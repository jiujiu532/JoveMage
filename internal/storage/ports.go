package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/proxy"
)

// Reader 是 Slice 1 的只读存储端口。实现不得写入 accounts / auth_keys / channel_usage。
// 实现（如 JSONReader）经 jsonio UseNumber 解码，返回的 map[string]any 中所有
// JSON 数值字段类型为 json.Number；调用方应避免假定 float64/int，优先用
// json.Number 保留 >2^53 大整数精度，或通过 json.Number 的 Float64/Int64 显式转换。
type Reader interface {
	LoadAccounts() []map[string]any
	LoadAuthKeys() []map[string]any
	LoadChannelUsage() []map[string]any
	QueryChannelUsage(query UsageQuery) []map[string]any
	Backend() BackendInfo
}

type BackendInfo struct {
	Type    string
	OK      bool
	Status  string
	Reason  string
	Details map[string]any
}

func (b BackendInfo) Payload() map[string]any {
	health := map[string]any{
		"ok":     b.OK,
		"status": firstNonEmpty(b.Status, map[bool]string{true: "healthy", false: "unhealthy"}[b.OK]),
	}
	if b.Reason != "" {
		health["reason"] = b.Reason
	}
	for key, value := range b.Details {
		health[key] = value
	}
	return map[string]any{
		"backend": map[string]any{"type": firstNonEmpty(b.Type, "unknown")},
		"health":  health,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

type UsageQuery struct {
	AccountID string
	TraceID   string
	Channel   string
	// Operation 对应 channel_usage 记录的 action 字段，是管理台 usage 只读 API 的 operation 筛选入参。
	Operation string
	From      *float64
	To        *float64
	Limit     int
}

const (
	DailyAggregateNote = "daily_aggregate"
	DefaultUsageLimit  = 100
	MaxUsageLimit      = 1000
)

func IsAggregateRow(entry map[string]any) bool {
	if entry == nil {
		return false
	}
	if asString(entry["note"]) == DailyAggregateNote {
		return true
	}
	cost, ok := entry["cost"].(map[string]any)
	return ok && asBool(cost["aggregated"])
}

func FilterUsage(items []map[string]any, query UsageQuery) []map[string]any {
	matched := make([]map[string]any, 0)
	for _, item := range items {
		if item == nil {
			continue
		}
		if query.AccountID != "" && asString(item["account_id"]) != query.AccountID {
			continue
		}
		if query.TraceID != "" && asString(item["trace_id"]) != query.TraceID {
			continue
		}
		if query.Channel != "" && asString(item["channel"]) != query.Channel {
			continue
		}
		if query.Operation != "" && asString(item["action"]) != query.Operation {
			continue
		}
		ts := asFloat(item["ts"])
		if query.From != nil && ts < *query.From {
			continue
		}
		if query.To != nil && ts > *query.To {
			continue
		}
		matched = append(matched, cloneMap(item))
	}
	sortUsageNewestFirst(matched)
	limit := query.Limit
	if limit <= 0 {
		limit = DefaultUsageLimit
	}
	if limit > MaxUsageLimit {
		limit = MaxUsageLimit
	}
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return matched
}

// ProjectRecord 是对外投影：递归保留未知字段，仅把已知敏感键改成 [REDACTED]，
// 并把字符串值中的代理 URL userinfo 屏蔽为 [REDACTED]@。非敏感字段（如 provider
// fingerprint）保持不变；本函数不修改原始记录。
func ProjectRecord(raw map[string]any) map[string]any {
	out := cloneMap(raw)
	if out == nil {
		return map[string]any{}
	}
	for key, value := range out {
		out[key] = projectValue(key, value)
	}
	return out
}

func projectValue(key string, value any) any {
	if isSecretKey(key) && !isEmptyProjectValue(value) {
		return "[REDACTED]"
	}
	switch typed := value.(type) {
	case map[string]any:
		return ProjectRecord(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = projectValue("", item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = proxy.MaskProxyCredentials(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(typed))
		for i, item := range typed {
			out[i] = ProjectRecord(item)
		}
		return out
	case string:
		return proxy.MaskProxyCredentials(typed)
	default:
		return value
	}
}

func isEmptyProjectValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []any:
		return len(typed) == 0
	case []string:
		return len(typed) == 0
	case []map[string]any:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	default:
		return false
	}
}

func ProjectRecords(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		out = append(out, ProjectRecord(item))
	}
	return out
}

// AdminProjectAccounts 是 admin-only account edit 投影：先经 ProjectRecord 全量递归
// 脱敏（保留代理 URL 密码 [REDACTED]@、嵌套敏感字段与非白名单密钥严格脱敏），再只恢复
// 顶层四类上游账号凭据原文（access_token、refresh_token、cookie、session_token）供已登录
// 单管理员按需查看/复制/编辑，同时确保返回稳定不透明 id。
// 仅限已认证管理员账号接口使用；非管理员通用投影（ProjectRecord/ProjectRecords）、
// 日志、错误信息、监控与健康检查必须保持严格脱敏，禁止暴露任何凭据原文。
func AdminProjectAccounts(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		projected := ProjectRecord(item)
		for _, credKey := range []string{"access_token", "refresh_token", "session_token"} {
			if rawVal := asString(item[credKey]); rawVal != "" {
				projected[credKey] = rawVal
			}
		}
		if rawCookie, exists := item["cookie"]; exists && !isEmptyProjectValue(rawCookie) {
			projected["cookie"] = cloneRawAdminValue(rawCookie)
		}
		if resolvedID := resolveAdminAccountID(item); resolvedID != "" {
			projected["id"] = resolvedID
		} else if looksLikeCredentialAccountID(asString(projected["id"])) {
			delete(projected, "id")
		}
		out = append(out, projected)
	}
	return out
}

// resolveAdminAccountID 与 accounts.SnapshotFromRaw 严格保持同一 ID 派生口径：
// 当原始 id 为空时优先取非凭据形态的 account_id；若仍为空、等于 access_token/session_token
// 或疑似 JWT / Bearer / Cookie 凭据串，则回退 deriveOpaqueAccountID 派生稳定不透明 token:<sha256前10位>。
func resolveAdminAccountID(item map[string]any) string {
	if item == nil {
		return ""
	}
	token := strings.TrimSpace(asString(item["access_token"]))
	if token == "" {
		token = strings.TrimSpace(asString(item["accessToken"]))
	}
	sessionTok := strings.TrimSpace(asString(item["session_token"]))
	if sessionTok == "" {
		sessionTok = strings.TrimSpace(asString(item["sessionToken"]))
	}
	id := strings.TrimSpace(asString(item["id"]))
	if id == "" {
		id = strings.TrimSpace(asString(item["account_id"]))
	}
	if id == "" || id == token || id == sessionTok || looksLikeCredentialAccountID(id) {
		return deriveOpaqueAccountID(item)
	}
	return id
}

func looksLikeCredentialAccountID(value string) bool {
	text := strings.TrimSpace(value)
	if strings.HasPrefix(text, "eyJ") && strings.Count(text, ".") == 2 {
		return true
	}
	lower := strings.ToLower(text)
	return strings.HasPrefix(lower, "bearer ") || (strings.Contains(text, "=") && strings.Contains(text, ";"))
}

// cloneRawAdminValue 深拷贝结构化 cookie 等原始值，避免调用方修改投影结果污染原始 map。
func cloneRawAdminValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		cp := make(map[string]any, len(typed))
		for k, v := range typed {
			cp[k] = cloneRawAdminValue(v)
		}
		return cp
	case []any:
		cp := make([]any, len(typed))
		for i, v := range typed {
			cp[i] = cloneRawAdminValue(v)
		}
		return cp
	default:
		return value
	}
}

// deriveOpaqueAccountID 为缺失显式 id 的账号（如 Vivify / igly 仅携带 session_token 或 cookie 的原始记录）
// 派生与 accounts.SnapshotFromRaw 完全同口径的稳定不透明标识 `token:<sha256前10位>`，绝不暴露明文凭据。
func deriveOpaqueAccountID(item map[string]any) string {
	for _, k := range []string{"access_token", "accessToken", "session_token", "sessionToken"} {
		if tok := strings.TrimSpace(asString(item[k])); tok != "" {
			return hashOpaqueTokenID(tok)
		}
	}
	for _, k := range []string{"cookie", "cookies"} {
		if raw, exists := item[k]; exists && raw != nil {
			if text := canonicalCookieForID(raw); text != "" {
				return hashOpaqueTokenID(text)
			}
		}
	}
	return ""
}

func hashOpaqueTokenID(secret string) string {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return "token:" + hex.EncodeToString(sum[:])[:10]
}

func canonicalCookieForID(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := canonicalCookieForID(item); text != "" {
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
				if text := canonicalCookieForID(typed[key]); text != "" {
					parts = append(parts, key+"="+text)
				}
			}
		}
		return strings.Join(parts, "; ")
	default:
		return strings.TrimSpace(asString(value))
	}
}
