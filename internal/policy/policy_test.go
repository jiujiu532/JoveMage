package policy

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCircuitOpensResetsAndHalfOpens(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{
		FailureThreshold: 3,
		Cooldown:         time.Minute,
		Now:              func() time.Time { return now },
	})

	if !breaker.Allow("vivify", "image") {
		t.Fatal("closed circuit must allow")
	}
	breaker.RecordFailure("vivify", "image")
	breaker.RecordFailure("vivify", "image")
	if breaker.Status("vivify", "image").Open {
		t.Fatal("below threshold must stay closed")
	}
	opened := breaker.RecordFailure("vivify", "image")
	if !opened.OpenedNow || !opened.Open || opened.State != StateOpen || opened.FailCount != 3 {
		t.Fatalf("open edge = %+v", opened)
	}
	if breaker.Allow("vivify", "image") {
		t.Fatal("open circuit must reject")
	}
	if !breaker.Allow("chatgpt", "chat") {
		t.Fatal("circuit keys must be isolated")
	}

	now = now.Add(time.Minute)
	half := breaker.Status("vivify", "image")
	if half.Open || half.State != StateHalfOpen || half.FailCount != 3 {
		t.Fatalf("half-open = %+v", half)
	}
	if !breaker.Allow("vivify", "image") {
		t.Fatal("half-open probe must allow once")
	}
	if breaker.Allow("vivify", "image") {
		t.Fatal("second half-open probe must be rejected")
	}

	success := breaker.RecordSuccess("vivify", "image")
	if success.Open || success.FailCount != 0 || success.State != StateClosed {
		t.Fatalf("success reset = %+v", success)
	}
	if !breaker.Allow("vivify", "image") {
		t.Fatal("closed after success")
	}
}

func TestCircuitHalfOpenSingleProbeConcurrent(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{
		FailureThreshold: 1,
		Cooldown:         time.Minute,
		Now:              func() time.Time { return now },
	})
	breaker.RecordFailure("vivify", "image")
	now = now.Add(time.Minute)
	if got := breaker.Status("vivify", "image"); got.State != StateHalfOpen {
		t.Fatalf("expected half-open, got %+v", got)
	}

	var allowed int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if breaker.Allow("vivify", "image") {
				atomic.AddInt32(&allowed, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if allowed != 1 {
		t.Fatalf("half-open concurrent probes = %d, want 1", allowed)
	}
	if breaker.Allow("chatgpt", "chat") == false {
		t.Fatal("other channel/resource must stay isolated")
	}

	reopen := breaker.RecordFailure("vivify", "image")
	if !reopen.OpenedNow || !reopen.Open || reopen.State != StateOpen {
		t.Fatalf("half-open failure must reopen immediately: %+v", reopen)
	}
	if breaker.Allow("vivify", "image") {
		t.Fatal("reopened circuit must reject")
	}
}

func TestCircuitSuccessClearsOpen(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{FailureThreshold: 1, Cooldown: time.Hour, Now: func() time.Time { return now }})
	breaker.RecordFailure("vivify", "")
	if breaker.Allow("vivify", "") {
		t.Fatal("expected open")
	}
	breaker.RecordSuccess("vivify", "")
	if !breaker.Allow("vivify", "") {
		t.Fatal("success must close")
	}
}

func TestRateBudgetCancelAndRelease(t *testing.T) {
	budget := NewRateBudget(RateBudgetConfig{PerSec: 0.01, Capacity: 1})
	lease, ok := budget.TryAcquire("vivify", "submit")
	if !ok {
		t.Fatal("first token")
	}
	if budget.InUse("vivify", "submit") != 1 {
		t.Fatalf("in use = %d", budget.InUse("vivify", "submit"))
	}
	if _, ok := budget.TryAcquire("vivify", "submit"); ok {
		t.Fatal("capacity 1 should be empty")
	}
	if _, ok := budget.TryAcquire("chatgpt", "chat"); !ok {
		t.Fatal("resource keys must be isolated")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := budget.Acquire(ctx, "vivify", "submit")
	if !errors.Is(err, ErrRateBudgetTimeout) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v", err)
	}
	if budget.InUse("vivify", "submit") != 1 {
		t.Fatalf("failed acquire must not leak, inuse=%d", budget.InUse("vivify", "submit"))
	}

	cancelCtx, stop := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := budget.Acquire(cancelCtx, "vivify", "submit")
		errCh <- err
	}()
	time.Sleep(10 * time.Millisecond)
	stop()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if budget.InUse("vivify", "submit") != 1 {
		t.Fatalf("cancel must not create a lease, inuse=%d", budget.InUse("vivify", "submit"))
	}

	lease.Release()
	lease.Release()
	if budget.InUse("vivify", "submit") != 0 {
		t.Fatalf("double release leaked, inuse=%d", budget.InUse("vivify", "submit"))
	}

	fast := NewRateBudget(RateBudgetConfig{PerSec: 100, Capacity: 1})
	first, ok := fast.TryAcquire("vivify", "submit")
	if !ok {
		t.Fatal("fast first token")
	}
	first.Release()
	got, err := fast.Acquire(context.Background(), "vivify", "submit")
	if err != nil {
		t.Fatalf("refill acquire = %v", err)
	}
	got.Release()
	if fast.InUse("vivify", "submit") != 0 {
		t.Fatalf("after refill inuse=%d", fast.InUse("vivify", "submit"))
	}
}

func TestRateBudgetCloseWakesWaiters(t *testing.T) {
	budget := NewRateBudget(RateBudgetConfig{PerSec: 0.001, Capacity: 1})
	lease, ok := budget.TryAcquire("vivify", "poll")
	if !ok {
		t.Fatal("first token")
	}
	errCh := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := budget.Acquire(context.Background(), "vivify", "poll")
		errCh <- err
	}()
	time.Sleep(15 * time.Millisecond)
	budget.Close()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrRateBudgetClosed) {
			t.Fatalf("close err = %v", err)
		}
		if time.Since(started) > 200*time.Millisecond {
			t.Fatalf("close waited too long: %s", time.Since(started))
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Close must wake waiter immediately")
	}
	lease.Release()
}

func TestCircuitReleaseProbeKeepsFailCount(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute, Now: func() time.Time { return now }})
	breaker.RecordFailure("vivify", "image")
	now = now.Add(time.Minute)
	if !breaker.Allow("vivify", "image") {
		t.Fatal("probe")
	}
	if breaker.Allow("vivify", "image") {
		t.Fatal("held")
	}
	before := breaker.Status("vivify", "image")
	if !before.ProbeHeld || before.FailCount != 1 || before.State != StateHalfOpen {
		t.Fatalf("held status = %+v", before)
	}
	released := breaker.ReleaseProbe("vivify", "image")
	if released.ProbeHeld || released.FailCount != 1 || released.State != StateHalfOpen || released.Open {
		t.Fatalf("release = %+v", released)
	}
	if !breaker.Allow("vivify", "image") {
		t.Fatal("released probe must allow again")
	}
}

func TestCircuitKeyDoesNotCollideOnSlash(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute, Now: func() time.Time { return now }})
	breaker.RecordFailure("vivify/image", "")
	if breaker.Allow("vivify", "image") == false {
		t.Fatal("slash in channel id must not collide with channel/resource")
	}
	if breaker.Allow("vivify/image", "") {
		t.Fatal("original key should be open")
	}
}

func TestCircuitPermitPreventsStaleSlowRequestFromClearingOpen(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{
		FailureThreshold: 2,
		Cooldown:         2 * time.Minute,
		Now:              func() time.Time { return now },
	})

	// 慢请求在关闭态获得旧世代放行凭据
	stalePermit, ok := breaker.AllowWithPermit("chatgpt", "image")
	if !ok {
		t.Fatal("expected initial request to be allowed")
	}

	// 后续两次快请求失败，触发熔断进入 StateOpen（世代递增）
	breaker.RecordFailure("chatgpt", "image")
	snap := breaker.RecordFailure("chatgpt", "image")
	if snap.State != StateOpen {
		t.Fatalf("expected StateOpen, got %s", snap.State)
	}

	// 旧世代慢请求此时迟到成功，绝不能清除熔断
	afterStale := breaker.RecordSuccessWithPermit(stalePermit)
	if afterStale.State != StateOpen {
		t.Fatalf("stale slow request must not clear open circuit, got %s", afterStale.State)
	}

	// 冷却期过后进入半开态，发放一个半开探针凭据；旧慢请求释放探针也不应影响新探针
	now = now.Add(2*time.Minute + time.Second)
	probePermit, ok := breaker.AllowWithPermit("chatgpt", "image")
	if !ok || !probePermit.HalfOpen() {
		t.Fatalf("expected half-open probe permit, got ok=%v halfOpen=%v", ok, probePermit.HalfOpen())
	}
	breaker.ReleaseProbeWithPermit(stalePermit)
	if _, secondAllowed := breaker.AllowWithPermit("chatgpt", "image"); secondAllowed {
		t.Fatal("stale permit must not release active half-open probe")
	}

	// 半开探针本身成功才允许关闭熔断
	closed := breaker.RecordSuccessWithPermit(probePermit)
	if closed.State != StateClosed {
		t.Fatalf("half-open probe success must close circuit, got %s", closed.State)
	}
}

// TestCircuitRecordFailureWithPermitIgnoresStaleGeneration 验证 Minor：
// 旧世代慢请求迟到失败绝不打断新一世代的半开恢复探针；仅当前世代的半开探针失败才立即 reopen。
func TestCircuitRecordFailureWithPermitIgnoresStaleGeneration(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{
		FailureThreshold: 2,
		Cooldown:         2 * time.Minute,
		Now:              func() time.Time { return now },
	})

	// 慢请求在关闭态获得旧世代放行凭据
	stalePermit, ok := breaker.AllowWithPermit("chatgpt", "image:web")
	if !ok {
		t.Fatal("expected initial request allowed")
	}

	// 两次快请求失败，打开熔断器（世代递增）
	p1, _ := breaker.AllowWithPermit("chatgpt", "image:web")
	breaker.RecordFailureWithPermit(p1)
	p2, _ := breaker.AllowWithPermit("chatgpt", "image:web")
	opened := breaker.RecordFailureWithPermit(p2)
	if opened.State != StateOpen {
		t.Fatalf("expected StateOpen, got %+v", opened)
	}

	// 冷却到期进入半开态，发放新世代半开探针
	now = now.Add(2*time.Minute + time.Second)
	probePermit, ok := breaker.AllowWithPermit("chatgpt", "image:web")
	if !ok || !probePermit.HalfOpen() {
		t.Fatalf("expected half-open probe permit, got ok=%v halfOpen=%v", ok, probePermit.HalfOpen())
	}

	// 旧世代慢请求此时迟到失败：绝不能打断当前半开探针或误触发 reopen！
	afterStaleFail := breaker.RecordFailureWithPermit(stalePermit)
	if afterStaleFail.State != StateHalfOpen || !afterStaleFail.ProbeHeld || afterStaleFail.OpenedNow {
		t.Fatalf("stale generation failure must not disrupt half-open probe: %+v", afterStaleFail)
	}

	// 当前世代半开探针本身失败：必须立即 reopen 且释放 probeHeld。
	reopened := breaker.RecordFailureWithPermit(probePermit)
	if reopened.State != StateOpen || !reopened.OpenedNow || reopened.ProbeHeld {
		t.Fatalf("current half-open probe failure must reopen circuit: %+v", reopened)
	}
}
