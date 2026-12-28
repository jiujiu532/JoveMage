package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// 本文件实现 Go TaskManager 任务管理写 API 切片（Track B 最小可恢复闭环）：
//   - POST /api/tasks        提交任务；`client_task_id` 幂等，同 key 不同请求 409。
//   - POST /api/tasks/{id}/cancel  请求取消（与 Python 一致，仅置 cancel_requested）。
//
// 全部仅管理员会话 Cookie + CSRF/同源校验；非 /v1 错误使用 FastAPI `{"detail": ...}` envelope。
// handler 不直接写 checkpoint 文件：持久化由 tasks.Manager 在提交/取消/终态时
// 负责，HTTP 层只做校验与投影。

// taskSubmitRequest 是 POST /api/tasks 的输入模型。
type taskSubmitRequest struct {
	Type         string         `json:"type"`
	Tier         string         `json:"tier"`
	Total        int            `json:"total"`
	ClientTaskID string         `json:"client_task_id"`
	Payload      map[string]any `json:"payload"`
}

// handleAPITasksSubmit 处理 POST /api/tasks：创建并启动一个任务。
// 同一 client_task_id 重试返回既有任务快照（幂等），同 key 不同 payload 返回 409。
func (s *Server) handleAPITasksSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var body taskSubmitRequest
	raw, readErr := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if readErr != nil {
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	// 用 jsonio.Unmarshal（UseNumber）解析请求体，保证 payload 中大整数保留精度。
	if err := jsonio.Unmarshal(raw, &body); err != nil {
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	taskType := strings.TrimSpace(body.Type)
	if taskType == "" {
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": "task type is required"})
		return
	}
	if body.Total < 0 {
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": "total must be >= 0"})
		return
	}
	requestID, traceID := observability.IDsFromRequest(r)
	clientKey := strings.TrimSpace(body.ClientTaskID)
	normalizedTier := string(tasks.Tier(body.Tier))
	if strings.TrimSpace(normalizedTier) == "" {
		normalizedTier = string(tasks.TierHeavy)
	}
	opts := tasks.SubmitOptions{
		Type:              taskType,
		Tier:              tasks.Tier(normalizedTier),
		Total:             body.Total,
		ClientTaskID:      clientKey,
		ClientFingerprint: taskClientFingerprint(identity.ID, taskType, normalizedTier, body.Total, body.Payload),
		Payload:           body.Payload,
	}
	if s == nil || s.Tasks == nil {
		s.writeTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "任务写入未启用：任务管理器未装配")
		return
	}
	runner := s.taskRunner(taskType)
	if runner == nil {
		s.writeTaskError(w, r, http.StatusBadRequest, "invalid_request", "unsupported task type")
		return
	}
	if err := r.Context().Err(); err != nil {
		s.writeTaskError(w, r, http.StatusServiceUnavailable, "cancelled", "任务写入已取消")
		return
	}
	snapshot, submitErr := s.Tasks.Submit(opts, runner)
	if submitErr != nil {
		switch {
		case errors.Is(submitErr, context.Canceled), errors.Is(submitErr, context.DeadlineExceeded):
			s.writeTaskError(w, r, http.StatusServiceUnavailable, "cancelled", "任务写入已取消")
		case errors.Is(submitErr, tasks.ErrInvalidTier):
			s.writeTaskError(w, r, http.StatusBadRequest, "invalid_request", "task tier must be heavy or light")
		case errors.Is(submitErr, tasks.ErrTierConflict):
			s.writeTaskError(w, r, http.StatusConflict, "tier_conflict", submitErr.Error())
		case errors.Is(submitErr, tasks.ErrClientTaskConflict):
			s.writeTaskError(w, r, http.StatusConflict, "idempotency_conflict", "client_task_id already used with a different request")
		default:
			s.writeTaskError(w, r, http.StatusInternalServerError, "task_submit_failed", "任务提交失败，请稍后重试")
		}
		return
	}
	payload := sanitizedTaskSnapshot(snapshot)
	payload["request_id"] = requestID
	payload["trace_id"] = traceID
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"ok": true, "task": payload})
}

// taskRunner 返回指定任务类型的执行器。未注册类型返回 nil，由 submit handler 以 400
// 拒绝；禁止用 no-op runner 把未知或未接线任务伪造成成功。
func (s *Server) taskRunner(taskType string) tasks.RunnerFunc {
	if s == nil || s.Runners == nil {
		return nil
	}
	if runner, ok := s.Runners[taskType]; ok && runner != nil {
		return runner
	}
	return nil
}

// handleAPITaskCancel 处理 POST /api/tasks/{task_id}/cancel：与 Python 一致，仅置
// cancel_requested，不改 status；任务体在批边界收尾。
func (s *Server) handleAPITaskCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if s == nil || s.Tasks == nil {
		s.writeTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "任务取消未启用：任务管理器未装配")
		return
	}
	if err := r.Context().Err(); err != nil {
		s.writeTaskError(w, r, http.StatusServiceUnavailable, "cancelled", "任务取消请求已取消")
		return
	}
	snapshot, cancelErr := s.Tasks.RequestCancel(id)
	if cancelErr != nil {
		if errors.Is(cancelErr, tasks.ErrTaskNotFound) || errors.Is(cancelErr, tasks.ErrTaskNotActive) {
			s.writeTaskError(w, r, http.StatusNotFound, "task_not_found", "task not found or already finished")
			return
		}
		if errors.Is(cancelErr, context.Canceled) || errors.Is(cancelErr, context.DeadlineExceeded) {
			s.writeTaskError(w, r, http.StatusServiceUnavailable, "cancelled", "任务取消请求已取消")
			return
		}
		s.writeTaskError(w, r, http.StatusInternalServerError, "task_cancel_failed", "任务取消失败，请稍后重试")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":               true,
		"task_id":          snapshot.TaskID,
		"status":           string(snapshot.Status),
		"cancel_requested": snapshot.CancelRequested,
		"batch_remaining":  snapshot.BatchRemaining,
		"tier":             string(snapshot.Tier),
	})
}

func (s *Server) writeTaskError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}

// taskClientFingerprint 计算 submit 幂等指纹：绑定 actor 与规范化请求，使同一
// client_task_id 在不同 actor/请求下不被误判为同一提交。
func taskClientFingerprint(actor, taskType, tier string, total int, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{
		"actor":   actor,
		"type":    taskType,
		"tier":    tier,
		"total":   total,
		"payload": payload,
	})
	if err != nil {
		return fmt.Sprintf("%s:%s:%s", actor, taskType, tier)
	}
	return sum
}
