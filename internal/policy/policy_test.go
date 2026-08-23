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

	if !breaker.Allow("firefly", "image") {
		t.Fatal("closed circuit must allow")
	}
	breaker.RecordFailure("firefly", "image")
	breaker.RecordFailure("firefly", "image")
	if breaker.Status("firefly", "image").Open {
		t.Fatal("below threshold must stay closed")
	}
	opened := breaker.RecordFailure("firefly", "image")
	if !opened.OpenedNow || !opened.Open || opened.State != StateOpen || opened.FailCount != 3 {
		t.Fatalf("open edge = %+v", opened)
	}
	if breaker.Allow("firefly", "image") {
		t.Fatal("open circuit must reject")
	}
	if !breaker.Allow("chatgpt", "chat") {
		t.Fatal("circuit keys must be isolated")
	}

	now = now.Add(time.Minute)
	half := breaker.Status("firefly", "image")
	if half.Open || half.State != StateHalfOpen || half.FailCount != 3 {
		t.Fatalf("half-open = %+v", half)
	}
	if !breaker.Allow("firefly", "image") {
		t.Fatal("half-open probe must allow once")
	}
	if breaker.Allow("firefly", "image") {
		t.Fatal("second half-open probe must be rejected")
	}

	success := breaker.RecordSuccess("firefly", "image")
	if success.Open || success.FailCount != 0 || success.State != StateClosed {
		t.Fatalf("success reset = %+v", success)
	}
	if !breaker.Allow("firefly", "image") {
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
	breaker.RecordFailure("firefly", "image")
	now = now.Add(time.Minute)
	if got := breaker.Status("firefly", "image"); got.State != StateHalfOpen {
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
			if breaker.Allow("firefly", "image") {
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

	reopen := breaker.RecordFailure("firefly", "image")
	if !reopen.OpenedNow || !reopen.Open || reopen.State != StateOpen {
		t.Fatalf("half-open failure must reopen immediately: %+v", reopen)
	}
	if breaker.Allow("firefly", "image") {
		t.Fatal("reopened circuit must reject")
	}
}

func TestCircuitSuccessClearsOpen(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{FailureThreshold: 1, Cooldown: time.Hour, Now: func() time.Time { return now }})
	breaker.RecordFailure("firefly", "")
	if breaker.Allow("firefly", "") {
		t.Fatal("expected open")
	}
	breaker.RecordSuccess("firefly", "")
	if !breaker.Allow("firefly", "") {
		t.Fatal("success must close")
	}
}

func TestRateBudgetCancelAndRelease(t *testing.T) {
	budget := NewRateBudget(RateBudgetConfig{PerSec: 0.01, Capacity: 1})
	lease, ok := budget.TryAcquire("firefly", "submit")
	if !ok {
		t.Fatal("first token")
	}
	if budget.InUse("firefly", "submit") != 1 {
		t.Fatalf("in use = %d", budget.InUse("firefly", "submit"))
	}
	if _, ok := budget.TryAcquire("firefly", "submit"); ok {
		t.Fatal("capacity 1 should be empty")
	}
	if _, ok := budget.TryAcquire("chatgpt", "chat"); !ok {
		t.Fatal("resource keys must be isolated")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := budget.Acquire(ctx, "firefly", "submit")
	if !errors.Is(err, ErrRateBudgetTimeout) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v", err)
	}
	if budget.InUse("firefly", "submit") != 1 {
		t.Fatalf("failed acquire must not leak, inuse=%d", budget.InUse("firefly", "submit"))
	}

	cancelCtx, stop := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := budget.Acquire(cancelCtx, "firefly", "submit")
		errCh <- err
	}()
	time.Sleep(10 * time.Millisecond)
	stop()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if budget.InUse("firefly", "submit") != 1 {
		t.Fatalf("cancel must not create a lease, inuse=%d", budget.InUse("firefly", "submit"))
	}

	lease.Release()
	lease.Release()
	if budget.InUse("firefly", "submit") != 0 {
		t.Fatalf("double release leaked, inuse=%d", budget.InUse("firefly", "submit"))
	}

	fast := NewRateBudget(RateBudgetConfig{PerSec: 100, Capacity: 1})
	first, ok := fast.TryAcquire("firefly", "submit")
	if !ok {
		t.Fatal("fast first token")
	}
	first.Release()
	got, err := fast.Acquire(context.Background(), "firefly", "submit")
	if err != nil {
		t.Fatalf("refill acquire = %v", err)
	}
	got.Release()
	if fast.InUse("firefly", "submit") != 0 {
		t.Fatalf("after refill inuse=%d", fast.InUse("firefly", "submit"))
	}
}

func TestRateBudgetCloseWakesWaiters(t *testing.T) {
	budget := NewRateBudget(RateBudgetConfig{PerSec: 0.001, Capacity: 1})
	lease, ok := budget.TryAcquire("firefly", "poll")
	if !ok {
		t.Fatal("first token")
	}
	errCh := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := budget.Acquire(context.Background(), "firefly", "poll")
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
	breaker.RecordFailure("firefly", "image")
	now = now.Add(time.Minute)
	if !breaker.Allow("firefly", "image") {
		t.Fatal("probe")
	}
	if breaker.Allow("firefly", "image") {
		t.Fatal("held")
	}
	before := breaker.Status("firefly", "image")
	if !before.ProbeHeld || before.FailCount != 1 || before.State != StateHalfOpen {
		t.Fatalf("held status = %+v", before)
	}
	released := breaker.ReleaseProbe("firefly", "image")
	if released.ProbeHeld || released.FailCount != 1 || released.State != StateHalfOpen || released.Open {
		t.Fatalf("release = %+v", released)
	}
	if !breaker.Allow("firefly", "image") {
		t.Fatal("released probe must allow again")
	}
}

func TestCircuitKeyDoesNotCollideOnSlash(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := NewCircuitBreaker(CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute, Now: func() time.Time { return now }})
	breaker.RecordFailure("firefly/image", "")
	if breaker.Allow("firefly", "image") == false {
		t.Fatal("slash in channel id must not collide with channel/resource")
	}
	if breaker.Allow("firefly/image", "") {
		t.Fatal("original key should be open")
	}
}
