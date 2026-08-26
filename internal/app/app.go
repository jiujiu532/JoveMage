package app

import (
	"context"
	"errors"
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
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/solver"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
	"github.com/jiujiu532/jovemage/internal/version"
)

type Options struct {
	ConfigPath   string
	VersionPath  string
	Listen       string
	WebRoot      string
	DataDir      string
	Env          config.EnvLookup
	SolverHTTP   *http.Client
	Storage      storage.Reader
	Channels     *channels.Registry
	Accounts     *accounts.Pool
	Tasks        *tasks.Manager
	ChatProvider channels.ChatProvider
	Meter        channels.ChannelMeter
	Circuit      *policy.CircuitBreaker
	Budget       *policy.RateBudget
	Ledger       *usage.Ledger
	Media        *media.Gallery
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
	// AuthUsers 覆盖 Auth Users 写仓库；nil 时组合根在 JSON 后端自动装配。
	AuthUsers auth.AuthUsersRepository
	// AccountGroups / AccountRepository 必须成对注入；只注入一侧时组合根保持另一侧 nil，
	// 禁止再自动创建第二个 AccountsDomain 形成 generation/idempotency split-brain。
	AccountGroups accounts.AccountGroupRepository
	// AccountRepository 覆盖 Accounts 写仓库；nil 时组合根仅在两者均未注入且 JSON
	// 后端路径可证明同源时自动装配共享 domain。
	AccountRepository accounts.AccountRepository
}

type App struct {
	Config       *config.Store
	Logger       *observability.Logger
	Calls        *observability.CallRecorder
	Solver       *solver.Client
	Storage      storage.Reader
	Channels     *channels.Registry
	Accounts     *accounts.Pool
	Tasks        *tasks.Manager
	ChatProvider channels.ChatProvider
	Meter        channels.ChannelMeter
	Circuit      *policy.CircuitBreaker
	Budget       *policy.RateBudget
	Ledger       *usage.Ledger
	Media        *media.Gallery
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
	Server            *http.Server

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
		taskManager = tasks.NewManager()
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
	apiServer := httpapi.NewServer(httpapi.Options{
		Config:        store,
		Logger:        logger,
		Calls:         calls,
		Solver:        solverClient,
		Storage:       reader,
		Channels:      registry,
		ChatProvider:  chatProvider,
		Accounts:      accountPool,
		Meter:         meter,
		Circuit:       circuit,
		Budget:        budget,
		Ledger:        ledger,
		Tasks:         taskManager,
		Media:         gallery,
		Proxy:         proxyRegistry,
		Control:       controlManager,
		AuthUsers:     authUsers,
		AccountGroups: accountGroups,
		AccountsRepo:  accountsRepo,
		WebRoot:       opts.WebRoot,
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
func wireControlPlane(store *config.Store, logger *observability.Logger, opts Options) (*control.Manager, *control.Controller) {
	ctrl := opts.Control
	if ctrl == nil {
		ctrl = control.NewManager(control.DefaultDomains, configControlFlags{store: store})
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

// openMediaGallery 从 data 目录装配只读媒体核心：JSONCatalog 兼容旧 image_index.json、
// JSONTagStore 兼容 image_tags.json、LocalBlobStore 指向 data/images。
// 只读切片不写 data/ 任何文件：catalog/tags 仅在文件已存在时读取，本地 blob 仅在
// data/images 目录已存在且 image_storage 模式允许本地存储时挂载。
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
	}
	return gallery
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
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Server.Shutdown(shutdownCtx)
		if a.Budget != nil {
			a.Budget.Close()
		}
		return <-errCh
	case err := <-errCh:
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
