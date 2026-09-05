package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// handleAPIUsageAppend 处理 POST /api/usage/append。唯一落盘者是 UsageDomain；
// 本 handler 只做鉴权、解析、owner-ready 检查与严格错误 envelope，绝不直接读写
// channel_usage.json。成功形状保持 Python 兼容的追加条目语义：返回写入/去重后的
// item 及 generation/idempotency/degraded 元数据。
func (s *Server) handleAPIUsageAppend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, authErr := auth.RequireAdmin(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	entry, meta, err := parseUsageAppend(r)
	if err != nil {
		s.writeUsageError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	if !s.usageWriteReady(w, r) {
		return
	}
	actor := usage.Actor{
		RequestID: observability.RequestIDFrom(r.Context()),
		TraceID:   observability.TraceIDFrom(r.Context()),
	}
	if identity != nil {
		actor.ID = identity.ID
	}
	result, err := s.UsageRepo.Append(r.Context(), entry, meta, actor)
	if err != nil {
		s.writeUsageWriteError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, usageAppendPayload(result))
}

// handleAPIUsageRetention 处理 POST /api/usage/retention。语义：先对过期明细做日聚合
// 落库（幂等），再删除过期明细，聚合行永久保留。返回 retention_days/cutoff_ts/
// days_processed/aggregate_rows_written/deleted 及 generation/idempotency/degraded。
func (s *Server) handleAPIUsageRetention(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, authErr := auth.RequireAdmin(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	retentionDays, meta, err := parseUsageRetention(r)
	if err != nil {
		s.writeUsageError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	if !s.usageWriteReady(w, r) {
		return
	}
	actor := usage.Actor{
		RequestID: observability.RequestIDFrom(r.Context()),
		TraceID:   observability.TraceIDFrom(r.Context()),
	}
	if identity != nil {
		actor.ID = identity.ID
	}
	result, err := s.UsageRepo.RunRetention(r.Context(), retentionDays, meta, actor)
	if err != nil {
		s.writeUsageWriteError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, usageRetentionPayload(result))
}

// usageWriteReady 只判断装配/后端能力；active+go 与 feature flag 判断由 UsageDomain
// 内部唯一 WithWrite 调用完成，防止 HTTP 与 domain 双重获取 owner permit。仓库未装配时
// 区分后端：非 JSON backend 返回 503 storage_backend_unsupported（不连库），JSON
// backend 缺路径返回 503 write_not_enabled。
func (s *Server) usageWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s == nil || s.Control == nil || s.Control.Owner(control.DomainUsage) == nil {
		s.writeUsageError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"usage 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return false
	}
	if s.UsageRepo != nil {
		return true
	}
	if s.storage() != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
		s.writeUsageError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
			"usage 写入仅支持 JSON 存储后端", nil)
		return false
	}
	s.writeUsageError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"usage 写入未启用：channel_usage.json 路径未装配", nil)
	return false
}

// writeUsageWriteError 把 usage 域错误映射为严格 envelope：generation/idempotency
// 冲突 409，校验失败 400，域不可用/未启用 503，其它 500 脱敏。内部路径、JSON 内容
// 与请求凭据绝不进入响应。
func (s *Server) writeUsageWriteError(w http.ResponseWriter, r *http.Request, err error) {
	var generation *usage.UsageGenerationConflictError
	if errors.As(err, &generation) {
		s.writeUsageError(w, r, http.StatusConflict, "generation_conflict", "usage 版本已变化，请刷新后重试", &generation.Current)
		return
	}
	var idem *usage.UsageIdempotencyConflictError
	if errors.As(err, &idem) {
		s.writeUsageError(w, r, http.StatusConflict, "idempotency_conflict", "该幂等键已用于不同的 usage 写入请求", nil)
		return
	}
	var stale *usage.StaleUsageError
	if errors.As(err, &stale) {
		s.writeUsageError(w, r, http.StatusConflict, "stale_write", "channel_usage.json 已被外部修改，请刷新后重试", nil)
		return
	}
	var validation *usage.UsageValidationError
	if errors.As(err, &validation) {
		s.writeUsageError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var unavailable *usage.UsageUnavailableError
	if errors.As(err, &unavailable) {
		s.writeUsageError(w, r, http.StatusServiceUnavailable, "usage_unavailable", "usage 存储不可用，请检查恢复状态", nil)
		return
	}
	var disabled *usage.UsageWriteNotEnabledError
	if errors.As(err, &disabled) {
		s.writeUsageError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "usage 写入未启用", nil)
		return
	}
	var denied *state.WriteDeniedError
	if errors.As(err, &denied) {
		s.writeUsageError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "usage 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeUsageError(w, r, http.StatusServiceUnavailable, "cancelled", "usage 写入已取消", nil)
		return
	}
	if s.Logger != nil {
		// 诊断只进入服务端日志；先统一脱敏，避免内部路径、JSON 内容或请求凭据外泄。
		s.Logger.Error(map[string]any{
			"event": "usage_write_failed",
			"error": observability.RedactAuth(err.Error(), 1000),
		})
	}
	s.writeUsageError(w, r, http.StatusInternalServerError, "usage_write_failed", "usage 写入失败，请稍后重试", nil)
}

// writeUsageError 输出非 /v1 FastAPI `{"detail": {...}}` envelope。
func (s *Server) writeUsageError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{"error": message, "code": code}
	if generation != nil {
		detail["generation"] = *generation
		detail["current_generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

func usageAppendPayload(result usage.AppendResult) map[string]any {
	payload := map[string]any{
		"item":                result.Item,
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

func usageRetentionPayload(result usage.RetentionResult) map[string]any {
	payload := map[string]any{
		"retention_days":         result.RetentionDays,
		"cutoff_ts":              result.CutoffTS,
		"days_processed":         result.DaysProcessed,
		"aggregate_rows_written": result.AggregateRowsWritten,
		"deleted":                result.Deleted,
		"generation":             result.Generation,
		"current_generation":     result.CurrentGeneration,
		"previous_generation":    result.PreviousGeneration,
		"idempotent":             result.Idempotent,
		"degraded":               result.Degraded,
	}
	if result.SnapshotID != "" {
		payload["snapshot_id"] = result.SnapshotID
	}
	return payload
}

// parseUsageAppend 解析 usage append 请求：`{"id"?, "ts"?, "trace_id", "channel",
// "account_id", "action", "model"?, "cost"?, "result", "upstream_id"?, "note"?,
// "attempt_seq"?, "elapsed_ms"?, "extra"?}` + 可选控制字段 expected_generation /
// idempotency_key。字段校验/脱敏统一交给 usage.Normalize（缺必填或非法 action/result
// 返回 400）。malformed body 即使 owner flag 关闭也返回 400。
func parseUsageAppend(r *http.Request) (usage.Entry, usage.WriteMeta, error) {
	raw, err := readLogsWriteBody(r)
	if err != nil {
		return usage.Entry{}, usage.WriteMeta{}, err
	}
	var req struct {
		ID         string         `json:"id"`
		TS         float64        `json:"ts"`
		TraceID    string         `json:"trace_id"`
		Channel    string         `json:"channel"`
		AccountID  string         `json:"account_id"`
		Action     string         `json:"action"`
		Model      string         `json:"model"`
		Cost       map[string]any `json:"cost"`
		Result     string         `json:"result"`
		UpstreamID string         `json:"upstream_id"`
		Note       string         `json:"note"`
		AttemptSeq *int           `json:"attempt_seq"`
		ElapsedMS  *int           `json:"elapsed_ms"`
		Extra      map[string]any `json:"extra"`
	}
	// raw 已是 UseNumber 解码的 map；把它重新编码再按强类型解码，避免手写类型断言。
	if err := decodeUsageAppendRequest(raw, &req); err != nil {
		return usage.Entry{}, usage.WriteMeta{}, err
	}
	entry := usage.Entry{
		ID:         req.ID,
		TS:         req.TS,
		TraceID:    req.TraceID,
		Channel:    req.Channel,
		AccountID:  req.AccountID,
		Action:     req.Action,
		Model:      req.Model,
		Cost:       usage.Cost{Raw: req.Cost},
		Result:     req.Result,
		UpstreamID: req.UpstreamID,
		Note:       req.Note,
		AttemptSeq: req.AttemptSeq,
		ElapsedMS:  req.ElapsedMS,
		Extra:      req.Extra,
	}
	meta := usage.WriteMeta{}
	if value, ok := raw["expected_generation"]; ok {
		generation, err := parseUint64(value)
		if err != nil {
			return usage.Entry{}, meta, fmt.Errorf("expected_generation 必须是非负整数：%v", err)
		}
		meta.ExpectedGeneration = &generation
	}
	if value, ok := raw["idempotency_key"]; ok && value != nil {
		key, ok := value.(string)
		if !ok {
			return usage.Entry{}, meta, errors.New("idempotency_key 字段必须是字符串")
		}
		meta.IdempotencyKey = strings.TrimSpace(key)
	}
	return entry, meta, nil
}

// decodeUsageAppendRequest 把 UseNumber 解码的 map 重新编码后强类型解码到 req，
// 保证 json.Number → float64 / *int 转换由 encoding/json 完成，行为与直接
// json.Unmarshal 请求体一致。
func decodeUsageAppendRequest(raw map[string]any, req any) error {
	payload, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("请求体编码失败：%v", err)
	}
	if err := jsonio.Unmarshal(payload, req); err != nil {
		return fmt.Errorf("请求体字段类型不合法：%v", err)
	}
	return nil
}

// parseUsageRetention 解析 usage retention 请求：`{"retention_days"?, ...}` + 可选控制
// 字段。retention_days<=0 时使用域默认（30）；上限由域内 MaxRetentionDays 钳制。
func parseUsageRetention(r *http.Request) (int, usage.WriteMeta, error) {
	raw, err := readLogsWriteBody(r)
	if err != nil {
		return 0, usage.WriteMeta{}, err
	}
	retentionDays := 0
	if value, ok := raw["retention_days"]; ok && value != nil {
		days, err := parseInt(value)
		if err != nil {
			return 0, usage.WriteMeta{}, fmt.Errorf("retention_days 必须是非负整数：%v", err)
		}
		retentionDays = days
	}
	meta := usage.WriteMeta{}
	if value, ok := raw["expected_generation"]; ok {
		generation, err := parseUint64(value)
		if err != nil {
			return 0, meta, fmt.Errorf("expected_generation 必须是非负整数：%v", err)
		}
		meta.ExpectedGeneration = &generation
	}
	if value, ok := raw["idempotency_key"]; ok && value != nil {
		key, ok := value.(string)
		if !ok {
			return 0, meta, errors.New("idempotency_key 字段必须是字符串")
		}
		meta.IdempotencyKey = strings.TrimSpace(key)
	}
	return retentionDays, meta, nil
}

// parseInt 把 JSON 数字/字符串安全解析为非负 int，拒绝负数与非整数。
func parseInt(value any) (int, error) {
	parsed, err := parseUint64(value)
	if err != nil {
		return 0, err
	}
	asInt := int(parsed)
	if int64(asInt) != int64(parsed) {
		return 0, errors.New("整数溢出")
	}
	return asInt, nil
}
