package lifecycle

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// waitFor 轮询 cond 直到为真或超时。
func waitFor(t *testing.T, cond func() bool, timeout time.Duration) {
	t.Helper()
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("condition not met within %v", timeout)
	}
}

// TestRuntimeEmptyStartShutdown 验证空 runtime：Start 不启动任何 goroutine、
// Shutdown 立即返回 nil，且整个过程无副作用。
func TestRuntimeEmptyStartShutdown(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	rt.Start()
	if got := rt.Jobs(); len(got) != 0 {
		t.Fatalf("empty runtime jobs = %v", got)
	}
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("empty shutdown = %v", err)
	}
	// 未 Start 的 runtime Shutdown 也是 no-op。
	rt2 := New(Options{Clock: RealClock{}})
	if err := rt2.Shutdown(context.Background()); err != nil {
		t.Fatalf("unstarted shutdown = %v", err)
	}
}

// TestAddValidation 验证 Add 的输入校验：nil Run 拒绝、Start 后 Add 拒绝。
func TestAddValidation(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	if err := rt.Add(Job{Name: "nil-run"}); err == nil {
		t.Fatal("nil Run must be rejected")
	}
	rt.Start()
	if err := rt.Add(Job{Name: "late", Run: func(context.Context, time.Time) error { return nil }}); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("Add after Start = %v, want ErrAlreadyStarted", err)
	}
	_ = rt.Shutdown(context.Background())
}

// TestJobRunOnStartRunsOnce 验证 RunOnStart 任务在 Start 时立即执行一次。
func TestJobRunOnStartRunsOnce(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	var mu sync.Mutex
	runs := 0
	if err := rt.Add(Job{
		Name:       "boot",
		RunOnStart: true,
		Run: func(context.Context, time.Time) error {
			mu.Lock()
			runs++
			mu.Unlock()
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	rt.Start()
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs == 1
	}, 2*time.Second)
	mu.Lock()
	got := runs
	mu.Unlock()
	if got != 1 {
		t.Fatalf("RunOnStart runs = %d, want 1", got)
	}
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestPeriodicJobRunsMultipleTimes 验证周期任务按间隔多次执行，且 Shutdown 后停止。
func TestPeriodicJobRunsMultipleTimes(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	var mu sync.Mutex
	runs := 0
	if err := rt.Add(Job{
		Name:     "ticker",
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
	rt.Start()
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs >= 3
	}, 2*time.Second)

	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	afterShutdown := runs
	mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	final := runs
	mu.Unlock()
	if final != afterShutdown {
		t.Fatalf("job kept running after shutdown: %d -> %d", afterShutdown, final)
	}
}

// TestJobErrorContinuesLoop 验证任务返回错误只记录 warning，后续调度不受影响。
func TestJobErrorContinuesLoop(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	var mu sync.Mutex
	runs := 0
	if err := rt.Add(Job{
		Name:     "flaky",
		Interval: 5 * time.Millisecond,
		Run: func(context.Context, time.Time) error {
			mu.Lock()
			runs++
			n := runs
			mu.Unlock()
			if n == 1 {
				return errors.New("boom")
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	rt.Start()
	// 首次失败后必须继续运行到至少 3 次。
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs >= 3
	}, 2*time.Second)
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestJobPanicContinuesLoop 验证任务 panic 被隔离，后续调度不受影响。
func TestJobPanicContinuesLoop(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	var mu sync.Mutex
	runs := 0
	if err := rt.Add(Job{
		Name:     "panicky",
		Interval: 5 * time.Millisecond,
		Run: func(context.Context, time.Time) error {
			mu.Lock()
			runs++
			n := runs
			mu.Unlock()
			if n == 1 {
				panic("kaboom")
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	rt.Start()
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs >= 3
	}, 2*time.Second)
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestShutdownCancelsInflightContext 验证 Shutdown 取消在飞任务的 ctx，任务能尽早退出。
func TestShutdownCancelsInflightContext(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	entered := make(chan struct{})
	var mu sync.Mutex
	canceled := 0
	if err := rt.Add(Job{
		Name:       "blocker",
		RunOnStart: true,
		Run: func(ctx context.Context, _ time.Time) error {
			close(entered)
			<-ctx.Done()
			mu.Lock()
			canceled++
			mu.Unlock()
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	rt.Start()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not enter run")
	}
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if canceled != 1 {
		t.Fatalf("in-flight ctx canceled = %d, want 1", canceled)
	}
}

// TestShutdownBoundedWithTimeout 验证 Shutdown 有界：在飞任务不退出时，调用方 ctx
// 超时后返回 ctx.Err()；任务随后释放后可再次 Shutdown 成功（幂等）。
func TestShutdownBoundedWithTimeout(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	entered := make(chan struct{})
	release := make(chan struct{})
	if err := rt.Add(Job{
		Name:       "stuck",
		RunOnStart: true,
		Run: func(ctx context.Context, _ time.Time) error {
			close(entered)
			<-ctx.Done()
			<-release
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	rt.Start()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("job did not enter run")
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := rt.Shutdown(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bounded shutdown = %v, want DeadlineExceeded", err)
	}
	close(release)
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatalf("post-release shutdown = %v", err)
	}
}

// TestStaticClockObservedByJob 验证可注入时钟：任务每次运行收到的 now 来自 Clock，
// 手动推进后后续运行能观察到新时间。
func TestStaticClockObservedByJob(t *testing.T) {
	start := time.Date(2026, 8, 29, 0, 0, 0, 0, time.UTC)
	clock := NewStaticClock(start)
	rt := New(Options{Clock: clock})
	var mu sync.Mutex
	times := []time.Time{}
	if err := rt.Add(Job{
		Name:       "clocked",
		RunOnStart: true,
		Interval:   5 * time.Millisecond,
		Run: func(_ context.Context, now time.Time) error {
			mu.Lock()
			times = append(times, now)
			mu.Unlock()
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	rt.Start()
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(times) >= 1
	}, 2*time.Second)

	next := start.Add(48 * time.Hour)
	clock.Set(next)
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, ts := range times {
			if ts.Equal(next) {
				return true
			}
		}
		return false
	}, 2*time.Second)
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(times) < 2 {
		t.Fatalf("runs = %d, want >= 2", len(times))
	}
	if !times[0].Equal(start) {
		t.Fatalf("first run now = %v, want %v", times[0], start)
	}
}

// TestJobsReportsRegisteredNames 验证 Jobs() 返回稳定注册名列表。
func TestJobsReportsRegisteredNames(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	if err := rt.Add(Job{Name: "a", Run: func(context.Context, time.Time) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Add(Job{Name: "b", Run: func(context.Context, time.Time) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	got := rt.Jobs()
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("Jobs = %v", got)
	}
}

// TestIdempotentStartAndShutdown 验证 Start/Shutdown 可重复调用且安全。
func TestIdempotentStartAndShutdown(t *testing.T) {
	rt := New(Options{Clock: RealClock{}})
	var mu sync.Mutex
	runs := 0
	if err := rt.Add(Job{
		Name:     "tick",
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
	rt.Start()
	rt.Start() // 第二次 Start 幂等，不重启任务
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := rt.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	after := runs
	mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	final := runs
	mu.Unlock()
	if final != after {
		t.Fatalf("runs changed after shutdown: %d -> %d", after, final)
	}
}
