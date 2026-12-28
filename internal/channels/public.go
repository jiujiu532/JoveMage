package channels

import (
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
)

func ListPublic(reg *Registry, cfg *config.Store, accounts []map[string]any, now time.Time) []map[string]any {
	if reg == nil {
		reg = Default()
	}
	out := make([]map[string]any, 0)
	freshness := FreshnessSeconds(cfg, nil)
	bypass := reg.BypassIDs()
	for _, entry := range reg.ListLive(cfg) {
		out = append(out, PublicDescriptor(entry, accounts, bypass, now, freshness))
	}
	return out
}

func PublicDescriptor(entry Descriptor, accounts []map[string]any, bypass map[string]struct{}, now time.Time, freshnessSeconds int) map[string]any {
	payload := entry.Public()
	matched := accountsForChannel(accounts, entry.ID, bypass)
	payload["account_count"] = len(matched)
	healthy, normal := poolCounts(matched, now, freshnessSeconds)
	payload["healthy_count"] = healthy
	payload["normal_count"] = normal
	if entry.CredentialType == "cookie" {
		payload["freshness_kind"] = "cookie_refresh"
	} else {
		payload["freshness_kind"] = "token_check"
	}
	payload["circuit"] = map[string]any{"open": false, "until": 0.0, "fail_count": 0}
	if entry.MeterKind == "credits" {
		payload["credits_total"] = creditsTotal(matched)
	}
	return payload
}

// accountsForChannel 按 source_type 与 channel_id 将账号精确归属到目标渠道。
// 已删除旧渠道（firefly/gptimage2/elss/tokshub）、未知来源或 source_type 与 channel_id 冲突的账号
// 绝不会回落计入 chatgpt 或其他保留渠道。
func accountsForChannel(accounts []map[string]any, channelID string, bypass map[string]struct{}) []map[string]any {
	want := strings.ToLower(strings.TrimSpace(channelID))
	out := make([]map[string]any, 0)
	if want == "" {
		return out
	}
	for _, account := range accounts {
		if account == nil {
			continue
		}
		rawSource := asCatalogString(account["source_type"])
		rawChannel := asCatalogString(account["channel_id"])
		if rawAccountBelongsToChannel(rawSource, rawChannel, want, bypass) {
			out = append(out, account)
		}
	}
	return out
}

func rawAccountBelongsToChannel(rawSource, rawChannel, wantChannel string, bypass map[string]struct{}) bool {
	src := strings.ToLower(strings.TrimSpace(rawSource))
	ch := strings.ToLower(strings.TrimSpace(rawChannel))

	isKnownNonDefault := func(id string) bool {
		if id == "" || id == DefaultID {
			return false
		}
		if _, ok := bypass[id]; ok {
			return true
		}
		for _, retained := range TargetRetainedChannelIDs {
			if retained != DefaultID && retained == id {
				return true
			}
		}
		return false
	}

	deriveChannel := func(source string) (string, bool) {
		switch source {
		case "", "web", "codex", "chatgpt":
			return DefaultID, true
		default:
			if isKnownNonDefault(source) {
				return source, true
			}
			return "", false
		}
	}

	if ch != "" {
		if ch != wantChannel {
			return false
		}
		if ch != DefaultID && !isKnownNonDefault(ch) {
			return false
		}
		if src == "" {
			return true
		}
		derived, ok := deriveChannel(src)
		return ok && derived == ch
	}

	derived, ok := deriveChannel(src)
	return ok && derived == wantChannel
}

func FreshnessSeconds(cfg *config.Store, override any) int {
	fallbackMinutes := 5
	if cfg != nil {
		fallbackMinutes = cfg.Int("refresh_account_interval_minute", 5)
	}
	fallback := fallbackMinutes * 60
	if fallback < 60 {
		fallback = 60
	}
	if override == nil || override == "" {
		return fallback
	}
	switch override.(type) {
	case bool:
		return fallback
	}
	n := int(asCatalogFloat(override))
	if n <= 0 {
		return fallback
	}
	if n < 60 {
		return 60
	}
	return n
}

func ParseRemoteCheckedAt(value any) (time.Time, bool) {
	raw := strings.TrimSpace(asCatalogString(value))
	if raw == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05",
	}
	normalized := strings.ReplaceAll(raw, "Z", "+00:00")
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
		if parsed, err := time.Parse(layout, normalized); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func RemoteCheckIsFresh(value any, now time.Time, freshnessSeconds int) bool {
	checkedAt, ok := ParseRemoteCheckedAt(value)
	if !ok {
		return false
	}
	age := now.UTC().Sub(checkedAt)
	return age >= 0 && age <= time.Duration(freshnessSeconds)*time.Second
}

func poolCounts(accounts []map[string]any, now time.Time, freshnessSeconds int) (healthy, normal int) {
	for _, account := range accounts {
		if rawEnabled, exists := account["enabled"]; exists && rawEnabled != nil && !asCatalogBoolDefault(rawEnabled, true) {
			continue
		}
		status := strings.TrimSpace(asCatalogString(account["status"]))
		if status != "正常" {
			continue
		}
		normal++
		if RemoteCheckIsFresh(account["last_remote_checked_at"], now, freshnessSeconds) {
			healthy++
		}
	}
	return healthy, normal
}

func creditsTotal(accounts []map[string]any) int {
	total := 0
	for _, account := range accounts {
		if amount, ok := nonNegInt(account["remaining_credits"]); ok {
			total += amount
			continue
		}
		credits := mapOf(account["credits"])
		if credits == nil {
			credits = mapOf(account["credits_balance"])
		}
		if credits != nil {
			found := false
			for _, key := range []string{"available", "remaining", "total"} {
				if amount, ok := nonNegInt(credits[key]); ok {
					total += amount
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		if amount, ok := nonNegInt(account["quota"]); ok {
			total += amount
		}
	}
	return total
}

func mapOf(value any) map[string]any {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	return typed
}

func nonNegInt(value any) (int, bool) {
	if value == nil || value == "" {
		return 0, false
	}
	n := int(asCatalogFloat(value))
	if n < 0 {
		n = 0
	}
	return n, true
}
