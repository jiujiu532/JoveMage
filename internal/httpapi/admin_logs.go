package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/state"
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
	identity, authErr := auth.RequireAdmin(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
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
	result, err := s.LogsRepo.Delete(r.Context(), ids, meta, actor)
	if err != nil {
		s.writeLogsWriteError(w, r, err)
		return
	}
	payload := logsResultPayload(result)
	payload["removed"] = result.Removed
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// logsWriteReady 只判断装配/后端能力；active+go 与 feature flag 判断由 LogsDomain
// 内部唯一 WithWrite 调用完成，防止 HTTP 与 domain 双重获取 owner permit。
func (s *Server) logsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s == nil || s.Control == nil || s.Control.Owner(control.DomainLogs) == nil {
		s.writeLogsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"日志删除未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return false
	}
	if s.LogsRepo != nil {
		return true
	}
	s.writeLogsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"日志删除未启用：logs.jsonl 路径未装配", nil)
	return false
}

func (s *Server) writeLogsWriteError(w http.ResponseWriter, r *http.Request, err error) {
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
	var denied *state.WriteDeniedError
	if errors.As(err, &denied) {
		s.writeLogsError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "日志删除未启用：owner 未激活或 Go 写 flag 关闭", nil)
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
