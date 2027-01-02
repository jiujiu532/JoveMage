package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	setupBodyLimit       = 32 << 10
	minSetupPasswordLen  = 8
	setupRequiredMessage = "JoveMage 尚未完成首次安装，请先访问控制台完成初始化"
)

// SetupStatus 描述对外 /auth/setup 只读状态投影。
// 已安装时仅返回 installed=true / needs_setup=false，绝不泄露数据库类型或部署细节；
// 写盘中途中断时返回 installed=false / needs_setup=false / interrupted=true，提示管理员重启续办或人工修复。
type SetupStatus struct {
	Installed   bool               `json:"installed"`
	NeedsSetup  bool               `json:"needs_setup"`
	Interrupted bool               `json:"interrupted,omitempty"`
	Database    *SetupDatabaseView `json:"database,omitempty"`
}

// SetupDatabaseView 在未安装态向首装页面标明默认数据库与环境变量接管项（绝不含任何连接串或密码）。
type SetupDatabaseView struct {
	Backend             string   `json:"backend"`
	BackendManagedByEnv bool     `json:"backend_managed_by_env"`
	DSNManagedByEnv     bool     `json:"dsn_managed_by_env"`
	SupportedBackends   []string `json:"supported_backends"`
}

// SetupSubmitRequest 是 POST /auth/setup 的严格结构化入参（严禁接收原始 DSN、文件路径或任意驱动参数）。
type SetupSubmitRequest struct {
	AdminPassword   string                    `json:"admin_password"`
	ConfirmPassword string                    `json:"confirm_password"`
	Database        storage.StructuredDBInput `json:"database"`
}

// SetupError 表示首装流程的结构化业务错误（含 HTTP 状态码、脱敏错误码与可读中文提示）。
type SetupError struct {
	Status  int
	Code    string
	Message string
}

func (e *SetupError) Error() string {
	if e == nil {
		return "安装失败"
	}
	return e.Message
}

// SetupController 由组合根（internal/app）实现，负责统一处理网页首装与运行态热切换。
type SetupController interface {
	Status() SetupStatus
	Complete(ctx context.Context, req SetupSubmitRequest) error
}

func (s *Server) isSetupRequired() bool {
	if s == nil {
		return false
	}
	return s.setupRequired.Load()
}

// setupModeGateMiddleware 在实例尚未完成首次安装时严格隔离非安装路由：
//   - 放行 /health（返回 503 {"status":"unavailable"}）、/auth/setup（首装入口）与静态前端资源；
//   - 非法/空媒体路径（如 /images/、编码穿越、非图片扩展名）维持与正常态一致的无 CORS 头 JSON 404；
//   - 已移除/未知后端路径继续落入 NoRoute 返回 JSON 404；
//   - 其余全部已注册的业务 / 管理 / 认证 / 媒体接口一律返回 503 setup_required（无 CORS 头），不暴露正常业务。
//
// 实例完成安装后通过单次 atomic.Bool 读走快路径零锁放行。
func (s *Server) setupModeGateMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !s.isSetupRequired() {
			c.Next()
			return
		}
		fullPath := c.FullPath()
		if fullPath == "" || fullPath == "/health" || fullPath == "/auth/setup" {
			c.Next()
			return
		}
		for _, prefix := range []string{"/images/", "/image-thumbnails/"} {
			if strings.HasPrefix(fullPath, prefix) {
				if _, ok := normalizeMediaImageRel(c.Request, prefix); !ok {
					protocol.WriteError(c.Writer, c.Request, http.StatusNotFound, "image not found")
					c.Writer.WriteHeaderNow()
					c.Abort()
					return
				}
			}
		}
		s.writeSetupRequired(c.Writer, c.Request)
		c.Writer.WriteHeaderNow()
		c.Abort()
	}
}

func (s *Server) writeSetupRequired(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r != nil && r.URL != nil && strings.HasPrefix(r.URL.Path, "/v1/") {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]any{
				"message": setupRequiredMessage,
				"type":    "service_unavailable",
				"code":    "setup_required",
			},
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
		"detail": map[string]any{
			"error": setupRequiredMessage,
			"code":  "setup_required",
		},
	})
}

// handleAuthSetup 处理 GET|HEAD|POST /auth/setup（位于 /auth 同源组，无跨域授权，无安装码，不限本机回环）。
func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAuthSetupGet(w, r)
	case http.MethodPost:
		s.handleAuthSetupPost(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

func (s *Server) handleAuthSetupGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s == nil || s.Setup == nil || !s.isSetupRequired() {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, SetupStatus{
			Installed:  true,
			NeedsSetup: false,
		})
		return
	}
	status := s.Setup.Status()
	if status.Interrupted {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, SetupStatus{
			Installed:   false,
			NeedsSetup:  false,
			Interrupted: true,
		})
		return
	}
	if !status.NeedsSetup {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, SetupStatus{
			Installed:  true,
			NeedsSetup: false,
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, status)
}

func (s *Server) handleAuthSetupPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if originErr := auth.VerifySameOrigin(r); originErr != nil {
		protocol.WriteError(w, r, originErr.Status, originErr.Detail)
		return
	}
	if s == nil || s.Setup == nil || !s.isSetupRequired() {
		s.writeAuthEndpointError(w, r, http.StatusConflict, "already_installed", "实例已完成安装，首次安装入口已永久关闭")
		return
	}
	preSetupStatus := s.Setup.Status()
	if preSetupStatus.Interrupted {
		s.writeAuthEndpointError(w, r, http.StatusConflict, "setup_interrupted", "首次安装在中途中断，已锁定已写入凭据禁止覆写；请重启服务自动续办或检查数据库与配置状态")
		return
	}

	req, parseErr := parseSetupSubmitRequest(r)
	if parseErr != nil {
		s.writeAuthEndpointError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error())
		return
	}
	if len(strings.TrimSpace(req.AdminPassword)) < minSetupPasswordLen {
		s.writeAuthEndpointError(w, r, http.StatusBadRequest, "validation_error", "管理员密码长度至少为 8 位，且不能为空白")
		return
	}
	if req.AdminPassword != req.ConfirmPassword {
		s.writeAuthEndpointError(w, r, http.StatusBadRequest, "validation_error", "两次输入的管理员密码不一致")
		return
	}

	if err := s.Setup.Complete(r.Context(), req); err != nil {
		var setupErr *SetupError
		if errors.As(err, &setupErr) {
			s.writeAuthEndpointError(w, r, setupErr.Status, setupErr.Code, setupErr.Message)
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			s.writeAuthEndpointError(w, r, http.StatusServiceUnavailable, "setup_timeout", "初始化超时或已取消，请检查数据库连接后重试")
			return
		}
		if s.Logger != nil {
			s.Logger.Error(map[string]any{"event": "setup_complete_failed"})
		}
		s.writeAuthEndpointError(w, r, http.StatusInternalServerError, "setup_failed", "初始化失败，请检查数据目录与数据库配置后重试")
		return
	}

	// 首装激活运行态后尽力记录安装完成审计：仅记录数据库后端类型与环境变量接管标记，严禁记录密码与 DSN。
	backendName := strings.ToLower(strings.TrimSpace(req.Database.Backend))
	backendManagedByEnv := false
	dsnManagedByEnv := false
	if preSetupStatus.Database != nil {
		backendManagedByEnv = preSetupStatus.Database.BackendManagedByEnv
		dsnManagedByEnv = preSetupStatus.Database.DSNManagedByEnv
		if backendName == "" || backendManagedByEnv {
			backendName = strings.ToLower(strings.TrimSpace(preSetupStatus.Database.Backend))
		}
	}
	if backendName == "" {
		backendName = storage.BackendSQLite
	}
	s.recordBestEffortSyncAudit(r, nil, ops.SyncOperationInput{
		Module:      "auth",
		Action:      "setup_complete",
		ActorType:   "admin",
		ActorID:     "admin",
		TargetType:  "instance",
		TargetID:    "setup",
		TargetLabel: "首次安装初始化",
		ScopeKind:   ops.ScopeKindGlobal,
		Diff: map[string]any{
			"backend":                backendName,
			"backend_managed_by_env": backendManagedByEnv,
			"dsn_managed_by_env":     dsnManagedByEnv,
		},
		Summary: "完成首次安装初始化（backend=" + backendName + "）",
	})

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":          true,
		"installed":   true,
		"needs_setup": false,
	})
}

func parseSetupSubmitRequest(r *http.Request) (SetupSubmitRequest, error) {
	if r == nil || r.Body == nil {
		return SetupSubmitRequest{}, errors.New("请提交合法的 JSON 安装参数")
	}
	rawBytes, err := io.ReadAll(io.LimitReader(r.Body, setupBodyLimit+1))
	if err != nil {
		return SetupSubmitRequest{}, errors.New("读取安装请求体失败")
	}
	if len(rawBytes) > setupBodyLimit {
		return SetupSubmitRequest{}, errors.New("安装请求体超过大小限制")
	}
	if len(bytes.TrimSpace(rawBytes)) == 0 {
		return SetupSubmitRequest{}, errors.New("安装请求体不能为空")
	}

	var req SetupSubmitRequest
	dec := json.NewDecoder(bytes.NewReader(rawBytes))
	// 严格禁止任意未知字段（阻断客户端注入原始 dsn / sqlite_path / 驱动扩展参数）。
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return SetupSubmitRequest{}, errors.New("安装参数格式无效：仅允许提交管理员密码与结构化数据库连接字段，不接受原始 DSN 或自定义路径")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return SetupSubmitRequest{}, errors.New("安装请求体包含多余 JSON 内容")
	}
	return req, nil
}

// businessStorageNotReady 报告当前存储后端是否尚未接入全部 P3 业务仓储。
func (s *Server) businessStorageNotReady() bool {
	reader := s.storage()
	if br, ok := reader.(storage.BusinessReadiness); ok {
		return !br.BusinessStorageReady()
	}
	return false
}

// domainNotReady 精确报告单个业务域是否尚未就绪（若后端实现 DomainReadiness 则按域判定，否则回退整体就绪）。
func (s *Server) domainNotReady(domain string) bool {
	reader := s.storage()
	if dr, ok := reader.(storage.DomainReadiness); ok {
		return !dr.IsDomainReady(domain)
	}
	if br, ok := reader.(storage.BusinessReadiness); ok {
		return !br.BusinessStorageReady()
	}
	return false
}

// isMaintenanceMode 报告当前实例是否正处于备份恢复或故障锁定的维护态。
func (s *Server) isMaintenanceMode() (bool, string) {
	reader := s.storage()
	if dr, ok := reader.(storage.DomainReadiness); ok && dr.IsMaintenance() {
		return true, dr.MaintenanceReason()
	}
	return false, ""
}

// isAllowedDuringMaintenance 判定给定路由路径与 HTTP 方法在维护模式期间是否允许放行：
//   - 放行 /health（返回 503 unavailable）、/auth/*（保持管理员登录态）、/api/storage/info、
//     GET/HEAD /api/backups、GET/HEAD /api/backups/:id/download、POST /api/backups/upload、
//     POST /api/backups/inspect、POST /api/backups/restore 以及静态前端壳层；
//   - 显式拦截维护态下的 POST /api/backups（C3：防止在恢复/锁定期间并发导出撕裂脏包或争抢锁）。
func isAllowedDuringMaintenance(method, fullPath string) bool {
	if fullPath == "" ||
		fullPath == "/health" ||
		strings.HasPrefix(fullPath, "/auth/") ||
		fullPath == "/api/storage/info" ||
		fullPath == "/api/storage/info/" {
		return true
	}
	if fullPath == "/api/backups" || fullPath == "/api/backups/" {
		return method == http.MethodGet || method == http.MethodHead
	}
	return strings.HasPrefix(fullPath, "/api/backups/")
}

// maintenanceModeGateMiddleware 在 Q4 原地覆盖恢复或异常回滚锁定期间拦截业务与常规管理请求。
func (s *Server) maintenanceModeGateMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		inMaint, reason := s.isMaintenanceMode()
		if !inMaint {
			c.Next()
			return
		}
		if isAllowedDuringMaintenance(c.Request.Method, c.FullPath()) {
			c.Next()
			return
		}
		s.writeMaintenanceMode(c.Writer, c.Request, reason)
		c.Writer.WriteHeaderNow()
		c.Abort()
	}
}

func (s *Server) writeMaintenanceMode(w http.ResponseWriter, r *http.Request, reason string) {
	w.Header().Set("Cache-Control", "no-store")
	msg := "系统当前处于备份恢复维护模式，请稍后重试"
	if strings.TrimSpace(reason) != "" {
		msg = msg + "（原因：" + strings.TrimSpace(reason) + "）"
	}
	if r != nil && r.URL != nil && strings.HasPrefix(r.URL.Path, "/v1/") {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]any{
				"message": "Service is temporarily in maintenance mode during backup restore",
				"type":    "service_unavailable",
				"param":   nil,
				"code":    "maintenance_mode",
			},
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
		"detail": map[string]any{
			"error":  msg,
			"code":   "maintenance_mode",
			"reason": strings.TrimSpace(reason),
		},
	})
}

func (s *Server) writeBusinessStorageNotReady(w http.ResponseWriter, r *http.Request, domain string) {
	if r != nil && strings.HasPrefix(r.URL.Path, "/v1/") {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]any{
				"message": "数据库基础设施已就绪，业务仓储将在 P3 接入（当前阶段未启用 " + domain + " 接口）",
				"type":    "service_unavailable",
				"code":    "business_storage_not_ready",
			},
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
		"detail": map[string]any{
			"error":  "数据库基础设施已就绪，业务仓储将在 P3 接入（当前阶段未启用该业务域）",
			"code":   "business_storage_not_ready",
			"domain": domain,
		},
	})
}
