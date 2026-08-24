package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/solver"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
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
	handler := httpapi.NewWithOptions(httpapi.Options{
		Config:       store,
		Logger:       logger,
		Calls:        calls,
		Solver:       solverClient,
		Storage:      reader,
		Channels:     registry,
		ChatProvider: opts.ChatProvider,
		Accounts:     accountPool,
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
		ChatProvider: opts.ChatProvider,
		Server: &http.Server{
			Addr:              listen,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
		},
	}, nil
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
