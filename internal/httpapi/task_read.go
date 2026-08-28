package httpapi

import (
	"net/http"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// 本文件实现 Go TaskManager 任务状态只读 API 切片（admin-only、Bearer、非 /v1 错误使用 detail envelope）。
// 只读：不提交、不取消、不重试、不删除任务，也不启动后台 worker。

// handleAPITasks 兼容 Python GET /api/tasks（进行中任务快照列表）并新增
// POST /api/tasks（提交任务，client_task_id 幂等）。
func (s *Server) handleAPITasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPITasksList(w, r)
	case http.MethodPost:
		s.handleAPITasksSubmit(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// handleAPITasksList 兼容 Python GET /api/tasks：返回进行中的任务快照列表（按创建时间升序）。
func (s *Server) handleAPITasksList(w http.ResponseWriter, r *http.Request) {
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	snapshots := s.tasks().Export()
	sort.Slice(snapshots, func(i, j int) bool {
		return snapshots[i].CreatedAt.Before(snapshots[j].CreatedAt)
	})
	items := make([]any, 0, len(snapshots))
	for _, snapshot := range snapshots {
		if snapshot.Terminal() {
			continue
		}
		items = append(items, sanitizedTaskSnapshot(snapshot))
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"tasks": items})
}

// handleAPITaskByID 兼容 Python GET /api/tasks/{task_id}：返回单个任务快照或 404 detail。
func (s *Server) handleAPITaskByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	snapshot, ok := s.tasks().Get(id)
	if !ok || id == "" {
		protocol.WriteError(w, r, http.StatusNotFound, map[string]any{"error": "task not found"})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, sanitizedTaskSnapshot(snapshot))
}

func (s *Server) tasks() *tasks.Manager {
	if s == nil || s.Tasks == nil {
		return tasks.NewManager()
	}
	return s.Tasks
}

// sanitizedTaskSnapshot 投影任务状态并脱敏：result 递归清理敏感键，error 走 RedactAuth，
// 避免把 access_token/cookie/Bearer 等凭据从任务快照泄漏到管理台。
func sanitizedTaskSnapshot(snapshot tasks.Snapshot) map[string]any {
	payload := map[string]any{
		"task_id":            snapshot.TaskID,
		"progress_id":        snapshot.ProgressID,
		"type":               snapshot.Type,
		"task_type":          snapshot.TaskType,
		"tier":               string(snapshot.Tier),
		"status":             string(snapshot.Status),
		"progress":           snapshot.Progress,
		"total":              snapshot.Total,
		"current_batch_size": snapshot.CurrentBatchSize,
		"current_batch_done": snapshot.CurrentBatchDone,
		"batch_remaining":    snapshot.BatchRemaining,
		"cancel_requested":   snapshot.CancelRequested,
		"client_task_id":     snapshot.ClientTaskID,
		"result":             observability.SanitizeValue(snapshot.Result),
		"error":              observability.RedactAuth(snapshot.Error, 1000),
		"created_at":         snapshot.CreatedAt,
		"updated_at":         snapshot.UpdatedAt,
	}
	return payload
}
