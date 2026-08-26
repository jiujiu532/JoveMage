package storage

import (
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

// AdminProjectAccounts 是 admin-only account edit 投影：先 ProjectRecords 全量递归
// 脱敏（refresh/id token、cookie、nested credential 全部 [REDACTED]），再只恢复顶层
// access_token（管理台列表/编辑需要它定位账号，且它本来就是 admin 可见的）。
// 供 GET /api/accounts 与账号写响应 item/items 使用；禁止把 access_token 之外的
// credential 恢复或扩散到日志/错误/audit。
func AdminProjectAccounts(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		projected := ProjectRecord(item)
		if token := asString(item["access_token"]); token != "" {
			projected["access_token"] = token
		}
		out = append(out, projected)
	}
	return out
}
