package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type v1CallCaptureCtxKey struct{}

const (
	// maxCapturedErrorBodyBytes 仅在非 2xx 响应时缓冲至多 2 KiB 用于提取受控错误码，绝不缓冲 200 图片正文。
	maxCapturedErrorBodyBytes = 2048
)

type v1CallCaptureState struct {
	mu sync.Mutex

	callID             string
	instanceGeneration uint64
	endpoint           string
	method    string
	operation string
	requestID string
	traceID   string

	startedAt   time.Time
	startedAtMs int64

	callerKind string
	apiKeyID   string
	apiKeyName string

	channelID    string
	lineID       string
	model        string
	accountID    string
	accountLabel string
	proxySource  string

	taskID             string
	idempotencyOutcome string
	requestedCount     int
	succeededCount     int
	outboundAttempts   int

	errorCode    string
	errorType    string
	errorMessage string
	errorStage   string

	reqHeaders        map[string]string
	clientCategory    string
	idempotencyKeySet bool
	reqParams         logs.CallRequestParams

	hasTrace        bool
	spans           []logs.CallTraceStageSpan
	subEvents       []observability.SubStageEvent
	stagesTruncated bool
}

func newV1CallCaptureState(callID, endpoint, method, operation string, r *http.Request, startedAt time.Time) *v1CallCaptureState {
	reqID := ""
	traceID := ""
	if r != nil {
		reqID = observability.RequestIDFrom(r.Context())
		traceID = observability.TraceIDFrom(r.Context())
	}
	reqHeaders := extractWhitelistedRequestHeaders(r, reqID, traceID)
	clientCat := classifyClientCategory(r)
	idemPresent := r != nil && strings.TrimSpace(r.Header.Get("Idempotency-Key")) != ""

	return &v1CallCaptureState{
		callID:             callID,
		endpoint:           endpoint,
		method:             strings.ToUpper(strings.TrimSpace(method)),
		operation:          operation,
		requestID:          reqID,
		traceID:            traceID,
		startedAt:          startedAt,
		startedAtMs:        startedAt.UTC().UnixMilli(),
		callerKind:         "anonymous",
		idempotencyOutcome: "none",
		reqHeaders:         reqHeaders,
		clientCategory:     clientCat,
		idempotencyKeySet:  idemPresent,
		reqParams: logs.CallRequestParams{
			Operation: operation,
		},
	}
}

func withV1CallCaptureState(ctx context.Context, st *v1CallCaptureState) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, v1CallCaptureCtxKey{}, st)
}

func v1CallCaptureFromContext(ctx context.Context) *v1CallCaptureState {
	if ctx == nil {
		return nil
	}
	st, _ := ctx.Value(v1CallCaptureCtxKey{}).(*v1CallCaptureState)
	return st
}

func (st *v1CallCaptureState) SetCallerAPIKey(keyID, keyName string) {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.callerKind = "api_key"
	st.apiKeyID = strings.TrimSpace(keyID)
	st.apiKeyName = logs.SanitizeCallRecordText(keyName, 128)
	st.mu.Unlock()
}

func (st *v1CallCaptureState) SetRequestParams(req media.ExecuteRequest) {
	if st == nil {
		return
	}
	st.mu.Lock()
	model := logs.SanitizeCallRecordText(req.Model, 128)
	if model != "" {
		st.model = model
	}
	reqN := req.N
	if reqN < 0 {
		reqN = 0
	}
	if reqN > 0 {
		st.requestedCount = reqN
	}
	st.reqParams = logs.CallRequestParams{
		Model:           model,
		Operation:       st.operation,
		Size:            sanitizeSafeParamToken(req.Size, 32),
		Quality:         sanitizeSafeParamToken(req.Quality, 32),
		ResponseFormat:  sanitizeSafeParamToken(req.ResponseFormat, 32),
		N:               reqN,
		InputImageCount: len(req.Images),
		HasMask:         req.Mask != nil,
	}
	st.mu.Unlock()
}

func (st *v1CallCaptureState) ApplyExecutionObservation(obs media.ExecutionObservation) {
	if st == nil {
		return
	}
	st.mu.Lock()
	if obs.TaskID != "" {
		st.taskID = strings.TrimSpace(obs.TaskID)
	}
	if ch := strings.ToLower(strings.TrimSpace(obs.ChannelID)); ch != "" && ch != "unknown" {
		st.channelID = ch
	}
	if line := strings.ToLower(strings.TrimSpace(obs.LineID)); line != "" && line != "auto" {
		st.lineID = line
	}
	if obs.Model != "" {
		st.model = logs.SanitizeCallRecordText(obs.Model, 128)
		st.reqParams.Model = st.model
	}
	if obs.AccountID != "" {
		st.accountID = strings.TrimSpace(obs.AccountID)
	}
	if obs.AccountLabel != "" {
		st.accountLabel = logs.SanitizeCallRecordText(obs.AccountLabel, 128)
	}
	if obs.ProxySource != "" {
		st.proxySource = logs.SanitizeCallRecordText(obs.ProxySource, 64)
	}
	if obs.IdempotencyOutcome != "" {
		st.idempotencyOutcome = obs.IdempotencyOutcome
	}
	if obs.RequestedCount > 0 {
		st.requestedCount = obs.RequestedCount
		st.reqParams.N = obs.RequestedCount
	}
	if obs.SucceededCount >= 0 {
		st.succeededCount = obs.SucceededCount
	}
	if obs.OutboundAttempts >= 0 {
		st.outboundAttempts = obs.OutboundAttempts
	}
	if obs.ErrorStage != "" {
		st.errorStage = obs.ErrorStage
	}
	st.mu.Unlock()
}

func (st *v1CallCaptureState) SetSucceeded(res media.ExecuteResult) {
	if st == nil {
		return
	}
	st.mu.Lock()
	if res.TaskID != "" {
		st.taskID = strings.TrimSpace(res.TaskID)
	}
	if ch := strings.ToLower(strings.TrimSpace(res.ChannelID)); ch != "" && ch != "unknown" {
		st.channelID = ch
	}
	if line := strings.ToLower(strings.TrimSpace(res.LineID)); line != "" && line != "auto" {
		st.lineID = line
	}
	if res.Model != "" {
		st.model = logs.SanitizeCallRecordText(res.Model, 128)
		st.reqParams.Model = st.model
	}
	if res.AccountID != "" && st.accountID == "" {
		st.accountID = strings.TrimSpace(res.AccountID)
	}
	if res.ProxySource != "" && st.proxySource == "" {
		st.proxySource = logs.SanitizeCallRecordText(res.ProxySource, 64)
	}
	st.succeededCount = len(res.Data)
	if res.Replayed {
		st.idempotencyOutcome = "replayed"
		st.outboundAttempts = 0
	}
	st.mu.Unlock()
}

func (st *v1CallCaptureState) SetError(code, errType, message, stage string) {
	if st == nil {
		return
	}
	st.mu.Lock()
	if code != "" {
		st.errorCode = logs.SanitizeCallRecordText(code, 64)
	}
	if errType != "" {
		st.errorType = logs.SanitizeCallRecordText(errType, 64)
	}
	if message != "" {
		st.errorMessage = logs.SanitizeCallRecordText(message, 300)
	}
	if stage != "" && st.errorStage == "" {
		st.errorStage = stage
	}
	st.mu.Unlock()
}

func (st *v1CallCaptureState) SetTrace(trace observability.CompletedCallTrace) {
	if st == nil {
		return
	}
	spans := make([]logs.CallTraceStageSpan, 0, len(trace.Spans))
	for _, sp := range trace.Spans {
		spans = append(spans, logs.CallTraceStageSpan{
			Stage:         sp.Stage,
			Status:        sp.Status,
			StartOffsetMs: cloneOptionalInt64(sp.StartElapsedMs),
			EndOffsetMs:   cloneOptionalInt64(sp.EndElapsedMs),
			DurationMs:    cloneOptionalInt64(sp.DurationMs),
			Incomplete:    sp.Incomplete,
			InProgress:    sp.InProgress,
		})
	}
	subEvents := trace.SubEvents
	if subEvents == nil {
		subEvents = []observability.SubStageEvent{}
	}

	st.mu.Lock()
	st.hasTrace = true
	st.spans = spans
	st.subEvents = subEvents
	st.stagesTruncated = trace.StagesTruncated
	if ch := strings.ToLower(strings.TrimSpace(trace.Info.ChannelID)); ch != "" && ch != "unknown" && st.channelID == "" {
		st.channelID = ch
	}
	if line := strings.ToLower(strings.TrimSpace(trace.Info.LineID)); line != "" && line != "auto" && st.lineID == "" {
		st.lineID = line
	}
	if trace.Info.Model != "" && st.model == "" {
		st.model = logs.SanitizeCallRecordText(trace.Info.Model, 128)
	}
	st.mu.Unlock()
}

type v1CaptureResponseWriter struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
	bytesSent   int64
	errBodyBuf  bytes.Buffer
}

func newV1CaptureResponseWriter(w http.ResponseWriter) *v1CaptureResponseWriter {
	return &v1CaptureResponseWriter{ResponseWriter: w}
}

func (w *v1CaptureResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.statusCode = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *v1CaptureResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.statusCode = http.StatusOK
		w.wroteHeader = true
	}
	if w.statusCode >= 400 && w.errBodyBuf.Len() < maxCapturedErrorBodyBytes {
		rem := maxCapturedErrorBodyBytes - w.errBodyBuf.Len()
		if len(p) <= rem {
			_, _ = w.errBodyBuf.Write(p)
		} else {
			_, _ = w.errBodyBuf.Write(p[:rem])
		}
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytesSent += int64(n)
	return n, err
}

func (w *v1CaptureResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// withV1CallCapture 在三条对外 `/v1` 业务路由最早可观测边界包裹捕获器：
//   - 排除 OPTIONS 预检与管理端 /api/diagnostics/images；
//   - 分配服务端唯一 call_id（call_ + NewID）并注入 context，与实时监控 CallRecorder 共用同一 call_id；
//   - 在请求结束或异常退出时一次收口冻结首次 HTTP 状态与耗时，并严格非阻塞异步入队 jm_call_records。
func (s *Server) withV1CallCapture(canonicalEndpoint, defaultOp string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s == nil {
			next(w, r)
			return
		}
		if r.Method == http.MethodOptions {
			next(w, r)
			return
		}

		callID := "call_" + observability.NewID()
		startedAt := time.Now()
		state := newV1CallCaptureState(callID, canonicalEndpoint, r.Method, defaultOp, r, startedAt)
		// 入口固定记录起始实例代次，防止跨恢复切换期在途旧请求被错标或串写入新代次库。
		if repo := s.callRecords(); repo != nil {
			state.instanceGeneration = repo.CurrentGeneration()
		}

		ctx := observability.WithCallID(r.Context(), callID)
		ctx = withV1CallCaptureState(ctx, state)
		reqWithCapture := r.WithContext(ctx)

		captureW := newV1CaptureResponseWriter(w)
		panicked := true
		defer func() {
			repo := s.callRecords()
			if panicked {
				state.SetError("internal_error", "server_error", "internal server error", observability.StageIngress)
				if repo != nil {
					row := state.finalizeRow(captureW, http.StatusInternalServerError, reqWithCapture.Context().Err(), time.Now())
					repo.Enqueue(row)
				}
				return
			}
			if repo != nil {
				row := state.finalizeRow(captureW, captureW.statusCode, reqWithCapture.Context().Err(), time.Now())
				repo.Enqueue(row)
			}
		}()

		next(captureW, reqWithCapture)
		panicked = false
	}
}

func (st *v1CallCaptureState) finalizeRow(captureW *v1CaptureResponseWriter, statusCode int, ctxErr error, endedAt time.Time) storage.CallRecordRow {
	endedAtMs := endedAt.UTC().UnixMilli()
	durMs := endedAt.Sub(st.startedAt).Milliseconds()
	if durMs < 0 {
		durMs = 0
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	if statusCode == 0 && captureW != nil && captureW.wroteHeader {
		statusCode = captureW.statusCode
	}

	// 从错误响应 JSON 中兜底提取受控 error_code / error_type / error_message（仅非 2xx 且经过严格脱敏）。
	if statusCode >= 400 && captureW != nil && captureW.errBodyBuf.Len() > 0 {
		code, errType, msg := parseSanitizedErrorEnvelope(captureW.errBodyBuf.Bytes())
		if st.errorCode == "" && code != "" {
			st.errorCode = code
		}
		if st.errorType == "" && errType != "" {
			st.errorType = errType
		}
		if st.errorMessage == "" && msg != "" {
			st.errorMessage = msg
		}
	}
	if st.errorCode == "" && statusCode >= 400 {
		st.errorCode = defaultErrorCodeForHTTPStatus(statusCode)
	}
	if statusCode >= 400 && st.errorStage == "" {
		st.errorStage = observability.StageIngress
	}

	finalStatus := deriveCallFinalStatus(statusCode, st.errorCode, st.requestedCount, st.succeededCount, ctxErr)
	hasImages := (st.operation == "generate" || st.operation == "edit") && st.succeededCount > 0

	// 若本次请求未进入 ImageService（例如 /v1/models、鉴权早拒、IP 拒绝、JSON 解析早拒），
	// 如实记录 1 条 ingress 阶段耗时，绝不伪造后续未经过的阶段。
	spans := st.spans
	subEvents := st.subEvents
	stagesTruncated := st.stagesTruncated
	if !st.hasTrace {
		spanStatus := observability.StageStatusOK
		if statusCode == 0 || statusCode >= 400 {
			spanStatus = observability.StageStatusFailed
		}
		start0 := int64(0)
		endD := durMs
		d := durMs
		spans = []logs.CallTraceStageSpan{{
			Stage:         observability.StageIngress,
			Status:        spanStatus,
			StartOffsetMs: &start0,
			EndOffsetMs:   &endD,
			DurationMs:    &d,
			Reason:        st.errorCode,
		}}
		subEvents = []observability.SubStageEvent{}
		stagesTruncated = false
	}
	if spans == nil {
		spans = []logs.CallTraceStageSpan{}
	}
	if subEvents == nil {
		subEvents = []observability.SubStageEvent{}
	}

	var respHeaders map[string]string
	if captureW != nil {
		respHeaders = extractWhitelistedResponseHeaders(captureW.Header(), captureW.bytesSent, st.requestID, st.traceID)
	} else {
		respHeaders = map[string]string{}
	}

	detailPayload := logs.CallRecordDetailPayload{
		Request: logs.CallRequestSnapshot{
			Headers:               st.reqHeaders,
			ClientCategory:        st.clientCategory,
			IdempotencyKeyPresent: st.idempotencyKeySet,
			Params:                st.reqParams,
		},
		Response: logs.CallResponseSnapshot{
			HTTPStatus:   statusCode,
			Headers:      respHeaders,
			ErrorCode:    st.errorCode,
			ErrorType:    st.errorType,
			ErrorMessage: st.errorMessage,
		},
		Trace: logs.CallTraceSnapshot{
			Spans:           spans,
			SubEvents:       subEvents,
			StagesTruncated: stagesTruncated,
		},
		Meta: logs.CallDetailMeta{
			ProxySource:       st.proxySource,
			Source:            "v1_capture",
			SnapshotTruncated: false,
			StagesTruncated:   stagesTruncated,
		},
	}

	detailJSON, snapshotTruncated, boundedStagesTrunc := logs.BoundCallDetailJSON(detailPayload, logs.DefaultCallRecordsMaxDetailBytes)
	if boundedStagesTrunc {
		stagesTruncated = true
	}

	summaryText := buildCallRecordSummaryText(st.method, st.endpoint, st.model, statusCode, finalStatus, st.errorCode, st.idempotencyOutcome)

	return storage.CallRecordRow{
		CallID:             st.callID,
		InstanceGeneration: st.instanceGeneration,
		RequestID:          st.requestID,
		TraceID:            st.traceID,
		Endpoint:           st.endpoint,
		Method:             st.method,
		Operation:          st.operation,
		CallerKind:         st.callerKind,
		APIKeyID:           st.apiKeyID,
		APIKeyName:         st.apiKeyName,
		ChannelID:          st.channelID,
		LineID:             st.lineID,
		Model:              st.model,
		AccountID:          st.accountID,
		AccountLabel:       st.accountLabel,
		TaskID:             st.taskID,
		IdempotencyOutcome: st.idempotencyOutcome,
		HTTPStatus:         statusCode,
		FinalStatus:        finalStatus,
		ErrorCode:          st.errorCode,
		ErrorStage:         st.errorStage,
		Summary:            summaryText,
		StartedAtMs:        st.startedAtMs,
		EndedAtMs:          endedAtMs,
		DurationMs:         durMs,
		RequestedCount:     st.requestedCount,
		SucceededCount:     st.succeededCount,
		OutboundAttempts:   st.outboundAttempts,
		HasImages:          hasImages,
		StagesTruncated:    stagesTruncated,
		SnapshotTruncated:  snapshotTruncated,
		DetailJSON:         storage.JSONText(detailJSON),
	}
}

func extractWhitelistedRequestHeaders(r *http.Request, sanitizedReqID, sanitizedTraceID string) map[string]string {
	out := map[string]string{}
	if r == nil {
		return out
	}
	if ct := normalizeWhitelistedContentType(r.Header.Get("Content-Type")); ct != "" {
		out["content-type"] = ct
	}
	if acc := logs.SanitizeCallRecordText(r.Header.Get("Accept"), 128); acc != "" {
		out["accept"] = acc
	}
	if cl := sanitizeDigitsOnly(r.Header.Get("Content-Length"), 16); cl != "" {
		out["content-length"] = cl
	}
	if sanitizedReqID != "" {
		out["x-request-id"] = sanitizedReqID
	}
	if sanitizedTraceID != "" {
		out["x-trace-id"] = sanitizedTraceID
	}
	return out
}

func extractWhitelistedResponseHeaders(h http.Header, bytesSent int64, sanitizedReqID, sanitizedTraceID string) map[string]string {
	out := map[string]string{}
	if h != nil {
		if ct := normalizeWhitelistedContentType(h.Get("Content-Type")); ct != "" {
			out["content-type"] = ct
		}
		if cl := sanitizeDigitsOnly(h.Get("Content-Length"), 16); cl != "" {
			out["content-length"] = cl
		} else if bytesSent > 0 {
			out["content-length"] = strconv.FormatInt(bytesSent, 10)
		}
		if ra := logs.SanitizeCallRecordText(h.Get("Retry-After"), 64); ra != "" {
			out["retry-after"] = ra
		}
	}
	if sanitizedReqID != "" {
		out["x-request-id"] = sanitizedReqID
	}
	if sanitizedTraceID != "" {
		out["x-trace-id"] = sanitizedTraceID
	}
	return out
}

// normalizeWhitelistedContentType 仅保留媒体主/子类型，彻底剥离 multipart boundary 与任意参数。
func normalizeWhitelistedContentType(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if mediaType, _, err := mime.ParseMediaType(trimmed); err == nil && mediaType != "" {
		return logs.SanitizeCallRecordText(strings.ToLower(mediaType), 64)
	}
	before, _, _ := strings.Cut(trimmed, ";")
	return logs.SanitizeCallRecordText(strings.ToLower(strings.TrimSpace(before)), 64)
}

func sanitizeDigitsOnly(raw string, maxLen int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxLen {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return ""
		}
	}
	return trimmed
}

func sanitizeSafeParamToken(raw string, maxBytes int) string {
	return logs.SanitizeCallRecordText(raw, maxBytes)
}

// classifyClientCategory 将 User-Agent 归类为固定受控类别枚举，绝不落库原始 User-Agent 字符串。
func classifyClientCategory(r *http.Request) string {
	if r == nil {
		return "other"
	}
	ua := strings.ToLower(strings.TrimSpace(r.Header.Get("User-Agent")))
	if ua == "" {
		return "other"
	}
	if strings.Contains(ua, "openai/") ||
		strings.Contains(ua, "openai-python") ||
		strings.Contains(ua, "openai-node") ||
		strings.Contains(ua, "openai-go") ||
		strings.Contains(ua, "stainless") {
		return "openai-sdk"
	}
	if strings.Contains(ua, "curl/") || ua == "curl" {
		return "curl"
	}
	if strings.Contains(ua, "mozilla/") &&
		(strings.Contains(ua, "chrome/") || strings.Contains(ua, "firefox/") || strings.Contains(ua, "safari/") || strings.Contains(ua, "edg/")) {
		return "browser"
	}
	return "other"
}

func deriveCallFinalStatus(httpStatus int, errCode string, reqCount, succCount int, ctxErr error) string {
	normCode := strings.ToLower(strings.TrimSpace(errCode))
	// 未决优先（D3 规范）
	if normCode == media.ErrCodeVerificationPending {
		return "pending_verification"
	}
	if httpStatus == http.StatusTooManyRequests ||
		normCode == media.ErrCodeRateLimitExceeded ||
		normCode == media.ErrCodeInsufficientQuota {
		return "rate_limited"
	}
	if httpStatus >= 200 && httpStatus < 300 {
		if reqCount > 0 && succCount > 0 && succCount < reqCount {
			return "partial"
		}
		return "succeeded"
	}
	if httpStatus == 499 || (ctxErr != nil && errors.Is(ctxErr, context.Canceled) && (httpStatus == 0 || httpStatus == http.StatusServiceUnavailable)) {
		return "cancelled"
	}
	if httpStatus == 0 {
		return "unknown"
	}
	if httpStatus >= 400 {
		return "failed"
	}
	return "unknown"
}

func parseSanitizedErrorEnvelope(raw []byte) (code, errType, message string) {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return "", "", ""
	}
	if errObj, ok := doc["error"].(map[string]any); ok && errObj != nil {
		code = logs.SanitizeCallRecordText(cleanString(errObj["code"]), 64)
		errType = logs.SanitizeCallRecordText(cleanString(errObj["type"]), 64)
		message = logs.SanitizeCallRecordText(cleanString(errObj["message"]), 300)
		return code, errType, message
	}
	if detailObj, ok := doc["detail"].(map[string]any); ok && detailObj != nil {
		code = logs.SanitizeCallRecordText(cleanString(detailObj["code"]), 64)
		errType = logs.SanitizeCallRecordText(cleanString(detailObj["type"]), 64)
		message = logs.SanitizeCallRecordText(firstNonEmptyAuditStr(cleanString(detailObj["error"]), cleanString(detailObj["message"])), 300)
		return code, errType, message
	}
	if detailStr, ok := doc["detail"].(string); ok && strings.TrimSpace(detailStr) != "" {
		return "", "", logs.SanitizeCallRecordText(detailStr, 300)
	}
	return "", "", ""
}

func defaultErrorCodeForHTTPStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "permission_denied"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusTooManyRequests:
		return "rate_limit_exceeded"
	case http.StatusBadGateway:
		return "upstream_error"
	case http.StatusServiceUnavailable:
		return "service_unavailable"
	case http.StatusGatewayTimeout:
		return "gateway_timeout"
	default:
		if status >= 500 {
			return "internal_error"
		}
		return "request_failed"
	}
}

func buildCallRecordSummaryText(method, endpoint, model string, status int, finalStatus, errCode, idemOutcome string) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%s %s", method, endpoint))
	if model != "" {
		parts = append(parts, model)
	}
	if idemOutcome == "replayed" {
		parts = append(parts, "replayed")
	}
	if status > 0 {
		parts = append(parts, fmt.Sprintf("HTTP %d", status))
	} else {
		parts = append(parts, finalStatus)
	}
	if errCode != "" {
		parts = append(parts, errCode)
	}
	return logs.SanitizeCallRecordText(strings.Join(parts, " · "), 512)
}

func cloneOptionalInt64(v *int64) *int64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}
