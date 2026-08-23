package storage

// Reader 是 Slice 1 的只读存储端口。实现不得写入 accounts / auth_keys / channel_usage。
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

// ProjectRecord 是对外投影：保留未知字段，仅把已知敏感键改成 [REDACTED]。
func ProjectRecord(raw map[string]any) map[string]any {
	out := cloneMap(raw)
	for key, value := range out {
		if !isSecretKey(key) {
			continue
		}
		text, ok := value.(string)
		if !ok || text == "" {
			continue
		}
		out[key] = "[REDACTED]"
	}
	return out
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
