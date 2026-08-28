package tasks

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestManagerMaxWorkersSerializesTasks 验证 worker pool 并发上限：maxWorkers=1 时，
// 不同 tier 的第二个任务也必须等待第一个完成后才能启动（不再每任务裸 goroutine）。
func TestManagerMaxWorkersSerializesTasks(t *testing.T) {
	mgr := NewManager(WithMaxWorkers(1))
	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	release := make(chan struct{})

	first, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 1, Tier: TierHeavy, ID: "w1"}, blockingRunner(firstStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, firstStarted)

	second, err := mgr.Submit(SubmitOptions{Type: "account_delete", Total: 1, Tier: TierLight, ID: "w2"}, blockingRunner(secondStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	// second 已入队，但唯一 worker 被 first 占用，必须等 first 结束才能启动。
	select {
	case <-secondStarted:
		t.Fatal("second task must not start before first finishes with maxWorkers=1")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	waitStatus(t, mgr, first.TaskID, StatusCompleted)
	waitChan(t, secondStarted)
	waitStatus(t, mgr, second.TaskID, StatusCompleted)
}

// TestManagerSubmitDoesNotBlockWhenPoolSaturated 验证 Submit 在 pool 满载时立即返回
// （任务入队而非阻塞调用方），与既有异步提交语义一致。
func TestManagerSubmitDoesNotBlockWhenPoolSaturated(t *testing.T) {
	mgr := NewManager(WithMaxWorkers(1))
	firstStarted := make(chan struct{})
	release := make(chan struct{})

	first, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 1, Tier: TierHeavy, ID: "s1"}, blockingRunner(firstStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, firstStarted)

	submitDone := make(chan struct{})
	go func() {
		_, _ = mgr.Submit(SubmitOptions{Type: "account_delete", Total: 1, Tier: TierLight, ID: "s2"}, blockingRunner(make(chan struct{}), release))
		close(submitDone)
	}()
	select {
	case <-submitDone:
		// Submit 立即返回，未阻塞。
	case <-time.After(200 * time.Millisecond):
		t.Fatal("submit blocked while pool saturated")
	}

	close(release)
	waitStatus(t, mgr, first.TaskID, StatusCompleted)
	waitStatus(t, mgr, "s2", StatusCompleted)
}

// TestManagerShutdownDrainsQueuedAndRunning 验证 Shutdown 排空语义：已排队和运行中的
// 任务都允许运行到终态后 worker 才退出；shutdown 完成前不接受新任务。
func TestManagerShutdownDrainsQueuedAndRunning(t *testing.T) {
	mgr := NewManager(WithMaxWorkers(1))
	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	release := make(chan struct{})

	first, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 1, Tier: TierHeavy, ID: "d1"}, blockingRunner(firstStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, firstStarted)

	second, err := mgr.Submit(SubmitOptions{Type: "account_delete", Total: 1, Tier: TierLight, ID: "d2"}, blockingRunner(secondStarted, release))
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- mgr.Shutdown(context.Background()) }()
	// first 尚未结束，shutdown 必须处于等待排空状态，不能提前返回。
	select {
	case err := <-done:
		t.Fatalf("shutdown returned early: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("shutdown = %v", err)
	}
	waitChan(t, secondStarted)
	waitStatus(t, mgr, first.TaskID, StatusCompleted)
	waitStatus(t, mgr, second.TaskID, StatusCompleted)

	// shutdown 完成后，带 runner 的新任务被拒绝。
	_, err = mgr.Submit(SubmitOptions{Type: "account_refresh", Total: 1, Tier: TierLight}, func(context.Context, Handle) error { return nil })
	if !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("submit after shutdown = %v", err)
	}
}

// TestManagerShutdownCancelsRemainingOnTimeout 验证 Shutdown 的 ctx 提前取消时会强制
// 取消剩余排队/运行中任务并使其到达终态（failed/cancelled），Shutdown 返回 ctx.Err()。
func TestManagerShutdownCancelsRemainingOnTimeout(t *testing.T) {
	mgr := NewManager(WithMaxWorkers(1))
	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	release := make(chan struct{})

	first, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 1, Tier: TierHeavy, ID: "t1"}, blockingRunner(firstStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, firstStarted)

	second, err := mgr.Submit(SubmitOptions{Type: "account_delete", Total: 1, Tier: TierLight, ID: "t2"}, blockingRunner(secondStarted, release))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即超时，触发强制取消路径。

	start := time.Now()
	err = mgr.Shutdown(ctx)
	if err == nil {
		t.Fatal("shutdown with canceled ctx must return error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown error = %v", err)
	}
	// blockingRunner 观察 ctx.Done 后返回 ctx.Err()，run 将其 Stop 为 cancelled。
	waitStatus(t, mgr, first.TaskID, StatusCancelled)
	// second 在入队后被取消，worker 取出时不再启动 runner，直接进入 cancelled 终态。
	waitStatus(t, mgr, second.TaskID, StatusCancelled)
	select {
	case <-secondStarted:
		t.Fatal("canceled queued task must not start its runner")
	case <-time.After(20 * time.Millisecond):
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("shutdown cancel path took too long")
	}
}

// TestManagerShutdownIdempotentRejectsNewSubmit 验证 Shutdown 幂等，且未启动过 pool 的
// Manager 关闭后同样拒绝新任务。
func TestManagerShutdownIdempotentRejectsNewSubmit(t *testing.T) {
	mgr := NewManager()
	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("first shutdown = %v", err)
	}
	if err := mgr.Shutdown(context.Background()); err != nil {
		t.Fatalf("second shutdown = %v", err)
	}
	if _, err := mgr.Submit(SubmitOptions{Type: "account_refresh", Total: 1, Tier: TierHeavy}, func(context.Context, Handle) error { return nil }); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("submit after shutdown = %v", err)
	}
}

// TestManagerWorkerPoolCancelQueuedBeforeStart 验证排队中的任务被 RequestCancel 后，
// 不启动 runner 直接进入 cancelled 终态（worker 取出时检查 per-task context）。
func TestManagerWorkerPoolCancelQueuedBeforeStart(t *testing.T) {
	mgr := NewManager(WithMaxWorkers(1))
	firstStarted := make(chan struct{})
	secondStarted := make(chan struct{})
	release := make(chan struct{})

	first, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 1, Tier: TierHeavy, ID: "q1"}, blockingRunner(firstStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, firstStarted)

	second, err := mgr.Submit(SubmitOptions{Type: "account_delete", Total: 1, Tier: TierLight, ID: "q2"}, blockingRunner(secondStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RequestCancel(second.TaskID); err != nil {
		t.Fatal(err)
	}

	close(release)
	waitStatus(t, mgr, first.TaskID, StatusCompleted)
	waitStatus(t, mgr, second.TaskID, StatusCancelled)
	select {
	case <-secondStarted:
		t.Fatal("canceled queued task must not start its runner")
	case <-time.After(20 * time.Millisecond):
	}
}
