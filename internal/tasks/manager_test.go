package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestManagerTierConflictAndParallelTiers(t *testing.T) {
	mgr := NewManager()
	heavyStarted := make(chan struct{})
	lightStarted := make(chan struct{})
	release := make(chan struct{})

	heavy, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 10, Tier: TierHeavy}, blockingRunner(heavyStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	light, err := mgr.Submit(SubmitOptions{Type: "account_delete", Total: 3, Tier: TierLight}, blockingRunner(lightStarted, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, heavyStarted)
	waitChan(t, lightStarted)

	_, err = mgr.Submit(SubmitOptions{Type: "account_refresh", Total: 5, Tier: TierHeavy}, func(context.Context, Handle) error {
		return nil
	})
	if !errors.Is(err, ErrTierConflict) {
		t.Fatalf("same tier error = %v", err)
	}

	active := mgr.ActiveSnapshots()
	heavyActive, _ := active["heavy"].(map[string]any)
	lightActive, _ := active["light"].(map[string]any)
	if heavyActive["task_id"] != heavy.TaskID || lightActive["task_id"] != light.TaskID {
		t.Fatalf("active = %#v", active)
	}
	if fmt.Sprint(heavyActive["status"]) != string(StatusRunning) {
		t.Fatalf("active status = %#v", heavyActive)
	}

	close(release)
	waitStatus(t, mgr, heavy.TaskID, StatusCompleted)
	waitStatus(t, mgr, light.TaskID, StatusCompleted)
}

func TestManagerCancelCancelsContextAndKeepsRunningUntilStop(t *testing.T) {
	mgr := NewManager()
	started := make(chan struct{})
	ctxDone := make(chan struct{})
	snap, err := mgr.Submit(SubmitOptions{Type: "account_refresh", Total: 4, Tier: TierLight, ID: "task-cancel"}, func(ctx context.Context, task Handle) error {
		close(started)
		<-ctx.Done()
		close(ctxDone)
		task.Stop(map[string]any{"stopped": true})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, started)

	got, err := mgr.RequestCancel(snap.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusRunning {
		t.Fatalf("cancel must not change status, got %s", got.Status)
	}
	if !got.CancelRequested {
		t.Fatal("cancel_requested should be true")
	}
	waitChan(t, ctxDone)
	waitStatus(t, mgr, snap.TaskID, StatusCancelled)
	final, _ := mgr.Get(snap.TaskID)
	if final.Result["stopped"] != true {
		t.Fatalf("stopped result = %#v", final.Result)
	}
}

func TestManagerBatchRemainingAndTerminalSnapshot(t *testing.T) {
	mgr := NewManager()
	started := make(chan struct{})
	done := make(chan struct{})
	_, err := mgr.Submit(SubmitOptions{Type: "account_refresh", Total: 40, Tier: TierHeavy, ID: "snap-1"}, func(_ context.Context, task Handle) error {
		close(started)
		task.BumpBatch(20, 0)
		if task.Snapshot().BatchRemaining != 20 {
			return errors.New("remaining 20")
		}
		task.BumpBatch(20, 12)
		if task.Snapshot().BatchRemaining != 8 {
			return errors.New("remaining 8")
		}
		task.Bump(12, map[string]any{"processed": 12})
		task.BumpBatch(10, 99)
		if task.Snapshot().CurrentBatchDone != 10 || task.Snapshot().BatchRemaining != 0 {
			return errors.New("done clamp")
		}
		close(done)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, started)
	waitChan(t, done)
	waitStatus(t, mgr, "snap-1", StatusCompleted)

	snap, ok := mgr.Get("snap-1")
	if !ok || snap.Status != StatusCompleted || snap.Progress != 12 {
		t.Fatalf("terminal snapshot = %+v", snap)
	}
	raw, err := MarshalSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["status"] != "completed" {
		t.Fatalf("public status = %s", raw)
	}

	restored, err := UnmarshalSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	other := NewManager()
	got, err := other.Restore(restored)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Terminal() || got.Status != StatusCompleted {
		t.Fatalf("restored = %+v", got)
	}
}

func TestManagerRestoreConflictsWithActiveTier(t *testing.T) {
	mgr := NewManager()
	started := make(chan struct{})
	release := make(chan struct{})
	active, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 2, Tier: TierHeavy}, blockingRunner(started, release))
	if err != nil {
		t.Fatal(err)
	}
	waitChan(t, started)

	_, err = mgr.Restore(Snapshot{
		TaskID: "other",
		Type:   "account_refresh",
		Tier:   TierHeavy,
		Status: StatusRunning,
	})
	if !errors.Is(err, ErrTierConflict) {
		t.Fatalf("restore conflict = %v", err)
	}
	still, _ := mgr.Get(active.TaskID)
	if still.Status != StatusRunning {
		t.Fatalf("active overwritten = %+v", still)
	}
	close(release)
	waitStatus(t, mgr, active.TaskID, StatusCompleted)
}

func blockingRunner(started chan struct{}, release <-chan struct{}) RunnerFunc {
	var once sync.Once
	return func(ctx context.Context, task Handle) error {
		once.Do(func() { close(started) })
		for {
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				task.Stop(map[string]any{"stopped": true})
				return ctx.Err()
			case <-time.After(10 * time.Millisecond):
				if task.CancelRequested() {
					task.Stop(map[string]any{"stopped": true})
					return nil
				}
			}
		}
	}
}

func waitChan(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for task event")
	}
}

func waitStatus(t *testing.T, mgr *Manager, id string, want Status) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := mgr.Get(id)
		if ok && snap.Status == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := mgr.Get(id)
	t.Fatalf("task %s status = %s want %s", id, snap.Status, want)
}
