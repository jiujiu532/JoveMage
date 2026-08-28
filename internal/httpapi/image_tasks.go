package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// 本文件实现 Track B 图片任务 Python 兼容 API（普通 user 可用，Bearer）：
//   - GET  /api/image-tasks                   列表/按 ids 查询（含 quota_summary）
//   - GET  /api/image-tasks/quota             quota stub
//   - POST /api/image-tasks/generations       提交文生图任务（client_task_id 幂等）
//   - POST /api/image-tasks/{id}/resume-poll  resume-poll 明确 stub
//
// 全部非 /v1 路由；错误使用 FastAPI `{"detail": {...}}` envelope。写路径委托给
// ImageTaskRepository（内部应用唯一 DomainImageTasks owner permit），handler 不直接
// 写 checkpoint/blob/catalog，也不再次获取 owner permit。

const imageTaskBodyLimit = 4 << 20

// handleAPIImageTasks 兼容 Python GET /api/image-tasks：按 ids 查询或列出该 owner
// 全部任务，并附带 quota_summary。
func (s *Server) handleAPIImageTasks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPIImageTasksList(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

func (s *Server) handleAPIImageTasksList(w http.ResponseWriter, r *http.Request) {
	identity, authErr := auth.RequireIdentity(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	if s.ImageTasks == nil {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"图片任务服务未装配")
		return
	}
	result, err := s.ImageTasks.ListTasks(imageTaskActor(identity, r), parseCSVQuery(r.URL.Query().Get("ids")))
	if err != nil {
		if s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event": "image_task_list_failed",
				"error": observability.RedactAuth(err.Error(), 1000),
			})
		}
		s.writeImageTaskError(w, r, http.StatusInternalServerError, "image_task_list_failed",
			"图片任务列表读取失败，请稍后重试")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":         result.Items,
		"missing_ids":   result.MissingIDs,
		"quota_summary": s.ImageTasks.QuotaSummary(),
	})
}

// handleAPIImageTasksQuota 是 quota stub：本地闭环无账号池，返回全零。
func (s *Server) handleAPIImageTasksQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, authErr := auth.RequireIdentity(s.Config, r, s.storage()); authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	if s.ImageTasks == nil {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"图片任务服务未装配")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, s.ImageTasks.QuotaSummary())
}

// handleAPIImageTasksGenerations 处理 POST /api/image-tasks/generations：提交文生图
// 任务。响应形状与 Python 一致：直接返回任务 item（`{"id":...,"status":...}`）。
func (s *Server) handleAPIImageTasksGenerations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, authErr := auth.RequireIdentity(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	if s.ImageTasks == nil {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"图片任务服务未装配")
		return
	}
	body, err := readImageTaskGenerationBody(r)
	if err != nil {
		s.writeImageTaskError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	req := media.ImageGenerationRequest{
		Prompt:     body.Prompt,
		Model:      body.Model,
		N:          body.N,
		Size:       body.Size,
		Quality:    body.Quality,
		Resolution: body.Resolution,
	}
	item, err := s.ImageTasks.SubmitGeneration(r.Context(), imageTaskActor(identity, r), req, body.ClientTaskID)
	if err != nil {
		s.writeImageTaskWriteError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, item)
}

// handleAPIImageTaskResumePoll 处理 POST /api/image-tasks/{id}/resume-poll：本地
// 闭环的明确 stub（域层恒返回 400）。
func (s *Server) handleAPIImageTaskResumePoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, authErr := auth.RequireIdentity(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	if s.ImageTasks == nil {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"图片任务服务未装配")
		return
	}
	taskID := strings.TrimSpace(r.PathValue("id"))
	if taskID == "" {
		s.writeImageTaskError(w, r, http.StatusBadRequest, "invalid_request", "task id is required")
		return
	}
	extra := 30.0
	if raw, readErr := io.ReadAll(io.LimitReader(r.Body, imageTaskBodyLimit+1)); readErr == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var body struct {
			ExtraTimeoutSecs float64 `json:"extra_timeout_secs"`
		}
		if jsonio.Unmarshal(raw, &body) == nil && body.ExtraTimeoutSecs >= 5 && body.ExtraTimeoutSecs <= 120 {
			extra = body.ExtraTimeoutSecs
		}
	}
	item, err := s.ImageTasks.ResumePoll(r.Context(), imageTaskActor(identity, r), taskID, extra)
	if err != nil {
		s.writeImageTaskWriteError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, item)
}

// writeImageTaskWriteError 映射 ImageTaskDomain/control/tasks 的领域错误到
// FastAPI detail envelope。
func (s *Server) writeImageTaskWriteError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *media.ImageTaskValidationError
	if errors.As(err, &validation) {
		s.writeImageTaskError(w, r, http.StatusBadRequest, "invalid_request", validation.Message)
		return
	}
	var notFound *media.ImageTaskNotFoundError
	if errors.As(err, &notFound) {
		s.writeImageTaskError(w, r, http.StatusNotFound, "task_not_found", notFound.Message)
		return
	}
	var idem *media.ImageTaskIdempotencyConflictError
	if errors.As(err, &idem) {
		s.writeImageTaskError(w, r, http.StatusConflict, "idempotency_conflict",
			"client_task_id 已用于不同的请求")
		return
	}
	var disabled *media.ImageTaskWriteNotEnabledError
	if errors.As(err, &disabled) {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"图片任务写入未启用")
		return
	}
	var unavailable *media.ImageTaskUnavailableError
	if errors.As(err, &unavailable) {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "image_task_unavailable",
			"图片任务存储不可用，请检查装配状态")
		return
	}
	var denied *state.WriteDeniedError
	if errors.As(err, &denied) {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"图片任务写入未启用：owner 未激活或 Go 写 flag 关闭")
		return
	}
	if errors.Is(err, tasks.ErrClientTaskConflict) {
		s.writeImageTaskError(w, r, http.StatusConflict, "idempotency_conflict",
			"client_task_id 已用于不同的请求")
		return
	}
	if errors.Is(err, tasks.ErrTierConflict) {
		s.writeImageTaskError(w, r, http.StatusConflict, "tier_conflict",
			"同一任务队列已有进行中的任务，请稍后重试")
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeImageTaskError(w, r, http.StatusServiceUnavailable, "cancelled",
			"图片任务写入已取消")
		return
	}
	if s.Logger != nil {
		// 诊断只进入服务端日志；先统一脱敏，避免内部路径、请求文本或凭据外泄。
		s.Logger.Error(map[string]any{
			"event": "image_task_submit_failed",
			"error": observability.RedactAuth(err.Error(), 1000),
		})
	}
	s.writeImageTaskError(w, r, http.StatusInternalServerError, "image_task_submit_failed",
		"图片任务提交失败，请稍后重试")
}

func (s *Server) writeImageTaskError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{"error": message, "code": code},
	})
}

func imageTaskActor(identity *auth.Identity, r *http.Request) media.ImageTaskActor {
	actor := media.ImageTaskActor{
		RequestID: observability.RequestIDFrom(r.Context()),
		TraceID:   observability.TraceIDFrom(r.Context()),
	}
	if identity != nil {
		actor.ID = identity.ID
		actor.Role = identity.Role
	}
	return actor
}

func parseCSVQuery(value string) []string {
	out := []string{}
	for _, item := range strings.Split(value, ",") {
		if t := strings.TrimSpace(item); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// imageTaskGenerationBody 是 POST /api/image-tasks/generations 的规范化输入。
type imageTaskGenerationBody struct {
	ClientTaskID string
	Prompt       string
	Model        string
	N            int
	Size         string
	Quality      string
	Resolution   string
}

func readImageTaskGenerationBody(r *http.Request) (imageTaskGenerationBody, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, imageTaskBodyLimit+1))
	if err != nil {
		return imageTaskGenerationBody{}, errors.New("读取请求体失败")
	}
	if len(raw) > imageTaskBodyLimit {
		return imageTaskGenerationBody{}, errors.New("请求体超过 4 MiB 限制")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return imageTaskGenerationBody{}, errors.New("请求体不能为空")
	}
	var body struct {
		ClientTaskID string  `json:"client_task_id"`
		Prompt       string  `json:"prompt"`
		Model        string  `json:"model"`
		N            *int    `json:"n"`
		Size         *string `json:"size"`
		Quality      *string `json:"quality"`
		Resolution   *string `json:"resolution"`
	}
	if err := jsonio.Unmarshal(raw, &body); err != nil {
		return imageTaskGenerationBody{}, errors.New("请求体必须是合法 JSON 对象")
	}
	clientTaskID := strings.TrimSpace(body.ClientTaskID)
	if clientTaskID == "" {
		return imageTaskGenerationBody{}, errors.New("client_task_id is required")
	}
	prompt := strings.TrimSpace(body.Prompt)
	if prompt == "" {
		return imageTaskGenerationBody{}, errors.New("prompt is required")
	}
	n := 1
	if body.N != nil {
		n = *body.N
	}
	model := strings.TrimSpace(body.Model)
	if model == "" {
		model = "gpt-image-2"
	}
	quality := "auto"
	if body.Quality != nil {
		quality = strings.TrimSpace(*body.Quality)
	}
	size := ""
	if body.Size != nil {
		size = strings.TrimSpace(*body.Size)
	}
	resolution := ""
	if body.Resolution != nil {
		resolution = strings.TrimSpace(*body.Resolution)
	}
	return imageTaskGenerationBody{
		ClientTaskID: clientTaskID,
		Prompt:       prompt,
		Model:        model,
		N:            n,
		Size:         size,
		Quality:      quality,
		Resolution:   resolution,
	}, nil
}
