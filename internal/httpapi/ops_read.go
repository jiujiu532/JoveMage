package httpapi

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// 本文件实现管理台日志/监控/usage 只读 API 切片（仅管理员会话 Cookie，非 /v1 使用 detail envelope）。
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
	opsMonitorCapacity        = observability.DefaultCallCompletedCapacity
	opsMonitorSlowLimit       = 50
	opsMonitorExceptionsLimit = 50
	opsMonitorEventsLimit     = 100

	monitorViewDashboard = "dashboard"
)

var (
	errInvalidChannelFilter   = errors.New("invalid channel filter")
	errDuplicateChannelFilter = errors.New("duplicate channel filter")
	errInvalidMonitorView     = errors.New("invalid monitor view")
	errInvalidMonitorRange    = errors.New("invalid monitor range_seconds")
)

// parseOptionalAdminChannelFilter 解析管理端只读列表（/api/logs、/api/images）的可选 channel 参数：
//   - 省略、"" 或 "all"（忽略纯 ASCII 大小写与普通 ASCII 首尾空格）表示不限制渠道；
//   - 仅允许保留规范渠道（channels.TargetRetainedChannelIDs：chatgpt / vivify / igly）；
//   - 重复提供 channel、含任何非可打印 ASCII（含 C0/C1 控制字符、非 ASCII 空白、非法 UTF-8 或非 ASCII 字母）、
//     非法转义或未知渠道值返回错误，禁止静默放宽或回显用户输入。
func parseOptionalAdminChannelFilter(rawURL *url.URL) (string, error) {
	if rawURL == nil || rawURL.RawQuery == "" {
		return "", nil
	}
	var (
		seen   int
		rawVal string
	)
	rest := rawURL.RawQuery
	for rest != "" {
		part, next, _ := strings.Cut(rest, "&")
		rest = next
		if part == "" {
			continue
		}
		rawKey, valPart, hasEq := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			continue
		}
		if key != "channel" {
			continue
		}
		seen++
		if seen > 1 {
			return "", errDuplicateChannelFilter
		}
		if !hasEq {
			rawVal = ""
			continue
		}
		unescaped, err := url.QueryUnescape(valPart)
		if err != nil {
			return "", errInvalidChannelFilter
		}
		rawVal = unescaped
	}
	if seen == 0 {
		return "", nil
	}
	// 严格仅允许可打印 ASCII（0x20..0x7E），彻底拦截 C0/C1 控制字符（如 %C2%85）、
	// 非 ASCII 空白（如 %C2%A0/%E2%80%A8/%E3%80%80）、非法 UTF-8 与非 ASCII 变体（如 %C4%B0）。
	for i := 0; i < len(rawVal); i++ {
		if rawVal[i] < 0x20 || rawVal[i] >= 0x7f {
			return "", errInvalidChannelFilter
		}
	}
	normalized := asciiToLower(strings.Trim(rawVal, " "))
	if normalized == "" || normalized == "all" {
		return "", nil
	}
	for _, allowed := range channels.TargetRetainedChannelIDs {
		if normalized == allowed {
			return normalized, nil
		}
	}
	return "", errInvalidChannelFilter
}

// asciiToLower 对纯 ASCII 字符串执行小写化，避免 Unicode 折叠语义分叉。
func asciiToLower(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		buf[i] = b
	}
	return string(buf)
}

func channelFilterErrorMessage(err error) string {
	if errors.Is(err, errDuplicateChannelFilter) {
		return "channel 参数不允许重复提供"
	}
	return "无效的 channel 参数，仅支持 all、chatgpt、vivify、igly"
}

// adminReadOnly 是 ops_read 系列 handler 的公共前导：只允许 GET/HEAD 且要求有效管理员会话 Cookie。
// 返回 false 时错误响应已写出，调用方应立即返回。
func (s *Server) adminReadOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return false
	}
	_, ok := s.requireAdmin(w, r)
	return ok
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

// handleAPILogs 兼容 Python GET /api/logs：
//   - SQL 模式下若 LogsRepo 实现 logs.LogQueryRepository，直接走索引分页查询 jm_call_logs，
//     数据库故障如实返回 503，绝不以空结果遮蔽错误；
//   - JSON 模式下优先读取明确注入的 logs.jsonl 文件，文件缺失时回退到内存 CallRecorder。
func (s *Server) handleAPILogs(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	var logsRepo any
	if s != nil {
		s.runtimeMu.RLock()
		logsRepo = s.LogsRepo
		s.runtimeMu.RUnlock()
	}
	if logsRepo == nil && strings.TrimSpace(s.LogsPath) == "" && s.domainNotReady(storage.DomainLogs) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainLogs)
		return
	}
	channelFilter, chErr := parseOptionalAdminChannelFilter(r.URL)
	if chErr != nil {
		s.writeLogsError(w, r, http.StatusBadRequest, "invalid_channel", channelFilterErrorMessage(chErr), nil)
		return
	}
	query := r.URL.Query()
	offset, limit := parseListPage(query, opsLogsDefaultLimit, opsLogsMaxLimit)

	if s != nil {
		if sqlLogs, ok := logsRepo.(logs.LogQueryRepository); ok && sqlLogs != nil {
			pageRes, err := sqlLogs.QueryLogs(r.Context(), logs.LogQuery{
				Type:           strings.TrimSpace(query.Get("type")),
				Channel:        channelFilter,
				StartDate:      strings.TrimSpace(query.Get("start_date")),
				EndDate:        strings.TrimSpace(query.Get("end_date")),
				Status:         strings.ToLower(strings.TrimSpace(query.Get("status"))),
				Endpoint:       strings.TrimSpace(query.Get("endpoint")),
				Model:          strings.TrimSpace(query.Get("model")),
				Account:        strings.TrimSpace(query.Get("account")),
				ConversationID: strings.TrimSpace(query.Get("conversation_id")),
				Search:         strings.TrimSpace(query.Get("search")),
				Limit:          limit,
				Offset:         offset,
			})
			if err != nil {
				s.writeLogsError(w, r, http.StatusServiceUnavailable, "logs_read_failed", "调用日志查询失败，请检查数据库连接后重试", nil)
				return
			}
			items := pageRes.Items
			if items == nil {
				items = []map[string]any{}
			}
			facets := pageRes.Facets
			if facets == nil {
				facets = map[string]map[string]int{"statuses": {}, "endpoints": {}, "models": {}, "accounts": {}}
			}
			stats := pageRes.Stats
			if stats == nil {
				stats = map[string]int{"total": pageRes.Total, "success": 0, "failed": 0, "limited": 0, "image": 0}
			}
			protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
				"items":        items,
				"total":        pageRes.Total,
				"limit":        limit,
				"offset":       offset,
				"has_more":     pageRes.HasMore,
				"facets_scope": "sql",
				"stats_scope":  "sql",
				"total_scope":  "sql",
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
			return
		}
	}

	if s != nil && strings.TrimSpace(s.LogsPath) != "" {
		if raw, present := storage.ReadJSONLLogs(s.LogsPath); present {
			writeJSONLLogsPage(w, r, raw, query, channelFilter)
			return
		}
	}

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
		if !matchesCallLog(call, query, channelFilter) {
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

func writeJSONLLogsPage(w http.ResponseWriter, r *http.Request, raw []map[string]any, query url.Values, channelFilter string) {
	ordered := newestFirstLogMaps(raw)
	filtered := make([]map[string]any, 0, len(ordered))
	facets := map[string]map[string]int{"statuses": {}, "endpoints": {}, "models": {}, "accounts": {}}
	stats := map[string]int{"total": 0, "success": 0, "failed": 0, "limited": 0, "image": 0}
	for _, item := range ordered {
		if !matchesJSONLog(item, query, channelFilter) {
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

// jsonLogChannelID 仅从结构化 channel / channel_id 字段提取归属，不依据模型或摘要猜测。
func jsonLogChannelID(item map[string]any) string {
	for _, candidate := range []string{
		logText(item, "channel"),
		logText(item, "channel_id"),
		logString(item, "channel"),
		logString(item, "channel_id"),
	} {
		if normalized := strings.ToLower(strings.TrimSpace(candidate)); normalized != "" {
			return normalized
		}
	}
	return ""
}

func matchesJSONLog(item map[string]any, query url.Values, channelFilter string) bool {
	if value := strings.TrimSpace(query.Get("type")); value != "" && logString(item, "type") != value {
		return false
	}
	if channelFilter != "" && jsonLogChannelID(item) != channelFilter {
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
func matchesCallLog(call observability.CallInfo, query url.Values, channelFilter string) bool {
	if typeFilter := strings.TrimSpace(query.Get("type")); typeFilter != "" && typeFilter != "call" {
		return false
	}
	if channelFilter != "" && strings.ToLower(strings.TrimSpace(call.ChannelID)) != channelFilter {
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

// handleAPIMonitorRealtime 从 CallRecorder 返回同一快照下的实时监控视图：
// 保留 updated_at/window/summary/recent/total/limit/offset 既有语义，并增量提供
// capabilities、在途请求 active、慢请求 slow、阶段事件 events 与有效样本耗时统计。
// 仅当显式传入 view=dashboard 时，在单次持锁内同步抓取全局滚动统计并附加 dashboard 字段；
// 未传 view 时零额外聚合负担且不输出 dashboard，保持既有客户端与概览 RecentOpsCard 100% 兼容。
// 支持 channel/operation/trace_id/endpoint/model/status 筛选、limit/offset 分页及 view/range_seconds 校验。
func (s *Server) handleAPIMonitorRealtime(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.adminReadOnly(w, r) {
		return
	}
	viewMode, viewErr := parseMonitorViewParam(r.URL)
	if viewErr != nil {
		s.writeMonitorError(w, r, http.StatusBadRequest, "invalid_monitor_view", "无效的 view 参数，仅支持 dashboard")
		return
	}
	rangeSeconds, rangeErr := parseMonitorRangeSecondsParam(r.URL)
	if rangeErr != nil {
		s.writeMonitorError(w, r, http.StatusBadRequest, "invalid_monitor_range", "无效的 range_seconds 参数，仅支持 300 或 900")
		return
	}

	query := r.URL.Query()
	offset, limit := parseListPage(query, opsMonitorDefaultLimit, opsMonitorMaxLimit)

	var (
		snap    observability.RealtimeSnapshot
		dash    observability.RealtimeDashboardSnapshot
		hasDash bool
	)
	if viewMode == monitorViewDashboard {
		snap, dash = s.calls().SnapshotRealtimeWithDashboard(rangeSeconds)
		hasDash = true
	} else {
		snap = s.calls().SnapshotRealtime()
	}

	activeNewest := newestFirstCallInfos(snap.Active)
	completedNewest := newestFirstCallInfos(snap.Completed)

	filteredActive := filterCallInfos(activeNewest, query)
	filteredCompleted := filterCallInfos(completedNewest, query)

	summaryActiveCount := len(filteredActive)
	if !hasMonitorQueryFilter(query) {
		summaryActiveCount = snap.ActiveTotal
	}
	summary := summarizeRealtimeCalls(filteredCompleted, summaryActiveCount)
	slow := collectSlowCalls(filteredCompleted, opsMonitorSlowLimit)
	events := filterRealtimeStageEvents(snap, filteredActive, filteredCompleted, query, opsMonitorEventsLimit)

	start := offset
	if start > len(filteredCompleted) {
		start = len(filteredCompleted)
	}
	end := start + limit
	if end > len(filteredCompleted) {
		end = len(filteredCompleted)
	}
	recent := filteredCompleted[start:end]
	if recent == nil {
		recent = []observability.CallInfo{}
	}

	payload := map[string]any{
		"updated_at": beijingNowString(),
		"capabilities": map[string]any{
			"active_tracking":   true,
			"duration_tracking": true,
			"stage_events":      true,
			"p95_latency":       true,
			"slow_threshold_ms": observability.DefaultSlowDurationThresholdMs,
		},
		"window": map[string]any{
			"completed":          len(snap.Completed),
			"completed_capacity": snap.CompletedCapacity,
			"active":             snap.ActiveTotal,
			"active_capacity":    snap.ActiveCapacity,
			"active_truncated":   snap.ActiveTruncated,
			"events":             len(snap.Events),
			"events_capacity":    snap.EventsCapacity,
		},
		"summary": summary,
		"active":  filteredActive,
		"recent":  recent,
		"slow":    slow,
		"events":  events,
		"total":   len(filteredCompleted),
		"limit":   limit,
		"offset":  offset,
	}
	if hasDash {
		exceptions, exceptionsRetained := collectExceptionCalls(filteredCompleted, opsMonitorExceptionsLimit)
		payload["dashboard"] = buildMonitorDashboardWire(
			dash,
			len(filteredActive),
			len(recent),
			len(events),
			exceptions,
			exceptionsRetained,
		)
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleAPIMonitorRealtimeDetail 返回单条 CallRecorder 记录（同时支持在途与已完成）；未找到时 404 detail envelope。
// 未传 view 时保持 {"detail": item} 旧契约不变；view=dashboard 时附加同代 epoch、as_of 与 stage_breakdown。
func (s *Server) handleAPIMonitorRealtimeDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.adminReadOnly(w, r) {
		return
	}
	viewMode, viewErr := parseMonitorViewParam(r.URL)
	if viewErr != nil {
		s.writeMonitorError(w, r, http.StatusBadRequest, "invalid_monitor_view", "无效的 view 参数，仅支持 dashboard")
		return
	}

	callID := strings.TrimSpace(r.PathValue("call_id"))
	if callID != "" {
		if viewMode == monitorViewDashboard {
			if item, epoch, asOf, spans, ok := s.calls().FindCallWithMeta(callID); ok {
				protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
					"detail":          item,
					"epoch":           epoch,
					"as_of":           asOf,
					"stage_breakdown": buildMonitorStageSpansWire(spans),
				})
				return
			}
		} else {
			if item, ok := s.calls().FindCall(callID); ok {
				protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"detail": item})
				return
			}
		}
	}
	protocol.WriteError(w, r, http.StatusNotFound, map[string]any{"error": "request not found"})
}

func (s *Server) writeMonitorError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}

func parseMonitorQueryParam(rawURL *url.URL, targetKey string) (string, error) {
	if rawURL == nil || rawURL.RawQuery == "" {
		return "", nil
	}
	var (
		seen   int
		rawVal string
	)
	rest := rawURL.RawQuery
	for rest != "" {
		part, next, _ := strings.Cut(rest, "&")
		rest = next
		if part == "" {
			continue
		}
		rawKey, valPart, hasEq := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			continue
		}
		if key != targetKey {
			continue
		}
		seen++
		if seen > 1 {
			return "", errors.New("duplicate parameter")
		}
		if !hasEq {
			rawVal = ""
			continue
		}
		unescaped, err := url.QueryUnescape(valPart)
		if err != nil {
			return "", err
		}
		rawVal = unescaped
	}
	if seen == 0 {
		return "", nil
	}
	for i := 0; i < len(rawVal); i++ {
		if rawVal[i] < 0x20 || rawVal[i] >= 0x7f {
			return "", errors.New("non-printable parameter")
		}
	}
	return strings.Trim(rawVal, " "), nil
}

func parseMonitorViewParam(rawURL *url.URL) (string, error) {
	val, err := parseMonitorQueryParam(rawURL, "view")
	if err != nil {
		return "", errInvalidMonitorView
	}
	switch val {
	case "":
		return "", nil
	case monitorViewDashboard:
		return monitorViewDashboard, nil
	default:
		return "", errInvalidMonitorView
	}
}

func parseMonitorRangeSecondsParam(rawURL *url.URL) (int, error) {
	val, err := parseMonitorQueryParam(rawURL, "range_seconds")
	if err != nil {
		return 0, errInvalidMonitorRange
	}
	switch val {
	case "", "300":
		return observability.DefaultDashboardRangeSeconds, nil
	case "900":
		return observability.ExtendedDashboardRangeSeconds, nil
	default:
		return 0, errInvalidMonitorRange
	}
}

// collectExceptionCalls 锁外从最新在前的已完成调用切片中提取最多 limit 条异常请求（429 与其余 >=400），
// 同步返回匹配异常总数用于披露截断范围；始终返回非 nil 切片且不额外复制完成环。
func collectExceptionCalls(completedNewest []observability.CallInfo, limit int) ([]observability.CallInfo, int) {
	out := make([]observability.CallInfo, 0)
	retained := 0
	for _, item := range completedNewest {
		if item.Status == http.StatusTooManyRequests || item.Status >= 400 {
			retained++
			if limit > 0 && len(out) < limit {
				out = append(out, item)
			}
		}
	}
	return out, retained
}

// 以下 monitorDashboard*Wire / monitorStageSpanWire 严格对齐 frontend/openapi/admin.json 中
// additionalProperties: false 的封闭契约字段名与可空性。
type monitorDashboardTotalsWire struct {
	Starts              int64    `json:"starts"`
	RPS                 float64  `json:"rps"`
	Active              int64    `json:"active"`
	Completed           int64    `json:"completed"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	RateLimited         int64    `json:"rate_limited"`
	Timeout             int64    `json:"timeout"`
	Unknown             int64    `json:"unknown"`
	Exceptions          int64    `json:"exceptions"`
	SuccessRate         *float64 `json:"success_rate"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	P95DurationMs       *int64   `json:"p95_duration_ms"`
	P95Approx           bool     `json:"p95_approx"`
	P95LowerMs          *int64   `json:"p95_lower_ms"`
	P95Overflow         bool     `json:"p95_overflow"`
	P95Degraded         bool     `json:"p95_degraded"`
	DurationSampleCount int64    `json:"duration_sample_count"`
	SlowCount           int64    `json:"slow_count"`
	VerySlowCount       int64    `json:"very_slow_count"`
}

type monitorDashboardLineWire struct {
	Key                 string   `json:"key"`
	ChannelID           string   `json:"channel_id"`
	LineID              string   `json:"line_id"`
	Label               string   `json:"label"`
	Active              int64    `json:"active"`
	Assigned            int64    `json:"assigned"`
	Completed           int64    `json:"completed"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	RateLimited         int64    `json:"rate_limited"`
	Timeout             int64    `json:"timeout"`
	Unknown             int64    `json:"unknown"`
	Exceptions          int64    `json:"exceptions"`
	SuccessRate         *float64 `json:"success_rate"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	P95DurationMs       *int64   `json:"p95_duration_ms"`
	P95Approx           bool     `json:"p95_approx"`
	P95LowerMs          *int64   `json:"p95_lower_ms"`
	P95Overflow         bool     `json:"p95_overflow"`
	P95Degraded         bool     `json:"p95_degraded"`
	DurationSampleCount int64    `json:"duration_sample_count"`
}

type monitorDashboardUnassignedWire struct {
	Active      int64 `json:"active"`
	Completed   int64 `json:"completed"`
	Success     int64 `json:"success"`
	Failed      int64 `json:"failed"`
	RateLimited int64 `json:"rate_limited"`
	Timeout     int64 `json:"timeout"`
	Unknown     int64 `json:"unknown"`
	Exceptions  int64 `json:"exceptions"`
}

type monitorDashboardSeriesPointWire struct {
	At            string `json:"at"`
	AtUnix        int64  `json:"at_unix"`
	Covered       bool   `json:"covered"`
	RPM           *int64 `json:"rpm"`
	Active        *int64 `json:"active"`
	P95DurationMs *int64 `json:"p95_duration_ms"`
	P95Overflow   bool   `json:"p95_overflow"`
	P95Degraded   bool   `json:"p95_degraded"`
	Failed5s      int64  `json:"failed_5s"`
	RateLimited5s int64  `json:"rate_limited_5s"`
}

type monitorDashboardDetailScopeWire struct {
	ActiveReturned      int  `json:"active_returned"`
	ActiveTotal         int  `json:"active_total"`
	ActiveCapacity      int  `json:"active_capacity"`
	ActiveTruncated     bool `json:"active_truncated"`
	RecentReturned      int  `json:"recent_returned"`
	RecentRetained      int  `json:"recent_retained"`
	RecentCapacity      int  `json:"recent_capacity"`
	ExceptionsReturned  int  `json:"exceptions_returned"`
	ExceptionsRetained  int  `json:"exceptions_retained"`
	ExceptionsCapacity  int  `json:"exceptions_capacity"`
	ExceptionsTruncated bool `json:"exceptions_truncated"`
	EventsReturned      int  `json:"events_returned"`
	EventsRetained      int  `json:"events_retained"`
	EventsCapacity      int  `json:"events_capacity"`
}

type monitorRealtimeDashboardWire struct {
	Epoch           string                            `json:"epoch"`
	AsOf            string                            `json:"as_of"`
	AsOfUnix        int64                             `json:"as_of_unix"`
	RangeSeconds    int                               `json:"range_seconds"`
	WindowSeconds   int                               `json:"window_seconds"`
	CoverageSeconds int                               `json:"coverage_seconds"`
	Complete        bool                              `json:"complete"`
	ClockReset      bool                              `json:"clock_reset"`
	Totals          monitorDashboardTotalsWire        `json:"totals"`
	Lines           []monitorDashboardLineWire        `json:"lines"`
	Unassigned      monitorDashboardUnassignedWire    `json:"unassigned"`
	Series          []monitorDashboardSeriesPointWire `json:"series"`
	DetailScope     monitorDashboardDetailScopeWire   `json:"detail_scope"`
	Exceptions      []observability.CallInfo          `json:"exceptions"`
}

type monitorStageSpanWire struct {
	Stage          string `json:"stage"`
	Status         string `json:"status"`
	StartedAt      string `json:"started_at,omitempty"`
	EndedAt        string `json:"ended_at,omitempty"`
	StartElapsedMs *int64 `json:"start_elapsed_ms,omitempty"`
	EndElapsedMs   *int64 `json:"end_elapsed_ms,omitempty"`
	DurationMs     *int64 `json:"duration_ms"`
	InProgress     bool   `json:"in_progress"`
	Truncated      bool   `json:"truncated"`
}

func buildMonitorDashboardWire(
	dash observability.RealtimeDashboardSnapshot,
	activeReturned int,
	recentReturned int,
	eventsReturned int,
	exceptions []observability.CallInfo,
	exceptionsRetained int,
) monitorRealtimeDashboardWire {
	windowSeconds := dash.WindowSeconds
	if windowSeconds <= 0 {
		windowSeconds = 60
	}
	rps := 0.0
	if dash.Complete {
		if dash.Totals.RPS != nil && !math.IsNaN(*dash.Totals.RPS) && !math.IsInf(*dash.Totals.RPS, 0) && *dash.Totals.RPS >= 0 {
			rps = *dash.Totals.RPS
		} else if dash.Totals.Starts > 0 {
			rps = math.Round((float64(dash.Totals.Starts)/float64(windowSeconds))*100) / 100
		}
	}
	totalsP95 := dash.Totals.P95DurationMs
	if dash.Totals.P95Overflow {
		totalsP95 = nil
	}

	totals := monitorDashboardTotalsWire{
		Starts:              dash.Totals.Starts,
		RPS:                 rps,
		Active:              dash.Totals.Active,
		Completed:           dash.Totals.Completed,
		Success:             dash.Totals.Success,
		Failed:              dash.Totals.Failed,
		RateLimited:         dash.Totals.RateLimited,
		Timeout:             dash.Totals.Timeout,
		Unknown:             dash.Totals.Unknown,
		Exceptions:          dash.Totals.Exceptions,
		SuccessRate:         dash.Totals.SuccessRate,
		AvgDurationMs:       dash.Totals.AvgDurationMs,
		P95DurationMs:       totalsP95,
		P95Approx:           dash.Totals.P95Approximate,
		P95LowerMs:          dash.Totals.P95LowerMs,
		P95Overflow:         dash.Totals.P95Overflow,
		P95Degraded:         dash.Totals.HistogramDegraded,
		DurationSampleCount: dash.Totals.DurationSampleCount,
		SlowCount:           dash.Totals.SlowCount,
		VerySlowCount:       dash.Totals.VerySlowCount,
	}

	lines := make([]monitorDashboardLineWire, len(dash.Lines))
	for i, line := range dash.Lines {
		lineP95 := line.P95DurationMs
		if line.P95Overflow {
			lineP95 = nil
		}
		lines[i] = monitorDashboardLineWire{
			Key:                 line.Key,
			ChannelID:           line.ChannelID,
			LineID:              line.LineID,
			Label:               line.Label,
			Active:              line.Active,
			Assigned:            line.Assigned,
			Completed:           line.Completed,
			Success:             line.Success,
			Failed:              line.Failed,
			RateLimited:         line.RateLimited,
			Timeout:             line.Timeout,
			Unknown:             line.Unknown,
			Exceptions:          line.Exceptions,
			SuccessRate:         line.SuccessRate,
			AvgDurationMs:       line.AvgDurationMs,
			P95DurationMs:       lineP95,
			P95Approx:           line.P95Approximate,
			P95LowerMs:          line.P95LowerMs,
			P95Overflow:         line.P95Overflow,
			P95Degraded:         line.HistogramDegraded,
			DurationSampleCount: line.DurationSampleCount,
		}
	}

	unassigned := monitorDashboardUnassignedWire{
		Active:      dash.Unassigned.Active,
		Completed:   dash.Unassigned.Completed,
		Success:     dash.Unassigned.Success,
		Failed:      dash.Unassigned.Failed,
		RateLimited: dash.Unassigned.RateLimited,
		Timeout:     dash.Unassigned.Timeout,
		Unknown:     dash.Unassigned.Unknown,
		Exceptions:  dash.Unassigned.Exceptions,
	}

	series := make([]monitorDashboardSeriesPointWire, len(dash.Series))
	for i, pt := range dash.Series {
		ptP95 := pt.P95DurationMs
		if pt.P95Overflow {
			ptP95 = nil
		}
		series[i] = monitorDashboardSeriesPointWire{
			At:            pt.At,
			AtUnix:        pt.TimestampSec,
			Covered:       pt.Covered,
			RPM:           pt.RPM,
			Active:        pt.Active,
			P95DurationMs: ptP95,
			P95Overflow:   pt.P95Overflow,
			P95Degraded:   pt.HistogramDegraded,
			Failed5s:      pt.Failed5s,
			RateLimited5s: pt.RateLimited5s,
		}
	}

	if exceptions == nil {
		exceptions = []observability.CallInfo{}
	}

	return monitorRealtimeDashboardWire{
		Epoch:           dash.Epoch,
		AsOf:            dash.AsOf,
		AsOfUnix:        dash.AsOfUnix,
		RangeSeconds:    dash.RangeSeconds,
		WindowSeconds:   windowSeconds,
		CoverageSeconds: dash.CoverageSeconds,
		Complete:        dash.Complete,
		ClockReset:      dash.ClockReset,
		Totals:          totals,
		Lines:           lines,
		Unassigned:      unassigned,
		Series:          series,
		DetailScope: monitorDashboardDetailScopeWire{
			ActiveReturned:      activeReturned,
			ActiveTotal:         dash.DetailScope.ActiveTotal,
			ActiveCapacity:      dash.DetailScope.ActiveCapacity,
			ActiveTruncated:     dash.DetailScope.ActiveTruncated,
			RecentReturned:      recentReturned,
			RecentRetained:      dash.DetailScope.CompletedRetained,
			RecentCapacity:      dash.DetailScope.CompletedCapacity,
			ExceptionsReturned:  len(exceptions),
			ExceptionsRetained:  exceptionsRetained,
			ExceptionsCapacity:  opsMonitorExceptionsLimit,
			ExceptionsTruncated: exceptionsRetained > len(exceptions),
			EventsReturned:      eventsReturned,
			EventsRetained:      dash.DetailScope.EventsRetained,
			EventsCapacity:      dash.DetailScope.EventsCapacity,
		},
		Exceptions: exceptions,
	}
}

func buildMonitorStageSpansWire(spans []observability.StageSpan) []monitorStageSpanWire {
	out := make([]monitorStageSpanWire, 0, len(spans))
	for _, sp := range spans {
		status := sp.Status
		switch status {
		case observability.StageStatusStarted,
			observability.StageStatusOK,
			observability.StageStatusFailed,
			observability.StageStatusSkipped:
		default:
			status = "unknown"
		}
		out = append(out, monitorStageSpanWire{
			Stage:          sp.Stage,
			Status:         status,
			StartedAt:      sp.StartedAt,
			EndedAt:        sp.EndedAt,
			StartElapsedMs: sp.StartElapsedMs,
			EndElapsedMs:   sp.EndElapsedMs,
			DurationMs:     sp.DurationMs,
			InProgress:     sp.InProgress,
			Truncated:      sp.Incomplete,
		})
	}
	return out
}

// handleAPIUsage 返回内存 UsageLedger 流水（usage.Entry 已脱敏），支持
// channel/operation/trace_id/account_id/from/to 筛选与 limit/offset 分页。
func (s *Server) handleAPIUsage(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	if s.UsageRepo == nil && s.domainNotReady(storage.DomainChannelUsage) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainChannelUsage)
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

type sqlUsageQueryRepo interface {
	Query(ctx context.Context, q storage.UsageQuery) ([]map[string]any, error)
}

type sqlUsagePageQueryRepo interface {
	QueryPage(ctx context.Context, q storage.UsageQuery, limit, offset int) ([]map[string]any, int64, error)
}

// handleAPIChannelUsage 读取渠道用量记录：
//   - SQL 模式下优先走 QueryPage 执行索引 COUNT(*) + OFFSET/LIMIT 真实分页，返回完整历史总量与当前页脱敏记录；
//   - 兼容仅实现 Query 的仓储以及 JSON 模式下的 storage reader 快照。
func (s *Server) handleAPIChannelUsage(w http.ResponseWriter, r *http.Request) {
	if !s.adminReadOnly(w, r) {
		return
	}
	if s.UsageRepo == nil && s.domainNotReady(storage.DomainChannelUsage) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainChannelUsage)
		return
	}
	query := r.URL.Query()
	offset, limit := parseListPage(query, opsUsageDefaultLimit, opsUsageMaxLimit)
	usageQuery := storage.UsageQuery{
		AccountID: strings.TrimSpace(query.Get("account_id")),
		TraceID:   strings.TrimSpace(query.Get("trace_id")),
		Channel:   strings.TrimSpace(query.Get("channel")),
		Operation: operationFilter(query),
		From:      parseFloatPtr(query, "from"),
		To:        parseFloatPtr(query, "to"),
		Limit:     storage.MaxUsageLimit,
	}

	var records []map[string]any
	if s != nil {
		s.runtimeMu.RLock()
		usageRepo := s.UsageRepo
		s.runtimeMu.RUnlock()
		if sqlPageUsage, ok := usageRepo.(sqlUsagePageQueryRepo); ok && sqlPageUsage != nil {
			pageRecords, total, err := sqlPageUsage.QueryPage(r.Context(), usageQuery, limit, offset)
			if err != nil {
				s.writeUsageError(w, r, http.StatusServiceUnavailable, "usage_read_failed", "渠道用量查询失败，请检查数据库连接后重试", nil)
				return
			}
			protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
				"items":  storage.ProjectRecords(pageRecords),
				"total":  total,
				"limit":  limit,
				"offset": offset,
			})
			return
		}
		if sqlUsage, ok := usageRepo.(sqlUsageQueryRepo); ok && sqlUsage != nil {
			var err error
			records, err = sqlUsage.Query(r.Context(), usageQuery)
			if err != nil {
				s.writeUsageError(w, r, http.StatusServiceUnavailable, "usage_read_failed", "渠道用量查询失败，请检查数据库连接后重试", nil)
				return
			}
		} else {
			records = s.storage().QueryChannelUsage(usageQuery)
		}
	}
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
	return summarizeRealtimeCalls(items, 0)
}

// summarizeRealtimeCalls 基于同一快照筛选后的已完成调用与在途数生成完整实时监控汇总：
//   - 状态四分严格对账：success(2xx) + failed(>=400 && !=429) + rate_limited(429) + unknown(其余) == completed；
//   - completed == 0 时 success_rate 为 nil（绝不误报 100%）；
//   - avg_duration_ms / p95_duration_ms 仅统计有效非负 DurationMs != nil，无样本返回 nil；
//   - slow_count / very_slow_count 严格按有效耗时阈值判定，失败不等于慢。
func summarizeRealtimeCalls(completed []observability.CallInfo, activeCount int) map[string]any {
	byChannel := map[string]int{}
	byOperation := map[string]int{}
	byStatus := map[string]int{}
	byEndpoint := map[string]int{}
	byModel := map[string]int{}

	var (
		successCount     int
		failedCount      int
		rateLimitedCount int
		unknownCount     int
		slowCount        int
		verySlowCount    int
		durationSum      int64
		validDurations   = make([]int64, 0, len(completed))
	)

	for _, item := range completed {
		increment(byChannel, item.ChannelID)
		increment(byOperation, item.Operation)
		increment(byStatus, statusLabel(item.Status))
		increment(byEndpoint, item.Endpoint)
		increment(byModel, item.Model)

		switch {
		case item.Status >= 200 && item.Status < 300:
			successCount++
		case item.Status == http.StatusTooManyRequests:
			rateLimitedCount++
		case item.Status >= 400:
			failedCount++
		default:
			unknownCount++
		}

		if item.DurationMs != nil && *item.DurationMs >= 0 {
			d := *item.DurationMs
			validDurations = append(validDurations, d)
			durationSum += d
			if d >= observability.DefaultSlowDurationThresholdMs {
				slowCount++
			}
			if d >= observability.DefaultVerySlowDurationThresholdMs {
				verySlowCount++
			}
		}
	}

	var successRate *float64
	if len(completed) > 0 {
		v := math.Round((float64(successCount)/float64(len(completed)))*1000) / 10
		successRate = &v
	}

	var (
		avgDurationMs *float64
		p95DurationMs *int64
	)
	if n := len(validDurations); n > 0 {
		avg := math.Round((float64(durationSum)/float64(n))*10) / 10
		avgDurationMs = &avg

		sort.Slice(validDurations, func(i, j int) bool { return validDurations[i] < validDurations[j] })
		// 整数精确计算 ceil(0.95 * n)（1-based），避免浮点误差。
		idx := (95*n+99)/100 - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= n {
			idx = n - 1
		}
		p95 := validDurations[idx]
		p95DurationMs = &p95
	}

	return map[string]any{
		"total":                 len(completed),
		"active":                activeCount,
		"completed":             len(completed),
		"success":               successCount,
		"failed":                failedCount,
		"rate_limited":          rateLimitedCount,
		"unknown":               unknownCount,
		"success_rate":          successRate,
		"avg_duration_ms":       avgDurationMs,
		"p95_duration_ms":       p95DurationMs,
		"duration_sample_count": len(validDurations),
		"slow_count":            slowCount,
		"very_slow_count":       verySlowCount,
		"by_channel":            byChannel,
		"by_operation":          byOperation,
		"by_status":             byStatus,
		"by_endpoint":           byEndpoint,
		"by_model":              byModel,
	}
}

func hasMonitorQueryFilter(query url.Values) bool {
	for _, key := range []string{"channel", "operation", "trace_id", "endpoint", "model", "status"} {
		if strings.TrimSpace(query.Get(key)) != "" {
			return true
		}
	}
	return false
}

// collectSlowCalls 从筛选后最新在前的已完成记录中提取有效耗时 >= 15000ms 的慢请求（绝不把快失败混入）。
func collectSlowCalls(completedNewest []observability.CallInfo, limit int) []observability.CallInfo {
	out := make([]observability.CallInfo, 0)
	if limit <= 0 {
		return out
	}
	for _, item := range completedNewest {
		if item.DurationMs != nil && *item.DurationMs >= observability.DefaultSlowDurationThresholdMs {
			out = append(out, item)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

// filterRealtimeStageEvents 从同一快照中按筛选条件倒序提取最新阶段事件（上限 limit）。
func filterRealtimeStageEvents(
	snap observability.RealtimeSnapshot,
	filteredActive []observability.CallInfo,
	filteredCompleted []observability.CallInfo,
	query url.Values,
	limit int,
) []observability.StageEvent {
	out := make([]observability.StageEvent, 0)
	if limit <= 0 || len(snap.Events) == 0 {
		return out
	}
	if !hasMonitorQueryFilter(query) {
		for i := len(snap.Events) - 1; i >= 0 && len(out) < limit; i-- {
			out = append(out, snap.Events[i])
		}
		return out
	}

	knownCalls := make(map[string]struct{}, len(snap.Active)+len(snap.Completed))
	for _, item := range snap.Active {
		knownCalls[item.CallID] = struct{}{}
	}
	for _, item := range snap.Completed {
		knownCalls[item.CallID] = struct{}{}
	}
	matchedCalls := make(map[string]struct{}, len(filteredActive)+len(filteredCompleted))
	for _, item := range filteredActive {
		matchedCalls[item.CallID] = struct{}{}
	}
	for _, item := range filteredCompleted {
		matchedCalls[item.CallID] = struct{}{}
	}

	channel := strings.ToLower(strings.TrimSpace(query.Get("channel")))
	model := strings.ToLower(strings.TrimSpace(query.Get("model")))
	traceID := strings.TrimSpace(query.Get("trace_id"))
	requiresCallMetadata := strings.TrimSpace(query.Get("operation")) != "" ||
		strings.TrimSpace(query.Get("endpoint")) != "" ||
		strings.TrimSpace(query.Get("status")) != ""

	for i := len(snap.Events) - 1; i >= 0 && len(out) < limit; i-- {
		ev := snap.Events[i]
		if _, known := knownCalls[ev.CallID]; known {
			if _, ok := matchedCalls[ev.CallID]; !ok {
				continue
			}
		} else {
			if requiresCallMetadata {
				continue
			}
			if channel != "" && strings.ToLower(ev.ChannelID) != channel {
				continue
			}
			if model != "" && strings.ToLower(ev.Model) != model {
				continue
			}
			if traceID != "" && ev.TraceID != traceID {
				continue
			}
		}
		out = append(out, ev)
	}
	return out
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
