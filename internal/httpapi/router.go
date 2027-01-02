package httpapi

import (
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/jiujiu532/jovemage/internal/protocol"
)

func init() {
	// 启动期全局设置 Gin ReleaseMode，禁止默认调试日志向控制台输出路由表或原始请求。
	gin.SetMode(gin.ReleaseMode)
}

// routeSpec 是单条 HTTP 路由的单一事实源定义：
// 同时驱动 Gin 规范路径注册、可选单尾斜杠别名（Q3-B）、显式 HEAD 支持、CORS 档位及预检方法校验。
type routeSpec struct {
	Path               string
	Methods            []string
	Handler            http.HandlerFunc
	CORS               corsProfile
	AllowTrailingSlash bool
}

type registeredCORSRoute struct {
	pattern string
	profile corsProfile
	methods []string
}

type ginRouteGroup interface {
	gin.IRoutes
	BasePath() string
}

// buildEngine 按身份与职责构建唯一 Gin 引擎，并严控重定向、404/405 信封与 SPA 回退契约。
func (s *Server) buildEngine() *gin.Engine {
	s.corsRoutes = nil
	engine := gin.New()
	// 严格禁用 Gin 自动尾斜杠 301/307 跳转与路径大小写/双斜杠自动纠正（P1-Q3 / D-02）。
	engine.RedirectTrailingSlash = false
	engine.RedirectFixedPath = false
	engine.HandleMethodNotAllowed = true
	// 按原始转义路径（RawPath）切分路由段并关闭 Gin 内置 QueryUnescape（会把 '+' 误转为空格），
	// 由 adaptHandler 统一调用 url.PathUnescape 解码参数，彻底杜绝 %2F 跨子路由走私与含 '/' 标签 404（C-1）。
	engine.UseRawPath = true
	engine.UnescapePathValues = false
	// 显式关闭 Gin 内置转发头客户端 IP 推断，强制统一使用 Server.clientIPResolver（N-2）。
	engine.ForwardedByClientIP = false
	_ = engine.SetTrustedProxies(nil)

	engine.Use(
		requestIDAndAccessLogMiddleware(s.Logger),
		recoveryMiddleware(s.Logger),
		s.setupModeGateMiddleware(),
		s.maintenanceModeGateMiddleware(),
	)

	// 1. 健康探针组（/health 精确匹配，允许无 Cookie 跨域只读；/health/ 与子路径落入 NoRoute 返回 JSON 404）
	s.registerRouteSpecs(engine, []routeSpec{
		{
			Path:               "/health",
			Methods:            []string{http.MethodGet, http.MethodHead},
			Handler:            s.handleHealth,
			CORS:               corsPublicRead,
			AllowTrailingSlash: false,
		},
	})

	// 2. 登录认证组（/auth/*，仅同源、不设跨域头、精确匹配无尾斜杠别名）
	authGroup := engine.Group("/auth")
	s.registerRouteSpecs(authGroup, []routeSpec{
		{Path: "/setup", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAuthSetup},
		{Path: "/status", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAuthStatus},
		{Path: "/login", Methods: []string{http.MethodPost}, Handler: s.handleAuthLogin},
		{Path: "/logout", Methods: []string{http.MethodPost}, Handler: s.handleAuthLogout},
	})

	// 3. 业务 API 组（唯一三条 /v1 业务接口，允许无 Cookie 跨域，宽容单个可选尾斜杠无跳转，最早边界接入 C04 请求捕获）
	v1Group := engine.Group("/v1")
	s.registerRouteSpecs(v1Group, []routeSpec{
		{
			Path:               "/models",
			Methods:            []string{http.MethodGet, http.MethodHead},
			Handler:            s.withV1CallCapture("/v1/models", "models", s.handleV1Models),
			CORS:               corsBusinessAPI,
			AllowTrailingSlash: true,
		},
		{
			Path:               "/images/generations",
			Methods:            []string{http.MethodPost},
			Handler:            s.withV1CallCapture("/v1/images/generations", "generate", s.handleV1ImagesGenerations),
			CORS:               corsBusinessAPI,
			AllowTrailingSlash: true,
		},
		{
			Path:               "/images/edits",
			Methods:            []string{http.MethodPost},
			Handler:            s.withV1CallCapture("/v1/images/edits", "edit", s.handleV1ImagesEdits),
			CORS:               corsBusinessAPI,
			AllowTrailingSlash: true,
		},
	})

	// 4. 管理接口组（/api/*，仅同源无跨域头，单管理员 Cookie + SameOrigin/CSRF，宽容单个可选尾斜杠无跳转）
	apiGroup := engine.Group("/api")
	s.registerAdminRoutes(apiGroup)

	// 5. 受保护私有媒体组（/images/* 与 /image-thumbnails/*，允许无 Cookie 跨域读取；无尾斜杠 /images 与 /image-thumbnails 落入 NoRoute 返回 JSON 404）
	s.registerMediaRoutes(engine)

	// 6. 方法不匹配（405）与未匹配/静态 SPA 兜底（NoRoute）
	engine.NoMethod(s.handleGinNoMethod)
	engine.NoRoute(s.handleGinNoRoute)

	return engine
}

func (s *Server) registerAdminRoutes(api *gin.RouterGroup) {
	specs := []routeSpec{
		// 认证密码重置
		{Path: "/auth/password", Methods: []string{http.MethodPost}, Handler: s.handleAPIAuthPassword, AllowTrailingSlash: true},
		// 渠道、配置、目录、安全策略与存储信息
		{Path: "/channels", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIChannels, AllowTrailingSlash: true},
		{Path: "/settings", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPISettings, AllowTrailingSlash: true},
		{Path: "/security/ip-policy", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPISecurityIPPolicy, AllowTrailingSlash: true},
		{Path: "/model-catalog", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIModelCatalog, AllowTrailingSlash: true},
		{Path: "/storage/info", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIStorageInfo, AllowTrailingSlash: true},
		{Path: "/storage/webdav/test", Methods: []string{http.MethodPost}, Handler: s.handleAPIStorageWebDAVTest, AllowTrailingSlash: true},
		// 账号池与账号分组
		{Path: "/accounts", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete}, Handler: s.handleAPIAccounts, AllowTrailingSlash: true},
		{Path: "/accounts/summary", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIAccountsSummary, AllowTrailingSlash: true},
		{Path: "/accounts/ids", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIAccountIDs, AllowTrailingSlash: true},
		{Path: "/accounts/update", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountUpdate, AllowTrailingSlash: true},
		{Path: "/accounts/batch-update", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountBatchUpdate, AllowTrailingSlash: true},
		{Path: "/accounts/probe", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountProbe, AllowTrailingSlash: true},
		{Path: "/accounts/refresh", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountRefresh, AllowTrailingSlash: true},
		{Path: "/accounts/group", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountGroupBind, AllowTrailingSlash: true},
		{Path: "/accounts/:id/clear-cooldown", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountClearCooldown, AllowTrailingSlash: true},
		{Path: "/account-groups", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPIAccountGroups, AllowTrailingSlash: true},
		{Path: "/account-groups/:group_id", Methods: []string{http.MethodDelete}, Handler: s.handleAPIAccountGroupDelete, AllowTrailingSlash: true},
		// 账号并行作业与统一管理操作（C02 / D2）
		{Path: "/account-jobs/preview", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountJobsPreview, AllowTrailingSlash: true},
		{Path: "/account-jobs", Methods: []string{http.MethodPost}, Handler: s.handleAPIAccountJobsSubmit, AllowTrailingSlash: true},
		{Path: "/admin-operations", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIAdminOperationsList, AllowTrailingSlash: true},
		{Path: "/admin-operations/:id", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIAdminOperationDetail, AllowTrailingSlash: true},
		{Path: "/admin-operations/:id/items", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIAdminOperationItems, AllowTrailingSlash: true},
		{Path: "/admin-operations/:id/cancel", Methods: []string{http.MethodPost}, Handler: s.handleAPIAdminOperationCancel, AllowTrailingSlash: true},
		// 应用 API Key
		{Path: "/keys", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPIKeys, AllowTrailingSlash: true},
		{Path: "/keys/:id", Methods: []string{http.MethodPatch, http.MethodPost, http.MethodDelete}, Handler: s.handleAPIKeyByID, AllowTrailingSlash: true},
		{Path: "/keys/:id/rotate", Methods: []string{http.MethodPost}, Handler: s.handleAPIKeyRotate, AllowTrailingSlash: true},
		// 代理池
		{Path: "/proxy", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIProxy, AllowTrailingSlash: true},
		{Path: "/proxy/profiles", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPIProxyProfiles, AllowTrailingSlash: true},
		{Path: "/proxy/profiles/:profile_id", Methods: []string{http.MethodDelete}, Handler: s.handleAPIProxyProfileDelete, AllowTrailingSlash: true},
		{Path: "/proxy/groups", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPIProxyGroups, AllowTrailingSlash: true},
		{Path: "/proxy/groups/:group_id", Methods: []string{http.MethodDelete}, Handler: s.handleAPIProxyGroupDelete, AllowTrailingSlash: true},
		{Path: "/proxy/runtime", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIProxyRuntime, AllowTrailingSlash: true},
		{Path: "/proxy/test", Methods: []string{http.MethodPost}, Handler: s.handleAPIProxyTest, AllowTrailingSlash: true},
		// 内部管理任务（非对外业务接口）
		{Path: "/tasks", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPITasks, AllowTrailingSlash: true},
		{Path: "/tasks/:id", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPITaskByID, AllowTrailingSlash: true},
		{Path: "/tasks/:id/cancel", Methods: []string{http.MethodPost}, Handler: s.handleAPITaskCancel, AllowTrailingSlash: true},
		// 持久化图片任务只读定位（P6）
		{Path: "/image-tasks", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIImageTasks, AllowTrailingSlash: true},
		{Path: "/image-tasks/:id", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIImageTaskByID, AllowTrailingSlash: true},
		// 图库与标签
		{Path: "/images", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleMediaGallery, AllowTrailingSlash: true},
		{Path: "/images/tags", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleMediaImageTags, AllowTrailingSlash: true},
		{Path: "/images/tags/:tag", Methods: []string{http.MethodDelete}, Handler: s.handleMediaImageTagByName, AllowTrailingSlash: true},
		{Path: "/images/storage", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleMediaImageStorage, AllowTrailingSlash: true},
		{Path: "/images/reconcile", Methods: []string{http.MethodPost}, Handler: s.handleMediaReconcile, AllowTrailingSlash: true},
		{Path: "/images/sync/status", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIMediaSyncStatus, AllowTrailingSlash: true},
		{Path: "/images/sync/jobs", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIMediaSyncJobs, AllowTrailingSlash: true},
		{Path: "/images/sync/history", Methods: []string{http.MethodPost}, Handler: s.handleAPIMediaSyncHistory, AllowTrailingSlash: true},
		{Path: "/images/sync/retry", Methods: []string{http.MethodPost}, Handler: s.handleAPIMediaSyncRetry, AllowTrailingSlash: true},
		{Path: "/images/retention/run", Methods: []string{http.MethodPost}, Handler: s.handleAPIMediaRetentionRun, AllowTrailingSlash: true},
		// 日志、外部调用记录（C04）、概览统计、实时监控与用量
		{Path: "/overview/stats", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIOverviewStats, AllowTrailingSlash: true},
		{Path: "/runtime-logs", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIRuntimeLogs, AllowTrailingSlash: true},
		{Path: "/logs", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPILogs, AllowTrailingSlash: true},
		{Path: "/logs/delete", Methods: []string{http.MethodPost}, Handler: s.handleAPILogsDelete, AllowTrailingSlash: true},
		{Path: "/calls", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPICallsList, AllowTrailingSlash: true},
		{Path: "/calls/:id", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPICallDetail, AllowTrailingSlash: true},
		{Path: "/calls/delete", Methods: []string{http.MethodPost}, Handler: s.handleAPICallsDelete, AllowTrailingSlash: true},
		{Path: "/monitor/realtime", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIMonitorRealtime, AllowTrailingSlash: true},
		{Path: "/monitor/realtime/:call_id", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIMonitorRealtimeDetail, AllowTrailingSlash: true},
		{Path: "/usage", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIUsage, AllowTrailingSlash: true},
		{Path: "/channel-usage", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIChannelUsage, AllowTrailingSlash: true},
		{Path: "/usage/append", Methods: []string{http.MethodPost}, Handler: s.handleAPIUsageAppend, AllowTrailingSlash: true},
		{Path: "/usage/retention", Methods: []string{http.MethodPost}, Handler: s.handleAPIUsageRetention, AllowTrailingSlash: true},
		// 同版本备份与恢复
		{Path: "/backups", Methods: []string{http.MethodGet, http.MethodHead, http.MethodPost}, Handler: s.handleAPIBackups, AllowTrailingSlash: true},
		{Path: "/backups/upload", Methods: []string{http.MethodPost}, Handler: s.handleAPIBackupUpload, AllowTrailingSlash: true},
		{Path: "/backups/inspect", Methods: []string{http.MethodPost}, Handler: s.handleAPIBackupInspect, AllowTrailingSlash: true},
		{Path: "/backups/restore", Methods: []string{http.MethodPost}, Handler: s.handleAPIBackupRestore, AllowTrailingSlash: true},
		{Path: "/backups/:id/download", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIBackupDownload, AllowTrailingSlash: true},
		// 管理员单图诊断与人工核验
		{Path: "/diagnostics/images", Methods: []string{http.MethodPost}, Handler: s.handleAPIDiagnosticsImages, AllowTrailingSlash: true},
		{Path: "/diagnostics/pending-verifications", Methods: []string{http.MethodGet, http.MethodHead}, Handler: s.handleAPIDiagnosticsPendingVerifications, AllowTrailingSlash: true},
		{Path: "/diagnostics/pending-verifications/:id/resolve", Methods: []string{http.MethodPost}, Handler: s.handleAPIDiagnosticsResolvePending, AllowTrailingSlash: true},
	}
	s.registerRouteSpecs(api, specs)
}

func (s *Server) registerMediaRoutes(engine *gin.Engine) {
	mediaMethods := []string{http.MethodGet, http.MethodHead}
	registerOne := func(prefix string, h http.Handler) {
		pattern := prefix + "*filepath"
		s.recordCORSRoute(pattern, corsProtectedMedia, mediaMethods)
		preflightHandler := makePreflightHandler(corsProtectedMedia, mediaMethods)
		preflight := func(c *gin.Context) {
			// 空相对路径（如 /images/）或含编码分隔符/非图片扩展名的异常路径不返回 204，按无 CORS 头的 JSON 404 拒绝。
			if _, ok := normalizeMediaImageRel(c.Request, prefix); !ok {
				protocol.WriteError(c.Writer, c.Request, http.StatusNotFound, "image not found")
				c.Writer.WriteHeaderNow()
				return
			}
			preflightHandler(c)
		}
		serve := func(c *gin.Context) {
			h.ServeHTTP(c.Writer, c.Request)
			c.Writer.WriteHeaderNow()
		}
		engine.GET(pattern, serve)
		engine.HEAD(pattern, serve)
		engine.OPTIONS(pattern, preflight)
	}
	registerOne("/images/", s.mediaImageHandler())
	registerOne("/image-thumbnails/", s.mediaThumbnailHandler())
}

func (s *Server) registerRouteSpecs(routes ginRouteGroup, specs []routeSpec) {
	basePath := routes.BasePath()
	for _, spec := range specs {
		paths := []string{spec.Path}
		if spec.AllowTrailingSlash && !strings.HasSuffix(spec.Path, "/") {
			paths = append(paths, spec.Path+"/")
		}
		corsMW := corsMiddleware(spec.CORS, spec.Methods)
		adapted := adaptHandler(spec.Handler)
		for _, p := range paths {
			if spec.CORS != corsNone {
				s.recordCORSRoute(joinGinRoutePath(basePath, p), spec.CORS, spec.Methods)
			}
			for _, method := range spec.Methods {
				if spec.CORS != corsNone {
					routes.Handle(method, p, corsMW, adapted)
				} else {
					routes.Handle(method, p, adapted)
				}
			}
			if spec.CORS != corsNone {
				routes.Handle(http.MethodOptions, p, makePreflightHandler(spec.CORS, spec.Methods))
			}
		}
	}
}

func (s *Server) recordCORSRoute(pattern string, profile corsProfile, methods []string) {
	if s == nil || profile == corsNone {
		return
	}
	s.corsRoutes = append(s.corsRoutes, registeredCORSRoute{
		pattern: pattern,
		profile: profile,
		methods: append([]string(nil), methods...),
	})
}

func joinGinRoutePath(basePath, relPath string) string {
	if relPath == "" {
		return basePath
	}
	finalPath := path.Join(basePath, relPath)
	if strings.HasSuffix(relPath, "/") && !strings.HasSuffix(finalPath, "/") {
		return finalPath + "/"
	}
	return finalPath
}

// adaptHandler 将标准库 http.HandlerFunc 适配为 Gin Handler：
//   - 当存在 RawPath 时按标准库 url.PathUnescape 解码动态参数（保留 '+' 且将单段内 '%2F' 还原为 '/'），并同步至 r.SetPathValue；
//   - 原样透传 r.Context()（取消/超时/追踪上下文）与 r.Body，绝不向业务服务泄漏 *gin.Context。
func adaptHandler(fn http.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		req := c.Request
		useRaw := req != nil && req.URL != nil && len(req.URL.RawPath) > 0
		for _, p := range c.Params {
			val := p.Value
			if useRaw {
				decoded, err := url.PathUnescape(val)
				if err != nil {
					protocol.WriteError(c.Writer, req, http.StatusBadRequest, "invalid URL escape")
					c.Writer.WriteHeaderNow()
					return
				}
				val = decoded
			}
			req.SetPathValue(p.Key, val)
		}
		fn(c.Writer, req)
		c.Writer.WriteHeaderNow()
	}
}

// handleGinNoMethod 统一处理已注册路径的方法不匹配（405）：
//   - 若命中开放跨域的业务/媒体/健康路径，自动按注册期记录的路由表输出对应域 CORS 响应头；
//   - 按路径域自动输出 OpenAI error 信封或 FastAPI detail 信封，HEAD 自动无正文；
//   - 调用 WriteHeaderNow 防止 Gin serveError 对无正文的 HEAD 405 追加默认纯文本。
func (s *Server) handleGinNoMethod(c *gin.Context) {
	rPath := effectiveRoutingPath(c.Request)
	// 对空或非法媒体路径（如 POST /images/ 或 POST /images/..%2fsecret.png）统一按 404 拒绝且不输出 CORS/Allow 头，
	// 与 GET/HEAD/OPTIONS 保持完全一致。
	for _, prefix := range []string{"/images/", "/image-thumbnails/"} {
		if strings.HasPrefix(c.Request.URL.Path, prefix) || strings.HasPrefix(rPath, prefix) {
			if _, ok := normalizeMediaImageRel(c.Request, prefix); !ok {
				c.Writer.Header().Del("Allow")
				protocol.WriteError(c.Writer, c.Request, http.StatusNotFound, "image not found")
				c.Writer.WriteHeaderNow()
				return
			}
		}
	}
	// 首装未完成态下，除放行的 /health 与 /auth/setup 外，其余已注册路由的错方法请求
	// 同样统一返回无 CORS/Allow 头的 503 setup_required，与正确方法及预检行为完全对称（W-5）。
	if s.isSetupRequired() && rPath != "/health" && rPath != "/auth/setup" {
		c.Writer.Header().Del("Allow")
		s.writeSetupRequired(c.Writer, c.Request)
		c.Writer.WriteHeaderNow()
		return
	}
	// 维护态下，对非恢复放行路由的错方法请求对称返回无 CORS/Allow 头的 503 maintenance_mode（W11）。
	if inMaint, reason := s.isMaintenanceMode(); inMaint && !isAllowedDuringMaintenance(c.Request.Method, rPath) {
		c.Writer.Header().Del("Allow")
		s.writeMaintenanceMode(c.Writer, c.Request, reason)
		c.Writer.WriteHeaderNow()
		return
	}
	profile, methods := s.lookupCORSRoute(rPath)
	if profile != corsNone {
		applyCORSHeaders(c.Writer, profile, methods)
	}
	s.methodNotAllowed(c.Writer, c.Request)
	c.Writer.WriteHeaderNow()
}

func effectiveRoutingPath(r *http.Request) string {
	if r == nil || r.URL == nil {
		return "/"
	}
	if len(r.URL.RawPath) > 0 {
		return r.URL.RawPath
	}
	return r.URL.Path
}

func (s *Server) lookupCORSRoute(reqPath string) (corsProfile, []string) {
	if s == nil {
		return corsNone, nil
	}
	for _, entry := range s.corsRoutes {
		if matchGinPattern(entry.pattern, reqPath) {
			return entry.profile, entry.methods
		}
	}
	return corsNone, nil
}

func matchGinPattern(pattern, reqPath string) bool {
	if pattern == reqPath {
		return true
	}
	patSegs := strings.Split(pattern, "/")
	reqSegs := strings.Split(reqPath, "/")
	for i, ps := range patSegs {
		if strings.HasPrefix(ps, "*") {
			return i < len(reqSegs)
		}
		if i >= len(reqSegs) {
			return false
		}
		if strings.HasPrefix(ps, ":") {
			if reqSegs[i] == "" {
				return false
			}
			continue
		}
		if ps != reqSegs[i] {
			return false
		}
	}
	return len(patSegs) == len(reqSegs)
}

// handleGinNoRoute 统一接管所有未注册路径与前端静态/SPA 回退。
// 调用 WriteHeaderNow 防止 Gin serveError 对无正文的 HEAD 404/405/301 追加默认纯文本。
func (s *Server) handleGinNoRoute(c *gin.Context) {
	s.serveRootFallback(c.Writer, c.Request)
	c.Writer.WriteHeaderNow()
}

// serveRootFallback 统一处理所有未匹配已注册路由的请求（P1-Q3 / D-01 / D-02 / AC5）：
//  1. 命中保留后端命名空间（/v1、/api、/auth、/health、/public、/version、/images、/image-thumbnails）
//     一律无论何种 HTTP 方法（含 OPTIONS）均返回标准 JSON 404（HEAD 无正文），绝不回落 SPA；
//  2. WebRoot 为空时一律返回 JSON 404；
//  3. WebRoot 非空时仅对 GET/HEAD 服务静态文件（其余方法含 OPTIONS 返回 JSON 405）；
//  4. 唯一批准的 301 例外：当部署前端（WebRoot/index.html 存在）时，精确 GET/HEAD /index.html 返回 301 至站点根 /（保留查询串，HEAD 无正文）；
//  5. 拒绝含重复斜杠、点段或大小写失配的非规范静态路径，并使用 ServeContent 消除标准库 ServeFile 的隐式重定向；
//  6. 缺失静态资源（/assets/*、/vendor/* 或带扩展名路径）直接返回 JSON 404，其余合法前端页面路由回落 WebRoot/index.html（Cache-Control: no-cache）。
func (s *Server) serveRootFallback(w http.ResponseWriter, r *http.Request) {
	rawPath := "/"
	escapedPath := "/"
	if r != nil && r.URL != nil {
		if r.URL.Path != "" {
			rawPath = r.URL.Path
		}
		if ep := r.URL.EscapedPath(); ep != "" {
			escapedPath = ep
		}
	}
	cleanURLPath := path.Clean("/" + strings.TrimPrefix(rawPath, "/"))
	if isReservedBackendPath(rawPath) || isReservedBackendPath(cleanURLPath) {
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
		return
	}
	root := ""
	if s != nil {
		root = strings.TrimSpace(s.WebRoot)
	}
	if root == "" {
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if hasEncodedSeparator(r.URL) ||
		strings.Contains(rawPath, "\\") ||
		strings.Contains(rawPath, "//") ||
		strings.Contains(escapedPath, "//") ||
		hasDotPathSegment(rawPath) {
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
		return
	}
	rel := strings.TrimPrefix(cleanURLPath, "/")
	target := filepath.Join(root, filepath.FromSlash(rel))
	if !isSafePath(root, target) {
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
		return
	}
	// 唯一批准的 301 例外：部署前端时仅精确 GET/HEAD /index.html 跳转至站点根 /（保留查询串，HEAD 无正文）；
	// 大小写变形（如 /INDEX.HTML）、非标准编码（如 /%69ndex.html）或带尾斜杠（/index.html/）一律返回 JSON 404。
	if strings.EqualFold(cleanURLPath, "/index.html") {
		if rawPath == "/index.html" && escapedPath == "/index.html" && hasExactRelativeCase(root, "index.html") {
			if info, err := os.Stat(target); err == nil && !info.IsDir() {
				loc := "/"
				if r.URL != nil && r.URL.RawQuery != "" {
					loc = "/?" + r.URL.RawQuery
				}
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("Location", loc)
				w.WriteHeader(http.StatusMovedPermanently)
				return
			}
		}
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
		return
	}
	// 带尾斜杠的路径（站点根 / 除外）绝不匹配普通静态文件；对存在的静态文件校验相对路径大小写并使用 ServeContent。
	if rel != "" && !strings.HasSuffix(rawPath, "/") && hasExactRelativeCase(root, rel) {
		if serveStaticFileContent(w, r, target) {
			return
		}
	}
	if isStaticAssetRequestPath(rawPath, cleanURLPath) {
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
		return
	}
	index := filepath.Join(root, "index.html")
	if hasExactRelativeCase(root, "index.html") {
		w.Header().Set("Cache-Control", "no-cache")
		if serveStaticFileContent(w, r, index) {
			return
		}
		w.Header().Del("Cache-Control")
	}
	protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
}

func hasDotPathSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func hasExactRelativeCase(root, rel string) bool {
	if rel == "" {
		return false
	}
	cur := root
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" {
			return false
		}
		entries, err := os.ReadDir(cur)
		if err != nil {
			return false
		}
		matched := false
		for _, entry := range entries {
			if entry.Name() == seg {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
		cur = filepath.Join(cur, seg)
	}
	return true
}

func serveStaticFileContent(w http.ResponseWriter, r *http.Request, target string) bool {
	f, err := os.Open(target)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	return true
}
