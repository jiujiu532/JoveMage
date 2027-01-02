package httpapi

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type Server struct {
	Config   *config.Store
	Logger   *observability.Logger
	Calls    *observability.CallRecorder
	Storage  storage.Reader
	Channels *channels.Registry
	Accounts *accounts.Pool
	// Meter 是可选的渠道额度预筛计量器。
	Meter channels.ChannelMeter
	// Cooldown / Circuit / Budget 是进程内风控策略；Ledger 保留内存用量流水。
	Cooldown *policy.CooldownTracker
	Circuit  *policy.CircuitBreaker
	Budget   *policy.RateBudget
	Ledger  *usage.Ledger
	// Proxy 是内存代理注册表；只读投影 API 用它返回脱敏快照。
	Proxy *proxy.GroupRegistry
	// Tasks 是进程内任务状态管理器。
	Tasks *tasks.Manager
	// Runners 是 POST /api/tasks 可用的任务执行器注册表（type → RunnerFunc）。
	// 未注册类型会按 invalid_request 拒绝；测试/本地闭环通过它注入 fake provider。
	Runners map[string]tasks.RunnerFunc
	// TaskTerminalSink 是可选的任务终态投影回调。
	TaskTerminalSink tasks.TerminalSink
	// Media 是只读 Gallery 核心；nil 时 `/api/images` 返回空 Gallery。
	Media *media.Gallery
	// Sessions 是单管理员内存 Cookie 会话管理器；nil 时按默认配置惰性初始化唯一实例。
	Sessions *auth.SessionManager
	// Keys 是无角色独立应用 API Key 写仓库；nil 时写路径返回 503。
	Keys auth.KeyRepository
	// AccountGroups 是账号分组写仓库；nil 时写路径返回 503。
	AccountGroups accounts.AccountGroupRepository
	// AccountsRepo 是账号管理写端口；nil 时写路径返回 503。与 Accounts（*Pool）不同：
	// Accounts 是运行期账号池指针，AccountsRepo 是管理写端口。
	AccountsRepo accounts.AccountRepository
	// GalleryTags 是 image_tags.json 写端口；nil 时写路径返回 503。
	GalleryTags media.GalleryTagRepository
	// LogsRepo 是 logs.jsonl 管理删除写端口；nil 时写路径返回 503 write_not_enabled。
	LogsRepo logs.LogRepository
	// CallRecords 是 C04 外部 `/v1` 请求级调用日志有界异步仓库；nil 时 /api/calls* 返回 503 calls_unavailable。
	CallRecords *logs.SQLCallRecordsDomain
	// OverviewStats 提供 F2 持久化派生调用统计只读聚合查询（/api/overview/stats）；nil 时返回 503。
	OverviewStats OverviewStatsProvider
	// LogsPath 是 logs.jsonl 的明确只读路径。空值时 /api/logs 仅使用内存 CallRecorder。
	LogsPath string
	// UsageRepo 是 channel_usage.json 管理写/查询端口；nil 时写路径返回 503。
	UsageRepo usage.UsageRepository
	// ImageService 是统一图片生成、编辑、幂等与管理员单图检测服务；nil 时图片写接口返回 503。
	ImageService *media.ImageService
	// ImageTasks 提供 P6 只读图片任务分页/详情与待核验脱敏投影查询。
	ImageTasks media.ImageTaskReader
	// MaintenanceEpoch 返回当前进程内维护/恢复世代号（用于签发与核验 resolution_token）。
	MaintenanceEpoch func() uint64
	// ResolutionTokens 为可选共享裁决条件令牌签名器；nil 时按 Server 实例惰性生成进程内随机密钥签名器。
	ResolutionTokens *media.ResolutionTokenSigner
	// WiredChannels 是可选的渠道/线路实际接线表；非 nil 时与 ImageService 共用同一份模型可见性过滤。
	WiredChannels map[string]bool
	// TokenRefresher 是已有账号单飞授权续期写端口；nil 时 /api/accounts/refresh 返回 503。
	TokenRefresher *accounts.TokenRefresher
	// ProbeRefresher 是账号额度与新鲜度探活写端口；nil 时 HTTP handler 返回 503。
	ProbeRefresher *accounts.ProbeRefresher
	// OpsStore 是 C02 统一管理操作头/分项/事件持久化仓库；nil 时 /api/admin-operations* 返回 503。
	OpsStore *ops.Store
	// AccountJobs 是 C02 账号并行作业引擎；nil 时 /api/account-jobs* 返回 503。
	AccountJobs *ops.AccountJobEngine
	// SnapshotCoordinator 协调在线备份与跨文件业务结算落盘（防止撕裂快照）。
	SnapshotCoordinator *backup.SnapshotCoordinator
	// LogicBackup 提供 P3 SQL 跨库逻辑备份（jovemage-v3）导出、上传、下载、预检与恢复能力。
	LogicBackup LogicBackupController
	// MediaSync 提供 P4 WebDAV 持久化补传队列、手动历史同步与远端复核控制能力。
	MediaSync MediaSyncController
	// MediaRetention 提供 P4 本地/远端/缩略图三通道独立保留期清理触发能力。
	MediaRetention MediaRetentionController
	// RemoteStorage 提供 P4 WebDAV 只读连通性探测客户端。
	RemoteStorage media.RemoteStorageClient
	// BackupDir 是同版本备份归档目录；空表示未配置备份能力（/api/backups* 返回 503）。
	BackupDir string
	// DataDir 是当前运行实例的数据目录，用于备份导出源与恢复目标目录防覆盖保护。
	DataDir string
	// ConfigPath 是当前运行实例的配置文件路径，用于备份导出源与恢复防覆盖保护。
	ConfigPath string
	// WebRoot 是前端静态资源根目录；为空时所有未知非 API 路径同样返回 JSON 404。
	WebRoot string
	// IPAccessPolicy 提供全局业务级与密钥级 IP/CIDR 黑白名单策略快照（P1-Q4 交接端口；nil 时为空策略）。
	IPAccessPolicy IPAccessPolicyProvider
	// IPPolicyStore 是管理端读写全局 IP/CIDR 黑白名单与可信代理的持久化仓储（P3 SQL 接入）。
	IPPolicyStore IPPolicyAdminStore
	// TrustedProxies 是允许采信 X-Forwarded-For / X-Real-IP 的可信反向代理 IP/CIDR 列表（空表示不信任转发头）。
	TrustedProxies []string
	// Setup 是可选的首装控制器；非 nil 且 NeedsSetup==true 时开启首装路由隔离并在首装成功后原地热切换运行态。
	Setup SetupController

	engine           *gin.Engine
	corsRoutes       []registeredCORSRoute
	clientIPResolver *ClientIPResolver
	trustedProxyErr  error
	trustedState     atomic.Pointer[trustedProxyState]
	sessionsOnce         sync.Once
	defaultSessions      *auth.SessionManager
	resolutionSignerOnce sync.Once
	defaultResSigner     *media.ResolutionTokenSigner
	securityLimiterOnce  sync.Once
	securityLimiter      *ops.SecurityEventLimiter
	runtimeMu            sync.RWMutex
	setupRequired        atomic.Bool
}

type Options struct {
	Config           *config.Store
	Logger           *observability.Logger
	Calls            *observability.CallRecorder
	Storage          storage.Reader
	Channels         *channels.Registry
	Accounts         *accounts.Pool
	Meter            channels.ChannelMeter
	Cooldown         *policy.CooldownTracker
	Circuit          *policy.CircuitBreaker
	Budget           *policy.RateBudget
	Ledger           *usage.Ledger
	Proxy            *proxy.GroupRegistry
	Tasks            *tasks.Manager
	Runners          map[string]tasks.RunnerFunc
	TaskTerminalSink tasks.TerminalSink
	Media            *media.Gallery
	Sessions         *auth.SessionManager
	Keys             auth.KeyRepository
	AccountGroups    accounts.AccountGroupRepository
	AccountsRepo     accounts.AccountRepository
	GalleryTags      media.GalleryTagRepository
	LogsRepo         logs.LogRepository
	CallRecords      *logs.SQLCallRecordsDomain
	OverviewStats    OverviewStatsProvider
	LogsPath         string
	UsageRepo        usage.UsageRepository
	ImageService     *media.ImageService
	ImageTasks       media.ImageTaskReader
	MaintenanceEpoch func() uint64
	ResolutionTokens *media.ResolutionTokenSigner
	WiredChannels    map[string]bool
	TokenRefresher      *accounts.TokenRefresher
	ProbeRefresher      *accounts.ProbeRefresher
	OpsStore            *ops.Store
	AccountJobs         *ops.AccountJobEngine
	SnapshotCoordinator *backup.SnapshotCoordinator
	LogicBackup         LogicBackupController
	MediaSync           MediaSyncController
	MediaRetention      MediaRetentionController
	RemoteStorage       media.RemoteStorageClient
	BackupDir           string
	DataDir          string
	ConfigPath          string
	WebRoot             string
	IPAccessPolicy      IPAccessPolicyProvider
	IPPolicyStore       IPPolicyAdminStore
	TrustedProxies      []string
	Setup               SetupController
}

func New(cfg *config.Store, logger *observability.Logger, calls *observability.CallRecorder, webRoot string) http.Handler {
	return NewWithOptions(Options{
		Config:  cfg,
		Logger:  logger,
		Calls:   calls,
		WebRoot: webRoot,
	})
}

func NewWithOptions(opts Options) http.Handler {
	return NewServer(opts).Handler()
}

// NewServer 构造并返回 *Server，供组合根持有同一实例并装配 http.Server。
func NewServer(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = observability.NewLogger(nil)
	}
	calls := opts.Calls
	if calls == nil {
		calls = observability.NewCallRecorder()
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
	sessions := opts.Sessions
	if sessions == nil {
		sessions = auth.NewSessionManager(auth.SessionOptions{})
	}
	api := &Server{
		Config:           opts.Config,
		Logger:           logger,
		Calls:            calls,
		Storage:          reader,
		Channels:         registry,
		Accounts:         opts.Accounts,
		Meter:            opts.Meter,
		Cooldown:         opts.Cooldown,
		Circuit:          opts.Circuit,
		Budget:           opts.Budget,
		Ledger:           opts.Ledger,
		Proxy:            proxyRegistry,
		Tasks:            taskManager,
		Runners:          opts.Runners,
		TaskTerminalSink: opts.TaskTerminalSink,
		Media:            opts.Media,
		Sessions:         sessions,
		Keys:             opts.Keys,
		AccountGroups:    opts.AccountGroups,
		AccountsRepo:     opts.AccountsRepo,
		GalleryTags:      opts.GalleryTags,
		LogsRepo:         opts.LogsRepo,
		CallRecords:      opts.CallRecords,
		OverviewStats:    opts.OverviewStats,
		LogsPath:         strings.TrimSpace(opts.LogsPath),
		UsageRepo:        opts.UsageRepo,
		ImageService:        opts.ImageService,
		ImageTasks:          opts.ImageTasks,
		MaintenanceEpoch:    opts.MaintenanceEpoch,
		ResolutionTokens:    opts.ResolutionTokens,
		WiredChannels:       opts.WiredChannels,
		TokenRefresher:      opts.TokenRefresher,
		ProbeRefresher:      opts.ProbeRefresher,
		OpsStore:            opts.OpsStore,
		AccountJobs:         opts.AccountJobs,
		SnapshotCoordinator: opts.SnapshotCoordinator,
		LogicBackup:         opts.LogicBackup,
		MediaSync:           opts.MediaSync,
		MediaRetention:      opts.MediaRetention,
		RemoteStorage:       opts.RemoteStorage,
		BackupDir:           strings.TrimSpace(opts.BackupDir),
		DataDir:             strings.TrimSpace(opts.DataDir),
		ConfigPath:          strings.TrimSpace(opts.ConfigPath),
		WebRoot:             strings.TrimSpace(opts.WebRoot),
		IPAccessPolicy:      opts.IPAccessPolicy,
		IPPolicyStore:       opts.IPPolicyStore,
		TrustedProxies:      append([]string(nil), opts.TrustedProxies...),
		Setup:               opts.Setup,
	}
	if opts.Setup != nil {
		if st := opts.Setup.Status(); st.NeedsSetup || st.Interrupted {
			api.setupRequired.Store(true)
		}
	}
	_ = api.SetTrustedProxies(api.TrustedProxies)
	api.engine = api.buildEngine()
	return api
}

// Handler 返回挂载了 Gin 路由组与统一中间件的完整 http.Handler。
func (s *Server) Handler() http.Handler {
	if s == nil || s.engine == nil {
		return http.NewServeMux()
	}
	return s.engine
}

// SQLRuntimeActivation 打包网页首装热激活所需替换的全部 SQL 业务仓储与运行态句柄。
type SQLRuntimeActivation struct {
	Config         *config.Store
	Storage        storage.Reader
	Proxy          *proxy.GroupRegistry
	ConfigPath     string
	BackupDir      string
	Media          *media.Gallery
	GalleryTags    media.GalleryTagRepository
	Keys           auth.KeyRepository
	AccountGroups  accounts.AccountGroupRepository
	AccountsRepo   accounts.AccountRepository
	UsageRepo      usage.UsageRepository
	LogsRepo         logs.LogRepository
	CallRecords      *logs.SQLCallRecordsDomain
	OverviewStats    OverviewStatsProvider
	ImageService     *media.ImageService
	ImageTasks       media.ImageTaskReader
	MaintenanceEpoch func() uint64
	ResolutionTokens *media.ResolutionTokenSigner
	WiredChannels    map[string]bool
	TokenRefresher *accounts.TokenRefresher
	ProbeRefresher *accounts.ProbeRefresher
	OpsStore       *ops.Store
	AccountJobs    *ops.AccountJobEngine
	IPPolicyStore  IPPolicyAdminStore
	IPAccessPolicy IPAccessPolicyProvider
	TrustedProxies []string
	LogicBackup    LogicBackupController
	MediaSync      MediaSyncController
	MediaRetention MediaRetentionController
	RemoteStorage  media.RemoteStorageClient
}

// ActivateInstalledRuntime 在网页首装完成后同进程原地切换至正常登录/运行态，无需重启监听端口。
func (s *Server) ActivateInstalledRuntime(cfg *config.Store, reader storage.Reader, proxyReg *proxy.GroupRegistry, configPath string) {
	s.ActivateSQLRuntime(SQLRuntimeActivation{
		Config:     cfg,
		Storage:    reader,
		Proxy:      proxyReg,
		ConfigPath: configPath,
	})
}

// ActivateSQLRuntime 在网页首装完成后原子替换配置、SQL 存储及全部 P3 业务域仓储并关闭首装隔离。
func (s *Server) ActivateSQLRuntime(act SQLRuntimeActivation) {
	if s == nil {
		return
	}
	if act.TrustedProxies != nil {
		_ = s.SetTrustedProxies(act.TrustedProxies)
	}
	s.runtimeMu.Lock()
	if act.Config != nil {
		s.Config = act.Config
	}
	if act.Storage != nil {
		s.Storage = act.Storage
	}
	if act.Proxy != nil {
		s.Proxy = act.Proxy
	}
	if strings.TrimSpace(act.ConfigPath) != "" {
		s.ConfigPath = strings.TrimSpace(act.ConfigPath)
	}
	if strings.TrimSpace(act.BackupDir) != "" {
		s.BackupDir = strings.TrimSpace(act.BackupDir)
	}
	if act.Media != nil {
		s.Media = act.Media
	}
	if act.GalleryTags != nil {
		s.GalleryTags = act.GalleryTags
	}
	if act.Keys != nil {
		s.Keys = act.Keys
	}
	if act.AccountGroups != nil {
		s.AccountGroups = act.AccountGroups
	}
	if act.AccountsRepo != nil {
		s.AccountsRepo = act.AccountsRepo
	}
	if act.UsageRepo != nil {
		s.UsageRepo = act.UsageRepo
	}
	if act.LogsRepo != nil {
		s.LogsRepo = act.LogsRepo
	}
	if act.CallRecords != nil {
		s.CallRecords = act.CallRecords
	}
	if act.OverviewStats != nil {
		s.OverviewStats = act.OverviewStats
	}
	if act.ImageService != nil {
		s.ImageService = act.ImageService
	}
	if act.ImageTasks != nil {
		s.ImageTasks = act.ImageTasks
	}
	if act.MaintenanceEpoch != nil {
		s.MaintenanceEpoch = act.MaintenanceEpoch
	}
	if act.ResolutionTokens != nil {
		s.ResolutionTokens = act.ResolutionTokens
	}
	if act.WiredChannels != nil {
		s.WiredChannels = act.WiredChannels
	}
	if act.TokenRefresher != nil {
		s.TokenRefresher = act.TokenRefresher
	}
	if act.ProbeRefresher != nil {
		s.ProbeRefresher = act.ProbeRefresher
	}
	if act.OpsStore != nil {
		s.OpsStore = act.OpsStore
	}
	if act.AccountJobs != nil {
		s.AccountJobs = act.AccountJobs
	}
	if act.IPPolicyStore != nil {
		s.IPPolicyStore = act.IPPolicyStore
	}
	if act.IPAccessPolicy != nil {
		s.IPAccessPolicy = act.IPAccessPolicy
	}
	if act.LogicBackup != nil {
		s.LogicBackup = act.LogicBackup
	}
	if act.MediaSync != nil {
		s.MediaSync = act.MediaSync
	}
	if act.MediaRetention != nil {
		s.MediaRetention = act.MediaRetention
	}
	if act.RemoteStorage != nil {
		s.RemoteStorage = act.RemoteStorage
	}
	if s.Calls != nil {
		s.Calls.Reset()
	}
	s.setupRequired.Store(false)
	s.runtimeMu.Unlock()
}

// handleAPIOverviewStats 读取并委托 OverviewStatsProvider 响应 GET|HEAD /api/overview/stats。
func (s *Server) handleAPIOverviewStats(w http.ResponseWriter, r *http.Request) {
	var provider OverviewStatsProvider
	if s != nil {
		s.runtimeMu.RLock()
		provider = s.OverviewStats
		s.runtimeMu.RUnlock()
	}
	handleAPIOverviewStatsWithProvider(s, w, r, provider)
}

// handleHealth 实现最小匿名健康检查（R10 / AC10）：
// 仅支持 GET/HEAD，完全忽略任何 query/header，仅返回固定 {"status":"ok"}（200）
// 或 {"status":"unavailable"}（503），不泄露版本、存储路径、账号或错误详情。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	cfg := s.config()
	inMaint, _ := s.isMaintenanceMode()
	ready := s != nil && !s.isSetupRequired() && !inMaint && cfg != nil && cfg.HasAdminCredential() && s.storage().Backend().OK
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if ready {
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(`{"status":"unavailable"}`))
}

func (s *Server) handleV1Models(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	capture := v1CallCaptureFromContext(r.Context())
	if s.Keys == nil && s.domainNotReady(storage.DomainAuthKeys) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAuthKeys)
		return
	}
	identity, err := auth.RequireAPIKey(r, s.keySource())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	capture.SetCallerAPIKey(identity.ID, identity.Name)
	if !s.enforceBusinessIPAccess(w, r, identity, true) {
		return
	}
	payload := channels.ListAuthorizedImageModelsWithRoutes(
		s.registry(),
		s.config(),
		s.catalogAccounts(),
		identity.AllowedChannels,
		identity.AllowedRoutes,
		s.WiredChannels,
	)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) channelForModel(modelID string) string {
	if spec, ok := s.registry().ResolveImageModelWithConfig(s.config(), modelID); ok {
		return spec.ChannelID
	}
	return channels.UnknownID
}

func (s *Server) catalogAccounts() []channels.AccountSnapshot {
	if s != nil && s.Accounts != nil {
		snaps := s.Accounts.AllSnapshots()
		freshWindow := time.Duration(channels.FreshnessSeconds(s.config(), nil)) * time.Second
		now := time.Now().UTC()
		out := make([]channels.AccountSnapshot, 0, len(snaps))
		for _, snap := range snaps {
			explicitLine := ""
			if snap.Fields != nil {
				explicitLine = cleanString(snap.Fields["line"])
			}
			freshKnownZero := !snap.ImageQuotaUnknown && snap.Quota <= 0 && accounts.IsFresh(snap.LastRemoteChecked, now, freshWindow)
			catSnap := channels.AccountSnapshot{
				SourceType:        snap.SourceType,
				ChannelID:         snap.ChannelID,
				ExplicitLine:      explicitLine,
				IsCodex:           snap.IsCodex,
				Status:            snap.Status,
				Disabled:          accounts.IsDisabledAccount(snap) || snap.IsVerificationPaused(),
				FreshKnownZero:    freshKnownZero,
				Quota:             float64(snap.Quota),
				ImageQuotaUnknown: snap.ImageQuotaUnknown,
			}
			if snap.Fields != nil {
				if rawCredits, ok := snap.Fields["remaining_credits"]; ok && rawCredits != nil && rawCredits != "" {
					if parsed := channels.AccountsFromRaw([]map[string]any{snap.Fields}); len(parsed) == 1 && parsed[0].RemainingCredits != nil {
						catSnap.RemainingCredits = parsed[0].RemainingCredits
					}
				}
			}
			out = append(out, catSnap)
		}
		return out
	}
	return channels.AccountsFromRaw(s.storage().LoadAccounts())
}

func (s *Server) handleAPIChannels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.AccountsRepo == nil && s.domainNotReady(storage.DomainAccounts) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
		return
	}
	accs, err := s.loadAccountsForAPI(r.Context())
	if err != nil {
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "accounts_read_failed", "渠道账号状态读取失败，请检查数据库连接后重试", nil)
		return
	}
	payload := map[string]any{
		"channels": channels.ListPublic(s.registry(), s.config(), accs, time.Now().UTC()),
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) sessions() *auth.SessionManager {
	if s == nil {
		return auth.NewSessionManager(auth.SessionOptions{})
	}
	if s.Sessions != nil {
		return s.Sessions
	}
	s.sessionsOnce.Do(func() {
		s.defaultSessions = auth.NewSessionManager(auth.SessionOptions{})
	})
	return s.defaultSessions
}

func (s *Server) keySource() auth.KeySource {
	if s == nil {
		return s.storage()
	}
	s.runtimeMu.RLock()
	keys := s.Keys
	s.runtimeMu.RUnlock()
	if keys != nil {
		return keys
	}
	return s.storage()
}

func (s *Server) config() *config.Store {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	cfg := s.Config
	s.runtimeMu.RUnlock()
	return cfg
}

func (s *Server) configPath() string {
	if s == nil {
		return ""
	}
	s.runtimeMu.RLock()
	p := s.ConfigPath
	s.runtimeMu.RUnlock()
	return p
}

func (s *Server) storage() storage.Reader {
	if s == nil {
		return storage.Memory{}
	}
	s.runtimeMu.RLock()
	reader := s.Storage
	s.runtimeMu.RUnlock()
	if reader == nil {
		return storage.Memory{}
	}
	return reader
}

func (s *Server) registry() *channels.Registry {
	if s == nil || s.Channels == nil {
		return channels.Default()
	}
	return s.Channels
}

func (s *Server) calls() *observability.CallRecorder {
	if s == nil || s.Calls == nil {
		return observability.NewCallRecorder()
	}
	return s.Calls
}

func (s *Server) callRecords() *logs.SQLCallRecordsDomain {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	repo := s.CallRecords
	s.runtimeMu.RUnlock()
	return repo
}

// rootFallbackHandler 保留供同包测试或直接复用，底层统一委托至 serveRootFallback。
func (s *Server) rootFallbackHandler() http.Handler {
	return http.HandlerFunc(s.serveRootFallback)
}

func isReservedBackendPath(p string) bool {
	lower := strings.ToLower(p)
	return lower == "/v1" || strings.HasPrefix(lower, "/v1/") ||
		lower == "/api" || strings.HasPrefix(lower, "/api/") ||
		lower == "/auth" || strings.HasPrefix(lower, "/auth/") ||
		lower == "/health" || strings.HasPrefix(lower, "/health/") ||
		lower == "/public" || strings.HasPrefix(lower, "/public/") ||
		lower == "/version" || strings.HasPrefix(lower, "/version/") ||
		lower == "/images" || strings.HasPrefix(lower, "/images/") ||
		lower == "/image-thumbnails" || strings.HasPrefix(lower, "/image-thumbnails/")
}

func isStaticAssetRequestPath(rawPath, cleanURLPath string) bool {
	if cleanURLPath == "/" {
		return false
	}
	if strings.HasPrefix(rawPath, "/assets/") || strings.HasPrefix(rawPath, "/vendor/") ||
		cleanURLPath == "/assets" || strings.HasPrefix(cleanURLPath, "/assets/") ||
		cleanURLPath == "/vendor" || strings.HasPrefix(cleanURLPath, "/vendor/") {
		return true
	}
	return path.Ext(path.Base(cleanURLPath)) != ""
}

func (s *Server) methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	protocol.WriteError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed")
}

func (s *Server) version() string {
	cfg := s.config()
	if cfg == nil {
		return "0.0.0"
	}
	return cfg.Version()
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

func (s *Server) resolutionTokenSigner() *media.ResolutionTokenSigner {
	if s == nil {
		return media.NewResolutionTokenSigner()
	}
	s.runtimeMu.RLock()
	explicit := s.ResolutionTokens
	s.runtimeMu.RUnlock()
	if explicit != nil {
		return explicit
	}
	s.resolutionSignerOnce.Do(func() {
		s.defaultResSigner = media.NewResolutionTokenSigner()
	})
	return s.defaultResSigner
}

func (s *Server) currentMaintenanceEpoch() uint64 {
	if s == nil {
		return 1
	}
	s.runtimeMu.RLock()
	fn := s.MaintenanceEpoch
	st := s.Storage
	s.runtimeMu.RUnlock()
	if fn != nil {
		if ep := fn(); ep > 0 {
			return ep
		}
	}
	if provider, ok := st.(interface{ MaintenanceEpoch() uint64 }); ok && provider != nil {
		if ep := provider.MaintenanceEpoch(); ep > 0 {
			return ep
		}
	}
	return 1
}
