package accounts

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	// CodexOAuthClientID 是 ChatGPT Codex OAuth 客户端 ID，用于从账号自身 JWT 只读识别 Codex 账号。
	CodexOAuthClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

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

// shanghaiZone 是账号每日生图软上限统计使用的固定东八区时区（Asia/Shanghai, UTC+8）。
var shanghaiZone = time.FixedZone("Asia/Shanghai", 8*3600)

// DailyImageDateInShanghai 返回指定时刻对应的东八区自然日字符串（YYYY-MM-DD）。
func DailyImageDateInShanghai(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.In(shanghaiZone).Format("2006-01-02")
}

// AccessTokenClaims 表示从账号自身 JWT access_token payload 中只读提取的非敏感声明。
type AccessTokenClaims struct {
	ClientID         string
	UserID           string
	PlanType         string
	IsWorkspace      bool
	ChatGPTAccountID string
}

// ParseAccessTokenClaims 使用标准 base64url 只读解析 JWT payload，提取 client_id、user_id、plan_type、
// is_workspace 与工作区 chatgpt_account_id。
// 仅当明确为工作区套餐（team/enterprise/edu/business/workspace 或非个人套餐下 is_workspace=true）且
// chatgpt_account_id 非空、不等于 user_id 且非邮箱/user-/凭据形态时，才填充 ChatGPTAccountID；
// 对 free/plus/pro 等个人号始终留空，避免污染 ChatGPT-Account-ID 工作区头护栏。
// 非三段式 JWT 或解码失败时返回零值与 false。
func ParseAccessTokenClaims(token string) (AccessTokenClaims, bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 || parts[1] == "" {
		return AccessTokenClaims{}, false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return AccessTokenClaims{}, false
	}
	var raw map[string]any
	if err := json.Unmarshal(payloadBytes, &raw); err != nil || raw == nil {
		return AccessTokenClaims{}, false
	}
	authObj, _ := raw["https://api.openai.com/auth"].(map[string]any)
	userID := firstNonEmptyTrim(
		mapString(authObj, "user_id"),
		asString(raw["user_id"]),
	)
	planType := firstNonEmptyTrim(
		mapString(authObj, "chatgpt_plan_type"),
		mapString(authObj, "plan_type"),
		asString(raw["chatgpt_plan_type"]),
		asString(raw["plan_type"]),
	)
	isWorkspace := (authObj != nil && asBool(authObj["is_workspace"])) || asBool(raw["is_workspace"])
	rawWSID := firstNonEmptyTrim(
		mapString(authObj, "chatgpt_account_id"),
		asString(raw["chatgpt_account_id"]),
	)

	var workspaceAccountID string
	lowerPlan := strings.ToLower(strings.TrimSpace(planType))
	allowWorkspace := false
	switch lowerPlan {
	case "team", "enterprise", "edu", "business", "workspace":
		allowWorkspace = true
	case "free", "plus", "pro":
		allowWorkspace = false
	default:
		allowWorkspace = isWorkspace
	}
	if allowWorkspace {
		workspaceAccountID = sanitizeWorkspaceAccountID(rawWSID, userID)
	}

	claims := AccessTokenClaims{
		ClientID: firstNonEmptyTrim(
			asString(raw["client_id"]),
			mapString(authObj, "client_id"),
		),
		UserID:           userID,
		PlanType:         planType,
		IsWorkspace:      isWorkspace,
		ChatGPTAccountID: workspaceAccountID,
	}
	return claims, true
}

func sanitizeWorkspaceAccountID(raw, userID string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || looksLikeCredentialID(trimmed) {
		return ""
	}
	if strings.Contains(trimmed, "@") || strings.Contains(trimmed, "|") || strings.Contains(trimmed, " ") {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "user-") || strings.HasPrefix(lower, "user_") || strings.HasPrefix(lower, "token:") {
		return ""
	}
	if uid := strings.TrimSpace(userID); uid != "" && strings.EqualFold(trimmed, uid) {
		return ""
	}
	return trimmed
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(asString(m[key]))
}

// resolveCodexMetadata 结合账号自身 JWT payload、source_type、显式 line 与 fields 计算 is_codex 与 client_id。
func resolveCodexMetadata(token, sourceType, channelID string, fields map[string]any) (isCodex bool, clientID string, claims AccessTokenClaims, hasClaims bool) {
	if ChannelIDOf(sourceType, channelID) != "chatgpt" {
		return false, "", AccessTokenClaims{}, false
	}
	explicitLine := strings.ToLower(strings.TrimSpace(mapString(fields, "line")))
	claims, hasClaims = ParseAccessTokenClaims(token)
	if hasClaims && claims.ClientID != "" {
		clientID = claims.ClientID
		switch explicitLine {
		case "web":
			isCodex = false
		case "codex":
			isCodex = true
		default:
			isCodex = (claims.ClientID == CodexOAuthClientID)
		}
		return isCodex, clientID, claims, true
	}
	clientID = strings.TrimSpace(mapString(fields, "client_id"))
	switch explicitLine {
	case "web":
		isCodex = false
	case "codex":
		isCodex = true
	default:
		isCodex = asBool(fields["is_codex"]) ||
			strings.EqualFold(strings.TrimSpace(sourceType), "codex") ||
			strings.EqualFold(clientID, CodexOAuthClientID)
	}
	return isCodex, clientID, claims, hasClaims
}

// syncChatGPTAccountMetadata 在导入、更新与刷新落盘时自动维护 ChatGPT 账号的 is_codex、client_id、
// chatgpt_account_id 与 plan_type/type 字段（非敏感元数据，保留在存储记录与管理端投影中）。
// resetIfUnclaimed 为 true（如替换 token 或变更 source_type）且新凭据不含 JWT client_id 时，
// 不沿用旧 item["is_codex"] 粘滞 true，而是严格按 explicitLine / source_type / client_id 重算。
func syncChatGPTAccountMetadata(item map[string]any, tokenReplaced bool, resetIfUnclaimed bool) {
	if item == nil {
		return
	}
	source := strings.TrimSpace(asString(item["source_type"]))
	channelID := ChannelIDOf(source, strings.TrimSpace(asString(item["channel_id"])))
	if channelID != "chatgpt" {
		delete(item, "is_codex")
		delete(item, "client_id")
		return
	}
	token := strings.TrimSpace(asString(item["access_token"]))
	claims, hasClaims := ParseAccessTokenClaims(token)
	explicitLine := strings.ToLower(strings.TrimSpace(asString(item["line"])))
	if hasClaims && claims.ClientID != "" {
		item["client_id"] = claims.ClientID
		switch explicitLine {
		case "web":
			item["is_codex"] = false
		case "codex":
			item["is_codex"] = true
		default:
			item["is_codex"] = (claims.ClientID == CodexOAuthClientID)
		}
	} else {
		if tokenReplaced {
			delete(item, "client_id")
		}
		clientID := strings.TrimSpace(asString(item["client_id"]))
		switch explicitLine {
		case "web":
			item["is_codex"] = false
		case "codex":
			item["is_codex"] = true
		default:
			if resetIfUnclaimed {
				item["is_codex"] = strings.EqualFold(source, "codex") ||
					strings.EqualFold(clientID, CodexOAuthClientID)
			} else {
				item["is_codex"] = asBool(item["is_codex"]) ||
					strings.EqualFold(source, "codex") ||
					strings.EqualFold(clientID, CodexOAuthClientID)
			}
		}
	}
	if tokenReplaced {
		if hasClaims && claims.ChatGPTAccountID != "" {
			item["chatgpt_account_id"] = claims.ChatGPTAccountID
		} else {
			// 新 token 非工作区或非 JWT 时清除旧工作区 ID，防止 Team 号换绑个人号后残留旧值。
			delete(item, "chatgpt_account_id")
		}
	} else if hasClaims && claims.ChatGPTAccountID != "" && strings.TrimSpace(asString(item["chatgpt_account_id"])) == "" {
		item["chatgpt_account_id"] = claims.ChatGPTAccountID
	}
	if hasClaims && claims.PlanType != "" && (tokenReplaced || strings.TrimSpace(asString(item["type"])) == "") {
		item["type"] = claims.PlanType
	}
}

// AccountSnapshot 是号池公共视图：不含 meter/probe 私有规则，只描述可调度事实。
// 同时承载与持久 Status（正常/异常/禁用）解耦的运行时分级限制（生图冷却、上传冷却、人工验证暂停）。
type AccountSnapshot struct {
	ID                string
	AccessToken       string
	SourceType        string
	ChannelID         string
	IsCodex           bool
	Status            string
	PlanType          string
	Quota             int
	ImageQuotaUnknown bool
	LastRemoteChecked time.Time
	InFlight          int
	Fields            map[string]any

	// 东八区自然日生图用量软上限追踪（YYYY-MM-DD）
	DailyImageDate  string
	DailyImageCount int

	// 运行时分级限制（与持久 Status 解耦，使用可控时钟判定）
	ImageCooldownUntil   time.Time
	ImageCooldownSetAt   time.Time
	UploadCooldownUntil  time.Time
	UploadCooldownSetAt  time.Time
	VerificationRequired bool
	VerificationReason   string
	VerificationSetAt    time.Time
}

// IsRetainedChannelID 报告渠道是否为首版保留的三个合法渠道之一（复用 channels.TargetRetainedChannelIDs）。
func IsRetainedChannelID(channelID string) bool {
	want := strings.ToLower(strings.TrimSpace(channelID))
	if want == "" {
		return false
	}
	for _, id := range channels.TargetRetainedChannelIDs {
		if want == id {
			return true
		}
	}
	return false
}

// IsDeletedChannelID 报告渠道是否属于必须彻底拒绝的已删除旧渠道（复用 channels.TargetDeletedChannelIDs）。
func IsDeletedChannelID(channelID string) bool {
	want := strings.ToLower(strings.TrimSpace(channelID))
	if want == "" {
		return false
	}
	for _, id := range channels.TargetDeletedChannelIDs {
		if want == id {
			return true
		}
	}
	return false
}

// IsValidAccountSourceType 报告显式传入的 source_type 是否属于合法保留来源。
func IsValidAccountSourceType(sourceType string) bool {
	switch strings.ToLower(strings.TrimSpace(sourceType)) {
	case "web", "codex", "chatgpt", "vivify", "igly":
		return true
	default:
		return false
	}
}

// ResolveAccountSourceAndChannel 严格解析并校验账号的 source_type 与 channel_id。
// 拒绝已删除旧渠道、未知渠道以及错配组合，绝不静默回落到 chatgpt。
func ResolveAccountSourceAndChannel(rawSource, rawChannel string) (sourceType, channelID string, ok bool) {
	src := strings.ToLower(strings.TrimSpace(rawSource))
	ch := strings.ToLower(strings.TrimSpace(rawChannel))

	if ch != "" && !IsRetainedChannelID(ch) {
		return "", "", false
	}
	if src != "" && !IsValidAccountSourceType(src) {
		return "", "", false
	}

	switch {
	case src == "" && ch == "":
		return "web", "chatgpt", true
	case src == "" && ch != "":
		if ch == "chatgpt" {
			return "web", "chatgpt", true
		}
		return ch, ch, true
	case src != "" && ch == "":
		return src, ChannelIDOf(src, ""), true
	default:
		derived := ChannelIDOf(src, "")
		if derived != ch {
			return "", "", false
		}
		return src, ch, true
	}
}

func (a AccountSnapshot) Identity() string {
	if strings.TrimSpace(a.ID) != "" {
		return strings.TrimSpace(a.ID)
	}
	if strings.TrimSpace(a.AccessToken) != "" {
		return opaqueAccountID(a.AccessToken)
	}
	if sessionTok := rawSessionToken(a.Fields); sessionTok != "" {
		return opaqueAccountID(sessionTok)
	}
	if cookie := rawCookie(a.Fields); cookie != nil && nonEmptyCredentialValue(cookie) {
		return opaqueCookieID(cookie)
	}
	return ""
}

func opaqueAccountID(secret string) string {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(trimmed))
	return "token:" + hex.EncodeToString(digest[:])[:10]
}

// opaqueCookieID 为仅携带 cookie 的保留渠道账号（如 Vivify / igly）派生稳定的不透明
// token:<sha256前10位> 账号 ID，对结构化或字符串 cookie 做确定性序列化，绝不暴露明文。
func opaqueCookieID(cookie any) string {
	text := canonicalCookie(cookie)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return opaqueAccountID(text)
}

func rawSessionToken(fields map[string]any) string {
	if fields == nil {
		return ""
	}
	if tok := strings.TrimSpace(asString(fields["session_token"])); tok != "" {
		return tok
	}
	return strings.TrimSpace(asString(fields["sessionToken"]))
}

// canonicalCookie 把 cookie 的 string/list/map 形态确定性序列化为字符串，
// map 键按字典序排列，保证同一结构两次调用得到相同指纹。
func canonicalCookie(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := canonicalCookie(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			switch key {
			case "name", "value":
				if text := strings.TrimSpace(asString(typed[key])); text != "" {
					parts = append(parts, key+"="+text)
				}
			default:
				if text := canonicalCookie(typed[key]); text != "" {
					parts = append(parts, key+"="+text)
				}
			}
		}
		return strings.Join(parts, "; ")
	default:
		return strings.TrimSpace(asString(value))
	}
}

func rawCookie(fields map[string]any) any {
	if fields == nil {
		return nil
	}
	if cookie, ok := fields["cookie"]; ok && nonEmptyCredentialValue(cookie) {
		return cookie
	}
	if cookies, ok := fields["cookies"]; ok && nonEmptyCredentialValue(cookies) {
		return cookies
	}
	return nil
}

func looksLikeCredentialID(value string) bool {
	text := strings.TrimSpace(value)
	if strings.HasPrefix(text, "eyJ") && strings.Count(text, ".") == 2 {
		return true
	}
	lower := strings.ToLower(text)
	return strings.HasPrefix(lower, "bearer ") || strings.Contains(text, "=") && strings.Contains(text, ";")
}

func (a AccountSnapshot) clone() AccountSnapshot {
	out := a
	if a.Fields != nil {
		out.Fields = cloneMap(a.Fields)
	}
	return out
}

// InImageCooldown 报告账号在给定时刻是否处于生图运行时冷却中。
func (a AccountSnapshot) InImageCooldown(now time.Time) bool {
	if a.ImageCooldownUntil.IsZero() || now.IsZero() {
		return false
	}
	return now.UTC().Before(a.ImageCooldownUntil)
}

// InUploadCooldown 报告账号在给定时刻是否处于参考图上传运行时冷却中。
func (a AccountSnapshot) InUploadCooldown(now time.Time) bool {
	if a.UploadCooldownUntil.IsZero() || now.IsZero() {
		return false
	}
	return now.UTC().Before(a.UploadCooldownUntil)
}

// IsVerificationPaused 报告账号是否处于待人工验证暂停状态。
func (a AccountSnapshot) IsVerificationPaused() bool {
	return a.VerificationRequired
}

// ReachedDailyLimit 报告账号在固定东八区自然日是否已达到每日生图软上限。
func (a AccountSnapshot) ReachedDailyLimit(limit int, now time.Time) bool {
	if limit <= 0 {
		return false
	}
	today := DailyImageDateInShanghai(now)
	return strings.TrimSpace(a.DailyImageDate) == today && a.DailyImageCount >= limit
}

// RuntimeBlockedFor 判断账号在给定时刻是否因运行时限制而不可用于当前操作。
// 上传冷却仅阻塞需要上传参考图的操作（如 edit），纯文生图（requireUpload=false）仍正常可选。
func (a AccountSnapshot) RuntimeBlockedFor(requireUpload bool, now time.Time) bool {
	if a.VerificationRequired {
		return true
	}
	if a.InImageCooldown(now) {
		return true
	}
	if requireUpload && a.InUploadCooldown(now) {
		return true
	}
	return false
}

// IsDisabledAccount 报告账号持久状态是否为禁用或显式设置了 enabled=false。
func IsDisabledAccount(account AccountSnapshot) bool {
	switch NormalizeStatus(account.Status) {
	case StatusDisabled, StatusDisabledEN:
		return true
	}
	if account.Fields != nil {
		if raw, exists := account.Fields["enabled"]; exists && raw != nil {
			if !asBoolWithDefault(raw, true) {
				return true
			}
		}
	}
	return false
}

func asBoolWithDefault(value any, def bool) bool {
	switch typed := value.(type) {
	case nil:
		return def
	case bool:
		return typed
	case string:
		trimmed := strings.ToLower(strings.TrimSpace(typed))
		if trimmed == "" {
			return def
		}
		switch trimmed {
		case "0", "false", "no", "n", "off":
			return false
		case "1", "true", "yes", "y", "on":
			return true
		default:
			return def
		}
	default:
		return asBool(value)
	}
}

// ApplyQuotaObservation 将一次远端额度观测结果单调地应用到账号快照：
//   - 若观测时间早于已有的 LastRemoteChecked（乱序迟到观测），拒绝回退覆盖；
//   - 已知零值（!unknown && observedQuota != nil && *observedQuota == 0）必须保留 Quota=0、
//     ImageQuotaUnknown=false，并在非死号时标记 StatusLimited，绝不被旧正数保留或当成未知放行；
//   - 已知正余额（*observedQuota > 0）更新余额并在原为 StatusLimited 时恢复 StatusNormal；
//   - 未知余额（unknown == true）设 Quota=0、ImageQuotaUnknown=true。
func ApplyQuotaObservation(account AccountSnapshot, observedQuota *int, unknown bool, observedAt time.Time) AccountSnapshot {
	if !observedAt.IsZero() {
		observedAt = observedAt.UTC()
	}
	if !observedAt.IsZero() && !account.LastRemoteChecked.IsZero() && observedAt.Before(account.LastRemoteChecked) {
		return account
	}
	if !observedAt.IsZero() {
		account.LastRemoteChecked = observedAt
	}
	if unknown {
		account.Quota = 0
		account.ImageQuotaUnknown = true
		if IsLimitedStatus(account.Status) {
			account.Status = StatusNormal
		}
		return account
	}
	if observedQuota == nil {
		return account
	}
	q := *observedQuota
	if q < 0 {
		q = 0
	}
	account.Quota = q
	account.ImageQuotaUnknown = false
	if q == 0 {
		if !IsDeadStatus(account.Status) {
			account.Status = StatusLimited
		}
	} else if IsLimitedStatus(account.Status) {
		account.Status = StatusNormal
	}
	return account
}

// SanitizeReason 对记录到快照上的验证暂停或错误提示执行脱敏。
func SanitizeReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return ""
	}
	return observability.RedactAuth(trimmed, 300)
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

// IsKnownStatus 报告 status 是否为项目已知的账号状态枚举（Python/Vue 兼容）。
func IsKnownStatus(value string) bool {
	switch NormalizeStatus(value) {
	case StatusNormal, StatusLimited, StatusAbnormal, StatusDisabled,
		StatusActive, StatusInvalid, StatusDisabledEN, StatusDeleted:
		return true
	}
	return false
}

// IsBypassSourceType 报告账号是否属于非默认 ChatGPT 池的独立保留渠道（vivify / igly）。
// 空 Filter 必须排除它们，防止跨渠道误调度。
func IsBypassSourceType(sourceType, channelID string) bool {
	id := ChannelIDOf(sourceType, channelID)
	return id != "chatgpt"
}

// TextSelectable 排除禁用/异常账号及待人工验证暂停账号。
func TextSelectable(account AccountSnapshot) bool {
	if account.Identity() == "" || account.VerificationRequired || IsDisabledAccount(account) {
		return false
	}
	return !IsDeadStatus(account.Status)
}

// ImageSelectable 对齐图片选号：排除限流/禁用/异常及待人工验证暂停账号。
func ImageSelectable(account AccountSnapshot) bool {
	if account.Identity() == "" || account.VerificationRequired || IsDisabledAccount(account) {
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
	if account.RuntimeBlockedFor(false, now) || IsDisabledAccount(account) {
		return AvailabilityUnavailable
	}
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
		if !IsNormalStatus(account.Status) || IsDisabledAccount(account) || account.VerificationRequired || account.InImageCooldown(now) {
			continue
		}
		// 若已新鲜确认额度为已知零（!ImageQuotaUnknown && Quota == 0 && IsFresh），
		// 该账号实际上已无可用图片额度，不得虚增 CurrentAvailable 或 EstimatedAvailable。
		fresh := IsFresh(account.LastRemoteChecked, now, window)
		if fresh && !account.ImageQuotaUnknown && account.Quota <= 0 {
			continue
		}
		metrics.EstimatedAvailable++
		if !account.ImageQuotaUnknown {
			metrics.EstimatedQuota += account.Quota
		}
		if fresh {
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
	source, channelID, ok := ResolveAccountSourceAndChannel(
		asString(raw["source_type"]),
		asString(raw["channel_id"]),
	)
	if !ok {
		return AccountSnapshot{}, false
	}

	token := strings.TrimSpace(asString(raw["access_token"]))
	if token == "" {
		token = strings.TrimSpace(asString(raw["accessToken"]))
	}
	sessionTok := rawSessionToken(raw)
	cookie := rawCookie(raw)
	if token == "" && sessionTok == "" && !nonEmptyCredentialValue(cookie) {
		return AccountSnapshot{}, false
	}

	id := strings.TrimSpace(asString(raw["id"]))
	if id == "" {
		id = strings.TrimSpace(asString(raw["account_id"]))
	}
	if id == "" || id == token || id == sessionTok || looksLikeCredentialID(id) {
		switch {
		case token != "":
			id = opaqueAccountID(token)
		case sessionTok != "":
			id = opaqueAccountID(sessionTok)
		default:
			id = opaqueCookieID(cookie)
		}
	}

	checked, _ := ParseTime(raw["last_remote_checked_at"])
	verRequired := asBool(raw["verification_required"])
	verReason := ""
	var verSetAt time.Time
	if verRequired {
		verReason = SanitizeReason(asString(raw["verification_reason"]))
		if verReason == "" {
			verReason = "human verification required"
		}
		verSetAt, _ = ParseTime(raw["verification_set_at"])
	}
	fields := cloneMap(raw)
	if sessionTok != "" && asString(fields["session_token"]) == "" {
		fields["session_token"] = sessionTok
	}
	isCodex, clientID, claims, hasClaims := resolveCodexMetadata(token, source, channelID, fields)
	if channelID == "chatgpt" {
		fields["is_codex"] = isCodex
		if clientID != "" {
			fields["client_id"] = clientID
		}
		if hasClaims && claims.ChatGPTAccountID != "" && strings.TrimSpace(asString(fields["chatgpt_account_id"])) == "" {
			fields["chatgpt_account_id"] = claims.ChatGPTAccountID
		}
	}
	planType := strings.TrimSpace(asString(raw["type"]))
	if planType == "" {
		planType = strings.TrimSpace(asString(raw["plan_type"]))
	}
	if planType == "" && hasClaims && claims.PlanType != "" {
		planType = claims.PlanType
	}
	snapshot := AccountSnapshot{
		ID:                   id,
		AccessToken:          token,
		SourceType:           source,
		ChannelID:            channelID,
		IsCodex:              isCodex,
		Status:               NormalizeStatus(asString(raw["status"])),
		PlanType:             planType,
		Quota:                asInt(raw["quota"]),
		ImageQuotaUnknown:    asBool(raw["image_quota_unknown"]),
		LastRemoteChecked:    checked,
		Fields:               fields,
		DailyImageDate:       strings.TrimSpace(asString(raw["daily_image_date"])),
		DailyImageCount:      asInt(raw["daily_image_count"]),
		VerificationRequired: verRequired,
		VerificationReason:   verReason,
		VerificationSetAt:    verSetAt,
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
			parsed = parsed.UTC()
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
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil || parsed < 0 {
			return 0
		}
		return int(parsed)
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
