package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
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
	Circuit      *policy.CircuitBreaker
	Budget       *policy.RateBudget
	Ledger       *usage.Ledger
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
	Circuit      *policy.CircuitBreaker
	Budget       *policy.RateBudget
	Ledger       *usage.Ledger
	Server       *http.Server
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
	if reader == nil {
		reader, _ = storage.Open(storage.OpenOptions{DataDir: opts.DataDir, Env: opts.Env})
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
	chatProvider := opts.ChatProvider
	if chatProvider == nil {
		endpoint := store.CurlBridgeEndpoint()
		if endpoint != "" {
			if err := validateCurlBridgeEndpoint(endpoint, store.CurlBridgeToken()); err != nil {
				return nil, err
			}
			chatProvider = chatgpt.New(transport.NewHTTPBridge(transport.HTTPBridgeOptions{
				Endpoint:  endpoint,
				AuthToken: store.CurlBridgeToken(),
			}))
		}
	}
	handler := httpapi.NewWithOptions(httpapi.Options{
		Config:       store,
		Logger:       logger,
		Calls:        calls,
		Solver:       solverClient,
		Storage:      reader,
		Channels:     registry,
		ChatProvider: chatProvider,
		Accounts:     accountPool,
		Circuit:      circuit,
		Budget:       budget,
		Ledger:       ledger,
		WebRoot:      opts.WebRoot,
	})
	return &App{
		Config:       store,
		Logger:       logger,
		Calls:        calls,
		Solver:       solverClient,
		Storage:      reader,
		Channels:     registry,
		Accounts:     accountPool,
		Tasks:        taskManager,
		ChatProvider: chatProvider,
		Circuit:      circuit,
		Budget:       budget,
		Ledger:       ledger,
		Server: &http.Server{
			Addr:              listen,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
		},
	}, nil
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
