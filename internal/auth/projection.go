package auth

import (
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
)

// 本文件提供 Auth Users 的公开投影与渠道白名单显示归一化，供只读列表与
// C3a 写响应复用。与 Python auth_service._public_item / _normalize_allowed_channels
// 对齐：只接受 role=user 且带 key_hash 的记录；输出不含 key_hash 或明文 key。
//
// 注意：显示投影对未知渠道采取「静默丢弃」（与 Python 只读行为一致），而 C3a 写入
// 路径的渠道白名单校验（internal/auth/repository.go::validateScope）对未知渠道整体
// 拒绝，两者语义不同且不可混用。

// PublicUserKey 对齐 Python auth_service._normalize_item + _public_item：
// 仅接受 role=user 且带 key_hash 的记录；输出不含 key_hash / 明文 key。
// reg 为 nil 时不做渠道白名单过滤（保留原始合法 id）。
func PublicUserKey(reg *channels.Registry, raw map[string]any) map[string]any {
	if raw == nil {
		return nil
	}
	role := strings.ToLower(strings.TrimSpace(authString(raw["role"])))
	if role != RoleUser {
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
		name = "普通用户"
	}
	// last_used_at 对齐 Python 的 `_clean(...) or None`：缺省/空白时返回 null 而非空串。
	var lastUsedAt any
	if value := authString(raw["last_used_at"]); value != "" {
		lastUsedAt = value
	}
	return map[string]any{
		"id":               id,
		"name":             name,
		"role":             role,
		"enabled":          keyEnabled(raw["enabled"]),
		"created_at":       authString(raw["created_at"]),
		"last_used_at":     lastUsedAt,
		"allowed_channels": NormalizeScopeForDisplay(reg, raw["allowed_channels"]),
	}
}

// NormalizeScopeForDisplay 对齐 Python auth_service._normalize_allowed_channels：
// 非 list / 缺省 / 空 → nil（=全部）；仅保留注册表合法 id，小写去重。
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
	for _, item := range items {
		cid := strings.ToLower(strings.TrimSpace(authString(item)))
		if cid == "" {
			continue
		}
		if _, exists := seen[cid]; exists {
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
		return nil
	}
	return out
}

// authString 与 httpapi cleanString 对齐：nil/空白归一化为空串并去除首尾空白。
func authString(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(asAuthString(value))
}
