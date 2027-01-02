package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const logsDeleteBodyLimit = 4 << 20

var errLogsBodyTooLarge = errors.New("请求体超过 4 MiB 限制")

// handleAPILogsDelete 处理 POST /api/logs/delete。它保持 Python `{"removed": N}`
// 成功形状，并附加 generation/idempotency/degraded 元数据；唯一落盘者是 LogsDomain。
// 只删除 id 命中的 JSONL raw line，保留 Python 生产 type=call writer；本切片不做
// append、retention、runtime 日志文件来源或 scheduler。
func (s *Server) handleAPILogsDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ids, meta, err := parseLogsDelete(r)
	if err != nil {
		status := http.StatusBadRequest
		code := "invalid_request"
		if errors.Is(err, errLogsBodyTooLarge) {
			status = http.StatusRequestEntityTooLarge
			code = "request_too_large"
		}
		s.recordRejectedSyncAudit(r, identity, "logs", "call_logs_delete", "call_logs", "", "清理调用日志", code, "清理调用日志请求格式错误")
		s.writeLogsError(w, r, status, code, err.Error(), nil)
		return
	}
	if !s.logsWriteReady(w, r) {
		return
	}
	actor := logs.Actor{
		RequestID: observability.RequestIDFrom(r.Context()),
		TraceID:   observability.TraceIDFrom(r.Context()),
	}
	if identity != nil {
		actor.ID = identity.ID
	}
	normIDs := normalizeSortedUniqueStrings(ids)
	_, isSQL := s.LogsRepo.(*logs.SQLLogsDomain)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:             "logs",
		Action:             "call_logs_delete",
		TargetType:         "call_logs",
		TargetLabel:        fmt.Sprintf("清理调用日志（%d 项）", len(ids)),
		ScopeKind:          ops.ScopeKindIDs,
		Scope:              map[string]any{"requested_count": len(ids)},
		IdempotencyKey:     meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("logs", "call_logs_delete", map[string]any{"ids": normIDs}),
		Summary:            fmt.Sprintf("主动清理调用日志（请求 %d 条）", len(ids)),
	})
	if !auditOK {
		return
	}
	result, err := s.LogsRepo.Delete(auditCtx, ids, meta, actor)
	if err != nil {
		st, code := classifyLogsWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "清理调用日志未完成")
		s.writeLogsWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:                ops.OpStatusSucceeded,
		Diff:                  map[string]any{"removed": result.Removed},
		Summary:               fmt.Sprintf("主动清理调用日志：请求 %d 条，实际删除 %d 条", len(ids), result.Removed),
		ReleaseIdempotencyKey: result.Removed == 0,
	})
	payload := logsResultPayload(result)
	payload["removed"] = result.Removed
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func normalizeSortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}

func classifyLogsWriteErr(err error) (status, code string) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var generation *logs.LogsGenerationConflictError
	if errors.As(err, &generation) {
		return ops.OpStatusRejected, "generation_conflict"
	}
	var idem *logs.LogsIdempotencyConflictError
	if errors.As(err, &idem) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var stale *logs.StaleLogsError
	if errors.As(err, &stale) {
		return ops.OpStatusRejected, "stale_write"
	}
	var validation *logs.LogsValidationError
	if errors.As(err, &validation) {
		return ops.OpStatusRejected, "validation_error"
	}
	var unavailable *logs.LogsUnavailableError
	if errors.As(err, &unavailable) {
		return ops.OpStatusFailed, "logs_unavailable"
	}
	var disabled *logs.LogsWriteNotEnabledError
	if errors.As(err, &disabled) {
		return ops.OpStatusFailed, "write_not_enabled"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ops.OpStatusFailed, "cancelled"
	}
	return ops.OpStatusFailed, "logs_delete_failed"
}

// logsWriteReady 校验 LogsRepo 是否已装配。
func (s *Server) logsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s != nil && s.LogsRepo != nil {
		return true
	}
	if s != nil && s.domainNotReady(storage.DomainLogs) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainLogs)
		return false
	}
	s.writeLogsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"日志删除未启用：logs.jsonl 路径未装配", nil)
	return false
}

func (s *Server) writeLogsWriteError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		s.writeLogsError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求", nil)
		return
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		s.writeAuditUnavailable(w, r)
		return
	}
	var generation *logs.LogsGenerationConflictError
	if errors.As(err, &generation) {
		s.writeLogsError(w, r, http.StatusConflict, "generation_conflict", "日志版本已变化，请刷新后重试", &generation.Current)
		return
	}
	var idem *logs.LogsIdempotencyConflictError
	if errors.As(err, &idem) {
		s.writeLogsError(w, r, http.StatusConflict, "idempotency_conflict", "该幂等键已用于不同的日志删除请求", nil)
		return
	}
	var stale *logs.StaleLogsError
	if errors.As(err, &stale) {
		s.writeLogsError(w, r, http.StatusConflict, "stale_write", "logs.jsonl 已被外部修改，请刷新后重试", nil)
		return
	}
	var validation *logs.LogsValidationError
	if errors.As(err, &validation) {
		s.writeLogsError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var unavailable *logs.LogsUnavailableError
	if errors.As(err, &unavailable) {
		s.writeLogsError(w, r, http.StatusServiceUnavailable, "logs_unavailable", "日志存储不可用，请检查恢复状态", nil)
		return
	}
	var disabled *logs.LogsWriteNotEnabledError
	if errors.As(err, &disabled) {
		s.writeLogsError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "日志删除未启用", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeLogsError(w, r, http.StatusServiceUnavailable, "cancelled", "日志删除已取消", nil)
		return
	}
	if s.Logger != nil {
		// 诊断只进入服务端日志；先统一脱敏，避免内部路径、JSON 内容或请求凭据外泄。
		s.Logger.Error(map[string]any{
			"event": "logs_delete_write_failed",
			"error": observability.RedactAuth(err.Error(), 1000),
		})
	}
	s.writeLogsError(w, r, http.StatusInternalServerError, "logs_delete_failed", "日志删除失败，请稍后重试", nil)
}

// writeLogsError 输出非 /v1 FastAPI `{"detail": {...}}` envelope。
func (s *Server) writeLogsError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{"error": message, "code": code}
	if generation != nil {
		detail["generation"] = *generation
		detail["current_generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

func logsResultPayload(result logs.DeleteResult) map[string]any {
	payload := map[string]any{
		"generation":          result.Generation,
		"current_generation":  result.CurrentGeneration,
		"previous_generation": result.PreviousGeneration,
		"idempotent":          result.Idempotent,
		"degraded":            result.Degraded,
	}
	if result.SnapshotID != "" {
		payload["snapshot_id"] = result.SnapshotID
	}
	return payload
}

// parseLogsDelete 解析 Python LogDeleteRequest：`{"ids": string[]}`，可选控制字段
// expected_generation / idempotency_key。malformed body 即使 owner flag 关闭也返回
// 400，符合 C5 写路由先 auth、再解析 body、最后 owner gate 的契约。
func parseLogsDelete(r *http.Request) ([]string, logs.WriteMeta, error) {
	raw, err := readLogsWriteBody(r)
	if err != nil {
		return nil, logs.WriteMeta{}, err
	}
	ids := make([]string, 0, 8)
	if value, ok := raw["ids"]; ok && value != nil {
		items, ok := value.([]any)
		if !ok {
			return nil, logs.WriteMeta{}, errors.New("ids 字段必须是字符串数组")
		}
		for _, item := range items {
			id, ok := item.(string)
			if !ok {
				return nil, logs.WriteMeta{}, errors.New("ids 字段必须是字符串数组")
			}
			ids = append(ids, id)
		}
	}
	meta := logs.WriteMeta{}
	if value, ok := raw["expected_generation"]; ok {
		generation, err := parseUint64(value)
		if err != nil {
			return nil, meta, fmt.Errorf("expected_generation 必须是非负整数：%v", err)
		}
		meta.ExpectedGeneration = &generation
	}
	if value, ok := raw["idempotency_key"]; ok && value != nil {
		key, ok := value.(string)
		if !ok {
			return nil, meta, errors.New("idempotency_key 字段必须是字符串")
		}
		meta.IdempotencyKey = strings.TrimSpace(key)
	}
	return ids, meta, nil
}

func readLogsWriteBody(r *http.Request) (map[string]any, error) {
	if r == nil || r.Body == nil {
		return nil, errors.New("请求体不能为空")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, logsDeleteBodyLimit+1))
	if err != nil {
		return nil, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(body) > logsDeleteBodyLimit {
		return nil, errLogsBodyTooLarge
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil, errors.New("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		if err == nil {
			err = errors.New("不是 JSON 对象")
		}
		return nil, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	return raw, nil
}
