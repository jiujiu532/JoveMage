package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const adminCallsDeleteBodyLimit = 256 << 10 // 256 KiB

var allowedListCallsQueryParams = map[string]bool{
	"start_ms":                     true,
	"end_ms":                       true,
	"call_id":                      true,
	"request_id":                   true,
	"trace_id":                     true,
	"task_id":                      true,
	"api_key_id":                   true,
	"account_id":                   true,
	"model":                        true,
	"channel":                      true,
	"line":                         true,
	"operation":                    true,
	"status":                       true,
	"http_status":                  true,
	"min_duration_ms":              true,
	"q":                            true,
	"include_previous_generations": true,
	"page":                         true,
	"page_size":                    true,
}

// handleAPICallsList 处理 GET|HEAD /api/calls：
// 按索引条件分页返回外部 `/v1` 调用日志轻量摘要（零 detail_json 扫描）、同条件分桶统计与捕获健康度。
func (s *Server) handleAPICallsList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	filter, err := parseListCallsQuery(r.URL.Query())
	if err != nil {
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	repo := s.callRecords()
	if repo == nil {
		s.writeAdminCallsError(w, r, http.StatusServiceUnavailable, "calls_unavailable", "调用记录仓库尚未装配")
		return
	}

	res, err := repo.List(r.Context(), filter)
	if err != nil {
		s.writeCallRecordsDomainError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, res)
}

// handleAPICallDetail 处理 GET|HEAD /api/calls/:id：
// 读取单笔外部调用完整脱敏详情（含白名单头、五阶段与四线路子事件、结构化防串联校验后的关联图片任务与同任务调用）。
func (s *Server) handleAPICallDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	if len(r.URL.Query()) > 0 {
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "invalid_request", "unexpected query parameters on call detail endpoint")
		return
	}

	callID := strings.TrimSpace(r.PathValue("id"))
	if callID == "" || utf8.RuneCountInString(callID) > 64 || hasControlChars(callID) {
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "invalid_request", "invalid call id parameter")
		return
	}

	repo := s.callRecords()
	if repo == nil {
		s.writeAdminCallsError(w, r, http.StatusServiceUnavailable, "calls_unavailable", "调用记录仓库尚未装配")
		return
	}

	detail, found, err := repo.GetByCallID(r.Context(), callID)
	if err != nil {
		s.writeCallRecordsDomainError(w, r, err)
		return
	}
	if !found {
		s.writeAdminCallsError(w, r, http.StatusNotFound, "call_not_found", "未找到指定的调用记录")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, detail)
}

// handleAPICallsDelete 处理 POST /api/calls/delete：
// 显式清理指定范围的 jm_call_records 记录并在同事务内留存 C03 审计（logs.call_records_delete），
// 绝对不触碰任务账本、防重事实、用量、图库产物、管理操作审计与旧系统日志。
func (s *Server) handleAPICallsDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if inMaint, reason := s.isMaintenanceMode(); inMaint {
		s.writeMaintenanceMode(w, r, reason)
		return
	}

	var req logs.CallRecordsDeleteInput
	if err := decodeStrictAdminJSON(r, adminCallsDeleteBodyLimit, &req); err != nil {
		s.recordRejectedSyncAudit(r, identity, "logs", "call_records_delete", "call_records", "", "清理外部调用日志", "invalid_request", "清理调用日志请求体非法")
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if utf8.RuneCountInString(strings.TrimSpace(req.IdempotencyKey)) > 128 {
		s.recordRejectedSyncAudit(r, identity, "logs", "call_records_delete", "call_records", "", "清理外部调用日志", "validation_error", "清理调用日志幂等键过长")
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "validation_error", "idempotency_key exceeds max length 128")
		return
	}
	if err := validateCallRecordsDeleteRequest(req); err != nil {
		s.recordRejectedSyncAudit(r, identity, "logs", "call_records_delete", "call_records", "", "清理外部调用日志", "validation_error", "清理调用日志范围校验未通过")
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "validation_error", err.Error())
		return
	}

	repo := s.callRecords()
	if repo == nil {
		s.writeAdminCallsError(w, r, http.StatusServiceUnavailable, "calls_unavailable", "调用记录仓库尚未装配")
		return
	}

	idemKey := strings.TrimSpace(req.IdempotencyKey)
	normIDs := normalizeCanonicalCallIDs(req.CallIDs)
	fpPayload := map[string]any{
		"call_ids":  normIDs,
		"before_ms": req.BeforeMs,
	}
	reqFP := computeAuditRequestFingerprint("logs", "call_records_delete", fpPayload)
	req.ActorID = adminActorID(identity)
	req.RequestFingerprint = reqFP
	auditCtx, auditHandle, auditOK := s.beginSQLTxAudit(w, r, identity, true, ops.SyncOperationInput{
		Module:             "logs",
		Action:             "call_records_delete",
		TargetType:         "call_records",
		TargetLabel:        "清理外部调用日志",
		ScopeKind:          "filter",
		IdempotencyKey:     idemKey,
		RequestFingerprint: reqFP,
		Summary:            "主动清理外部调用日志",
	})
	if !auditOK {
		return
	}

	res, err := repo.Delete(auditCtx, req)
	if err != nil {
		if errors.Is(err, storage.ErrAuditUnavailable) {
			s.writeAuditUnavailable(w, r)
			return
		}
		if errors.Is(err, storage.ErrAuditIdempotencyConflict) || errors.Is(err, logs.ErrCallRecordsIdempotencyConflict) {
			s.writeAdminCallsError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求")
			return
		}
		if errors.Is(err, logs.ErrCallRecordsValidation) {
			auditHandle.RecordFailure(r, err, ops.OpStatusRejected, "validation_error", "清理调用日志范围参数非法")
			s.writeAdminCallsError(w, r, http.StatusBadRequest, "validation_error", err.Error())
			return
		}
		auditHandle.RecordFailure(r, err, ops.OpStatusFailed, "calls_delete_failed", "清理调用日志执行失败")
		s.writeCallRecordsDomainError(w, r, err)
		return
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, res)
}

func validateCallRecordsDeleteRequest(req logs.CallRecordsDeleteInput) error {
	if len(req.CallIDs) > logs.MaxCallRecordsDeleteIDs {
		return fmt.Errorf("call_ids exceeds maximum %d items", logs.MaxCallRecordsDeleteIDs)
	}
	for _, raw := range req.CallIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return errors.New("call_ids must not contain empty strings")
		}
		if utf8.RuneCountInString(id) > 64 || hasControlChars(id) {
			return errors.New("call_ids contains invalid call_id")
		}
	}
	hasBefore := false
	if req.BeforeMs != nil {
		if *req.BeforeMs <= 0 {
			return errors.New("before_ms must be >= 1")
		}
		hasBefore = true
	}
	if len(req.CallIDs) == 0 && !hasBefore {
		return errors.New("must specify non-empty call_ids or before_ms >= 1")
	}
	return nil
}

func parseListCallsQuery(query url.Values) (logs.CallRecordsFilter, error) {
	for k, vals := range query {
		if !allowedListCallsQueryParams[k] {
			return logs.CallRecordsFilter{}, fmt.Errorf("unsupported query parameter %q", k)
		}
		if len(vals) > 1 {
			return logs.CallRecordsFilter{}, fmt.Errorf("duplicate query parameter %q", k)
		}
	}

	f := logs.CallRecordsFilter{
		CallID:    strings.TrimSpace(query.Get("call_id")),
		RequestID: strings.TrimSpace(query.Get("request_id")),
		TraceID:   strings.TrimSpace(query.Get("trace_id")),
		TaskID:    strings.TrimSpace(query.Get("task_id")),
		APIKeyID:  strings.TrimSpace(query.Get("api_key_id")),
		AccountID: strings.TrimSpace(query.Get("account_id")),
		Model:     strings.TrimSpace(query.Get("model")),
		Channel:   strings.ToLower(strings.TrimSpace(query.Get("channel"))),
		Line:      strings.ToLower(strings.TrimSpace(query.Get("line"))),
		Operation: strings.ToLower(strings.TrimSpace(query.Get("operation"))),
		Status:    strings.ToLower(strings.TrimSpace(query.Get("status"))),
		Query:     strings.TrimSpace(query.Get("q")),
		Page:      1,
		PageSize:  logs.DefaultCallRecordsPageSize,
	}

	if utf8.RuneCountInString(f.CallID) > 64 {
		return f, errors.New("call_id exceeds max length 64")
	}
	if utf8.RuneCountInString(f.RequestID) > 128 {
		return f, errors.New("request_id exceeds max length 128")
	}
	if utf8.RuneCountInString(f.TraceID) > 128 {
		return f, errors.New("trace_id exceeds max length 128")
	}
	if utf8.RuneCountInString(f.TaskID) > 128 {
		return f, errors.New("task_id exceeds max length 128")
	}
	if utf8.RuneCountInString(f.APIKeyID) > 64 {
		return f, errors.New("api_key_id exceeds max length 64")
	}
	if utf8.RuneCountInString(f.AccountID) > 128 {
		return f, errors.New("account_id exceeds max length 128")
	}
	if utf8.RuneCountInString(f.Model) > 128 {
		return f, errors.New("model exceeds max length 128")
	}
	if utf8.RuneCountInString(f.Line) > 32 {
		return f, errors.New("line exceeds max length 32")
	}
	if utf8.RuneCountInString(f.Query) > 128 {
		return f, errors.New("q exceeds max length 128")
	}

	if f.Channel != "" {
		switch f.Channel {
		case "chatgpt", "vivify", "igly":
		default:
			return f, fmt.Errorf("invalid channel %q", f.Channel)
		}
	}
	if f.Line != "" {
		switch f.Line {
		case "web", "codex", "chatgpt_web", "chatgpt_codex", "vivify", "igly":
		default:
			return f, fmt.Errorf("invalid line %q", f.Line)
		}
	}
	if f.Operation != "" {
		switch f.Operation {
		case "models", "generate", "edit", "image":
		default:
			return f, fmt.Errorf("invalid operation %q", f.Operation)
		}
	}
	if f.Status != "" {
		switch f.Status {
		case "succeeded", "partial", "pending_verification", "rate_limited", "failed", "cancelled", "unknown":
		default:
			return f, fmt.Errorf("invalid status %q", f.Status)
		}
	}

	if rawStart := strings.TrimSpace(query.Get("start_ms")); rawStart != "" {
		v, err := strconv.ParseInt(rawStart, 10, 64)
		if err != nil || v < 0 {
			return f, errors.New("start_ms must be a non-negative integer")
		}
		f.StartMs = &v
	}
	if rawEnd := strings.TrimSpace(query.Get("end_ms")); rawEnd != "" {
		v, err := strconv.ParseInt(rawEnd, 10, 64)
		if err != nil || v < 0 {
			return f, errors.New("end_ms must be a non-negative integer")
		}
		f.EndMs = &v
	}
	if f.StartMs != nil && f.EndMs != nil && *f.StartMs > *f.EndMs {
		return f, errors.New("start_ms must not exceed end_ms")
	}

	if rawHTTP := strings.TrimSpace(query.Get("http_status")); rawHTTP != "" {
		v, err := strconv.Atoi(rawHTTP)
		if err != nil || v < 0 || v > 599 {
			return f, errors.New("http_status must be an integer between 0 and 599")
		}
		f.HTTPStatus = &v
	}
	if rawMinDur := strings.TrimSpace(query.Get("min_duration_ms")); rawMinDur != "" {
		v, err := strconv.ParseInt(rawMinDur, 10, 64)
		if err != nil || v < 0 {
			return f, errors.New("min_duration_ms must be a non-negative integer")
		}
		f.MinDurationMs = &v
	}
	if rawInc := strings.TrimSpace(query.Get("include_previous_generations")); rawInc != "" {
		b, err := parseStrictQueryBool(rawInc)
		if err != nil {
			return f, errors.New("include_previous_generations must be a boolean")
		}
		f.IncludePreviousGenerations = b
	}
	if rawPage := strings.TrimSpace(query.Get("page")); rawPage != "" {
		n, err := strconv.Atoi(rawPage)
		if err != nil || n < 1 {
			return f, errors.New("page must be an integer >= 1")
		}
		f.Page = n
	}
	if rawSize := strings.TrimSpace(query.Get("page_size")); rawSize != "" {
		n, err := strconv.Atoi(rawSize)
		if err != nil || n < 1 || n > logs.MaxCallRecordsPageSize {
			return f, fmt.Errorf("page_size must be an integer between 1 and %d", logs.MaxCallRecordsPageSize)
		}
		f.PageSize = n
	}
	return f, nil
}

func normalizeCanonicalCallIDs(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		id := strings.TrimSpace(s)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func (s *Server) writeCallRecordsDomainError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, logs.ErrCallRecordsValidation):
		s.writeAdminCallsError(w, r, http.StatusBadRequest, "validation_error", logs.SanitizeCallRecordText(err.Error(), 300))
	case errors.Is(err, logs.ErrCallRecordsUnavailable):
		s.writeAdminCallsError(w, r, http.StatusServiceUnavailable, "calls_unavailable", "调用记录仓库暂不可用")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		s.writeAdminCallsError(w, r, http.StatusServiceUnavailable, "cancelled", "调用日志查询已取消或超时")
	default:
		if s != nil && s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event": "admin_calls_error",
				"error": logs.SanitizeCallRecordText(err.Error(), 300),
			})
		}
		s.writeAdminCallsError(w, r, http.StatusServiceUnavailable, "calls_unavailable", "调用记录读取失败，请检查数据库连接后重试")
	}
}

func (s *Server) writeAdminCallsError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}
