package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/search"
	"github.com/jiujiu532/jovemage/internal/solver"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type Server struct {
	Config       *config.Store
	Logger       *observability.Logger
	Calls        *observability.CallRecorder
	Solver       *solver.Client
	Storage      storage.Reader
	Channels     *channels.Registry
	ChatProvider channels.ChatProvider
	Accounts     *accounts.Pool
	// Meter 是可选的 ChatGPT quota 预筛计量器；nil 时 shadow 保留旧的无预筛路径。
	Meter channels.ChannelMeter
	// Circuit / Budget 是进程内 shadow policy；Ledger 同样只保留内存观察数据。
	Circuit *policy.CircuitBreaker
	Budget  *policy.RateBudget
	Ledger  *usage.Ledger
	// Proxy 是内存代理注册表；只读投影 API 用它返回脱敏快照，不写 data/config。
	Proxy *proxy.GroupRegistry
	// Tasks 是进程内任务状态；只读管理 API 不触发任务执行或持久化。
	Tasks *tasks.Manager
	// Runners 是 POST /api/tasks 可用的任务执行器注册表（type → RunnerFunc）。
	// 未注册类型会按 invalid_request 拒绝；测试/本地闭环通过它注入 fake provider。
	Runners map[string]tasks.RunnerFunc
	// Search 是本地/注入的 web-search provider；nil 时保持 shadow 不可用。
	Search search.Provider
	// TaskTerminalSink 是可选的任务终态投影回调；默认 nil，不接管生产。
	TaskTerminalSink tasks.TerminalSink
	// Media 是只读 Gallery 核心；nil 时 `/api/images` 返回空 Gallery。
	Media *media.Gallery
	// Control 是 Phase C0 控制面 owner 管理器；C1~C5 写 handler 用它做统一写入
	// gate，但本 slice 不暴露 owner 管理 API，也不改变现有只读行为。nil 表示
	// 控制面未装配。
	Control *control.Manager
	// AuthUsers 是 Phase C3a Auth Users 写仓库；nil 时写路径返回 503（非 JSON
	// 后端为 storage_backend_unsupported，其余为 write_not_enabled）。
	AuthUsers auth.AuthUsersRepository
	// AccountGroups 是 Phase C3b Account Groups 写仓库；nil 时写路径返回 503
	// （非 JSON 后端为 storage_backend_unsupported，其余为 write_not_enabled）。
	AccountGroups accounts.AccountGroupRepository
	// AccountsRepo 是 Phase C3c Accounts 写仓库；nil 时写路径返回 503（非 JSON 后端为
	// storage_backend_unsupported，其余为 write_not_enabled）。与 Accounts（*Pool）不同：
	// Accounts 是运行期账号池指针，AccountsRepo 是管理写端口。
	AccountsRepo accounts.AccountRepository
	// GalleryTags 是 Phase C4 image_tags.json 写端口；它内部获取唯一 DomainGallery
	// owner permit，HTTP handler 不得再次调用 Control.WithWrite。
	GalleryTags media.GalleryTagRepository
	// LogsRepo 是 Phase C5b logs.jsonl 管理删除写端口；它内部获取唯一 DomainLogs
	// owner permit，HTTP handler 不得再次调用 Control.WithWrite。nil 时写路径返回 503
	// write_not_enabled（logs.jsonl 路径未装配或控制面未激活）。
	LogsRepo logs.LogRepository
	// LogsPath 是 logs.jsonl 的明确只读路径。空值时 /api/logs 仅使用内存 CallRecorder。
	LogsPath string
	// UsageRepo 是 Phase C5c channel_usage.json 管理写/查询端口；它内部获取唯一
	// DomainUsage owner permit，HTTP handler 不得再次调用 Control.WithWrite。nil 时
	// 写路径返回 503 write_not_enabled（channel_usage.json 路径未装配或控制面未激活）。
	UsageRepo usage.UsageRepository
	// ImageTasks 是 Track B 图片任务写/查端口；nil 时 /api/image-tasks* 返回 503。
	// 内部获取唯一 DomainImageTasks owner permit，HTTP handler 不得再次调用
	// Control.WithWrite。默认组合根不装配，保持 Python owner 与 flag-off 行为。
	// 任务结果要出现在 /api/images 与 /images/* 时，注入的仓库必须与 Media 共用
	// 同一 Catalog/BlobStore 指针。
	ImageTasks media.ImageTaskRepository
	// ProbeRefresher 是 Track A quota/freshness/probe 写端口；nil 时保持 Python owner
	// 与 flag-off 行为，HTTP handler 返回 503。它不在组合根中自动连接真实上游。
	ProbeRefresher *accounts.ProbeRefresher
	// WebRoot 是静态资源兜底目录；空则不挂载。
	WebRoot string

	mux *http.ServeMux
}

type Options struct {
	Config           *config.Store
	Logger           *observability.Logger
	Calls            *observability.CallRecorder
	Solver           *solver.Client
	Storage          storage.Reader
	Channels         *channels.Registry
	ChatProvider     channels.ChatProvider
	Accounts         *accounts.Pool
	Meter            channels.ChannelMeter
	Circuit          *policy.CircuitBreaker
	Budget           *policy.RateBudget
	Ledger           *usage.Ledger
	Proxy            *proxy.GroupRegistry
	Tasks            *tasks.Manager
	Runners          map[string]tasks.RunnerFunc
	Search           search.Provider
	TaskTerminalSink tasks.TerminalSink
	Media            *media.Gallery
	Control          *control.Manager
	AuthUsers        auth.AuthUsersRepository
	AccountGroups    accounts.AccountGroupRepository
	AccountsRepo     accounts.AccountRepository
	GalleryTags      media.GalleryTagRepository
	LogsRepo         logs.LogRepository
	LogsPath         string
	UsageRepo        usage.UsageRepository
	ImageTasks       media.ImageTaskRepository
	ProbeRefresher   *accounts.ProbeRefresher
	WebRoot          string
}

func New(cfg *config.Store, logger *observability.Logger, calls *observability.CallRecorder, solverClient *solver.Client, webRoot string) http.Handler {
	return NewWithOptions(Options{
		Config:  cfg,
		Logger:  logger,
		Calls:   calls,
		Solver:  solverClient,
		WebRoot: webRoot,
	})
}

func NewWithOptions(opts Options) http.Handler {
	return NewServer(opts).Handler()
}

// NewServer 构造并返回 *Server，供组合根持有同一实例（含 Control）再注入
// handler；测试可读取字段验证同实例装配。
func NewServer(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = observability.NewLogger(nil)
	}
	calls := opts.Calls
	if calls == nil {
		calls = observability.NewCallRecorder()
	}
	solverClient := opts.Solver
	if solverClient == nil {
		solverClient = solver.NewClient(nil)
	}
	registry := opts.Channels
	if registry == nil {
		registry = channels.Default()
	}
	reader := opts.Storage
	if reader == nil {
		reader = storage.Memory{}
	}
	proxyRegistry := opts.Proxy
	if proxyRegistry == nil {
		proxyRegistry = proxy.NewGroupRegistry()
		if opts.Config != nil {
			// 组合根未显式注入注册表时，从 raw config 装载，保证 /api/proxy 聚合
			// 与 runtime 投影从启动起就与配置同源；后续写入在同一实例中刷新。
			proxyRegistry = proxy.LoadGroupRegistry(opts.Config.Raw())
		}
	}
	taskManager := opts.Tasks
	if taskManager == nil {
		taskManager = tasks.NewManager()
	}
	if opts.TaskTerminalSink != nil {
		taskManager.SetTerminalSink(opts.TaskTerminalSink)
	}
	api := &Server{
		Config:           opts.Config,
		Logger:           logger,
		Calls:            calls,
		Solver:           solverClient,
		Storage:          reader,
		Channels:         registry,
		ChatProvider:     opts.ChatProvider,
		Accounts:         opts.Accounts,
		Meter:            opts.Meter,
		Circuit:          opts.Circuit,
		Budget:           opts.Budget,
		Ledger:           opts.Ledger,
		Proxy:            proxyRegistry,
		Tasks:            taskManager,
		Runners:          opts.Runners,
		Search:           opts.Search,
		TaskTerminalSink: opts.TaskTerminalSink,
		Media:            opts.Media,
		Control:          opts.Control,
		AuthUsers:        opts.AuthUsers,
		AccountGroups:    opts.AccountGroups,
		AccountsRepo:     opts.AccountsRepo,
		GalleryTags:      opts.GalleryTags,
		LogsRepo:         opts.LogsRepo,
		LogsPath:         strings.TrimSpace(opts.LogsPath),
		UsageRepo:        opts.UsageRepo,
		ImageTasks:       opts.ImageTasks,
		ProbeRefresher:   opts.ProbeRefresher,
		WebRoot:          strings.TrimSpace(opts.WebRoot),
	}
	mux := http.NewServeMux()
	api.mux = mux
	mux.HandleFunc("/health", api.handleHealth)
	mux.HandleFunc("/version", api.handleVersion)
	mux.HandleFunc("/auth/status", api.handleAuthStatus)
	mux.HandleFunc("/auth/login", api.handleAuthLogin)
	mux.HandleFunc("/v1/models", api.handleV1Models)
	mux.HandleFunc("/v1/chat/completions", api.handleV1ChatCompletions)
	mux.HandleFunc("/v1/search", api.handleV1Search)
	mux.HandleFunc("/v1/messages", api.handleV1Messages)
	mux.HandleFunc("/api/channels", api.handleAPIChannels)
	mux.HandleFunc("/api/settings", api.handleAPISettings)
	mux.HandleFunc("/api/model-catalog", api.handleAPIModelCatalog)
	mux.HandleFunc("/api/storage/info", api.handleAPIStorageInfo)
	mux.HandleFunc("/api/accounts", api.handleAPIAccounts)
	mux.HandleFunc("/api/accounts/ids", api.handleAPIAccountIDs)
	mux.HandleFunc("/api/accounts/update", api.handleAPIAccountUpdate)
	mux.HandleFunc("/api/accounts/batch-update", api.handleAPIAccountBatchUpdate)
	mux.HandleFunc("/api/accounts/probe", api.handleAPIAccountProbe)
	mux.HandleFunc("/api/account-groups", api.handleAPIAccountGroups)
	mux.HandleFunc("/api/account-groups/{group_id}", api.handleAPIAccountGroupDelete)
	mux.HandleFunc("/api/accounts/group", api.handleAPIAccountGroupBind)
	mux.HandleFunc("/api/auth/users", api.handleAPIAuthUsers)
	mux.HandleFunc("/api/auth/users/{key_id}", api.handleAPIAuthUsersByID)
	mux.HandleFunc("/api/proxy", api.handleAPIProxy)
	mux.HandleFunc("/api/proxy/profiles", api.handleAPIProxyProfiles)
	mux.HandleFunc("/api/proxy/profiles/{profile_id}", api.handleAPIProxyProfileDelete)
	mux.HandleFunc("/api/proxy/groups", api.handleAPIProxyGroups)
	mux.HandleFunc("/api/proxy/groups/{group_id}", api.handleAPIProxyGroupDelete)
	mux.HandleFunc("/api/proxy/runtime", api.handleAPIProxyRuntime)
	mux.HandleFunc("/api/tasks", api.handleAPITasks)
	mux.HandleFunc("/api/tasks/{id}", api.handleAPITaskByID)
	mux.HandleFunc("/api/tasks/{id}/cancel", api.handleAPITaskCancel)
	mux.HandleFunc("/api/images", api.handleMediaGallery)
	mux.HandleFunc("/api/images/tags", api.handleMediaImageTags)
	mux.HandleFunc("/api/images/tags/{tag}", api.handleMediaImageTagByName)
	mux.HandleFunc("/api/images/storage", api.handleMediaImageStorage)
	// 公开原图/缩略图静态只读路由：无鉴权，复用 MediaReadHandler 的路径安全与
	// Range/HEAD/CORS 语义；Blob 未接线（webdav/缺 root）时 fail-safe 404。
	mux.Handle("/images/", api.mediaImageHandler())
	mux.Handle("/image-thumbnails/", api.mediaThumbnailHandler())
	mux.HandleFunc("/api/runtime-logs", api.handleAPIRuntimeLogs)
	mux.HandleFunc("/api/logs", api.handleAPILogs)
	mux.HandleFunc("/api/logs/delete", api.handleAPILogsDelete)
	mux.HandleFunc("/api/monitor/realtime", api.handleAPIMonitorRealtime)
	mux.HandleFunc("/api/monitor/realtime/{call_id}", api.handleAPIMonitorRealtimeDetail)
	mux.HandleFunc("/api/usage", api.handleAPIUsage)
	mux.HandleFunc("/api/channel-usage", api.handleAPIChannelUsage)
	mux.HandleFunc("/api/usage/append", api.handleAPIUsageAppend)
	mux.HandleFunc("/api/usage/retention", api.handleAPIUsageRetention)
	// Track B 图片任务 Python 兼容 API：普通 user 可用；默认组合根不装配
	// （ImageTasks nil → 503 write_not_enabled），保持 Python owner 与 flag-off。
	mux.HandleFunc("/api/image-tasks", api.handleAPIImageTasks)
	mux.HandleFunc("/api/image-tasks/quota", api.handleAPIImageTasksQuota)
	mux.HandleFunc("/api/image-tasks/generations", api.handleAPIImageTasksGenerations)
	mux.HandleFunc("/api/image-tasks/{id}/resume-poll", api.handleAPIImageTaskResumePoll)
	mux.HandleFunc("/api/solver/health", api.handleSolverHealth)
	mux.HandleFunc("/api/solver/test-solve", api.handleSolverTestSolve)
	mux.HandleFunc("/api/admin/control/status", api.handleAdminControlStatus)
	if api.WebRoot != "" {
		mux.Handle("/", api.staticHandler())
	}
	return api
}

// Handler 返回带公共 middleware（CORS、request/trace id、请求日志）的完整
// handler。组合根用它与 Control 字段装配 http.Server。
func (s *Server) Handler() http.Handler {
	if s == nil || s.mux == nil {
		return http.NewServeMux()
	}
	logger := s.Logger
	if logger == nil {
		logger = observability.NewLogger(nil)
	}
	return withMiddleware(s.mux, logger)
}

func withMiddleware(next http.Handler, logger *observability.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		if strings.HasPrefix(r.URL.Path, "/images/") || strings.HasPrefix(r.URL.Path, "/image-thumbnails/") {
			// Static media is a public read-only surface; keep its preflight contract
			// narrower than the management API's wildcard method policy.
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		requestID, traceID := observability.IDsFromRequest(r)
		w.Header().Set(observability.RequestIDHeader, requestID)
		w.Header().Set(observability.TraceIDHeader, traceID)
		ctx := observability.WithRequestIDs(r.Context(), requestID, traceID)
		logger.Debug(map[string]any{
			"event":      "http_request",
			"method":     r.Method,
			"path":       r.URL.Path,
			"request_id": requestID,
			"trace_id":   traceID,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	info := s.storage().Backend()
	healthy := info.OK
	status := "ok"
	if !healthy {
		status = "degraded"
	}
	payload := map[string]any{
		"status":        status,
		"healthy":       healthy,
		"version":       s.version(),
		"storage":       info.Payload(),
		"proxy_runtime": map[string]any{"enabled": false},
		"accounts":      map[string]any{},
	}
	if wantsJSON(r) {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(`<!DOCTYPE html><html lang="zh"><head><meta charset="UTF-8"><title>JoveMage health</title></head><body><p>ok</p><div class="refresh">JSON: <span class="api-url">/health?format=json</span></div></body></html>`))
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"version": s.version()})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	identity, err := auth.RequireIdentity(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"ok":            false,
			"authenticated": false,
			"version":       s.version(),
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, authPayload(true, s.version(), identity))
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, err := auth.RequireIdentity(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, authPayload(true, s.version(), identity))
}

func (s *Server) handleV1Models(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireIdentity(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	accounts := channels.AccountsFromRaw(s.storage().LoadAccounts())
	payload := channels.ListOpenAIModels(s.registry(), s.Config, accounts)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) handleAPIChannels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireIdentity(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	payload := map[string]any{
		"channels": channels.ListPublic(s.registry(), s.Config, s.storage().LoadAccounts(), time.Now().UTC()),
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) storage() storage.Reader {
	if s == nil || s.Storage == nil {
		return storage.Memory{}
	}
	return s.Storage
}

func (s *Server) registry() *channels.Registry {
	if s == nil || s.Channels == nil {
		return channels.Default()
	}
	return s.Channels
}

func (s *Server) handleSolverHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	results := s.Solver.CheckAll(r.Context(), s.Config.SolverURLs())
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleSolverTestSolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	result := s.Solver.TestSolve(r.Context(), s.Config.SolverURLs())
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

func (s *Server) staticHandler() http.Handler {
	root := s.WebRoot
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			s.methodNotAllowed(w, r)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/")
		target := filepath.Join(root, filepath.FromSlash(rel))
		if !isSafePath(root, target) {
			protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
			return
		}
		info, err := os.Stat(target)
		if err == nil && !info.IsDir() {
			http.ServeFile(w, r, target)
			return
		}
		index := filepath.Join(root, "index.html")
		if _, err := os.Stat(index); err == nil {
			http.ServeFile(w, r, index)
			return
		}
		protocol.WriteError(w, r, http.StatusNotFound, "Not Found")
	})
}

func (s *Server) methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	protocol.WriteError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed")
}

func (s *Server) version() string {
	if s == nil || s.Config == nil {
		return "0.0.0"
	}
	return s.Config.Version()
}

func authPayload(ok bool, version string, identity *auth.Identity) map[string]any {
	payload := map[string]any{
		"ok":            ok,
		"authenticated": ok,
		"version":       version,
	}
	if identity != nil {
		payload["role"] = identity.Role
		payload["subject_id"] = identity.ID
		payload["name"] = identity.Name
		payload["allowed_channels"] = identity.AllowedChannels
	}
	return payload
}

func wantsJSON(r *http.Request) bool {
	return strings.TrimSpace(r.URL.Query().Get("format")) == "json"
}

func isSafePath(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
