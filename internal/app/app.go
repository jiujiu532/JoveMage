package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/lifecycle"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/search"
	"github.com/jiujiu532/jovemage/internal/solver"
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
	Env              config.EnvLookup
	SolverHTTP       *http.Client
	Storage          storage.Reader
	Channels         *channels.Registry
	Accounts         *accounts.Pool
	Tasks            *tasks.Manager
	TaskRunners      map[string]tasks.RunnerFunc
	ChatProvider     channels.ChatProvider
	Search           search.Provider
	TaskTerminalSink tasks.TerminalSink
	Meter            channels.ChannelMeter
	Circuit          *policy.CircuitBreaker
	Budget           *policy.RateBudget
	Ledger           *usage.Ledger
	Media            *media.Gallery
	// Proxy 是内存代理注册表；nil 时组合根从 config.json raw 装载唯一实例。
	// C2 读写 handler 与 selector/lease 共享同一 registry；本 slice 不实现写入。
	Proxy *proxy.GroupRegistry
	// Control 是 Phase C0 控制面 owner 管理器；nil 时组合根创建默认只读管理器。
	// 所有域默认 inactive/python + flag 关闭，保持既有只读与 Python 生产 owner 行为。
	Control *control.Manager
	// ControlAudit 是 owner 生命周期审计钩子；nil 时写运行时 info 日志。
	ControlAudit control.AuditFunc
	// OwnerDir 覆盖 owner 状态持久化目录；默认 <DataDir>/go_migrate/owners。
	// 为空时使用该默认目录；owner 状态文件仍仅在显式 Save 时写入。
	OwnerDir string
	// StopProof 覆盖跨进程停止证明提供者；nil 且组合根自建 Control 时安装
	// FileStopProof（目录见 StopProofDir）。注入 opts.Control 的调用方自行配置其
	// Manager 的停止证明，组合根不改动注入实例。
	StopProof control.StopProof
	// StopProofDir 覆盖停止证明 marker 目录；默认 <DataDir>/go_migrate/python_stopped
	//（DataDir 为空时为 data/go_migrate/python_stopped）。仅在组合根创建 Manager 时生效。
	StopProofDir string
	// ProcessLock 覆盖跨进程排他写锁提供者；nil 且组合根自建 Control 时安装
	// FileProcessLock（目录见 ProcessLockDir）。注入 opts.Control 的调用方自行配置其
	// Manager 的跨进程锁，组合根不改动注入实例。
	ProcessLock control.ProcessLock
	// ProcessLockDir 覆盖跨进程锁根目录；默认 <DataDir>/go_migrate/process_locks
	//（DataDir 为空时为 data/go_migrate/process_locks）。仅在组合根创建 Manager 时生效。
	ProcessLockDir string
	// TaskCheckpointPath 覆盖任务 checkpoint 持久化路径；非空时组合根创建带恢复的
	// tasks.Manager（Track B 最小可恢复闭环），默认不启用持久化。显式路径恢复失败时
	// New 直接返回错误，不得降级为可写内存 manager，以免覆盖损坏的 durable 文件。
	TaskCheckpointPath string
	// ImageProvider / ImageTaskCatalogPath / ImageTaskBlobRoot 是离线候选装配入口。
	// 三者必须一起显式提供才会创建 ImageTaskDomain；禁止从 DataDir 猜测 catalog 或
	// blob 路径，也不得默认装配 FakeImageProvider 或真实上游。
	ImageProvider        media.ImageProvider
	ImageTaskCatalogPath string
	ImageTaskBlobRoot    string
	// ProbeFor 是显式 quota probe 解析函数。非 nil 且 ProbeRefresher 未注入时，组合根
	// 用当前 AccountPool / AccountsRepository 装配本地 ProbeRefresher；不得连接真实上游。
	ProbeFor func(accounts.AccountSnapshot) (channels.QuotaProbe, bool)
	// LeaseTTL 覆盖各域 owner 写权租约有效时长；<=0 时回退 go_migrate.lease_ttl_seconds
	// 配置 / control.DefaultLeaseTTL。仅在组合根创建 Manager 时生效。
	LeaseTTL time.Duration
	// AuthUsers 覆盖 Auth Users 写仓库；nil 时组合根在 JSON 后端自动装配。
	AuthUsers auth.AuthUsersRepository
	// AccountGroups / AccountRepository 必须成对注入；只注入一侧时组合根保持另一侧 nil，
	// 禁止再自动创建第二个 AccountsDomain 形成 generation/idempotency split-brain。
	AccountGroups accounts.AccountGroupRepository
	// AccountRepository 覆盖 Accounts 写仓库；nil 时组合根仅在两者均未注入且 JSON
	// 后端路径可证明同源时自动装配共享 domain。
	AccountRepository accounts.AccountRepository
	// GalleryTags 覆盖 Gallery tags 写端口；nil 时组合根仅在 Media 暴露同源
	// JSONCatalog/JSONTagStore 路径时自动装配，禁止从 DataDir 猜 writer path。
	GalleryTags media.GalleryTagRepository
	// LogsRepo 覆盖 C5b Logs 管理删除写端口；nil 时组合根按 logs.jsonl 派生路径
	// 自动装配 LogsDomain（只读 reader 与写域同源）。
	LogsRepo logs.LogRepository
	// UsageRepo 覆盖 C5c Usage 管理写/查询端口；nil 时组合根仅在 JSON 后端 reader
	// 明确暴露 channel_usage_path 时自动装配 UsageDomain（禁止从 DataDir 猜 writer
	// path，否则读写会静默分叉）。非 JSON 后端保持 nil，写路由 fail-closed 503。
	UsageRepo usage.UsageRepository
	// ImageTasks 覆盖 Track B 图片任务写/查端口；nil 时组合根不自动装配，保持
	// Python owner 与 flag-off 行为（/api/image-tasks* 返回 503）。调用方注入的
	// 实现仍须内部应用 DomainImageTasks owner gate，组合根不改动注入实例。
	ImageTasks media.ImageTaskRepository
	// ProbeRefresher 覆盖 Track A quota/freshness/probe 写端口；nil 时组合根不自动装配，
	// 保持 Python owner 与 flag-off 行为（/api/accounts/probe 返回 503）。
	ProbeRefresher *accounts.ProbeRefresher
	// Lifecycle 是可选的后台生命周期 runtime；nil 时组合根创建空 runtime（不注册任何
	// Job、不启动任何 goroutine、不创建文件/不触网）。默认保持 Python owner 与
	// flag-off 行为，后台 scheduler/worker 仍由 Python 负责。
	Lifecycle *lifecycle.Runtime
	// LifecycleHooks 是显式注入的后台职责适配器。只有对应 Hook 非 nil 且其
	// Schedule interval > 0 或 RunOnStart=true 时才注册；Hook 自身必须完成 owner gate、
	// 单 writer 与脱敏。QuotaRefresh 为空但显式设置周期且 ProbeRefresher 非 nil 时，
	// 组合根会安装本地 probe Plan→WithWrite→Commit 适配器。
	LifecycleHooks    lifecycle.Hooks
	LifecycleSchedule lifecycle.Schedule
	// LifecycleJobs 是预注册到组合根生命周期 runtime 的后台任务；仅当调用方显式提供时
	// 才在 App.Run 启动并在 ctx 取消时 bounded shutdown。每个 Job.Run 的调用方负责自身
	// owner gate（如经 control.Manager.WithWrite 包裹写入）与脱敏；默认不注册任何任务。
	LifecycleJobs []lifecycle.Job
}

type App struct {
	Config           *config.Store
	Logger           *observability.Logger
	Calls            *observability.CallRecorder
	Solver           *solver.Client
	Storage          storage.Reader
	Channels         *channels.Registry
	Accounts         *accounts.Pool
	Tasks            *tasks.Manager
	TaskRunners      map[string]tasks.RunnerFunc
	ChatProvider     channels.ChatProvider
	Search           search.Provider
	TaskTerminalSink tasks.TerminalSink
	Meter            channels.ChannelMeter
	Circuit          *policy.CircuitBreaker
	Budget           *policy.RateBudget
	Ledger           *usage.Ledger
	Media            *media.Gallery
	// Proxy 是组合根装载/注入的代理注册表；HTTP server 持有同一实例。
	Proxy *proxy.GroupRegistry
	// Control 是 Phase C0 控制面 owner 管理器；OwnerController 是内部/运维控制器，
	// 不面向普通用户，HTTP server 不暴露 owner 管理 API。
	Control         *control.Manager
	OwnerController *control.Controller
	// AuthUsers 是组合根装配的 Auth Users 写仓库；非 JSON 后端为 nil。
	AuthUsers auth.AuthUsersRepository
	// AccountGroups 是组合根装配的 Account Groups 写仓库；非 JSON 后端为 nil。
	AccountGroups accounts.AccountGroupRepository
	// AccountRepository 是组合根装配的 Accounts 写仓库；非 JSON 后端为 nil。
	AccountRepository accounts.AccountRepository
	// GalleryTags 是组合根装配的 C4 tags 写域；nil 时 Gallery 写路由 fail-closed。
	GalleryTags media.GalleryTagRepository
	// LogsRepo 是组合根装配的 C5b Logs 管理删除写域；nil 时 /api/logs/delete 返回 503。
	LogsRepo logs.LogRepository
	// UsageRepo 是组合根装配的 C5c Usage 管理写/查询域；nil 时
	// /api/usage/append 与 /api/usage/retention 返回 503。
	UsageRepo usage.UsageRepository
	// ImageTasks 是组合根注入的 Track B 图片任务写/查端口；默认 nil（不接管）。
	ImageTasks media.ImageTaskRepository
	// ProbeRefresher 是组合根注入的 Track A quota/freshness/probe 写端口；默认 nil（不接管）。
	ProbeRefresher *accounts.ProbeRefresher
	// StopProof 是组合根安装的跨进程停止证明提供者（生产路径为 *control.FileStopProof；
	// 注入 opts.Control 时为调用方配置的提供者，可为 nil）。
	StopProof control.StopProof
	// ProcessLock 是组合根安装的跨进程排他写锁提供者（生产路径为
	// *control.FileProcessLock；注入 opts.Control 时为调用方配置的提供者，可为 nil）。
	ProcessLock control.ProcessLock
	// Lifecycle 是组合根装配/注入的后台生命周期 runtime；默认空 runtime 不启动任何
	// goroutine。App.Run 在 ctx 取消时对其实施 bounded shutdown。
	Lifecycle *lifecycle.Runtime
	Server    *http.Server

	// apiServer 是组合根创建的 httpapi.Server，持有同一 Control 实例。
	apiServer *httpapi.Server
}

func New(opts Options) (*App, error) {
	store, err := config.Load(config.LoadOptions{
		Path:        opts.ConfigPath,
		VersionPath: version.Resolve(opts.VersionPath),
		Env:         opts.Env,
	})
	if err != nil {
		return nil, err
	}
	logger := observability.NewLogger(store.LogLevels())
	calls := observability.NewCallRecorder()
	solverClient := solver.NewClient(opts.SolverHTTP)
	listen := opts.Listen
	if listen == "" {
		listen = store.ListenAddress()
	}
	registry := opts.Channels
	if registry == nil {
		registry = channels.Default()
	}
	reader := opts.Storage
	backendInfo := storage.BackendInfo{Type: storage.BackendJSON, OK: true, Status: "healthy"}
	if reader == nil {
		reader, backendInfo = storage.Open(storage.OpenOptions{DataDir: opts.DataDir, Env: opts.Env})
	} else {
		backendInfo = reader.Backend()
	}
	gallery := opts.Media
	if gallery == nil {
		gallery = openMediaGallery(store, opts.DataDir)
	}
	proxyRegistry := opts.Proxy
	if proxyRegistry == nil {
		// C2-0：从 config.json raw 装载唯一 GroupRegistry（proxy_profiles /
		// proxy_groups / account_groups / proxy / fallback_proxy / proxy_runtime）。
		// 纯内存只读，不写 data/config、不建目录、不触网。
		proxyRegistry = proxy.LoadGroupRegistry(store.Raw())
	}
	accountPool := opts.Accounts
	if accountPool == nil {
		accountPool = accounts.NewPoolFromRaw(reader.LoadAccounts(), accounts.PoolConfig{})
	}
	taskManager := opts.Tasks
	if taskManager == nil {
		// Track B：可选的任务 checkpoint 持久化/恢复。只在组合根显式传入路径时启用；
		// 默认启动不创建任务 checkpoint 文件，也不改变既有内存行为。显式路径恢复失败
		// 必须 fail-closed：拒绝启动，不得降级为可写内存 manager（否则后续 Persist
		// 可能覆盖损坏的 durable 文件）。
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
	chatProvider := opts.ChatProvider
	if chatProvider == nil {
		endpoint := store.CurlBridgeEndpoint()
		if endpoint != "" {
			if err := validateCurlBridgeEndpoint(endpoint, store.CurlBridgeToken()); err != nil {
				return nil, err
			}
			chatProvider = chatgpt.New(transport.NewHTTPBridge(transport.HTTPBridgeOptions{
				Endpoint:       endpoint,
				AuthToken:      store.CurlBridgeToken(),
				AllowedTargets: chatgpt.AllowedUpstreamHosts(),
			}))
		}
	}
	controlManager, controller := wireControlPlane(store, logger, opts)
	authUsers := opts.AuthUsers
	if authUsers == nil && storage.JSONCompatible(backendInfo.Type) {
		// C3a-0：只在 reader 明确暴露 auth_keys.json 实际路径时装配写仓库。
		// 外部注入 Storage 时不得从 opts.DataDir 猜 writer 路径，否则读写会静默分叉。
		authKeysPath, _ := backendInfo.Details["auth_keys_path"].(string)
		authKeysPath = strings.TrimSpace(authKeysPath)
		if authKeysPath != "" {
			writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: authKeysPath})
			authUsers = auth.NewAuthUserRepository(writer, reader, authKeysPath, registry, store.AuthKey)
		}
	}
	accountGroups := opts.AccountGroups
	accountsRepo := opts.AccountRepository
	if storage.JSONCompatible(backendInfo.Type) {
		// C3b-0/C3c-0：只在 reader 明确暴露 accounts.json 实际路径时装配写仓库；
		// 与 C3a 同源——注入同一个 config.Store / proxy registry / account pool，
		// 写后原地刷新。C3b 与 C3c 共享唯一 AccountsDomain（transaction mutex /
		// generation / idempotency / unavailable 状态）。外部注入 Storage 时不得从
		// opts.DataDir 猜 writer 路径，否则读写会静默分叉。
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
		// C4：只在 Gallery 自身暴露同源 JSON reader path 时装配唯一写域；外部注入
		// Memory/WebDAV/自定义 reader 时不得从 opts.DataDir 猜测 image_tags.json。
		catalog, catalogOK := gallery.Catalog.(*media.JSONCatalog)
		tags, tagsOK := gallery.Tags.(*media.JSONTagStore)
		if catalogOK && tagsOK && strings.TrimSpace(tags.Path()) != "" &&
			strings.TrimSpace(catalog.Path()) != "" && samePathDir(catalog.Path(), tags.Path()) {
			domain := media.NewGalleryDomain(controlManager, tags.Path(), catalog)
			domain.SetReadTagStore(tags)
			// C4 审计：只投影脱敏标量（actor/trace/request、opaque fingerprint、
			// snapshot checksum、generation/count/degraded/result），不写 raw rel/tag、
			// 绝对路径、请求体或 credential。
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
	logsPath := filepath.Join(strings.TrimSpace(opts.DataDir), "logs.jsonl")
	if strings.TrimSpace(opts.DataDir) == "" {
		logsPath = filepath.Join("data", "logs.jsonl")
	}
	logsRepo := opts.LogsRepo
	if logsRepo == nil {
		// C5b：logs.jsonl 不是 storage backend 文件，而是 data/ 下的 Python
		// LogService 输出；写域与只读 reader 使用同一个派生路径。组合根始终装配
		// LogsDomain（control 恒非 nil），删除仍受 DomainLogs owner+flag 双门控，
		// 默认 inactive/python + flag 关闭保持只读。
		domain := logs.NewLogsDomain(controlManager, logsPath)
		// C5b 审计：只投影脱敏标量（actor/trace/request、opaque fingerprint、
		// snapshot checksum、generation/count/degraded/result），不写 raw ids、绝对
		// 路径、请求体或 credential。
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
		// C5c：只在 reader 明确暴露 channel_usage.json 实际路径时装配写域；外部注入
		// Storage 时不得从 opts.DataDir 猜 writer 路径，否则读写会静默分叉。非 JSON
		// 后端（sqlite/postgres/git/memory 等）保持 nil，写路由 fail-closed 503。
		usagePath, _ := backendInfo.Details["channel_usage_path"].(string)
		usagePath = strings.TrimSpace(usagePath)
		if usagePath != "" {
			domain := usage.NewUsageDomain(controlManager, usagePath)
			// C5c 审计：只投影脱敏标量（actor/trace/request、opaque fingerprint、
			// snapshot checksum、generation/count/degraded/result），不写 raw item、
			// 绝对路径、请求体或 credential。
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
	imageTasks, err := wireImageTasks(opts, gallery, controlManager, taskManager)
	if err != nil {
		return nil, err
	}
	probeRefresher := wireProbeRefresher(opts, accountPool, accountsRepo)
	registerLifecycleJobs(logger, lifecycleRuntime, append(
		lifecycleJobs(opts.LifecycleHooks, opts.LifecycleSchedule, probeRefresher, controlManager, usageRepo),
		opts.LifecycleJobs...,
	))
	apiServer := httpapi.NewServer(httpapi.Options{
		Config:           store,
		Logger:           logger,
		Calls:            calls,
		Solver:           solverClient,
		Storage:          reader,
		Channels:         registry,
		ChatProvider:     chatProvider,
		Accounts:         accountPool,
		Meter:            meter,
		Circuit:          circuit,
		Budget:           budget,
		Ledger:           ledger,
		Tasks:            taskManager,
		Runners:          opts.TaskRunners,
		Search:           opts.Search,
		TaskTerminalSink: opts.TaskTerminalSink,
		Media:            gallery,
		Proxy:            proxyRegistry,
		Control:          controlManager,
		AuthUsers:        authUsers,
		AccountGroups:    accountGroups,
		AccountsRepo:     accountsRepo,
		GalleryTags:      galleryTags,
		LogsRepo:         logsRepo,
		LogsPath:         logsPath,
		UsageRepo:        usageRepo,
		ImageTasks:       imageTasks,
		ProbeRefresher:   probeRefresher,
		WebRoot:          opts.WebRoot,
	})
	return &App{
		Config:            store,
		Logger:            logger,
		Calls:             calls,
		Solver:            solverClient,
		Storage:           reader,
		Channels:          registry,
		Accounts:          accountPool,
		Tasks:             taskManager,
		TaskRunners:       opts.TaskRunners,
		Search:            opts.Search,
		TaskTerminalSink:  opts.TaskTerminalSink,
		ChatProvider:      chatProvider,
		Meter:             meter,
		Circuit:           circuit,
		Budget:            budget,
		Ledger:            ledger,
		Media:             gallery,
		Proxy:             proxyRegistry,
		Control:           controlManager,
		AuthUsers:         authUsers,
		AccountGroups:     accountGroups,
		AccountRepository: accountsRepo,
		GalleryTags:       galleryTags,
		LogsRepo:          logsRepo,
		UsageRepo:         usageRepo,
		ImageTasks:        imageTasks,
		ProbeRefresher:    probeRefresher,
		StopProof:         controlManager.StopProof(),
		ProcessLock:       controlManager.ProcessLock(),
		Lifecycle:         lifecycleRuntime,
		OwnerController:   controller,
		apiServer:         apiServer,
		Server: &http.Server{
			Addr:              listen,
			Handler:           apiServer.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		},
	}, nil
}

// wireControlPlane 装配 Phase C0 控制面：创建唯一 control.Manager（含全部域的
// WriterOwner 与 feature flag），加载 owner 状态持久化目录（坏状态 fail-closed，
// 该域留在 inactive 并记录 degraded），并返回审计钩子已接线的内部控制器。
// 默认所有域 inactive/python + flag 关闭，不改变只读与 Python 生产 owner 行为。
//
// C6.1：组合根自建 Control 时同时安装跨进程停止证明提供者（opts.StopProof 或
// 默认 FileStopProof），使 CanWrite/WithWrite 成为 owner + flag + 停止证明 +
// 写权租约四道门。Python 停机钩子（后续 C6）在 Python 为某域停机后写入
// <stop-proof-dir>/<domain>.json；缺失/损坏/过期时 Go 写入一律 fail-closed，
// 避免与仍运行的 Python 双写。注入 opts.Control 的调用方自行配置停止证明。
func wireControlPlane(store *config.Store, logger *observability.Logger, opts Options) (*control.Manager, *control.Controller) {
	ctrl := opts.Control
	if ctrl == nil {
		ctrl = control.NewManager(control.DefaultDomains, configControlFlags{store: store})
		// 写权租约 TTL：CLI（opts.LeaseTTL）> go_migrate.lease_ttl_seconds 配置 > 默认。
		// 未配置时保持 control.DefaultLeaseTTL；flag-off / Python owner 行为不变。
		if opts.LeaseTTL > 0 {
			ctrl.SetLeaseTTL(opts.LeaseTTL)
		} else if ttl := store.GoLeaseTTLSeconds(); ttl > 0 {
			ctrl.SetLeaseTTL(time.Duration(ttl) * time.Second)
		}
		ownerDir := strings.TrimSpace(opts.OwnerDir)
		if ownerDir == "" {
			ownerDir = strings.TrimSpace(opts.DataDir)
			if ownerDir != "" {
				ownerDir = filepath.Join(ownerDir, "go_migrate", "owners")
			}
		}
		if ownerDir != "" {
			ctrl.SetDir(ownerDir)
			if err := ctrl.LoadDir(ownerDir); err != nil {
				logger.Warning(map[string]any{
					"event":  "control_owner_load_degraded",
					"dir":    ownerDir,
					"reason": err.Error(),
				})
			}
		}
		stopProof := opts.StopProof
		if stopProof == nil {
			stopProofDir := strings.TrimSpace(opts.StopProofDir)
			if stopProofDir == "" {
				base := strings.TrimSpace(opts.DataDir)
				if base == "" {
					base = "data"
				}
				stopProofDir = filepath.Join(base, "go_migrate", "python_stopped")
			}
			stopProof = control.NewFileStopProof(stopProofDir)
		}
		ctrl.SetStopProof(stopProof)
		// C6 跨进程排他写锁：生产组合根安装 FileProcessLock（目录默认
		// <DataDir>/go_migrate/process_locks）。锁目录只在写 gate 预检通过后由
		// WithWrite 按域创建/清理；默认只读启动不创建任何目录。注入 opts.Control 的
		// 调用方自行配置跨进程锁，组合根不改动注入实例。
		procLock := opts.ProcessLock
		if procLock == nil {
			procLockDir := strings.TrimSpace(opts.ProcessLockDir)
			if procLockDir == "" {
				base := strings.TrimSpace(opts.DataDir)
				if base == "" {
					base = "data"
				}
				procLockDir = filepath.Join(base, "go_migrate", "process_locks")
			}
			procLock = control.NewFileProcessLock(procLockDir)
		}
		ctrl.SetProcessLock(procLock)
	}
	audit := opts.ControlAudit
	if audit == nil {
		audit = func(ev control.AuditEvent) {
			logger.Info(map[string]any{
				"event":             ev.Event,
				"domain":            ev.Domain,
				"action":            ev.Action,
				"actor":             ev.Actor,
				"state":             ev.State,
				"owner":             ev.Owner,
				"generation":        ev.Generation,
				"snapshot_id":       ev.SnapshotID,
				"rollback_deadline": ev.RollbackDeadline,
				"result":            ev.Result,
				"error":             ev.Error,
			})
		}
	}
	return ctrl, control.NewController(ctrl, audit)
}

// configControlFlags 把 config.Store 的 go_migrate.<domain>.enabled 解析为
// control.FlagProvider；未配置的域默认关闭。
type configControlFlags struct {
	store *config.Store
}

func (f configControlFlags) DomainEnabled(domain string) bool {
	if f.store == nil {
		return false
	}
	return f.store.GoWriteEnabled(domain)
}

// wireImageTasks 装配离线候选图片任务域。默认保持 nil（Python owner / flag-off）。
// 显式注入 ImageTasks 优先；否则仅当 ImageProvider、catalog path 与 blob root 三者都
// 显式提供时才创建 ImageTaskDomain。禁止从 DataDir 或已挂载 Gallery 猜测 writer path。
func wireImageTasks(opts Options, gallery *media.Gallery, ctrl *control.Manager, taskManager *tasks.Manager) (media.ImageTaskRepository, error) {
	if opts.ImageTasks != nil {
		return opts.ImageTasks, nil
	}
	provider := opts.ImageProvider
	catalogPath := strings.TrimSpace(opts.ImageTaskCatalogPath)
	blobRoot := strings.TrimSpace(opts.ImageTaskBlobRoot)
	if provider == nil && catalogPath == "" && blobRoot == "" {
		return nil, nil
	}
	if provider == nil || catalogPath == "" || blobRoot == "" {
		return nil, errors.New("image tasks candidate requires explicit ImageProvider, ImageTaskCatalogPath and ImageTaskBlobRoot")
	}
	catalog, catalogOK := galleryCatalog(gallery)
	if catalogOK {
		if !samePath(catalog.Path(), catalogPath) {
			return nil, errors.New("image tasks catalog path must match the assembled gallery catalog")
		}
	} else {
		opened, err := media.OpenJSONCatalog(catalogPath)
		if err != nil {
			return nil, fmt.Errorf("image tasks catalog: %w", err)
		}
		catalog = opened
	}
	var blobs media.BlobStore
	if gallery != nil && gallery.Blobs != nil {
		existing, ok := gallery.Blobs.(*media.LocalBlobStore)
		if !ok {
			return nil, errors.New("image tasks blob root requires a local gallery blob store")
		}
		if !samePath(existing.Root(), blobRoot) {
			return nil, errors.New("image tasks blob root must match the assembled gallery blob store")
		}
		blobs = existing
	} else {
		created, err := media.NewLocalBlobStore(blobRoot)
		if err != nil {
			return nil, fmt.Errorf("image tasks blob root: %w", err)
		}
		blobs = created
	}
	return media.NewImageTaskDomain(ctrl, taskManager, provider, blobs, catalog), nil
}

func galleryCatalog(gallery *media.Gallery) (*media.JSONCatalog, bool) {
	if gallery == nil {
		return nil, false
	}
	catalog, ok := gallery.Catalog.(*media.JSONCatalog)
	if !ok || catalog == nil || strings.TrimSpace(catalog.Path()) == "" {
		return nil, false
	}
	return catalog, true
}

func samePath(a, b string) bool {
	left, err := resolvePath(a)
	if err != nil {
		return false
	}
	right, err := resolvePath(b)
	if err != nil {
		return false
	}
	return left == right
}

func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		resolved = abs
	} else {
		resolved, err = filepath.Abs(resolved)
		if err != nil {
			return "", err
		}
		resolved = filepath.Clean(resolved)
	}
	if filepath.Separator == '\\' {
		resolved = strings.ToLower(resolved)
	}
	return resolved, nil
}

// wireProbeRefresher 装配离线候选探活端口。显式 ProbeRefresher 优先；否则仅当调用方
// 注入 ProbeFor 时用当前号池与可选 durable accounts repo 创建本地 refresher。默认 nil，
// 不连接真实上游，也不从 DataDir 猜测账号路径。
func wireProbeRefresher(opts Options, pool *accounts.Pool, durable accounts.AccountRepository) *accounts.ProbeRefresher {
	if opts.ProbeRefresher != nil {
		return opts.ProbeRefresher
	}
	if opts.ProbeFor == nil || pool == nil {
		return nil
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
		ProbeFor: opts.ProbeFor,
	}
}

// openMediaGallery 从 data 目录装配只读媒体核心：JSONCatalog 兼容旧 image_index.json、
// JSONTagStore 兼容 image_tags.json、LocalBlobStore 指向 data/images、缩略图缓存
// LocalBlobStore 指向 data/image_thumbnails（磁盘名 `<rel>.png`）。
// 只读切片不写 data/ 任何文件：catalog/tags 仅在文件已存在时读取，本地 blob 仅在
// data/images 目录已存在且 image_storage 模式允许本地存储时挂载；缩略图缓存仅在
// data/image_thumbnails 已存在、且与原图 root 不重叠时挂载。任何 root 缺失、模式为
// webdav 或 root 来源重叠都保持未挂载（公开静态请求 fail-safe 404），不创建目录。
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
				// NewLocalBlobStore 会把既存的符号链接/junction 解析到规范 root。
				// 必须比较两个规范 root，不能拿原图 root 与未解析的 thumbDir
				// 文本路径比较，否则 junction 指向 images 子目录时会绕过重叠拒绝。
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
// 符号链接/junction，使互为别名（例如 `data` 是指向真实目录的 junction）的两个
// 目录能被识别为同一目录；Windows 下比较不区分大小写。任一步骤失败（路径不存在、
// 权限不足、不是目录）都返回错误，调用方按 fail-closed 处理（视为不同目录）。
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

// useLocalImages 决定本地 data/images 是否作为只读 blob 来源：image_storage 未启用或
// mode 为 local/both 时使用本地目录；mode=webdav 时媒体文件仅存在于 WebDAV
// （本只读切片不接 WebDAV client），本地 blob 置空。
func useLocalImages(store *config.Store) bool {
	if store == nil {
		return true
	}
	return store.ImageStorageMode() != "webdav"
}

func validateCurlBridgeEndpoint(endpoint, token string) error {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("curl_cffi bridge endpoint must use http or https")
	}
	host := strings.ToLower(parsed.Hostname())
	loopback := host == "localhost"
	if ip := net.ParseIP(host); ip != nil {
		loopback = ip.IsLoopback()
	}
	if !loopback && parsed.Scheme != "https" {
		return errors.New("remote curl_cffi bridge endpoint must use https")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("curl_cffi bridge endpoint requires an authentication token")
	}
	return nil
}

func (a *App) Handler() http.Handler {
	if a == nil || a.Server == nil {
		return nil
	}
	return a.Server.Handler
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
		a.Logger.Info(map[string]any{
			"event":   "http_listen",
			"address": a.Server.Addr,
			"version": a.Config.Version(),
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
		if a.Budget != nil {
			a.Budget.Close()
		}
		return <-errCh
	case err := <-errCh:
		// HTTP server 启动失败或主动退出：关闭后台 runtime，避免 goroutine 泄漏。
		if a.Lifecycle != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = a.Lifecycle.Shutdown(shutdownCtx)
		}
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
