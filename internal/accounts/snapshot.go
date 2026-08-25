package accounts

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

const (
	StatusNormal     = "正常"
	StatusLimited    = "限流"
	StatusAbnormal   = "异常"
	StatusDisabled   = "禁用"
	StatusActive     = "active"
	StatusInvalid    = "invalid"
	StatusDisabledEN = "disabled"
	StatusDeleted    = "deleted"

	AvailabilityCurrent     Availability = "current"
	AvailabilityEstimated   Availability = "estimated"
	AvailabilityUnconfirmed Availability = "unconfirmed"
	AvailabilityUnavailable Availability = "unavailable"

	DefaultFreshness = 5 * time.Minute
	MinFreshness     = 60 * time.Second
)

type Availability string

// AccountSnapshot 是号池公共视图：不含 meter/probe 私有规则，只描述可调度事实。
type AccountSnapshot struct {
	ID                string
	AccessToken       string
	SourceType        string
	ChannelID         string
	Status            string
	PlanType          string
	Quota             int
	ImageQuotaUnknown bool
	LastRemoteChecked time.Time
	InFlight          int
	Fields            map[string]any
}

func (a AccountSnapshot) Identity() string {
	if strings.TrimSpace(a.ID) != "" {
		return strings.TrimSpace(a.ID)
	}
	return opaqueAccountID(a.AccessToken)
}

func opaqueAccountID(token string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return "token:" + hex.EncodeToString(digest[:])[:10]
}

func looksLikeCredentialID(value string) bool {
	text := strings.TrimSpace(value)
	if strings.HasPrefix(text, "eyJ") && strings.Count(text, ".") == 2 {
		return true
	}
	return strings.HasPrefix(strings.ToLower(text), "bearer ")
}

func (a AccountSnapshot) clone() AccountSnapshot {
	out := a
	if a.Fields != nil {
		out.Fields = cloneMap(a.Fields)
	}
	return out
}

func NormalizeSourceType(value string) string {
	text := strings.ToLower(strings.TrimSpace(value))
	if text == "" {
		return "web"
	}
	return text
}

func ChannelIDOf(sourceType, channelID string) string {
	if id := strings.ToLower(strings.TrimSpace(channelID)); id != "" {
		return id
	}
	source := NormalizeSourceType(sourceType)
	switch source {
	case "web", "codex", "chatgpt":
		return "chatgpt"
	default:
		return source
	}
}

func MatchesChannel(sourceType, channelID, wantChannel string) bool {
	want := strings.ToLower(strings.TrimSpace(wantChannel))
	if want == "" {
		return true
	}
	if strings.ToLower(strings.TrimSpace(channelID)) == want {
		return true
	}
	source := NormalizeSourceType(sourceType)
	if source == want {
		return true
	}
	if want == "chatgpt" {
		return source == "web" || source == "codex" || source == "chatgpt"
	}
	return false
}

func NormalizeStatus(value string) string {
	return strings.TrimSpace(value)
}

func IsBlockedStatus(status string) bool {
	switch NormalizeStatus(status) {
	case StatusDisabled, StatusLimited, StatusAbnormal, StatusInvalid, StatusDisabledEN, StatusDeleted:
		return true
	default:
		return false
	}
}

func IsNormalStatus(status string) bool {
	return NormalizeStatus(status) == StatusNormal
}

func IsLimitedStatus(status string) bool {
	return NormalizeStatus(status) == StatusLimited
}

func IsDeadStatus(status string) bool {
	switch NormalizeStatus(status) {
	case StatusDisabled, StatusAbnormal, StatusInvalid, StatusDisabledEN, StatusDeleted:
		return true
	default:
		return false
	}
}

// IsBypassSourceType 非默认号池（Firefly 等旁路渠道）。空 Filter 必须排除它们。
func IsBypassSourceType(sourceType, channelID string) bool {
	id := ChannelIDOf(sourceType, channelID)
	return id != "chatgpt"
}

// TextSelectable 对齐 Python get_text_access_token：排除禁用/异常，限流号仍可进文本池。
func TextSelectable(account AccountSnapshot) bool {
	if account.Identity() == "" {
		return false
	}
	return !IsDeadStatus(account.Status)
}

// ImageSelectable 对齐图片选号：排除限流/禁用/异常，不读 credits/meter。
func ImageSelectable(account AccountSnapshot) bool {
	if account.Identity() == "" {
		return false
	}
	status := NormalizeStatus(account.Status)
	if IsBlockedStatus(status) {
		return false
	}
	if status == StatusNormal || status == StatusActive || status == "" {
		return true
	}
	if account.ImageQuotaUnknown {
		return true
	}
	return account.Quota > 0
}

// Selectable 默认按图片口径，避免误把限流号送进占槽路径。
func Selectable(account AccountSnapshot) bool {
	return ImageSelectable(account)
}

func FreshnessWindow(value time.Duration) time.Duration {
	if value <= 0 {
		return DefaultFreshness
	}
	if value < MinFreshness {
		return MinFreshness
	}
	return value
}

func IsFresh(checkedAt time.Time, now time.Time, freshness time.Duration) bool {
	if checkedAt.IsZero() || now.IsZero() {
		return false
	}
	age := now.Sub(checkedAt)
	return age >= 0 && age <= FreshnessWindow(freshness)
}

func Classify(account AccountSnapshot, now time.Time, freshness time.Duration) Availability {
	if !IsNormalStatus(account.Status) {
		if Selectable(account) {
			return AvailabilityEstimated
		}
		return AvailabilityUnavailable
	}
	if IsFresh(account.LastRemoteChecked, now, freshness) {
		return AvailabilityCurrent
	}
	return AvailabilityUnconfirmed
}

type Metrics struct {
	CurrentQuota         int
	CurrentAvailable     int
	EstimatedQuota       int
	EstimatedAvailable   int
	UnconfirmedAvailable int
	UnknownQuotaCount    int
	FreshnessSeconds     int
	LastCheckedAt        *time.Time
	InFlight             int
}

func Evaluate(accounts []AccountSnapshot, now time.Time, freshness time.Duration) Metrics {
	window := FreshnessWindow(freshness)
	metrics := Metrics{FreshnessSeconds: int(window / time.Second)}
	var latest time.Time
	for _, account := range accounts {
		metrics.InFlight += account.InFlight
		if !account.LastRemoteChecked.IsZero() && (latest.IsZero() || account.LastRemoteChecked.After(latest)) {
			latest = account.LastRemoteChecked
		}
		if !IsNormalStatus(account.Status) {
			continue
		}
		metrics.EstimatedAvailable++
		if !account.ImageQuotaUnknown {
			metrics.EstimatedQuota += account.Quota
		}
		if IsFresh(account.LastRemoteChecked, now, window) {
			metrics.CurrentAvailable++
			if account.ImageQuotaUnknown {
				metrics.UnknownQuotaCount++
			} else {
				metrics.CurrentQuota += account.Quota
			}
		} else {
			metrics.UnconfirmedAvailable++
		}
	}
	if !latest.IsZero() {
		checked := latest.UTC()
		metrics.LastCheckedAt = &checked
	}
	return metrics
}

func SnapshotFromRaw(raw map[string]any) (AccountSnapshot, bool) {
	if raw == nil {
		return AccountSnapshot{}, false
	}
	token := strings.TrimSpace(asString(raw["access_token"]))
	if token == "" {
		token = strings.TrimSpace(asString(raw["accessToken"]))
	}
	if token == "" {
		return AccountSnapshot{}, false
	}
	source := NormalizeSourceType(asString(raw["source_type"]))
	id := strings.TrimSpace(asString(raw["account_id"]))
	if id == "" {
		id = strings.TrimSpace(asString(raw["id"]))
	}
	if id == "" || id == token || looksLikeCredentialID(id) {
		id = opaqueAccountID(token)
	}
	checked, _ := ParseTime(raw["last_remote_checked_at"])
	snapshot := AccountSnapshot{
		ID:                id,
		AccessToken:       token,
		SourceType:        source,
		ChannelID:         ChannelIDOf(source, asString(raw["channel_id"])),
		Status:            NormalizeStatus(asString(raw["status"])),
		PlanType:          strings.TrimSpace(asString(raw["type"])),
		Quota:             asInt(raw["quota"]),
		ImageQuotaUnknown: asBool(raw["image_quota_unknown"]),
		LastRemoteChecked: checked,
		Fields:            cloneMap(raw),
	}
	if snapshot.Status == "" {
		snapshot.Status = StatusNormal
	}
	return snapshot, true
}

func ParseTime(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		if typed.IsZero() {
			return time.Time{}, false
		}
		return typed.UTC(), true
	case *time.Time:
		if typed == nil || typed.IsZero() {
			return time.Time{}, false
		}
		return typed.UTC(), true
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return time.Time{}, false
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05.999999999Z07:00",
			"2006-01-02T15:04:05.999999",
			"2006-01-02T15:04:05",
			"2006-01-02 15:04:05",
		} {
			parsed, err := time.Parse(layout, text)
			if err != nil {
				continue
			}
			if parsed.Location() == time.Local {
				parsed = parsed.UTC()
			} else {
				parsed = parsed.UTC()
			}
			return parsed, true
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

func asString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func asInt(value any) int {
	switch typed := value.(type) {
	case nil:
		return 0
	case int:
		if typed < 0 {
			return 0
		}
		return typed
	case int64:
		if typed < 0 {
			return 0
		}
		return int(typed)
	case float64:
		if typed < 0 {
			return 0
		}
		return int(typed)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil || parsed < 0 {
			return 0
		}
		return int(parsed)
	default:
		return 0
	}
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "y", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func cloneMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}
