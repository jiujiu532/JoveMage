package app

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/lifecycle"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// TestNewDefaultLifecycleEmptyNoSideEffects 验证默认组合根装配空 lifecycle runtime：
// 不注册任何 Job，Start/Shutdown 无副作用，也不创建 data 目录/文件。
func TestNewDefaultLifecycleEmptyNoSideEffects(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Lifecycle == nil {
		t.Fatal("composition root must wire a lifecycle runtime")
	}
	if jobs := application.Lifecycle.Jobs(); len(jobs) != 0 {
		t.Fatalf("default lifecycle jobs = %v, want none", jobs)
	}
	// 空 runtime Start/Shutdown 不启动 goroutine、不创建文件。
	application.Lifecycle.Start()
	if err := application.Lifecycle.Shutdown(context.Background()); err != nil {
		t.Fatalf("default lifecycle shutdown = %v", err)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("default startup created data dir entries: %v", entries)
	}
}

// TestNewLifecycleJobsRegisteredFromOptions 验证调用方注入的 LifecycleJobs 被注册到
// 组合根 runtime，且 App 与注入 runtime 为同一实例。
func TestNewLifecycleJobsRegisteredFromOptions(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	rt := lifecycle.New(lifecycle.Options{Clock: lifecycle.RealClock{}})
	if err := rt.Add(lifecycle.Job{
		Name: "fake-retention",
		Run:  func(context.Context, time.Time) error { return nil },
	}); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Lifecycle:  rt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Lifecycle != rt {
		t.Fatal("injected lifecycle runtime was replaced")
	}
	if jobs := application.Lifecycle.Jobs(); len(jobs) != 1 || jobs[0] != "fake-retention" {
		t.Fatalf("lifecycle jobs = %v", jobs)
	}
}

// TestAppRunStartsAndDrainsLifecycle 端到端验证 App.Run 启动注入的 lifecycle runtime、
// 按周期运行 fake provider，并在 ctx 取消后完成 bounded shutdown（任务停止增长）。
func TestAppRunStartsAndDrainsLifecycle(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	rt := lifecycle.New(lifecycle.Options{Clock: lifecycle.RealClock{}})
	var mu sync.Mutex
	runs := 0
	if err := rt.Add(lifecycle.Job{
		Name:     "fake-provider",
		Interval: 5 * time.Millisecond,
		Run: func(context.Context, time.Time) error {
			mu.Lock()
			runs++
			mu.Unlock()
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Lifecycle:  rt,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()

	waitForAppLifecycle(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs >= 3
	})
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("App.Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("App.Run did not return after cancel")
	}
	// Shutdown 完成后任务不再增长。
	mu.Lock()
	afterShutdown := runs
	mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	final := runs
	mu.Unlock()
	if final != afterShutdown {
		t.Fatalf("lifecycle kept running after App.Run returned: %d -> %d", afterShutdown, final)
	}
}

// TestNewLifecycleJobsOptionPreloadsRuntime 验证 Options.LifecycleJobs 被组合根自动
// 注册到自建 runtime（未注入 Lifecycle 时）。
func TestNewLifecycleJobsOptionPreloadsRuntime(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		LifecycleJobs: []lifecycle.Job{
			{Name: "opt-in-job", Run: func(context.Context, time.Time) error { return nil }},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Lifecycle == nil {
		t.Fatal("lifecycle runtime must be wired")
	}
	jobs := application.Lifecycle.Jobs()
	if len(jobs) != 1 || jobs[0] != "opt-in-job" {
		t.Fatalf("preloaded lifecycle jobs = %v", jobs)
	}
}

func TestNewLifecycleHooksRegisterOnlyWhenScheduled(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	hook := func(context.Context, time.Time) error { return nil }
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		LifecycleHooks: lifecycle.Hooks{
			Cleanup: hook,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if jobs := application.Lifecycle.Jobs(); len(jobs) != 0 {
		t.Fatalf("unscheduled hooks registered jobs = %v", jobs)
	}

	application, err = New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		LifecycleHooks: lifecycle.Hooks{
			Cleanup: hook,
		},
		LifecycleSchedule: lifecycle.Schedule{CleanupInterval: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	if jobs := application.Lifecycle.Jobs(); len(jobs) != 1 || jobs[0] != "cleanup" {
		t.Fatalf("scheduled hooks registered jobs = %v", jobs)
	}
}

func TestLifecycleRetentionAdapterUsesRepositoryGateOnly(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	repo := &lifecycleUsageRepo{}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		UsageRepo:  repo,
		LifecycleSchedule: lifecycle.Schedule{
			RetentionInterval: time.Minute,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if jobs := application.Lifecycle.Jobs(); len(jobs) != 1 || jobs[0] != "retention" {
		t.Fatalf("lifecycle jobs = %v, want retention", jobs)
	}
	if err := lifecycleJobs(lifecycle.Hooks{}, applicationLifecycleSchedule(time.Minute), nil, nil, repo)[0].Run(context.Background(), time.Now()); err != nil {
		t.Fatalf("retention hook = %v", err)
	}
	if repo.retentionCalls != 1 || repo.retentionDays != 0 || repo.actor.ID != "go-lifecycle" {
		t.Fatalf("retention invocation = calls:%d days:%d actor:%#v", repo.retentionCalls, repo.retentionDays, repo.actor)
	}
}

func TestLifecycleCustomRetentionHookOverridesBuiltin(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	repo := &lifecycleUsageRepo{}
	var customCalls atomic.Int32
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		UsageRepo:  repo,
		LifecycleHooks: lifecycle.Hooks{
			Retention: func(context.Context, time.Time) error {
				customCalls.Add(1)
				return nil
			},
		},
		LifecycleSchedule: lifecycle.Schedule{RunOnStart: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	application.Lifecycle.Start()
	waitForAppLifecycle(t, func() bool { return customCalls.Load() == 1 })
	if err := application.Lifecycle.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repo.retentionCalls != 0 {
		t.Fatalf("builtin retention was not overridden: %d calls", repo.retentionCalls)
	}
}

func TestLifecycleQuotaAdapterPlansOutsideOwnerGate(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	pool := accounts.NewPoolFromRaw([]map[string]any{{
		"access_token": "fake-account-token",
		"email":        "user@example.test",
		"status":       "正常",
		"source_type":  "chatgpt",
	}}, accounts.PoolConfig{})
	enteredProbe := make(chan struct{}, 1)
	var probeCompleted atomic.Bool
	refresher := &accounts.ProbeRefresher{
		Pool:      pool,
		Freshness: time.Minute,
		Now:       func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		ProbeFor: func(accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
			return lifecycleProbe{entered: enteredProbe, completed: &probeCompleted}, true
		},
	}
	flags := lifecycleFlags{control.DomainAccounts: true}
	manager := control.NewManager([]string{control.DomainAccounts}, flags)
	manager.SetDir(t.TempDir())
	lock := &lifecycleProbeLock{probeCompleted: &probeCompleted}
	manager.SetProcessLock(lock)
	if err := control.NewController(manager, nil).Switch(control.DomainAccounts, "lifecycle-probe", "operator"); err != nil {
		t.Fatal(err)
	}
	persistLifecycleOwner(t, manager, control.DomainAccounts)
	hook := probeLifecycleHook(refresher, manager)
	if err := hook(context.Background(), time.Now()); err != nil {
		t.Fatalf("quota hook = %v", err)
	}
	select {
	case <-enteredProbe:
	default:
		t.Fatal("probe was not called")
	}
	if lock.acquired.Load() != 1 {
		t.Fatalf("process lock acquisitions = %d, want 1", lock.acquired.Load())
	}
}

func applicationLifecycleSchedule(interval time.Duration) lifecycle.Schedule {
	return lifecycle.Schedule{RetentionInterval: interval}
}

type lifecycleUsageRepo struct {
	retentionCalls int
	retentionDays  int
	actor          usage.Actor
}

func (r *lifecycleUsageRepo) Generation() uint64 { return 0 }
func (r *lifecycleUsageRepo) Append(context.Context, usage.Entry, usage.WriteMeta, usage.Actor) (usage.AppendResult, error) {
	return usage.AppendResult{}, errors.New("unexpected append")
}
func (r *lifecycleUsageRepo) RunRetention(_ context.Context, days int, _ usage.WriteMeta, actor usage.Actor) (usage.RetentionResult, error) {
	r.retentionCalls++
	r.retentionDays = days
	r.actor = actor
	return usage.RetentionResult{}, nil
}
func (r *lifecycleUsageRepo) Query(context.Context, storage.UsageQuery) ([]map[string]any, error) {
	return nil, nil
}

type lifecycleFlags map[string]bool

func (f lifecycleFlags) DomainEnabled(domain string) bool { return f[domain] }

func persistLifecycleOwner(t *testing.T, manager *control.Manager, domain string) {
	t.Helper()
	if err := manager.Save(domain); err != nil {
		t.Fatalf("persist %s owner: %v", domain, err)
	}
}

type lifecycleProbe struct {
	entered   chan<- struct{}
	completed *atomic.Bool
}

func (p lifecycleProbe) Probe(context.Context, map[string]any) (channels.QuotaProbeResult, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	p.completed.Store(true)
	return channels.QuotaProbeResult{Outcome: channels.ProbeOK}, nil
}

type lifecycleProbeLock struct {
	probeCompleted *atomic.Bool
	acquired       atomic.Int32
}

func (p *lifecycleProbeLock) Acquire(context.Context, string) (func(), error) {
	if !p.probeCompleted.Load() {
		return nil, errors.New("probe ran while owner/process lock was held")
	}
	p.acquired.Add(1)
	return func() {}, nil
}

// waitForAppLifecycle 轮询 cond 直到为真或超时。
func waitForAppLifecycle(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !cond() {
		t.Fatal("lifecycle condition not met within timeout")
	}
}
