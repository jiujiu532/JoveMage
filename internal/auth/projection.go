package auth

import (
	"fmt"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
)

// IsRetainedChannelID 报告渠道 ID 是否属于首版唯一保留的三个渠道（chatgpt / vivify / igly）。
func IsRetainedChannelID(channelID string) bool {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	for _, retained := range channels.TargetRetainedChannelIDs {
		if cid == retained {
			return true
		}
	}
	return false
}

// MaskKeyPrefix 从完整 sk-... 密钥生成非敏感展示掩码（如 sk-...a1b2），绝不包含完整密钥原文。
func MaskKeyPrefix(rawKey string) string {
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "sk-") && len(trimmed) >= 12 {
		return "sk-..." + trimmed[len(trimmed)-4:]
	}
	if len(trimmed) >= 8 {
		return trimmed[:3] + "..." + trimmed[len(trimmed)-2:]
	}
	return "sk-****"
}

// PublicAPIKey 生成单把无角色独立应用 API Key 的脱敏公开投影：
// 绝不包含明文 key、key_hash 或任何历史 role 字段。
func PublicAPIKey(reg *channels.Registry, raw map[string]any) map[string]any {
	if raw == nil {
		return nil
	}
	role := strings.ToLower(strings.TrimSpace(authString(raw["role"])))
	if role == legacyAdminRole {
		return nil
	}
	keyHash := authString(raw["key_hash"])
	if keyHash == "" {
		return nil
	}
	id := authString(raw["id"])
	if id == "" {
		id = keyIDFromStoredHash(keyHash)
	}
	name := authString(raw["name"])
	if name == "" {
		name = "应用密钥"
	}
	keyPrefix := sanitizeStoredKeyPrefix(authString(raw["key_prefix"]))

	var rotatedAt any
	if value := authString(raw["rotated_at"]); value != "" {
		rotatedAt = value
	}
	var lastUsedAt any
	if value := authString(raw["last_used_at"]); value != "" {
		lastUsedAt = value
	}
	return map[string]any{
		"id":               id,
		"name":             name,
		"key_prefix":       keyPrefix,
		"enabled":          keyEnabled(raw["enabled"]),
		"allowed_channels": NormalizeScopeForDisplay(reg, raw["allowed_channels"]),
		"allowed_routes":   normalizeAllowedRoutesForDisplay(raw["allowed_routes"]),
		"ip_allow":         normalizeIPListForDisplay(raw["ip_allow"]),
		"ip_deny":          normalizeIPListForDisplay(raw["ip_deny"]),
		"created_at":       authString(raw["created_at"]),
		"rotated_at":       rotatedAt,
		"last_used_at":     lastUsedAt,
	}
}

// NormalizeAllowedRoutes 校验并归一化应用 API Key 的可选 ChatGPT 执行线路白名单：
//   - 仅允许 "web" / "codex"（小写去重）；
//   - nil 或空切片统一返回 nil, nil（表示不限线路、自动分流）；
//   - 包含其他值或非法类型返回明确的中文校验错误（*ValidationError）。
func NormalizeAllowedRoutes(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case []string:
		items = make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, item)
		}
	default:
		return nil, &ValidationError{Message: "allowed_routes 必须是字符串数组"}
	}
	if len(items) == 0 {
		return nil, nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, &ValidationError{Message: "allowed_routes 元素必须是字符串"}
		}
		route := strings.ToLower(strings.TrimSpace(text))
		if route == "" {
			return nil, &ValidationError{Message: "allowed_routes 包含空白线路名"}
		}
		if route != "web" && route != "codex" {
			return nil, &ValidationError{Message: fmt.Sprintf("allowed_routes 包含不支持的线路：%s（仅允许 web、codex）", route)}
		}
		if _, dup := seen[route]; dup {
			continue
		}
		seen[route] = struct{}{}
		out = append(out, route)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// normalizeAllowedRoutesForDisplay 用于只读鉴权与展示投影，容错过滤历史或缺失字段，未配置返回 nil。
func normalizeAllowedRoutesForDisplay(raw any) []string {
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case []string:
		items = make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, item)
		}
	default:
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		route := strings.ToLower(strings.TrimSpace(authString(item)))
		if route != "web" && route != "codex" {
			continue
		}
		if _, dup := seen[route]; dup {
			continue
		}
		seen[route] = struct{}{}
		out = append(out, route)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeStoredKeyPrefix(prefix string) string {
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "...") || strings.Contains(trimmed, "****") {
		if len(trimmed) <= 20 {
			return trimmed
		}
	}
	return MaskKeyPrefix(trimmed)
}

// NormalizeScopeForDisplay 对只读展示的 allowed_channels 进行归一化：
//   - 非列表 / nil / 原为空列表 → nil（JSON null，表示允许全部保留渠道）；
//   - 原本显式限制了非空渠道列表，但过滤已删除/未知渠道后无有效保留渠道 → 返回非 nil 空切片 []string{}（JSON []，表示 0 个可用保留渠道，防止管理台误判为全渠道无限制而静默提权）；
//   - 其余情况仅保留合法保留渠道 ID，小写去重。
func NormalizeScopeForDisplay(reg *channels.Registry, raw any) []string {
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case []string:
		items = make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, item)
		}
	default:
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(items))
	hadNonBlankEntry := false
	for _, item := range items {
		cid := strings.ToLower(strings.TrimSpace(authString(item)))
		if cid == "" {
			continue
		}
		hadNonBlankEntry = true
		if _, exists := seen[cid]; exists {
			continue
		}
		if !IsRetainedChannelID(cid) {
			continue
		}
		if reg != nil {
			if _, ok := reg.Get(cid); !ok {
				continue
			}
		}
		seen[cid] = struct{}{}
		out = append(out, cid)
	}
	if len(out) == 0 {
		if hadNonBlankEntry {
			return []string{}
		}
		return nil
	}
	return out
}

// authString 将 nil/空白归一化为空串并去除首尾空白。
func authString(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(asAuthString(value))
}
