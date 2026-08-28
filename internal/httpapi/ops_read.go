package httpapi

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// 本文件实现管理台日志/监控/usage 只读 API 切片（admin-only，Bearer，非 /v1 使用 detail envelope）。
// 所有 handler 只读：只读取内存 logger / CallRecorder / UsageLedger 与 storage reader，
// 不写入 accounts/auth_keys/channel_usage/config/任何 data/ 文件，不产生持久化 writer。
//
// 约定：
//   - GET/HEAD 均可用，HEAD 不写响应体（protocol.WriteJSONFor 处理）。
//   - 分页统一 limit+offset，limit 有上限（runtime-logs 2000；monitor/usage 1000；logs 20000）。
//   - 筛选统一支持 channel、operation、trace_id 等只读维度。
//   - 敏感字段：日志 message 在写入内存时已脱敏；CallInfo.Error 在 Complete 时已 RedactAuth；
//     usage Entry 的 note/extra 在 Normalize 时已脱敏；channel_usage 原始 JSON 经 storage.ProjectRecord 投影；
//     /api/logs 的 detail 在投影时再次经过 observability.SanitizeValue 兜底脱敏。

const (
	opsLogsDefaultLimit = 200
	opsLogsMaxLimit     = 20000

	opsRuntimeLogsDefaultLimit = 300
	opsRuntimeLogsMaxLimit     = 2000

	opsMonitorDefaultLimit = 100
	opsMonitorMaxLimit     = 1000

	opsUsageDefaultLimit = 100
	opsUsageMaxLimit     = 1000

	// opsMonitorCapacity 对齐 observability.CallRecorder 的环形上限。
	opsMonitorCapacity = 1000
)

// adminReadOnly 是 ops_read 系列 handler 的公共前导：只允许 GET/HEAD 且要求 admin Bearer。
// 返回 false 时错误响应已写出，调用方应立即返回。
func (s *Server) adminReadOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return false
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return false
	}
	return true
}

// parseListPage 解析统一分页参数 limit/offset，应用默认值与上限。
// query 为 url.Values（GET 查询参数），避免与 admin.go 的 firstQuery 命名冲突。
func parseListPage(query url.Values, defaultLimit, maxLimit int) (offset, limit int) {
	limit = defaultLimit
	offset = 0
	if value := strings.TrimSpace(query.Get("limit")); value != "" {
		if n, err := strconv.Atoi(value); err == nil && n >= 1 {
			limit = n
		}
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if value := strings.TrimSpace(query.Get("offset")); value != "" {
		if n, err := strconv.Atoi(value); err == nil && n >= 0 {
			offset = n
		}
	}
	return offset, limit
}

// operationFilter 读取 operation 筛选入参；兼容 action 别名（channel_usage/ledger 字段名）。
func operationFilter(query url.Values) string {
	if value := strings.TrimSpace(query.Get("operation")); value != "" {
		return value
	}
	return strings.TrimSpace(query.Get("action"))
}

func parseFloatPtr(query url.Values, key string) *float64 {
	value := strings.TrimSpace(query.Get(key))
	if value == "" {
		return nil
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return nil
	}
	return &n
}

func (s *Server) ledger() *usage.Ledger {
	if s == nil || s.Ledger == nil {
		return usage.NewLedger()
	}
	return s.Ledger
}

func (s *Server) runtimeLogger() *observability.Logger {
	if s == nil || s.Logger == nil {
		return observability.NewLogger(nil)
	}
	return s.Logger
}

func beijingNowString() string {
	return time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05")
}

// handleAPIRuntimeLogs 兼容 Python GET /api/runtime-logs：读取内存 RuntimeLogger 记录，
// 支持 level/source/search 筛选与 limit 上限。source 仅 memory（Go 不读 Python 日志文件）。
func (s *Server) handleAPIRuntimeLogs(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	query := r.URL.Query()
	level := strings.ToLower(strings.TrimSpace(query.Get("level")))
	source := strings.ToLower(strings.TrimSpace(query.Get("source")))
	search := strings.ToLower(strings.TrimSpace(query.Get("search")))
	offset, limit := parseListPage(query, opsRuntimeLogsDefaultLimit, opsRuntimeLogsMaxLimit)

	records := s.runtimeLogger().Records(opsRuntimeLogsMaxLimit)
	filtered := make([]observability.Record, 0, len(records))
	for _, record := range records {
		if level != "" && strings.ToLower(record.Level) != level {
			continue
		}
		if source != "" && strings.ToLower(record.Source) != source {
			continue
		}
		if search != "" && !runtimeLogSearchable(record, search) {
			continue
		}
		filtered = append(filtered, record)
	}
	start := offset
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":   filtered[start:end],
		"total":   len(filtered),
		"limit":   limit,
		"offset":  offset,
		"sources": map[string]any{"memory": true, "files": []string{}},
	})
}

func runtimeLogSearchable(record observability.Record, search string) bool {
	haystack := strings.ToLower(strings.Join([]string{record.Time, record.Level, record.Message, record.Source}, " "))
	return strings.Contains(haystack, search)
}

// handleAPILogs 兼容 Python GET /api/logs：优先读取明确注入的 logs.jsonl 文件，文件
// 缺失时回退到内存 CallRecorder；两种来源均投影为 {id,time,type,summary,detail}，支持 Python list_page 的
// type/start_date/end_date/status/endpoint/model/account/conversation_id/search 筛选。
// 只读：不创建或修改 logs.jsonl、data/ 其它文件；空文件视为已存在并优先返回空结果。
func (s *Server) handleAPILogs(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	query := r.URL.Query()
	if s != nil && strings.TrimSpace(s.LogsPath) != "" {
		if raw, present := storage.ReadJSONLLogs(s.LogsPath); present {
			writeJSONLLogsPage(w, r, raw, query)
			return
		}
	}
	offset, limit := parseListPage(query, opsLogsDefaultLimit, opsLogsMaxLimit)

	calls := newestFirstCallInfos(s.calls().Snapshot())
	filtered := make([]map[string]any, 0, len(calls))
	facets := map[string]map[string]int{
		"statuses":  {},
		"endpoints": {},
		"models":    {},
		"accounts":  {},
	}
	stats := map[string]int{"total": 0, "success": 0, "failed": 0, "limited": 0, "image": 0}
	for _, call := range calls {
		if !matchesCallLog(call, query) {
			continue
		}
		filtered = append(filtered, callLogItem(call))
		accumulateCallLogStats(call, facets, stats)
	}
	total := len(filtered)
	stats["total"] = total

	start := offset
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	items := filtered[start:end]
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":        items,
		"total":        total,
		"limit":        limit,
		"offset":       offset,
		"has_more":     end < total,
		"facets_scope": "window",
		"stats_scope":  "window",
		"total_scope":  "window",
		"facets": map[string]any{
			"statuses":  facets["statuses"],
			"endpoints": facets["endpoints"],
			"models":    facets["models"],
			"accounts":  facets["accounts"],
		},
		"stats": map[string]any{
			"total":   stats["total"],
			"success": stats["success"],
			"failed":  stats["failed"],
			"limited": stats["limited"],
			"image":   stats["image"],
		},
	})
}

func writeJSONLLogsPage(w http.ResponseWriter, r *http.Request, raw []map[string]any, query url.Values) {
	ordered := newestFirstLogMaps(raw)
	filtered := make([]map[string]any, 0, len(ordered))
	facets := map[string]map[string]int{"statuses": {}, "endpoints": {}, "models": {}, "accounts": {}}
	stats := map[string]int{"total": 0, "success": 0, "failed": 0, "limited": 0, "image": 0}
	for _, item := range ordered {
		if !matchesJSONLog(item, query) {
			continue
		}
		filtered = append(filtered, projectJSONLog(item))
		accumulateJSONLogStats(item, facets, stats)
	}
	stats["total"] = len(filtered)
	offset, limit := parseListPage(query, opsLogsDefaultLimit, opsLogsMaxLimit)
	start := offset
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items": filtered[start:end], "total": len(filtered), "limit": limit, "offset": offset,
		"has_more": end < len(filtered), "facets_scope": "window", "stats_scope": "window", "total_scope": "window",
		"facets": map[string]any{"statuses": facets["statuses"], "endpoints": facets["endpoints"], "models": facets["models"], "accounts": facets["accounts"]},
		"stats":  map[string]any{"total": stats["total"], "success": stats["success"], "failed": stats["failed"], "limited": stats["limited"], "image": stats["image"]},
	})
}

func newestFirstLogMaps(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		out = append(out, items[i])
	}
	return out
}

func logDetail(item map[string]any) map[string]any {
	if detail, ok := item["detail"].(map[string]any); ok {
		return detail
	}
	return map[string]any{}
}

func logText(item map[string]any, key string) string {
	value, _ := logDetail(item)[key].(string)
	return strings.TrimSpace(value)
}

func logString(item map[string]any, key string) string {
	value, _ := item[key].(string)
	return strings.TrimSpace(value)
}

func logStatus(item map[string]any) string {
	status := strings.ToLower(logText(item, "status"))
	errorCode := strings.ToLower(logText(item, "error_code"))
	failureCode := strings.ToLower(logText(item, "failure_code"))
	if isLogLimited(status, errorCode, failureCode) {
		return "limited"
	}
	if status == "success" {
		return "success"
	}
	if status == "text_review" && errorCode == "" && failureCode == "" {
		return "unknown"
	}
	if status != "" || logText(item, "error") != "" || errorCode != "" || failureCode != "" {
		return "failed"
	}
	return "unknown"
}

func isLogLimited(values ...string) bool {
	for _, value := range values {
		if value == "429" || strings.Contains(value, "rate_limit") || strings.Contains(value, "quota") || strings.Contains(value, "limited") || strings.Contains(value, "限流") {
			return true
		}
	}
	return false
}

func matchesJSONLog(item map[string]any, query url.Values) bool {
	if value := strings.TrimSpace(query.Get("type")); value != "" && logString(item, "type") != value {
		return false
	}
	day := logString(item, "time")
	if len(day) > 10 {
		day = day[:10]
	}
	if value := strings.TrimSpace(query.Get("start_date")); value != "" && day < value {
		return false
	}
	if value := strings.TrimSpace(query.Get("end_date")); value != "" && day > value {
		return false
	}
	if value := strings.ToLower(strings.TrimSpace(query.Get("status"))); value != "" && logStatus(item) != value {
		return false
	}
	if value := strings.TrimSpace(query.Get("endpoint")); value != "" && logText(item, "endpoint") != value {
		return false
	}
	if value := strings.TrimSpace(query.Get("model")); value != "" && logText(item, "model") != value {
		return false
	}
	if value := strings.TrimSpace(query.Get("account")); value != "" && logText(item, "account_email") != value {
		return false
	}
	if value := strings.TrimSpace(query.Get("conversation_id")); value != "" && logText(item, "conversation_id") != value {
		return false
	}
	if value := strings.ToLower(strings.TrimSpace(query.Get("search"))); value != "" {
		haystack := strings.ToLower(logString(item, "id") + " " + logString(item, "time") + " " + logString(item, "type") + " " + logString(item, "summary"))
		for _, key := range []string{"endpoint", "model", "status", "key_id", "key_name", "account_email", "conversation_id", "request_text", "request_text_full", "error", "error_code", "reason", "stage"} {
			haystack += " " + logText(item, key)
		}
		if !strings.Contains(haystack, value) {
			return false
		}
	}
	return true
}

func projectJSONLog(item map[string]any) map[string]any {
	if projected, ok := observability.SanitizeValue(item).(map[string]any); ok {
		return projected
	}
	return map[string]any{}
}

func accumulateJSONLogStats(item map[string]any, facets map[string]map[string]int, stats map[string]int) {
	status := logStatus(item)
	facets["statuses"][status]++
	if endpoint := logText(item, "endpoint"); endpoint != "" {
		facets["endpoints"][endpoint]++
	}
	if model := logText(item, "model"); model != "" {
		facets["models"][model]++
	}
	if account := logText(item, "account_email"); account != "" {
		facets["accounts"][account]++
	}
	switch status {
	case "success":
		stats["success"]++
	case "failed":
		stats["failed"]++
	case "limited":
		stats["limited"]++
	}
	endpoint, model := strings.ToLower(logText(item, "endpoint")), strings.ToLower(logText(item, "model"))
	if strings.Contains(endpoint, "/images/") || (strings.Contains(endpoint, "/v1/chat") && strings.Contains(model, "image")) {
		stats["image"]++
	}
}

// 但内存 CallInfo 只含非敏感 IdentityID，因此匹配 key_id/identity_id 投影。
func matchesCallLog(call observability.CallInfo, query url.Values) bool {
	if typeFilter := strings.TrimSpace(query.Get("type")); typeFilter != "" && typeFilter != "call" {
		return false
	}
	startDate := strings.TrimSpace(query.Get("start_date"))
	endDate := strings.TrimSpace(query.Get("end_date"))
	if startDate != "" || endDate != "" {
		day := call.Time
		if len(day) > 10 {
			day = day[:10]
		}
		if startDate != "" && day < startDate {
			return false
		}
		if endDate != "" && day > endDate {
			return false
		}
	}
	if status := strings.ToLower(strings.TrimSpace(query.Get("status"))); status != "" && callLogStatusLabel(call) != status {
		return false
	}
	if endpoint := strings.TrimSpace(query.Get("endpoint")); endpoint != "" && call.Endpoint != endpoint {
		return false
	}
	if model := strings.TrimSpace(query.Get("model")); model != "" && call.Model != model {
		return false
	}
	if account := strings.TrimSpace(query.Get("account")); account != "" && call.IdentityID != account {
		return false
	}
	if conv := strings.TrimSpace(query.Get("conversation_id")); conv != "" && call.TraceID != conv {
		return false
	}
	if search := strings.ToLower(strings.TrimSpace(query.Get("search"))); search != "" {
		haystack := strings.ToLower(strings.Join([]string{
			call.CallID, call.Time, "call", call.Endpoint, call.Model,
			callLogStatusLabel(call), call.IdentityID, call.TraceID, call.Error,
		}, " "))
		if !strings.Contains(haystack, search) {
			return false
		}
	}
	return true
}

// callLogStatusLabel 把 HTTP 状态投影为前端日志状态标签：2xx success、429 limited、
// 其余 4xx/5xx 或带错误 failed，否则 unknown。
func callLogStatusLabel(call observability.CallInfo) string {
	switch {
	case call.Status >= 200 && call.Status < 300:
		return "success"
	case call.Status == http.StatusTooManyRequests:
		return "limited"
	case call.Status >= 400:
		return "failed"
	case call.Error != "":
		return "failed"
	default:
		return "unknown"
	}
}

// callLogItem 把 CallInfo 投影为前端 SystemLog 项 {id,time,type,summary,detail}。
// detail 携带 endpoint/model/status/status_code/error/trace 等前端字段；
// conversation_id 使用 trace_id 作为只读投影的关联标识（Python 为真实会话 id）。
// 输出整体再次经过 observability.SanitizeValue，确保 token/cookie/Bearer/api_key/base64 不泄漏。
func callLogItem(call observability.CallInfo) map[string]any {
	detail := map[string]any{
		"endpoint": call.Endpoint,
		"model":    call.Model,
		"status":   callLogStatusLabel(call),
		"trace_id": call.TraceID,
	}
	if call.RequestID != "" {
		detail["request_id"] = call.RequestID
	}
	if call.Status != 0 {
		detail["status_code"] = call.Status
	}
	if call.ChannelID != "" {
		detail["channel"] = call.ChannelID
	}
	if call.Operation != "" {
		detail["operation"] = call.Operation
	}
	if call.TraceID != "" {
		detail["conversation_id"] = call.TraceID
	}
	if call.IdentityID != "" {
		detail["identity_id"] = call.IdentityID
		detail["key_id"] = call.IdentityID
	}
	if call.Error != "" {
		detail["error"] = call.Error
	}
	item := map[string]any{
		"id":      call.CallID,
		"time":    call.Time,
		"type":    "call",
		"summary": strings.TrimSpace(call.Endpoint + " " + call.Model),
		"detail":  detail,
	}
	if sanitized, ok := observability.SanitizeValue(item).(map[string]any); ok {
		return sanitized
	}
	return item
}

// accumulateCallLogStats 统计筛选后 CallLog 的 facets 与 stats（success/failed/limited/image）。
func accumulateCallLogStats(call observability.CallInfo, facets map[string]map[string]int, stats map[string]int) {
	label := callLogStatusLabel(call)
	facets["statuses"][label]++
	if call.Endpoint != "" {
		facets["endpoints"][call.Endpoint]++
	}
	if call.Model != "" {
		facets["models"][call.Model]++
	}
	if call.IdentityID != "" {
		facets["accounts"][call.IdentityID]++
	}
	switch label {
	case "success":
		stats["success"]++
	case "failed":
		stats["failed"]++
	case "limited":
		stats["limited"]++
	}
	if isCallLogImage(call) {
		stats["image"]++
	}
}

// isCallLogImage 对齐 Python 的 _is_image_log：endpoint 含 /images/，或 chat endpoint + image model。
func isCallLogImage(call observability.CallInfo) bool {
	endpoint := strings.ToLower(call.Endpoint)
	model := strings.ToLower(call.Model)
	return strings.Contains(endpoint, "/images/") || (strings.Contains(endpoint, "/v1/chat") && strings.Contains(model, "image"))
}

// handleAPIMonitorRealtime 从 CallRecorder 返回监控快照：window/summary/recent。
// 支持 channel/operation/trace_id/endpoint/model/status 筛选与 limit/offset 分页。
func (s *Server) handleAPIMonitorRealtime(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	query := r.URL.Query()
	offset, limit := parseListPage(query, opsMonitorDefaultLimit, opsMonitorMaxLimit)

	snapshot := s.calls().Snapshot()
	calls := newestFirstCallInfos(snapshot)
	filtered := filterCallInfos(calls, query)
	summary := summarizeCalls(filtered)
	start := offset
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"updated_at": beijingNowString(),
		"window": map[string]any{
			"completed":          len(snapshot),
			"completed_capacity": opsMonitorCapacity,
		},
		"summary": summary,
		"recent":  filtered[start:end],
		"total":   len(filtered),
		"limit":   limit,
		"offset":  offset,
	})
}

// handleAPIMonitorRealtimeDetail 返回单条 CallRecorder 记录；未找到时 404 detail envelope。
func (s *Server) handleAPIMonitorRealtimeDetail(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	callID := strings.TrimSpace(r.PathValue("call_id"))
	if callID != "" {
		for _, item := range s.calls().Snapshot() {
			if item.CallID == callID {
				protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"detail": item})
				return
			}
		}
	}
	protocol.WriteError(w, r, http.StatusNotFound, map[string]any{"error": "request not found"})
}

// handleAPIUsage 返回内存 UsageLedger 流水（usage.Entry 已脱敏），支持
// channel/operation/trace_id/account_id/from/to 筛选与 limit/offset 分页。
func (s *Server) handleAPIUsage(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	query := r.URL.Query()
	offset, limit := parseListPage(query, opsUsageDefaultLimit, opsUsageMaxLimit)
	entries := s.ledger().Query(usage.Query{
		AccountID: strings.TrimSpace(query.Get("account_id")),
		TraceID:   strings.TrimSpace(query.Get("trace_id")),
		Channel:   strings.TrimSpace(query.Get("channel")),
		Operation: operationFilter(query),
		From:      parseFloatPtr(query, "from"),
		To:        parseFloatPtr(query, "to"),
		Limit:     opsUsageMaxLimit,
	})
	start := offset
	if start > len(entries) {
		start = len(entries)
	}
	end := start + limit
	if end > len(entries) {
		end = len(entries)
	}
	items := make([]map[string]any, 0, end-start)
	for _, entry := range entries[start:end] {
		items = append(items, usageEntryPayload(entry))
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":  items,
		"total":  len(entries),
		"limit":  limit,
		"offset": offset,
	})
}

// handleAPIChannelUsage 读取 storage reader（JSON 快照）的 channel_usage 原始记录，
// 经 storage.ProjectRecord 脱敏后返回，支持 channel/operation/trace_id/account_id/from/to 筛选。
func (s *Server) handleAPIChannelUsage(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	query := r.URL.Query()
	offset, limit := parseListPage(query, opsUsageDefaultLimit, opsUsageMaxLimit)
	records := s.storage().QueryChannelUsage(storage.UsageQuery{
		AccountID: strings.TrimSpace(query.Get("account_id")),
		TraceID:   strings.TrimSpace(query.Get("trace_id")),
		Channel:   strings.TrimSpace(query.Get("channel")),
		Operation: operationFilter(query),
		From:      parseFloatPtr(query, "from"),
		To:        parseFloatPtr(query, "to"),
		Limit:     storage.MaxUsageLimit,
	})
	start := offset
	if start > len(records) {
		start = len(records)
	}
	end := start + limit
	if end > len(records) {
		end = len(records)
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":  storage.ProjectRecords(records[start:end]),
		"total":  len(records),
		"limit":  limit,
		"offset": offset,
	})
}

// filterCallInfos 按查询参数筛选 CallRecorder 记录。
// channel/operation/model/trace_id/status 精确匹配；endpoint 子串匹配；均不区分大小写。
func filterCallInfos(items []observability.CallInfo, query url.Values) []observability.CallInfo {
	channel := strings.ToLower(strings.TrimSpace(query.Get("channel")))
	operation := strings.ToLower(strings.TrimSpace(query.Get("operation")))
	traceID := strings.TrimSpace(query.Get("trace_id"))
	endpoint := strings.ToLower(strings.TrimSpace(query.Get("endpoint")))
	model := strings.ToLower(strings.TrimSpace(query.Get("model")))
	status := strings.TrimSpace(query.Get("status"))
	out := make([]observability.CallInfo, 0, len(items))
	for _, item := range items {
		if channel != "" && strings.ToLower(item.ChannelID) != channel {
			continue
		}
		if operation != "" && strings.ToLower(item.Operation) != operation {
			continue
		}
		if traceID != "" && item.TraceID != traceID {
			continue
		}
		if endpoint != "" && !strings.Contains(strings.ToLower(item.Endpoint), endpoint) {
			continue
		}
		if model != "" && strings.ToLower(item.Model) != model {
			continue
		}
		if status != "" && statusLabel(item.Status) != status {
			continue
		}
		out = append(out, item)
	}
	return out
}

// summarizeCalls 统计筛选后 CallRecorder 记录的分组计数，用于 monitor summary。
func summarizeCalls(items []observability.CallInfo) map[string]any {
	byChannel := map[string]int{}
	byOperation := map[string]int{}
	byStatus := map[string]int{}
	byEndpoint := map[string]int{}
	byModel := map[string]int{}
	for _, item := range items {
		increment(byChannel, item.ChannelID)
		increment(byOperation, item.Operation)
		increment(byStatus, statusLabel(item.Status))
		increment(byEndpoint, item.Endpoint)
		increment(byModel, item.Model)
	}
	return map[string]any{
		"total":        len(items),
		"by_channel":   byChannel,
		"by_operation": byOperation,
		"by_status":    byStatus,
		"by_endpoint":  byEndpoint,
		"by_model":     byModel,
	}
}

func increment(counter map[string]int, key string) {
	if key == "" {
		key = "unknown"
	}
	counter[key]++
}

func statusLabel(status int) string {
	if status == 0 {
		return "unknown"
	}
	return strconv.Itoa(status)
}

// newestFirstCallInfos 把 CallRecorder 追加顺序（旧→新）反转成最新在前。
func newestFirstCallInfos(items []observability.CallInfo) []observability.CallInfo {
	out := make([]observability.CallInfo, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		out = append(out, items[i])
	}
	return out
}

// usageEntryPayload 把 usage.Entry 投影为对外安全 JSON；entry 的 note/extra/cost
// 在写入 ledger 时已经过脱敏，account_id 只含非敏感投影标识。
func usageEntryPayload(entry usage.Entry) map[string]any {
	payload := map[string]any{
		"id":          entry.ID,
		"ts":          entry.TS,
		"trace_id":    entry.TraceID,
		"channel":     entry.Channel,
		"account_id":  entry.AccountID,
		"action":      entry.Action,
		"model":       entry.Model,
		"cost":        entry.Cost.Map(),
		"result":      entry.Result,
		"upstream_id": entry.UpstreamID,
	}
	if entry.Note != "" {
		payload["note"] = entry.Note
	}
	if entry.AttemptSeq != nil {
		payload["attempt_seq"] = *entry.AttemptSeq
	}
	if entry.ElapsedMS != nil {
		payload["elapsed_ms"] = *entry.ElapsedMS
	}
	if len(entry.Extra) > 0 {
		payload["extra"] = entry.Extra
	}
	return payload
}
