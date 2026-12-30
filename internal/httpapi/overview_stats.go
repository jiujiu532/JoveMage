package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// OverviewStatsProvider 是管理端 GET|HEAD /api/overview/stats 的只读历史统计查询端口。
// *logs.CallStatsEngine 直接实现该接口，禁止回退扫描 jm_call_logs 明细表。
type OverviewStatsProvider interface {
	QueryOverviewStats(ctx context.Context, req logs.OverviewStatsRequest) (logs.OverviewStatsResponse, error)
}

var _ OverviewStatsProvider = (*logs.CallStatsEngine)(nil)

// OverviewStatsQueryError 表示 /api/overview/stats 查询参数校验失败（统一映射 400 脱敏错误）。
type OverviewStatsQueryError struct {
	Code    string
	Message string
}

func (e *OverviewStatsQueryError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// ParseOverviewStatsQuery 严格校验 /api/overview/stats 查询参数：
//   - 仅允许 range、start_date、end_date 三个键，拒绝未知键、重复键与非可打印 ASCII；
//   - range=24h 与 start_date/end_date 严格互斥，缺省或混传一律 400；
//   - start_date/end_date 必须为 UTC+8 合法 YYYY-MM-DD，非未来日期、不反序且双端包含不超过 365 天。
func ParseOverviewStatsQuery(query url.Values, now time.Time) (logs.OverviewStatsRequest, error) {
	if len(query) == 0 {
		return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
			Code:    "missing_range",
			Message: "缺少查询范围参数，请提供 range=24h 或 start_date 与 end_date",
		}
	}

	var (
		hasRange bool
		hasStart bool
		hasEnd   bool
		rangeVal string
		startVal string
		endVal   string
	)

	for key, vals := range query {
		switch key {
		case "range", "start_date", "end_date":
		default:
			return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
				Code:    "unknown_query_param",
				Message: "包含不支持的查询参数，仅支持 range、start_date、end_date",
			}
		}
		if len(vals) > 1 {
			return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
				Code:    "duplicate_query_param",
				Message: "查询参数不允许重复提供",
			}
		}
		raw := ""
		if len(vals) == 1 {
			raw = vals[0]
		}
		if !isPrintableASCII(raw) {
			return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
				Code:    "invalid_query_param",
				Message: "查询参数包含非法字符",
			}
		}
		trimmed := strings.Trim(raw, " ")
		switch key {
		case "range":
			hasRange = true
			rangeVal = trimmed
		case "start_date":
			hasStart = true
			startVal = trimmed
		case "end_date":
			hasEnd = true
			endVal = trimmed
		}
	}

	if hasRange && (hasStart || hasEnd) {
		return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
			Code:    "conflicting_range_params",
			Message: "range 不能与 start_date 或 end_date 同时提供",
		}
	}

	var req logs.OverviewStatsRequest
	switch {
	case hasRange:
		if rangeVal != logs.OverviewRangeMode24h {
			return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
				Code:    "invalid_range",
				Message: "无效的 range 参数，仅支持 range=24h",
			}
		}
		req = logs.OverviewStatsRequest{
			RangeMode: logs.OverviewRangeMode24h,
		}
	case hasStart || hasEnd:
		if !hasStart || !hasEnd || startVal == "" || endVal == "" {
			return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
				Code:    "missing_date_range",
				Message: "自定义日期查询必须同时提供有效的 start_date 和 end_date",
			}
		}
		req = logs.OverviewStatsRequest{
			RangeMode: logs.OverviewRangeModeDates,
			StartDate: startVal,
			EndDate:   endVal,
		}
	default:
		return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
			Code:    "missing_range",
			Message: "缺少查询范围参数，请提供 range=24h 或 start_date 与 end_date",
		}
	}

	if err := logs.ValidateOverviewStatsRequest(req, now); err != nil {
		var valErr *logs.OverviewStatsValidationError
		if errors.As(err, &valErr) {
			return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
				Code:    valErr.Code,
				Message: valErr.Message,
			}
		}
		return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
			Code:    "invalid_range",
			Message: "查询范围参数无效",
		}
	}
	return req, nil
}

func parseOverviewStatsFromRequest(r *http.Request, now time.Time) (logs.OverviewStatsRequest, error) {
	if r == nil || r.URL == nil {
		return ParseOverviewStatsQuery(nil, now)
	}
	rawQuery := r.URL.RawQuery
	if strings.TrimSpace(rawQuery) == "" {
		return ParseOverviewStatsQuery(nil, now)
	}
	// 先严格解析 RawQuery，拦截非法百分号转义（如 %ZZ）与裸空段/重复键。
	parsed, err := url.ParseQuery(rawQuery)
	if err != nil {
		return logs.OverviewStatsRequest{}, &OverviewStatsQueryError{
			Code:    "invalid_query_encoding",
			Message: "查询参数编码格式无效",
		}
	}
	return ParseOverviewStatsQuery(parsed, now)
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// ServeOverviewStats 处理纯概览统计 HTTP 响应（方法校验、no-store、严格参数校验、脱敏错误映射与 HEAD 无响应体）。
// 鉴权（管理员 Cookie）由上层 handleAPIOverviewStatsWithProvider / Server 负责。
func ServeOverviewStats(w http.ResponseWriter, r *http.Request, provider OverviewStatsProvider, now time.Time) {
	w.Header().Set("Cache-Control", "no-store")
	if r == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		protocol.WriteError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	req, err := parseOverviewStatsFromRequest(r, now)
	if err != nil {
		writeOverviewStatsError(w, r, err)
		return
	}
	if provider == nil {
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_unavailable", "历史调用统计服务尚未就绪，请稍后重试")
		return
	}

	resp, err := provider.QueryOverviewStats(r.Context(), req)
	if err != nil {
		writeOverviewStatsError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

// handleAPIOverviewStatsWithProvider 供 W6 集成阶段在 Server.handleAPIOverviewStats 一行调用：
// 统一校验 GET/HEAD、单管理员会话 Cookie、业务域就绪态并委托 ServeOverviewStats 输出脱敏 JSON/HEAD 响应。
func handleAPIOverviewStatsWithProvider(s *Server, w http.ResponseWriter, r *http.Request, provider OverviewStatsProvider) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.adminReadOnly(w, r) {
		return
	}
	if s != nil && s.domainNotReady(storage.DomainLogs) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainLogs)
		return
	}
	ServeOverviewStats(w, r, provider, time.Now())
}

func writeOverviewStatsError(w http.ResponseWriter, r *http.Request, err error) {
	var qErr *OverviewStatsQueryError
	if errors.As(err, &qErr) {
		writeOverviewStatsDetail(w, r, http.StatusBadRequest, qErr.Code, qErr.Message)
		return
	}
	var valErr *logs.OverviewStatsValidationError
	if errors.As(err, &valErr) {
		writeOverviewStatsDetail(w, r, http.StatusBadRequest, valErr.Code, valErr.Message)
		return
	}
	switch {
	case errors.Is(err, logs.ErrCallStatsPaused):
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_paused", "历史调用统计正处于维护暂停状态，请稍后重试")
	case errors.Is(err, logs.ErrCallStatsBusy):
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_busy", "历史调用统计查询繁忙，请稍后重试")
	case errors.Is(err, logs.ErrCallStatsNotReady):
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_not_ready", "历史调用统计存储尚未就绪，请稍后重试")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_timeout", "历史调用统计查询超时或已取消，请稍后重试")
	case errors.Is(err, logs.ErrCallStatsUnavailable), errors.Is(err, storage.ErrDatabaseUnavailable):
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_unavailable", "历史调用统计查询失败，请检查数据库连接后重试")
	default:
		writeOverviewStatsDetail(w, r, http.StatusServiceUnavailable, "overview_stats_unavailable", "历史调用统计暂不可用，请稍后重试")
	}
}

func writeOverviewStatsDetail(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}
