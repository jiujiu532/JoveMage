package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/lifecycle"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
	"github.com/jiujiu532/jovemage/internal/version"
)

type Options struct {
	ConfigPath       string
	VersionPath      string
	Listen           string
	WebRoot          string
	DataDir          string
	BackupDir        string
	Env              config.EnvLookup
	Storage          storage.Reader
	Channels         *channels.Registry
	Accounts         *accounts.Pool
	Tasks            *tasks.Manager
	TaskRunners      map[string]tasks.RunnerFunc
	TaskTerminalSink tasks.TerminalSink
	Meter            channels.ChannelMeter
	Circuit          *policy.CircuitBreaker
	Budget           *policy.RateBudget
	Ledger           *usage.Ledger
	Media            *media.Gallery
	// Proxy 是内存代理注册表；nil 时组合根从 config.json raw 装载唯一实例。
	Proxy *proxy.GroupRegistry
	// TaskCheckpointPath 覆盖任务 checkpoint 持久化路径；非空时组合根创建带恢复的
	// tasks.Manager，默认不启用持久化。显式路径恢复失败时 New 直接返回错误，不得降级为
	// 可写内存 manager，以免覆盖损坏的 durable 文件。
	TaskCheckpointPath string
	// Transport 覆盖组合根共享的纯 Go 上游传输器；nil 时创建唯一的标准库 GoTransport 实例并在停机时回收连接池。
	Transport transport.Transport
	// ImageService 覆盖统一图片生成与编辑服务；nil 时组合根自动装配并在启动时执行 RecoverOnStartup。
	ImageService *media.ImageService
	// ImageExecutor 覆盖渠道图片执行器；非 nil 时优先于 ImageProviders。
	ImageExecutor media.ChannelExecutor
	// ImageProviders 按渠道 ID（或 `channel:line`）注入渠道图片适配器；nil 时默认装配三个保留渠道纯 Go 适配器。
	ImageProviders map[string]channels.ImageProvider
	// WiredChannels 覆盖已接线渠道/线路表；nil 时自动按实际装配的 ImageProviders 派生。
	WiredChannels map[string]bool
	// Cooldown 覆盖渠道/账号分级风控冷却追踪器；nil 时组合根创建共享实例。
	Cooldown *policy.CooldownTracker
	// ExecutionStorePath 覆盖图片执行幂等与状态账本路径；为空且使用本地 JSON 存储时默认 <DataDir>/image_tasks.json。
	ExecutionStorePath string
	// TokenRefresher 覆盖已有账号单飞 OAuth/会话续期协调器；nil 时组合根自动装配。
	TokenRefresher *accounts.TokenRefresher
	// ProbeFor 是可选自定义 quota probe 解析函数；nil 时组合根默认装配三个保留渠道纯 Go 探活器。
	ProbeFor func(accounts.AccountSnapshot) (channels.QuotaProbe, bool)
	// Sessions 是单管理员内存 Cookie 会话管理器；nil 时组合根自动装配默认唯一实例。
	Sessions *auth.SessionManager
	// Keys 覆盖无角色独立应用 API Key 写仓库；nil 时组合根在 JSON 后端自动装配。
	Keys auth.KeyRepository
	// AccountGroups / AccountRepository 必须成对注入；只注入一侧时组合根保持另一侧 nil，
	// 禁止再自动创建第二个 AccountsDomain 形成 generation/idempotency split-brain。
	AccountGroups accounts.AccountGroupRepository
	// AccountRepository 覆盖 Accounts 写仓库；nil 时组合根仅在两者均未注入且 JSON
	// 后端路径可证明同源时自动装配共享 domain。
	AccountRepository accounts.AccountRepository
	// GalleryTags 覆盖 Gallery tags 写端口；nil 时组合根仅在 Media 暴露同源
	// JSONCatalog/JSONTagStore 路径时自动装配，禁止从 DataDir 猜 writer path。
	GalleryTags media.GalleryTagRepository
	// LogsRepo 覆盖 Logs 管理删除写端口；nil 时组合根按 logs.jsonl 派生路径自动装配
	// LogsDomain（只读 reader 与写域同源）。
	LogsRepo logs.LogRepository
	// UsageRepo 覆盖 Usage 管理写/查询端口；nil 时组合根仅在 JSON 后端 reader 明确暴露
	// channel_usage_path 时自动装配 UsageDomain（禁止从 DataDir 猜 writer path）。
	UsageRepo usage.UsageRepository
	// ProbeRefresher 覆盖 quota/freshness/probe 写端口；nil 时默认不自动连接上游。
	ProbeRefresher *accounts.ProbeRefresher
	// SnapshotCoordinator 覆盖跨业务文件在线备份一致性协调器；nil 时组合根创建唯一共享实例。
	SnapshotCoordinator *backup.SnapshotCoordinator
	// Lifecycle 是可选的后台生命周期 runtime；nil 时组合根创建空 runtime（不注册任何
	// Job、不启动任何 goroutine、不创建文件/不触网）。
	Lifecycle *lifecycle.Runtime
	// LifecycleHooks 是显式注入的后台职责适配器。只有对应 Hook 非 nil 且其 Schedule
	// interval > 0 或 RunOnStart=true 时才注册。QuotaRefresh 为空但显式设置周期且
	// ProbeRefresher 非 nil 时，组合根会安装本地 probe PlanProbe→Commit 适配器。
	LifecycleHooks    lifecycle.Hooks
	LifecycleSchedule lifecycle.Schedule
	// LifecycleJobs 是预注册到组合根生命周期 runtime 的后台任务；仅当调用方显式提供时
	// 才在 App.Run 启动并在 ctx 取消时 bounded shutdown。
	LifecycleJobs []lifecycle.Job
	// IPAccessPolicy 提供全局业务级与密钥级 IP/CIDR 黑白名单策略来源（P1-Q4 交接端口，P3 接线持久化仓储）。
	IPAccessPolicy httpapi.IPAccessPolicyProvider
	// TrustedProxies 是允许解析 X-Forwarded-For / X-Real-IP 的可信反向代理 IP/CIDR 列表。
	TrustedProxies []string
	// RemoteStorage 可选注入自定义远端对象存储客户端（默认使用纯 Go *webdav.Client 适配器）。
	RemoteStorage media.RemoteStorageClient
	// MediaNow 可选注入媒体保留期与副本时钟源（默认 time.Now，供可控时钟测试使用）。
	MediaNow func() time.Time
	// MediaSyncPollInterval 可选覆盖后台补传队列轮询间隔（默认 2s）。
	MediaSyncPollInterval time.Duration
	// ImageRecoveryExecutor 可选覆盖 P6 只读上游原任务回查执行器（默认基于 ImageProviders 自动构造）。
	ImageRecoveryExecutor media.UpstreamRecoveryExecutor
	// ImageRecoveryTickInterval 可选覆盖 P6 后台恢复工作器轮询周期（默认 2s）。
	ImageRecoveryTickInterval time.Duration
	// ImageRecoverySweepInterval 可选覆盖 P6 后台本地修复兜底巡检周期（默认 15s）。
	ImageRecoverySweepInterval time.Duration
	// ImageRecoveryInitialBackoff 可选覆盖 P6 后台恢复初始退避时长（默认 5s）。
	ImageRecoveryInitialBackoff time.Duration

	// 包内故障注入钩子（仅供 P2 中断恢复单测使用，生产路径保持 nil）。
	testAfterInstallingPersist func() error
	testAfterDBInit            func() error
}

type App struct {
	Config           *config.Store
	Logger           *observability.Logger
	Calls            *observability.CallRecorder
	Storage          storage.Reader
	Channels         *channels.Registry
	Accounts         *accounts.Pool
	Tasks            *tasks.Manager
	TaskRunners      map[string]tasks.RunnerFunc
	TaskTerminalSink tasks.TerminalSink
	Meter            channels.ChannelMeter
	Circuit          *policy.CircuitBreaker
	Budget           *policy.RateBudget
	Ledger           *usage.Ledger
	Media            *media.Gallery
	// Proxy 是组合根装载/注入的代理注册表；HTTP server 持有同一实例。
	Proxy *proxy.GroupRegistry
	// SnapshotCoordinator 是组合根装配的跨业务文件在线备份一致性协调器。
	SnapshotCoordinator *backup.SnapshotCoordinator
	// BackupDir 是组合根解析后的备份归档目录（默认 <DataDir>/backups）。
	BackupDir string
	// Sessions 是组合根装配的单管理员内存会话管理器。
	Sessions *auth.SessionManager
	// Keys 是组合根装配的无角色独立应用 API Key 写仓库；非 JSON 后端为 nil。
	Keys auth.KeyRepository
	// AccountGroups 是组合根装配的 Account Groups 写仓库；非 JSON 后端为 nil。
	AccountGroups accounts.AccountGroupRepository
	// AccountRepository 是组合根装配的 Accounts 写仓库；非 JSON 后端为 nil。
	AccountRepository accounts.AccountRepository
	// GalleryTags 是组合根装配的 tags 写域；nil 时 Gallery 写路由 fail-closed。
	GalleryTags media.GalleryTagRepository
	// LogsRepo 是组合根装配的 Logs 管理删除写域；nil 时 /api/logs/delete 返回 503。
	LogsRepo logs.LogRepository
	// UsageRepo 是组合根装配的 Usage 管理写/查询域；nil 时写路由返回 503。
	UsageRepo usage.UsageRepository
	// ImageService 是组合根装配并完成启动恢复的统一图片生成/编辑服务。
	ImageService *media.ImageService
	// ImageTasks 是组合根装配的 P6 只读图片任务查询端口。
	ImageTasks media.ImageTaskReader
	// ImageRecovery 是组合根装配的 P6 进程内有界自动恢复工作器，停机时须先于传输层与 SQLStore 排空关闭。
	ImageRecovery *media.ImageRecoveryWorker
	// WiredChannels 是组合根解析的渠道/线路实际接线表。
	WiredChannels map[string]bool
	// Cooldown 是组合根装配的风控冷却追踪器。
	Cooldown *policy.CooldownTracker
	// Transport 是组合根共享的上游传输器实例。
	Transport transport.Transport
	// TokenRefresher 是组合根装配的已有账号单飞授权续期器。
	TokenRefresher *accounts.TokenRefresher
	// ProbeRefresher 是组合根装配的三渠道远端额度探活写端口。
	ProbeRefresher *accounts.ProbeRefresher
	// OpsStore 是组合根装配的 C02 统一管理操作持久化仓库。
	OpsStore *ops.Store
	// AccountJobs 是组合根装配的 C02 账号并行作业引擎，停机时须先于传输层与 SQLStore 关闭。
	AccountJobs *ops.AccountJobEngine
	// Lifecycle 是组合根装配/注入的后台生命周期 runtime；默认空 runtime 不启动任何
	// goroutine。App.Run 在 ctx 取消时对其实施 bounded shutdown。
	Lifecycle *lifecycle.Runtime
	Server    *http.Server

	// apiServer 是组合根创建的 httpapi.Server。
	apiServer      *httpapi.Server
	ownedTransport io.Closer
	// SQLStore 是 P2/P3 组合根打开的共享三数据库基础设施实例（未注入外部 Storage 时装配）。
	SQLStore *storage.SQLStore
	// sqlLogs 是 Q6 异步批量日志域，停机时须先于 SQLStore.Close 排空关闭。
	sqlLogs *logs.SQLLogsDomain
	// CallRecords 是 C04 有界非阻塞外部调用记录仓库，停机时须先于 SQLStore.Close 排空关闭。
	CallRecords *logs.SQLCallRecordsDomain
	// CallStats 是 F2 派生调用统计增量聚合与查询引擎，停机时须在 sqlLogs 排空后、SQLStore 关闭前停止。
	CallStats *logs.CallStatsEngine
	// ipPolicyStore 是 P1-Q4 双层 IP/CIDR 策略与可信代理 SQL 仓储。
	ipPolicyStore *auth.SQLIPPolicyStore
	// logicBackup 是 P3 jovemage-v3 跨库逻辑备份与恢复控制器。
	logicBackup *sqlLogicBackupController
	// MediaSync 是 P4 持久化 WebDAV 补传队列与历史同步引擎，停机时须先于 SQLStore 排空关闭。
	MediaSync *media.MediaSyncWorker
	// MediaRetention 是 P4 三通道独立保留期清理引擎，停机时须先于 SQLStore 排空关闭。
	MediaRetention *media.RetentionRunner
	// RemoteStorage 是 P4 WebDAV 远端存储客户端。
	RemoteStorage media.RemoteStorageClient
	// ReplicaManager 是 P4 统一图片副本管理器。
	ReplicaManager *media.ReplicaManager
	// initOpts 与 dataDir/backupDir 保留给网页首装完成后的同进程热装配。
	initOpts  Options
	dataDir   string
	backupDir string
	// setupMgr 统一管理全新实例的网页首装与原地热切换。
	setupMgr *setupManager

	runtimeMu sync.RWMutex
	closed    bool
	closeOnce sync.Once
}

func New(opts Options) (*App, error) {
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = "data"
	}
	backupDir := strings.TrimSpace(opts.BackupDir)
	if backupDir == "" {
		backupDir = filepath.Join(dataDir, "backups")
	}

	env := opts.Env
	if env == nil {
		env = os.LookupEnv
	}
	configPath := resolveConfigPath(opts.ConfigPath, env)
	versionPath := version.Resolve(opts.VersionPath)
	appVersion := resolveAppVersion(versionPath)

	// 生产路径（未显式注入 opts.Storage 测试夹具）统一走 P2 全新安装预检与 GORM 三库基础设施：
	//   - 绝不回退 JSON 业务双轨，绝不静默切换数据库；
	//   - 全新未配管理员密码时进入单页首装模式（不提前建目录或空库）；
	//   - 完整预配置自动初始化、已安装实例按本地标识+数据库元数据核验启动、中断安装仅续办同实例。
	if opts.Storage == nil {
		return newWithSQLBootstrap(opts, dataDir, configPath, versionPath, appVersion, env)
	}

	// 显式注入 opts.Storage 的测试/嵌入式装配路径：保留依赖注入语义，不私自从 DataDir 猜写路径。
	return newWithInjectedStorage(opts, dataDir, backupDir, configPath, versionPath, env)
}

func newWithSQLBootstrap(
	opts Options,
	dataDir string,
	configPath string,
	versionPath string,
	appVersion string,
	env config.EnvLookup,
) (*App, error) {
	// 1. 写入任何文件前先执行数据目录与配置只读预检（无损拦截旧版 Python/JSON 目录、损坏配置与畸形哈希）。
	dirInsp, err := storage.InspectSQLDataDirWithConfig(dataDir, configPath)
	if err != nil {
		return nil, err
	}
	cfgInsp, err := config.InspectBootstrap(configPath, env)
	if err != nil {
		return nil, err
	}

	var (
		store    *config.Store
		sqlStore *storage.SQLStore
		setupMgr *setupManager
		ctx      = context.Background()
	)

	switch {
	// 分支 A：已安装实例（数据目录与配置均标明 installed）
	case dirInsp.State == storage.DataDirInstalled && cfgInsp.InstallState == config.InstallStateInstalled:
		if !cfgInsp.Exists || cfgInsp.InstanceID != dirInsp.Marker.InstanceID {
			return nil, fmt.Errorf("%w: 已安装配置与数据目录实例标识不匹配，拒绝重新开放安装", storage.ErrInstanceMismatch)
		}
		if !cfgInsp.HasAdminHash && !cfgInsp.HasLegacyAuthKey {
			return nil, fmt.Errorf("%w: 已安装实例缺少管理员密码凭据，拒绝重新开放安装", config.ErrInvalidBootstrapCredential)
		}
		resolved, resErr := storage.ResolveStorageConfig(storage.ResolveStorageOptions{
			DataDir:                 dataDir,
			ConfigStorage:           cfgInsp.StorageRaw,
			Env:                     env,
			AllowIncompleteForSetup: false,
		})
		if resErr != nil {
			return nil, resErr
		}
		if resolved.Backend != dirInsp.Marker.Backend {
			return nil, fmt.Errorf("%w: 当前配置数据库类型 %q 与已安装实例 %q 不匹配，禁止静默切换数据库", storage.ErrInstanceMismatch, resolved.Backend, dirInsp.Marker.Backend)
		}
		sqlStore, err = storage.OpenSQL(ctx, storage.SQLOpenOptions{
			Backend:        resolved.Backend,
			DSN:            resolved.DSN,
			SQLitePath:     resolved.SQLitePath,
			Pool:           resolved.Pool,
			Mode:           storage.OpenModeOpenExisting,
			InstanceID:     dirInsp.Marker.InstanceID,
			AppVersion:     appVersion,
			ConnectTimeout: 10 * time.Second,
			QueryTimeout:   10 * time.Second,
		})
		if err != nil {
			return nil, err
		}
		if dirInsp.Marker.SchemaVersion < sqlStore.SchemaVersion() {
			updatedMarker := *dirInsp.Marker
			updatedMarker.SchemaVersion = sqlStore.SchemaVersion()
			if markErr := storage.WriteInstanceMarker(ctx, dataDir, updatedMarker); markErr != nil {
				_ = sqlStore.Close()
				return nil, fmt.Errorf("app: update upgraded instance marker: %w", markErr)
			}
		}
		store, err = config.Load(config.LoadOptions{
			Path:        configPath,
			VersionPath: versionPath,
			Env:         env,
		})
		if err != nil {
			_ = sqlStore.Close()
			return nil, err
		}

	// 分支 B：安装中断续办（仅允许证明同属一个 instance_id 且保留既有密码哈希）
	case dirInsp.State == storage.DataDirInstalling || cfgInsp.InstallState == config.InstallStateInstalling:
		resolved, resErr := storage.ResolveStorageConfig(storage.ResolveStorageOptions{
			DataDir:                 dataDir,
			ConfigStorage:           cfgInsp.StorageRaw,
			Env:                     env,
			AllowIncompleteForSetup: false,
		})
		if resErr != nil {
			return nil, resErr
		}
		store, sqlStore, err = resumeInterruptedInstall(ctx, dataDir, cfgInsp, dirInsp, resolved, versionPath, appVersion, env)
		if err != nil {
			return nil, err
		}

	// 分支 C：已安装状态残缺冲突（一侧 installed 另一侧缺失），绝不重新开放首装
	case dirInsp.State == storage.DataDirInstalled || cfgInsp.InstallState == config.InstallStateInstalled:
		return nil, fmt.Errorf("%w: 检测到已安装状态残缺（配置与数据目录标识不同步），拒绝重新开放安装，请恢复持久化文件后重试", storage.ErrInstanceMismatch)

	// 分支 D：全新未安装实例（完整引导凭据 -> 自动初始化；否则 -> 进入单页首装模式）
	default:
		adminHash, hasAdmin, hashErr := config.ResolveBootstrapAdminHash(cfgInsp, env)
		if hashErr != nil {
			return nil, hashErr
		}
		if hasAdmin {
			resolved, resErr := storage.ResolveStorageConfig(storage.ResolveStorageOptions{
				DataDir:                 dataDir,
				ConfigStorage:           cfgInsp.StorageRaw,
				Env:                     env,
				AllowIncompleteForSetup: false,
			})
			if resErr != nil {
				return nil, resErr
			}
			store, sqlStore, err = initializeFreshInstance(ctx, freshInitParams{
				DataDir:                    dataDir,
				ConfigPath:                 configPath,
				VersionPath:                versionPath,
				AppVersion:                 appVersion,
				Env:                        env,
				BaseConfigRaw:              cfgInsp.Raw,
				AdminPasswordHash:          adminHash,
				Target:                     resolved,
				TestAfterInstallingPersist: opts.testAfterInstallingPersist,
				TestAfterDBInit:            opts.testAfterDBInit,
			})
			if err != nil {
				return nil, err
			}
		} else {
			resolved, resErr := storage.ResolveStorageConfig(storage.ResolveStorageOptions{
				DataDir:                 dataDir,
				ConfigStorage:           cfgInsp.StorageRaw,
				Env:                     env,
				AllowIncompleteForSetup: true,
			})
			if resErr != nil {
				return nil, resErr
			}
			setupMgr = &setupManager{
				dataDir:                    dataDir,
				configPath:                 configPath,
				versionPath:                versionPath,
				appVersion:                 appVersion,
				env:                        env,
				baseConfigRaw:              cloneAnyMap(cfgInsp.Raw),
				resolved:                   resolved,
				testAfterInstallingPersist: opts.testAfterInstallingPersist,
				testAfterDBInit:            opts.testAfterDBInit,
			}
		}
	}

	var logLevels []string
	listen := strings.TrimSpace(opts.Listen)
	if store != nil {
		logLevels = store.LogLevels()
		if listen == "" {
			listen = store.ListenAddress()
		}
	} else if listen == "" {
		listen = resolveBootstrapListen("", env)
	}

	logger := observability.NewLogger(logLevels)
	calls := observability.NewCallRecorder()
	registry := opts.Channels
	if registry == nil {
		registry = channels.Default()
	}
	var reader storage.Reader
	if sqlStore != nil {
		reader = sqlStore
	} else {
		reader = storage.Unsupported{Kind: setupMgr.resolved.Backend, Reason: "setup_required"}
	}
	proxyRegistry := opts.Proxy
	if proxyRegistry == nil {
		if store != nil {
			proxyRegistry = proxy.LoadGroupRegistry(store.Raw())
		} else {
			proxyRegistry = proxy.NewGroupRegistry()
		}
	}
	accountPool := opts.Accounts
	if accountPool == nil {
		accountPool = accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	}
	taskManager := opts.Tasks
	if taskManager == nil {
		if path := strings.TrimSpace(opts.TaskCheckpointPath); path != "" {
			recovered, recoverErr := tasks.NewManagerWithCheckpoint(path)
			if recoverErr != nil {
				if sqlStore != nil {
					_ = sqlStore.Close()
				}
				return nil, recoverErr
			}
			taskManager = recovered
		} else {
			taskManager = tasks.NewManager()
		}
	}
	circuit := opts.Circuit
	if circuit == nil {
		circuit = policy.NewCircuitBreaker(policy.CircuitConfig{})
	}
	budget := opts.Budget
	if budget == nil {
		budget = policy.NewRateBudget(policy.RateBudgetConfig{})
	}
	ledger := opts.Ledger
	if ledger == nil {
		ledger = usage.NewLedger()
	}
	meter := opts.Meter
	if meter == nil {
		meter = chatgpt.NewQuotaMeter()
	}
	sessions := opts.Sessions
	if sessions == nil {
		sessions = auth.NewSessionManager(auth.SessionOptions{})
	}
	cooldown := opts.Cooldown
	if cooldown == nil {
		cooldown = policy.NewCooldownTracker(policy.CooldownConfig{})
	}
	lifecycleRuntime := opts.Lifecycle
	if lifecycleRuntime == nil {
		lifecycleRuntime = lifecycle.New(lifecycle.Options{
			Logger: logger,
			Clock:  lifecycle.RealClock{},
		})
	}
	transportLayer := opts.Transport
	var ownedTransport io.Closer
	if transportLayer == nil {
		goTr := transport.NewGoTransport(transport.GoTransportOptions{
			SkipSSLVerify: configSkipSSLVerify(store),
		})
		transportLayer = goTr
		ownedTransport = goTr
	}
	snapshotCoord := opts.SnapshotCoordinator
	if snapshotCoord == nil {
		snapshotCoord = backup.NewSnapshotCoordinator()
	}
	// 当 SQLStore 已打开（已安装、自动初始化或中断续办）时，立即通过共享 SQL 装配函数接入全部 8 个 P3 业务域；
	// 当实例处于全新待首装模式（sqlStore == nil）时，绝不提前创建 images/backups 目录或空库，待网页首装完成后在 activateInstalledRuntime 中热装配。
	var (
		sqlBundle        *sqlRuntimeBundle
		effectiveMedia   = opts.Media
		effectiveKeys    = opts.Keys
		effectiveGroups  = opts.AccountGroups
		effectiveAccRepo = opts.AccountRepository
		effectiveTags    = opts.GalleryTags
		effectiveLogs    = opts.LogsRepo
		effectiveUsage   = opts.UsageRepo
		effectiveImgSvc  = opts.ImageService
		effectiveTasks   media.ImageTaskReader
		effectiveResTok  *media.ResolutionTokenSigner
		effectiveMaintEp func() uint64
		effectiveWired   = opts.WiredChannels
		effectiveRefresh = opts.TokenRefresher
		effectiveProbe   = opts.ProbeRefresher
		effectiveOps     *ops.Store
		effectiveAccJobs *ops.AccountJobEngine
		effectivePolicy  = opts.IPAccessPolicy
		effectiveProxies = opts.TrustedProxies
		effectiveBackup  = ""
		ipPolicyAdmin    httpapi.IPPolicyAdminStore
		logicBackupCtrl  httpapi.LogicBackupController
		mediaSyncCtrl    httpapi.MediaSyncController
		mediaRetCtrl     httpapi.MediaRetentionController
		remoteStorage    media.RemoteStorageClient
		replicaMgr       *media.ReplicaManager
		syncWorker       *media.MediaSyncWorker
		retentionRunner  *media.RetentionRunner
		recoveryWorker   *media.ImageRecoveryWorker
		sqlLogsDomain    *logs.SQLLogsDomain
		sqlCallRecords   *logs.SQLCallRecordsDomain
		callStatsEngine  *logs.CallStatsEngine
		sqlIPPolicyStore *auth.SQLIPPolicyStore
		sqlLogicCtrl     *sqlLogicBackupController
	)
	if sqlStore != nil {
		var wireErr error
		sqlBundle, wireErr = wireSQLBusinessRuntime(ctx, sqlWiringDeps{
			Opts:          opts,
			Store:         store,
			SQLStore:      sqlStore,
			DataDir:       dataDir,
			BackupDir:     opts.BackupDir,
			Registry:      registry,
			ProxyRegistry: proxyRegistry,
			AccountPool:   accountPool,
			Logger:        logger,
			Calls:         calls,
			Cooldown:      cooldown,
			Circuit:       circuit,
			Budget:        budget,
			SnapshotCoord: snapshotCoord,
			Transport:     transportLayer,
		})
		if wireErr != nil {
			if ownedTransport != nil {
				_ = ownedTransport.Close()
			}
			_ = sqlStore.Close()
			return nil, wireErr
		}
		effectiveMedia = sqlBundle.gallery
		effectiveKeys = sqlBundle.keys
		effectiveGroups = sqlBundle.accountGroups
		effectiveAccRepo = sqlBundle.accountsRepo
		effectiveTags = sqlBundle.galleryTags
		effectiveLogs = sqlBundle.logsRepo
		effectiveUsage = sqlBundle.usageRepo
		effectiveImgSvc = sqlBundle.imageService
		effectiveTasks = sqlBundle.imageTasks
		effectiveResTok = sqlBundle.resolutionTokens
		effectiveMaintEp = sqlStore.MaintenanceEpoch
		effectiveWired = sqlBundle.wiredChannels
		effectiveRefresh = sqlBundle.tokenRefresher
		effectiveProbe = sqlBundle.probeRefresher
		effectiveOps = sqlBundle.opsStore
		effectiveAccJobs = sqlBundle.accountJobs
		effectivePolicy = sqlBundle.ipAccessProvider
		effectiveProxies = sqlBundle.trustedProxies
		effectiveBackup = sqlBundle.backupDir
		ipPolicyAdmin = sqlBundle.ipPolicyStore
		logicBackupCtrl = sqlBundle.logicBackup
		mediaSyncCtrl = sqlBundle.syncWorker
		mediaRetCtrl = sqlBundle.retentionRunner
		remoteStorage = sqlBundle.remoteStorage
		replicaMgr = sqlBundle.replicaMgr
		syncWorker = sqlBundle.syncWorker
		retentionRunner = sqlBundle.retentionRunner
		recoveryWorker = sqlBundle.recoveryWorker
		sqlLogsDomain = sqlBundle.logsDomain
		sqlCallRecords = sqlBundle.callRecords
		callStatsEngine = sqlBundle.callStats
		sqlIPPolicyStore = sqlBundle.ipPolicyStore
		sqlLogicCtrl = sqlBundle.logicBackup
	}

	registerLifecycleJobs(logger, lifecycleRuntime, append(
		lifecycleJobs(opts.LifecycleHooks, opts.LifecycleSchedule, effectiveProbe, effectiveUsage),
		opts.LifecycleJobs...,
	))

	cfgFilePath := ""
	if store != nil {
		cfgFilePath = store.Path()
	}
	apiServer := httpapi.NewServer(httpapi.Options{
		Config:              store,
		Logger:              logger,
		Calls:               calls,
		Storage:             reader,
		Channels:            registry,
		Accounts:            accountPool,
		Meter:               meter,
		Cooldown:            cooldown,
		Circuit:             circuit,
		Budget:              budget,
		Ledger:              ledger,
		Tasks:               taskManager,
		Runners:             opts.TaskRunners,
		TaskTerminalSink:    opts.TaskTerminalSink,
		Media:               effectiveMedia,
		Proxy:               proxyRegistry,
		Sessions:            sessions,
		Keys:                effectiveKeys,
		AccountGroups:       effectiveGroups,
		AccountsRepo:        effectiveAccRepo,
		GalleryTags:         effectiveTags,
		LogsRepo:            effectiveLogs,
		CallRecords:         sqlCallRecords,
		OverviewStats:       callStatsEngine,
		LogsPath:            "",
		UsageRepo:           effectiveUsage,
		ImageService:        effectiveImgSvc,
		ImageTasks:          effectiveTasks,
		MaintenanceEpoch:    effectiveMaintEp,
		ResolutionTokens:    effectiveResTok,
		WiredChannels:       effectiveWired,
		TokenRefresher:      effectiveRefresh,
		ProbeRefresher:      effectiveProbe,
		OpsStore:            effectiveOps,
		AccountJobs:         effectiveAccJobs,
		SnapshotCoordinator: snapshotCoord,
		LogicBackup:         logicBackupCtrl,
		MediaSync:           mediaSyncCtrl,
		MediaRetention:      mediaRetCtrl,
		RemoteStorage:       remoteStorage,
		BackupDir:           effectiveBackup,
		DataDir:             dataDir,
		ConfigPath:          cfgFilePath,
		WebRoot:             opts.WebRoot,
		IPAccessPolicy:      effectivePolicy,
		IPPolicyStore:       ipPolicyAdmin,
		TrustedProxies:      effectiveProxies,
		Setup:               setupMgr,
	})
	if sqlIPPolicyStore != nil {
		sqlIPPolicyStore.SetOnTrustedProxiesChange(func(proxies []string) {
			_ = apiServer.SetTrustedProxies(proxies)
		})
	}
	if sqlLogicCtrl != nil {
		sqlLogicCtrl.SetOnProxiesSync(func(proxies []string) {
			_ = apiServer.SetTrustedProxies(proxies)
		})
	}

	application := &App{
		Config:              store,
		Logger:              logger,
		Calls:               calls,
		Storage:             reader,
		Channels:            registry,
		Accounts:            accountPool,
		Tasks:               taskManager,
		TaskRunners:         opts.TaskRunners,
		TaskTerminalSink:    opts.TaskTerminalSink,
		Meter:               meter,
		Circuit:             circuit,
		Budget:              budget,
		Ledger:              ledger,
		Media:               effectiveMedia,
		Proxy:               proxyRegistry,
		SnapshotCoordinator: snapshotCoord,
		BackupDir:           effectiveBackup,
		Sessions:            sessions,
		Keys:                effectiveKeys,
		AccountGroups:       effectiveGroups,
		AccountRepository:   effectiveAccRepo,
		GalleryTags:         effectiveTags,
		LogsRepo:            effectiveLogs,
		UsageRepo:           effectiveUsage,
		ImageService:        effectiveImgSvc,
		ImageTasks:          effectiveTasks,
		ImageRecovery:       recoveryWorker,
		WiredChannels:       effectiveWired,
		Cooldown:            cooldown,
		Transport:           transportLayer,
		TokenRefresher:      effectiveRefresh,
		ProbeRefresher:      effectiveProbe,
		OpsStore:            effectiveOps,
		AccountJobs:         effectiveAccJobs,
		Lifecycle:           lifecycleRuntime,
		apiServer:           apiServer,
		ownedTransport:      ownedTransport,
		SQLStore:            sqlStore,
		sqlLogs:             sqlLogsDomain,
		CallRecords:         sqlCallRecords,
		CallStats:           callStatsEngine,
		ipPolicyStore:       sqlIPPolicyStore,
		logicBackup:         sqlLogicCtrl,
		MediaSync:           syncWorker,
		MediaRetention:      retentionRunner,
		RemoteStorage:       remoteStorage,
		ReplicaManager:      replicaMgr,
		initOpts:            opts,
		dataDir:             dataDir,
		backupDir:           opts.BackupDir,
		setupMgr:            setupMgr,
		Server: &http.Server{
			Addr:              listen,
			Handler:           apiServer.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		},
	}
	if setupMgr != nil {
		setupMgr.app = application
	}
	return application, nil
}

func (a *App) activateInstalledRuntime(store *config.Store, sqlStore *storage.SQLStore, proxyReg *proxy.GroupRegistry) (bool, error) {
	if a == nil {
		if sqlStore != nil {
			_ = sqlStore.Close()
		}
		return false, nil
	}
	a.runtimeMu.RLock()
	if a.closed {
		a.runtimeMu.RUnlock()
		if sqlStore != nil {
			_ = sqlStore.Close()
		}
		return false, nil
	}
	initOpts := a.initOpts
	dataDir := a.dataDir
	backupDir := a.backupDir
	registry := a.Channels
	accountPool := a.Accounts
	logger := a.Logger
	calls := a.Calls
	cooldown := a.Cooldown
	circuit := a.Circuit
	budget := a.Budget
	snapshotCoord := a.SnapshotCoordinator
	transportLayer := a.Transport
	apiSrv := a.apiServer
	lifecycleRt := a.Lifecycle
	a.runtimeMu.RUnlock()

	onProxiesSync := func(proxies []string) {
		if apiSrv != nil {
			_ = apiSrv.SetTrustedProxies(proxies)
		}
	}
	bundle, err := wireSQLBusinessRuntime(context.Background(), sqlWiringDeps{
		Opts:          initOpts,
		Store:         store,
		SQLStore:      sqlStore,
		DataDir:       dataDir,
		BackupDir:     backupDir,
		Registry:      registry,
		ProxyRegistry: proxyReg,
		AccountPool:   accountPool,
		Logger:        logger,
		Calls:         calls,
		Cooldown:      cooldown,
		Circuit:       circuit,
		Budget:        budget,
		SnapshotCoord: snapshotCoord,
		Transport:     transportLayer,
		OnProxiesSync: onProxiesSync,
	})
	if err != nil {
		_ = sqlStore.Close()
		return false, err
	}

	a.runtimeMu.Lock()
	if a.closed {
		a.runtimeMu.Unlock()
		bundle.closePartial()
		_ = sqlStore.Close()
		return false, nil
	}
	a.Config = store
	a.Storage = sqlStore
	a.SQLStore = sqlStore
	a.Proxy = proxyReg
	a.BackupDir = bundle.backupDir
	a.Media = bundle.gallery
	a.GalleryTags = bundle.galleryTags
	a.Keys = bundle.keys
	a.AccountGroups = bundle.accountGroups
	a.AccountRepository = bundle.accountsRepo
	a.UsageRepo = bundle.usageRepo
	a.LogsRepo = bundle.logsRepo
	a.ImageService = bundle.imageService
	a.ImageTasks = bundle.imageTasks
	a.ImageRecovery = bundle.recoveryWorker
	a.WiredChannels = bundle.wiredChannels
	a.TokenRefresher = bundle.tokenRefresher
	a.ProbeRefresher = bundle.probeRefresher
	a.OpsStore = bundle.opsStore
	a.AccountJobs = bundle.accountJobs
	a.sqlLogs = bundle.logsDomain
	a.CallRecords = bundle.callRecords
	a.CallStats = bundle.callStats
	a.ipPolicyStore = bundle.ipPolicyStore
	a.logicBackup = bundle.logicBackup
	a.MediaSync = bundle.syncWorker
	a.MediaRetention = bundle.retentionRunner
	a.RemoteStorage = bundle.remoteStorage
	a.ReplicaManager = bundle.replicaMgr
	a.runtimeMu.Unlock()

	if lifecycleRt != nil {
		registerLifecycleJobs(logger, lifecycleRt, lifecycleJobs(initOpts.LifecycleHooks, initOpts.LifecycleSchedule, bundle.probeRefresher, bundle.usageRepo))
	}

	if apiSrv != nil {
		cfgPath := ""
		if store != nil {
			cfgPath = store.Path()
		}
		apiSrv.ActivateSQLRuntime(httpapi.SQLRuntimeActivation{
			Config:         store,
			Storage:        sqlStore,
			Proxy:          proxyReg,
			ConfigPath:     cfgPath,
			BackupDir:      bundle.backupDir,
			Media:          bundle.gallery,
			GalleryTags:    bundle.galleryTags,
			Keys:           bundle.keys,
			AccountGroups:  bundle.accountGroups,
			AccountsRepo:   bundle.accountsRepo,
			UsageRepo:      bundle.usageRepo,
			LogsRepo:         bundle.logsRepo,
			CallRecords:      bundle.callRecords,
			OverviewStats:    bundle.callStats,
			ImageService:     bundle.imageService,
			ImageTasks:       bundle.imageTasks,
			MaintenanceEpoch: sqlStore.MaintenanceEpoch,
			ResolutionTokens: bundle.resolutionTokens,
			WiredChannels:    bundle.wiredChannels,
			TokenRefresher: bundle.tokenRefresher,
			ProbeRefresher: bundle.probeRefresher,
			OpsStore:       bundle.opsStore,
			AccountJobs:    bundle.accountJobs,
			IPPolicyStore:  bundle.ipPolicyStore,
			IPAccessPolicy: bundle.ipAccessProvider,
			TrustedProxies: bundle.trustedProxies,
			LogicBackup:    bundle.logicBackup,
			MediaSync:      bundle.syncWorker,
			MediaRetention: bundle.retentionRunner,
			RemoteStorage:  bundle.remoteStorage,
		})
	}
	return true, nil
}

func newWithInjectedStorage(
	opts Options,
	dataDir string,
	backupDir string,
	configPath string,
	versionPath string,
	env config.EnvLookup,
) (*App, error) {
	if configPath != "" && configAndBackupAbsent(configPath) {
		if config.HasAdminCredentialInEnv(env) {
			if _, err := config.EnsureConfigFile(
				context.Background(),
				configPath,
				map[string]any{"log_levels": []string{"info", "warning", "error"}},
			); err != nil {
				return nil, err
			}
		}
	}

	store, err := config.Load(config.LoadOptions{
		Path:        configPath,
		VersionPath: versionPath,
		Env:         opts.Env,
	})
	if err != nil {
		return nil, err
	}

	logger := observability.NewLogger(store.LogLevels())
	calls := observability.NewCallRecorder()
	listen := opts.Listen
	if listen == "" {
		listen = store.ListenAddress()
	}
	registry := opts.Channels
	if registry == nil {
		registry = channels.Default()
	}
	reader := opts.Storage
	backendInfo := reader.Backend()
	gallery := opts.Media
	if gallery == nil {
		gallery = openMediaGallery(store, dataDir)
		if gallery.Blobs == nil && useLocalImages(store) {
			if lazyBlobs, lazyErr := media.NewLazyLocalBlobStore(filepath.Join(dataDir, "images")); lazyErr == nil {
				gallery.Blobs = lazyBlobs
			}
		}
	}
	proxyRegistry := opts.Proxy
	if proxyRegistry == nil {
		// 从 config.json raw 装载唯一 GroupRegistry（proxy_profiles / proxy_groups /
		// account_groups / proxy / fallback_proxy / proxy_runtime）。
		proxyRegistry = proxy.LoadGroupRegistry(store.Raw())
	}
	accountPool := opts.Accounts
	if accountPool == nil {
		accountPool = accounts.NewPoolFromRaw(reader.LoadAccounts(), accounts.PoolConfig{})
	}
	taskManager := opts.Tasks
	if taskManager == nil {
		// 可选的任务 checkpoint 持久化/恢复：只在组合根显式传入路径时启用。显式路径
		// 恢复失败必须 fail-closed，拒绝启动而非降级为内存 manager。
		if path := strings.TrimSpace(opts.TaskCheckpointPath); path != "" {
			recovered, recoverErr := tasks.NewManagerWithCheckpoint(path)
			if recoverErr != nil {
				return nil, recoverErr
			}
			taskManager = recovered
		} else {
			taskManager = tasks.NewManager()
		}
	}
	circuit := opts.Circuit
	if circuit == nil {
		circuit = policy.NewCircuitBreaker(policy.CircuitConfig{})
	}
	budget := opts.Budget
	if budget == nil {
		budget = policy.NewRateBudget(policy.RateBudgetConfig{})
	}
	ledger := opts.Ledger
	if ledger == nil {
		ledger = usage.NewLedger()
	}
	meter := opts.Meter
	if meter == nil {
		meter = chatgpt.NewQuotaMeter()
	}

	sessions := opts.Sessions
	if sessions == nil {
		sessions = auth.NewSessionManager(auth.SessionOptions{})
	}
	keysRepo := opts.Keys
	if keysRepo == nil && storage.JSONCompatible(backendInfo.Type) {
		// 只在 reader 明确暴露 auth_keys.json 实际路径时装配写仓库；外部注入 Storage
		// 时不得从 opts.DataDir 猜 writer 路径，否则读写会静默分叉。
		authKeysPath, _ := backendInfo.Details["auth_keys_path"].(string)
		authKeysPath = strings.TrimSpace(authKeysPath)
		if authKeysPath != "" {
			writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: authKeysPath})
			keysRepo = auth.NewKeyRepository(writer, reader, authKeysPath, registry, store.VerifyAdminPassword)
		}
	}
	accountGroups := opts.AccountGroups
	accountsRepo := opts.AccountRepository
	if storage.JSONCompatible(backendInfo.Type) {
		// 只在 reader 明确暴露 accounts.json 实际路径时装配写仓库，注入同一个
		// config.Store / proxy registry / account pool，写后原地刷新。AccountGroups
		// 与 AccountsRepository 共享唯一 AccountsDomain。
		accountsPath, _ := backendInfo.Details["accounts_path"].(string)
		accountsPath = strings.TrimSpace(accountsPath)
		if accountsPath != "" && accountGroups == nil && accountsRepo == nil {
			writer := storage.NewJSONWriter(storage.JSONOptions{AccountsPath: accountsPath})
			domain := accounts.NewAccountsDomain(store, writer, accountsPath, proxyRegistry, accountPool)
			domain.SetChannelRegistry(registry)
			accountGroups = accounts.FromAccountDomain(domain)
			accountsRepo = accounts.NewAccountsRepository(domain)
		}
	}
	galleryTags := opts.GalleryTags
	if galleryTags == nil && gallery != nil {
		// 只在 Gallery 自身暴露同源 JSON reader path 时装配唯一写域；外部注入
		// Memory/WebDAV/自定义 reader 时不得从 DataDir 猜测 image_tags.json。
		catalog, catalogOK := gallery.Catalog.(*media.JSONCatalog)
		tags, tagsOK := gallery.Tags.(*media.JSONTagStore)
		if catalogOK && tagsOK && strings.TrimSpace(tags.Path()) != "" &&
			strings.TrimSpace(catalog.Path()) != "" && samePathDir(catalog.Path(), tags.Path()) {
			domain := media.NewGalleryDomain(tags.Path(), catalog)
			domain.SetReadTagStore(tags)
			// 审计只投影脱敏标量，不写 raw rel/tag、绝对路径、请求体或 credential。
			domain.SetAuditFunc(func(ev media.GalleryAuditEvent) {
				logger.Info(map[string]any{
					"event":               "gallery_audit",
					"domain":              ev.Domain,
					"action":              ev.Action,
					"actor":               ev.Actor,
					"fingerprint":         ev.Fingerprint,
					"count":               ev.Count,
					"generation":          ev.Generation,
					"current_generation":  ev.CurrentGeneration,
					"previous_generation": ev.PreviousGeneration,
					"snapshot_id":         ev.SnapshotID,
					"request_id":          ev.RequestID,
					"trace_id":            ev.TraceID,
					"degraded":            ev.Degraded,
					"result":              ev.Result,
				})
			})
			galleryTags = domain
		}
	}
	logsPath := filepath.Join(dataDir, "logs.jsonl")
	logsRepo := opts.LogsRepo
	if logsRepo == nil {
		domain := logs.NewLogsDomain(logsPath)
		domain.SetAuditFunc(func(ev logs.AuditEvent) {
			logger.Info(map[string]any{
				"event":               "logs_audit",
				"domain":              ev.Domain,
				"action":              ev.Action,
				"actor":               ev.Actor,
				"fingerprint":         ev.Fingerprint,
				"count":               ev.Count,
				"generation":          ev.Generation,
				"current_generation":  ev.CurrentGeneration,
				"previous_generation": ev.PreviousGeneration,
				"snapshot_id":         ev.SnapshotID,
				"request_id":          ev.RequestID,
				"trace_id":            ev.TraceID,
				"degraded":            ev.Degraded,
				"result":              ev.Result,
			})
		})
		logsRepo = domain
	}
	usageRepo := opts.UsageRepo
	if usageRepo == nil && storage.JSONCompatible(backendInfo.Type) {
		// 只在 reader 明确暴露 channel_usage.json 实际路径时装配写域；非 JSON 后端
		// 保持 nil，写路由 fail-closed 503。
		usagePath, _ := backendInfo.Details["channel_usage_path"].(string)
		usagePath = strings.TrimSpace(usagePath)
		if usagePath != "" {
			domain := usage.NewUsageDomain(usagePath)
			domain.SetAuditFunc(func(ev usage.AuditEvent) {
				logger.Info(map[string]any{
					"event":               "usage_audit",
					"domain":              ev.Domain,
					"action":              ev.Action,
					"actor":               ev.Actor,
					"fingerprint":         ev.Fingerprint,
					"count":               ev.Count,
					"generation":          ev.Generation,
					"current_generation":  ev.CurrentGeneration,
					"previous_generation": ev.PreviousGeneration,
					"snapshot_id":         ev.SnapshotID,
					"request_id":          ev.RequestID,
					"trace_id":            ev.TraceID,
					"degraded":            ev.Degraded,
					"result":              ev.Result,
				})
			})
			usageRepo = domain
		}
	}
	lifecycleRuntime := opts.Lifecycle
	if lifecycleRuntime == nil {
		// 默认空 lifecycle runtime：不注册任何 Job、不启动 goroutine、不创建文件。
		lifecycleRuntime = lifecycle.New(lifecycle.Options{
			Logger: logger,
			Clock:  lifecycle.RealClock{},
		})
	}
	cooldown := opts.Cooldown
	if cooldown == nil {
		cooldown = policy.NewCooldownTracker(policy.CooldownConfig{})
	}
	transportLayer := opts.Transport
	var ownedTransport io.Closer
	if transportLayer == nil {
		goTr := transport.NewGoTransport(transport.GoTransportOptions{
			SkipSSLVerify: configSkipSSLVerify(store),
		})
		transportLayer = goTr
		ownedTransport = goTr
	}
	snapshotCoord := opts.SnapshotCoordinator
	if snapshotCoord == nil {
		snapshotCoord = backup.NewSnapshotCoordinator()
	}
	registerLifecycleJobs(logger, lifecycleRuntime, append(
		lifecycleJobs(opts.LifecycleHooks, opts.LifecycleSchedule, opts.ProbeRefresher, opts.UsageRepo),
		opts.LifecycleJobs...,
	))
	proxyResolver := proxy.NewResolver(proxyRegistry, nil)
	tokenRefresher := wireTokenRefresher(opts, transportLayer, store, proxyResolver, accountPool, accountsRepo)
	imageService, wiredChannels, err := wireImageService(
		opts,
		transportLayer,
		tokenRefresher,
		store,
		registry,
		accountPool,
		proxyResolver,
		snapshotCoord,
		cooldown,
		circuit,
		budget,
		gallery,
		usageRepo,
		logsRepo,
		backendInfo,
		dataDir,
	)
	if err != nil {
		if ownedTransport != nil {
			_ = ownedTransport.Close()
		}
		return nil, err
	}
	probeRefresher := wireProbeRefresher(opts, transportLayer, store, proxyResolver, tokenRefresher, accountPool, accountsRepo)
	registerLifecycleJobs(logger, lifecycleRuntime, append(
		lifecycleJobs(opts.LifecycleHooks, opts.LifecycleSchedule, probeRefresher, usageRepo),
		opts.LifecycleJobs...,
	))
	apiServer := httpapi.NewServer(httpapi.Options{
		Config:           store,
		Logger:           logger,
		Calls:            calls,
		Storage:          reader,
		Channels:         registry,
		Accounts:         accountPool,
		Meter:            meter,
		Cooldown:         cooldown,
		Circuit:          circuit,
		Budget:           budget,
		Ledger:           ledger,
		Tasks:            taskManager,
		Runners:          opts.TaskRunners,
		TaskTerminalSink: opts.TaskTerminalSink,
		Media:            gallery,
		Proxy:            proxyRegistry,
		Sessions:         sessions,
		Keys:             keysRepo,
		AccountGroups:    accountGroups,
		AccountsRepo:     accountsRepo,
		GalleryTags:      galleryTags,
		LogsRepo:         logsRepo,
		LogsPath:         logsPath,
		UsageRepo:        usageRepo,
		ImageService:     imageService,
		WiredChannels:    wiredChannels,
		TokenRefresher:      tokenRefresher,
		ProbeRefresher:      probeRefresher,
		SnapshotCoordinator: snapshotCoord,
		BackupDir:           backupDir,
		DataDir:             dataDir,
		ConfigPath:          store.Path(),
		WebRoot:             opts.WebRoot,
		IPAccessPolicy:      opts.IPAccessPolicy,
		TrustedProxies:      opts.TrustedProxies,
	})
	return &App{
		Config:            store,
		Logger:            logger,
		Calls:             calls,
		Storage:           reader,
		Channels:          registry,
		Accounts:          accountPool,
		Tasks:             taskManager,
		TaskRunners:       opts.TaskRunners,
		TaskTerminalSink:  opts.TaskTerminalSink,
		Meter:             meter,
		Circuit:           circuit,
		Budget:            budget,
		Ledger:            ledger,
		Media:             gallery,
		Proxy:               proxyRegistry,
		SnapshotCoordinator: snapshotCoord,
		BackupDir:           backupDir,
		Sessions:          sessions,
		Keys:              keysRepo,
		AccountGroups:     accountGroups,
		AccountRepository: accountsRepo,
		GalleryTags:       galleryTags,
		LogsRepo:          logsRepo,
		UsageRepo:         usageRepo,
		ImageService:      imageService,
		WiredChannels:     wiredChannels,
		Cooldown:          cooldown,
		Transport:         transportLayer,
		TokenRefresher:    tokenRefresher,
		ProbeRefresher:    probeRefresher,
		Lifecycle:         lifecycleRuntime,
		apiServer:         apiServer,
		ownedTransport:    ownedTransport,
		Server: &http.Server{
			Addr:              listen,
			Handler:           apiServer.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		},
	}, nil
}

// configAndBackupAbsent 报告目标配置文件及其 .bak 恢复副本是否均不存在。
func configAndBackupAbsent(path string) bool {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if _, err := os.Lstat(path + ".bak"); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return true
}

// wireImageService 装配统一图片生成/编辑与幂等计量服务，并在启动期间执行 RecoverOnStartup：
//   - 显式注入 opts.ImageService 时直接复用并执行启动恢复；
//   - 当 Gallery 具备 Blobs 与 Catalog 时自动装配服务，确保 /v1/models、/v1/images/* 与 /api/diagnostics/images
//     共用同一份模型目录、接线表、账号池、代理解析、风控、用量与调用日志域。
func wireImageService(
	opts Options,
	transportLayer transport.Transport,
	tokenRefresher *accounts.TokenRefresher,
	store *config.Store,
	registry *channels.Registry,
	accountPool *accounts.Pool,
	proxyResolver *proxy.Resolver,
	snapshotCoord *backup.SnapshotCoordinator,
	cooldown *policy.CooldownTracker,
	circuit *policy.CircuitBreaker,
	budget *policy.RateBudget,
	gallery *media.Gallery,
	usageRepo usage.UsageRepository,
	logsRepo logs.LogRepository,
	backendInfo storage.BackendInfo,
	dataDir string,
) (*media.ImageService, map[string]bool, error) {
	wired := opts.WiredChannels
	if opts.ImageService != nil {
		if _, err := opts.ImageService.RecoverOnStartup(context.Background()); err != nil {
			return nil, nil, err
		}
		return opts.ImageService, wired, nil
	}
	providers := opts.ImageProviders
	if opts.ImageExecutor == nil && providers == nil {
		providers = defaultChannelImageProviders(transportLayer, store)
	}
	if opts.ImageExecutor == nil && wired == nil {
		wired = WiredChannelsFromProviders(providers)
	}
	if gallery == nil || gallery.Blobs == nil || gallery.Catalog == nil || accountPool == nil {
		return nil, wired, nil
	}

	executor := opts.ImageExecutor
	if executor == nil {
		executor = NewProviderMapExecutorWithRefresher(providers, tokenRefresher)
	}

	execStorePath := strings.TrimSpace(opts.ExecutionStorePath)
	if execStorePath == "" && storage.JSONCompatible(backendInfo.Type) && strings.TrimSpace(dataDir) != "" {
		execStorePath = filepath.Join(dataDir, "image_tasks.json")
	}

	var callAppender logs.CallAppender
	if appender, ok := logsRepo.(logs.CallAppender); ok {
		callAppender = appender
	}

	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionStorePath:  execStorePath,
		ResolveModel:        NewRegistryModelResolver(registry, store, wired),
		Executor:            executor,
		Pool:                accountPool,
		ProxyResolver:       proxyResolver,
		SnapshotCoordinator: snapshotCoord,
		Cooldown:            cooldown,
		Circuit:             circuit,
		Budget:              budget,
		Gallery:             *gallery,
		UsageRepo:           usageRepo,
		CallLogs:            callAppender,
		DailyLimitProvider: func() int {
			if store == nil {
				return 0
			}
			return store.ChatGPTAccountDailyLimit()
		},
	})
	if err != nil {
		return nil, nil, err
	}
	if _, err := svc.RecoverOnStartup(context.Background()); err != nil {
		return nil, nil, err
	}
	return svc, wired, nil
}

// wireTokenRefresher 装配已有账号单飞 OAuth/会话续期协调器（绝不触发注册或补号）。
func wireTokenRefresher(
	opts Options,
	transportLayer transport.Transport,
	store *config.Store,
	proxyResolver *proxy.Resolver,
	pool *accounts.Pool,
	durable accounts.AccountRepository,
) *accounts.TokenRefresher {
	if opts.TokenRefresher != nil {
		return opts.TokenRefresher
	}
	if pool == nil {
		return nil
	}
	var refreshStore accounts.AccountRefreshStore
	if durable != nil {
		if repo, ok := durable.(accounts.AccountRefreshStore); ok {
			refreshStore = repo
		}
	}
	return accounts.NewTokenRefresher(
		pool,
		refreshStore,
		defaultCredentialRefresherResolver(transportLayer, store, proxyResolver),
	)
}

// wireProbeRefresher 装配三渠道（ChatGPT / Vivify / igly）远端额度探活端口。
// 显式 ProbeRefresher 优先；否则采用 opts.ProbeFor 或默认的纯 Go 三渠道探活器（统一经过共享 proxy.Resolver）。
func wireProbeRefresher(
	opts Options,
	transportLayer transport.Transport,
	store *config.Store,
	proxyResolver *proxy.Resolver,
	tokenRefresher *accounts.TokenRefresher,
	pool *accounts.Pool,
	durable accounts.AccountRepository,
) *accounts.ProbeRefresher {
	if opts.ProbeRefresher != nil {
		return opts.ProbeRefresher
	}
	if pool == nil {
		return nil
	}
	probeFor := opts.ProbeFor
	if probeFor == nil {
		probeFor = defaultChannelProbeResolver(transportLayer, store, proxyResolver, tokenRefresher)
	}
	var probeRepo accounts.AccountProbeRepository
	if durable != nil {
		if repo, ok := durable.(accounts.AccountProbeRepository); ok {
			probeRepo = repo
		}
	}
	return &accounts.ProbeRefresher{
		Pool:     pool,
		Durable:  probeRepo,
		ProbeFor: probeFor,
	}
}

// openMediaGallery 从 data 目录装配媒体画廊核心：JSONCatalog 指向 image_index.json、
// JSONTagStore 指向 image_tags.json、LocalBlobStore 指向 data/images、缩略图缓存
// LocalBlobStore 指向 data/image_thumbnails（磁盘名 `<rel>.png`）。
// openMediaGallery 自身不创建子目录或文件：catalog/tags 仅在文件已存在时读取，本地
// blob 仅在 data/images 目录已存在且 image_storage 模式允许本地存储时挂载；缩略图缓存
// 仅在 data/image_thumbnails 已存在、且与原图 root 不重叠时挂载。
func openMediaGallery(store *config.Store, dataDir string) *media.Gallery {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		dir = "data"
	}
	gallery := &media.Gallery{}
	if catalog, err := media.OpenJSONCatalog(filepath.Join(dir, "image_index.json")); err == nil {
		gallery.Catalog = catalog
	}
	if tags, err := media.OpenJSONTagStore(filepath.Join(dir, "image_tags.json")); err == nil {
		gallery.Tags = tags
	}
	if useLocalImages(store) {
		imagesDir := filepath.Join(dir, "images")
		if info, err := os.Stat(imagesDir); err == nil && info.IsDir() {
			if blobs, err := media.NewLocalBlobStore(imagesDir); err == nil {
				gallery.Blobs = blobs
			}
		}
		// 缩略图缓存必须独立于原图 root：无本地原图 root 时视为 fail-closed 不挂载；
		// root 重叠或目录缺失时同样不挂载，避免公开 GET 读写错位。
		if gallery.Blobs != nil {
			thumbDir := filepath.Join(dir, "image_thumbnails")
			if info, err := os.Stat(thumbDir); err == nil && info.IsDir() {
				if thumbs, err := media.NewLocalBlobStore(thumbDir); err == nil {
					if !media.RootsOverlap(gallery.Blobs.Root(), thumbs.Root()) {
						gallery.Thumbnails = thumbs
					}
				}
			}
		}
	}
	return gallery
}

func samePathDir(a, b string) bool {
	left, err := canonicalDir(filepath.Dir(a))
	if err != nil {
		return false
	}
	right, err := canonicalDir(filepath.Dir(b))
	if err != nil {
		return false
	}
	return left == right
}

// canonicalDir 返回目录的绝对、去符号链接的规范路径。EvalSymlinks 解析既存的
// 符号链接/junction，使互为别名的两个目录能被识别为同一目录；Windows 下比较不区分
// 大小写。任一步骤失败（路径不存在、权限不足、不是目录）都返回错误，按 fail-closed 处理。
func canonicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	resolved = filepath.Clean(resolved)
	if filepath.Separator == '\\' {
		resolved = strings.ToLower(resolved)
	}
	return resolved, nil
}

// useLocalImages 决定本地 data/images 是否作为 blob 来源：image_storage 未启用或
// mode 为 local/both 时使用本地目录；mode=webdav 时本地 blob 置空。
func useLocalImages(store *config.Store) bool {
	if store == nil {
		return true
	}
	return store.ImageStorageMode() != "webdav"
}

func (a *App) Handler() http.Handler {
	if a == nil || a.Server == nil {
		return nil
	}
	return a.Server.Handler
}

// Close 幂等按 Q6 顺序排空并释放组合根资源：
// 先排空关闭异步调用日志队列，再关闭速率预算器与上游传输连接池，最后关闭 SQLStore 连接池，
// 并标记 closed 防止在途首装完成时回挂新连接造成池泄漏（W2）。
func (a *App) Close() error {
	if a == nil {
		return nil
	}
	var closeErr error
	a.closeOnce.Do(func() {
		a.runtimeMu.Lock()
		a.closed = true
		accountJobs := a.AccountJobs
		recoveryWorker := a.ImageRecovery
		syncWorker := a.MediaSync
		retentionRunner := a.MediaRetention
		remoteStorage := a.RemoteStorage
		sqlLogs := a.sqlLogs
		callRecords := a.CallRecords
		callStats := a.CallStats
		sqlStore := a.SQLStore
		ownedTr := a.ownedTransport
		budget := a.Budget
		a.runtimeMu.Unlock()

		if accountJobs != nil {
			_ = accountJobs.Close()
		}
		if recoveryWorker != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = recoveryWorker.Stop(drainCtx)
			cancel()
		}
		if syncWorker != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = syncWorker.Stop(drainCtx)
			cancel()
		}
		if retentionRunner != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = retentionRunner.Stop(drainCtx)
			cancel()
		}
		if closer, ok := remoteStorage.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
		if sqlLogs != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = sqlLogs.Close(drainCtx)
			cancel()
		}
		if callRecords != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = callRecords.Close(drainCtx)
			cancel()
		}
		if callStats != nil {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = callStats.Stop(drainCtx)
			cancel()
		}
		if budget != nil {
			budget.Close()
		}
		if ownedTr != nil {
			_ = ownedTr.Close()
		}
		if sqlStore != nil {
			closeErr = sqlStore.Close()
		}
	})
	return closeErr
}

func (a *App) Run(ctx context.Context) error {
	if a == nil || a.Server == nil {
		return errors.New("app is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	errCh := make(chan error, 1)
	go func() {
		appVer := "0.0.0"
		a.runtimeMu.RLock()
		if a.Config != nil {
			appVer = a.Config.Version()
		} else if a.setupMgr != nil && a.setupMgr.appVersion != "" {
			appVer = a.setupMgr.appVersion
		}
		a.runtimeMu.RUnlock()
		a.Logger.Info(map[string]any{
			"event":   "http_listen",
			"address": a.Server.Addr,
			"version": appVer,
		})
		err := a.Server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()
	// 启动可选的后台生命周期 runtime；默认空 runtime 不启动任何 goroutine。
	if a.Lifecycle != nil {
		a.Lifecycle.Start()
		if jobs := a.Lifecycle.Jobs(); len(jobs) > 0 {
			a.Logger.Info(map[string]any{
				"event": "lifecycle_started",
				"jobs":  jobs,
			})
		}
	}
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Server.Shutdown(shutdownCtx)
		if a.Lifecycle != nil {
			// bounded shutdown：停止调度新周期并等待在飞任务；超时只记录不阻塞退出。
			if err := a.Lifecycle.Shutdown(shutdownCtx); err != nil {
				a.Logger.Warning(map[string]any{
					"event":  "lifecycle_shutdown_bounded",
					"reason": err.Error(),
				})
			}
		}
		_ = a.Close()
		return <-errCh
	case err := <-errCh:
		// HTTP server 启动失败或主动退出：关闭后台 runtime 并释放数据库连接池，避免泄漏。
		if a.Lifecycle != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = a.Lifecycle.Shutdown(shutdownCtx)
		}
		_ = a.Close()
		return err
	}
}

func Run(opts Options) error {
	application, err := New(opts)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return application.Run(ctx)
}
