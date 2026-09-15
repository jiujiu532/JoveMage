package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestManagerCheckpointPersistAndRecoverTerminalVsInterrupted 验证：终态任务重启后
// 原样恢复；running/queued 任务被明确终止（failed + interrupted by process restart）。
func TestManagerCheckpointPersistAndRecoverTerminalVsInterrupted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.json")

	released := make(chan struct{})
	started := make(chan struct{})
	mgr := NewManager()
	mgr.SetCheckpointPath(path)

	if _, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 10, Tier: TierHeavy, ID: "running-1"}, blockingRunner(started, released)); err != nil {
		t.Fatal(err)
	}
	waitChan(t, started)
	done, err := mgr.Submit(SubmitOptions{Type: "account_delete", Total: 3, Tier: TierLight, ID: "done-1"}, func(context.Context, Handle) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, done.TaskID, StatusCompleted)
	// 在 running-1 仍处于 running 时持久化，验证重启后它被明确终止。
	if err := mgr.Persist(); err != nil {
		t.Fatal(err)
	}

	recovered := NewManager()
	recovered.SetCheckpointPath(path)
	result, err := recovered.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if result.Recovered != 2 || result.Interrupted != 1 {
		t.Fatalf("recover result = %#v", result)
	}
	if result.Degraded || result.FromBackup {
		t.Fatalf("recover should not be degraded: %#v", result)
	}

	runSnap, ok := recovered.Get("running-1")
	if !ok || runSnap.Status != StatusFailed || runSnap.Error != "interrupted by process restart" {
		t.Fatalf("running task not terminated = %+v ok=%v", runSnap, ok)
	}
	doneSnap, ok := recovered.Get("done-1")
	if !ok || doneSnap.Status != StatusCompleted || doneSnap.Terminal() != true {
		t.Fatalf("done task not restored = %+v ok=%v", doneSnap, ok)
	}

	// 清理原 manager 的阻塞 goroutine，避免 TempDir 清理期间仍有后台写。
	close(released)
	waitStatus(t, mgr, "running-1", StatusCompleted)
}

// TestManagerCheckpointMissingFileFirstRun 验证缺失 checkpoint 视为首次运行。
func TestManagerCheckpointMissingFileFirstRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.json")
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	result, err := mgr.Recover()
	if err != nil {
		t.Fatalf("missing file recover error = %v", err)
	}
	if result.Recovered != 0 || result.Degraded {
		t.Fatalf("first-run result = %#v", result)
	}
}

// TestManagerCheckpointPrimaryCorruptBackupRecover 验证主文件损坏时从 `.bak` 恢复，
// 并标记 degraded。
func TestManagerCheckpointPrimaryCorruptBackupRecover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	if _, err := mgr.Submit(SubmitOptions{Type: "account_refresh", Total: 2, Tier: TierLight, ID: "keep-1"}, func(context.Context, Handle) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, mgr, "keep-1", StatusCompleted)
	if err := mgr.Persist(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path + ".bak")); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	// 破坏主文件，保留 .bak。
	if err := os.WriteFile(path, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}

	recovered := NewManager()
	recovered.SetCheckpointPath(path)
	result, err := recovered.Recover()
	if err != nil {
		t.Fatalf("recover error = %v", err)
	}
	if !result.Degraded || !result.FromBackup || result.Recovered != 1 {
		t.Fatalf("recover result = %#v", result)
	}
	snap, ok := recovered.Get("keep-1")
	if !ok || snap.Status != StatusCompleted {
		t.Fatalf("restored from backup = %+v ok=%v", snap, ok)
	}
}

// TestManagerCheckpointBothCorruptFailClosed 验证主/备均坏时 fail-closed：返回错误，
// 且不保留任何可读数据。
func TestManagerCheckpointBothCorruptFailClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	if err := os.WriteFile(path, []byte("{corrupt-primary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", []byte("{corrupt-backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	if _, err := mgr.Recover(); err == nil {
		t.Fatal("both-corrupt recover should fail")
	}
	if len(mgr.Export()) != 0 {
		t.Fatalf("fail-closed must not retain partial data, got %d", len(mgr.Export()))
	}
	// 显式 Recover 失败后不得静默降级为可写内存 Manager。
	_, submitErr := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy}, nil)
	if !errors.Is(submitErr, ErrRecoverFailed) {
		t.Fatalf("submit after recover failure = %v, want ErrRecoverFailed", submitErr)
	}
	if _, cancelErr := mgr.RequestCancel("missing"); !errors.Is(cancelErr, ErrRecoverFailed) {
		t.Fatalf("cancel after recover failure = %v, want ErrRecoverFailed", cancelErr)
	}
	if persistErr := mgr.Persist(); !errors.Is(persistErr, ErrRecoverFailed) {
		t.Fatalf("persist after recover failure = %v, want ErrRecoverFailed", persistErr)
	}
	constructed, constructErr := NewManagerWithCheckpoint(path)
	if constructErr == nil || constructed != nil {
		t.Fatalf("NewManagerWithCheckpoint must fail-closed, mgr=%v err=%v", constructed, constructErr)
	}
}

// TestManagerRecoverPersistFailureMarksUnavailable 验证：中断结果写回 checkpoint
// 失败时 Recover fail-closed，后续 Submit/Restore 一律拒绝。
func TestManagerRecoverPersistFailureMarksUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	released := make(chan struct{})
	started := make(chan struct{})
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	if _, err := mgr.Submit(SubmitOptions{Type: "account_inspect", Total: 1, Tier: TierHeavy, ID: "running-1"}, blockingRunner(started, released)); err != nil {
		t.Fatal(err)
	}
	waitChan(t, started)
	if err := mgr.Persist(); err != nil {
		t.Fatal(err)
	}

	recovered := NewManager()
	recovered.SetCheckpointPath(path)
	recovered.checkpointFn = func(context.Context, string, []Snapshot) error {
		return errors.New("disk full")
	}
	if _, err := recovered.Recover(); err == nil {
		t.Fatal("recover persist failure should fail")
	}
	_, submitErr := recovered.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierLight}, nil)
	if !errors.Is(submitErr, ErrRecoverFailed) {
		t.Fatalf("submit after persist-recovery failure = %v", submitErr)
	}
	_, restoreErr := recovered.Restore(Snapshot{TaskID: "other", Type: "account_refresh", Tier: TierLight, Status: StatusCompleted})
	if !errors.Is(restoreErr, ErrRecoverFailed) {
		t.Fatalf("restore after persist-recovery failure = %v", restoreErr)
	}
	if _, cancelErr := recovered.RequestCancel("running-1"); !errors.Is(cancelErr, ErrRecoverFailed) {
		t.Fatalf("cancel after persist-recovery failure = %v", cancelErr)
	}
	if persistErr := recovered.Persist(); !errors.Is(persistErr, ErrRecoverFailed) {
		t.Fatalf("persist after persist-recovery failure = %v", persistErr)
	}

	close(released)
	waitStatus(t, mgr, "running-1", StatusCompleted)
}

// TestManagerSubmitOnCommittedRollbackPersistErrorNotSwallowed 验证：OnCommitted 失败后
// 回写 checkpoint 也失败时，Submit 必须同时返回业务错误与回写错误，不得只报业务错误。
func TestManagerSubmitOnCommittedRollbackPersistErrorNotSwallowed(t *testing.T) {
	mgr := NewManager()
	mgr.SetCheckpointPath(filepath.Join(t.TempDir(), "tasks.json"))
	writes := 0
	rollbackPersistErr := errors.New("rollback persist failed")
	mgr.checkpointFn = func(context.Context, string, []Snapshot) error {
		writes++
		if writes >= 2 {
			return rollbackPersistErr
		}
		return nil
	}
	onCommittedErr := errors.New("durable persist failed")
	runnerCalled := false
	_, submitErr := mgr.Submit(SubmitOptions{
		Type: "image_generation", Total: 1, Tier: TierLight, ID: "atomic-rollback",
		ClientTaskID: "user-a:key-1", ClientFingerprint: "fp-1",
		OnCommitted: func(Snapshot) error { return onCommittedErr },
	}, func(context.Context, Handle) error {
		runnerCalled = true
		return nil
	})
	if !errors.Is(submitErr, onCommittedErr) || !errors.Is(submitErr, rollbackPersistErr) {
		t.Fatalf("Submit err = %v, want join of OnCommitted and rollback persist errors", submitErr)
	}
	if runnerCalled {
		t.Fatal("runner must not start after OnCommitted rollback")
	}
	if len(mgr.Export()) != 0 {
		t.Fatalf("task not rolled back: %#v", mgr.Export())
	}
}

// TestManagerClientTaskIDIdempotentRetry 验证同一 client_task_id + 相同指纹重试
// 返回既有任务；不同指纹返回冲突。
func TestManagerClientTaskIDIdempotentRetry(t *testing.T) {
	mgr := NewManager()
	first, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ClientTaskID: "client-1", Payload: map[string]any{"prompt": "cat"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.ClientTaskID != "client-1" || first.TaskID == "" {
		t.Fatalf("first = %+v", first)
	}
	second, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ClientTaskID: "client-1", Payload: map[string]any{"prompt": "cat"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.TaskID != first.TaskID {
		t.Fatalf("idempotent retry created duplicate: %s vs %s", second.TaskID, first.TaskID)
	}
	if len(mgr.Export()) != 1 {
		t.Fatalf("duplicate task created: %d", len(mgr.Export()))
	}

	// 同一 key 不同 payload → 冲突。
	_, err = mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ClientTaskID: "client-1", Payload: map[string]any{"prompt": "dog"}}, nil)
	if !errors.Is(err, ErrClientTaskConflict) {
		t.Fatalf("conflict error = %v", err)
	}
}

// TestManagerClientTaskIDSurvivesRestart 验证 client_task_id 幂等映射随 checkpoint
// 持久化：重启后同一 key 重试返回已恢复的任务，不重复创建。
func TestManagerClientTaskIDSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	if _, err := mgr.Submit(SubmitOptions{
		Type:              "media_generate",
		Total:             1,
		Tier:              TierHeavy,
		ID:                "task-abc",
		ClientTaskID:      "client-restart",
		Payload:           map[string]any{"prompt": "cat"},
		ClientFingerprint: "fp-1",
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Persist(); err != nil {
		t.Fatal(err)
	}

	recovered := NewManager()
	recovered.SetCheckpointPath(path)
	if _, err := recovered.Recover(); err != nil {
		t.Fatal(err)
	}
	// 重试（相同指纹）→ 返回已恢复任务（非终态，已标记 interrupted），不新建。
	snap, err := recovered.Submit(SubmitOptions{
		Type:              "media_generate",
		Total:             1,
		Tier:              TierHeavy,
		ClientTaskID:      "client-restart",
		ClientFingerprint: "fp-1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if snap.TaskID != "task-abc" {
		t.Fatalf("restart retry got new task %s", snap.TaskID)
	}
	if len(recovered.Export()) != 1 {
		t.Fatalf("restart retry created duplicate: %d", len(recovered.Export()))
	}
}

// TestManagerCheckpointRoundTripPreservesResultNumber 验证 result 中的大整数在
// checkpoint round-trip 后仍保持 json.Number 精度（不丢失 unknown 数值）。
func TestManagerCheckpointRoundTripPreservesResultNumber(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	bumped := make(chan struct{})
	block := make(chan struct{})
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ID: "big-1"}, func(ctx context.Context, task Handle) error {
		task.Bump(50, map[string]any{"big": json.Number("9007199254740993")})
		close(bumped)
		<-block
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitChan(t, bumped)
	if err := mgr.Persist(); err != nil {
		t.Fatal(err)
	}
	close(block)
	waitStatus(t, mgr, "big-1", StatusCompleted)

	recovered := NewManager()
	recovered.SetCheckpointPath(path)
	if _, err := recovered.Recover(); err != nil {
		t.Fatal(err)
	}
	snap, ok := recovered.Get("big-1")
	if !ok {
		t.Fatal("task missing after recover")
	}
	raw, err := json.Marshal(snap.Result["big"])
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "9007199254740993" {
		t.Fatalf("big number = %s", raw)
	}
}

// TestManagerSubmitPersistFailureRollsBack 验证：checkpoint 写入失败时 Submit
// fail-closed——新任务不对外可见（内存回滚），避免重启后重复创建。
func TestManagerSubmitPersistFailureRollsBack(t *testing.T) {
	mgr := NewManager()
	mgr.SetCheckpointPath(filepath.Join(t.TempDir(), "tasks.json"))
	mgr.checkpointFn = func(context.Context, string, []Snapshot) error {
		return errors.New("disk full")
	}
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ClientTaskID: "client-fail"}, nil); err == nil {
		t.Fatal("submit must fail when checkpoint cannot be persisted")
	}
	if len(mgr.Export()) != 0 {
		t.Fatalf("failed submit must roll back, got %d tasks", len(mgr.Export()))
	}
	// 同一 key 重试也应失败（不会残留幂等映射导致误判）。
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ClientTaskID: "client-fail"}, nil); err == nil {
		t.Fatal("retry after rollback must still fail")
	}
}

// TestManagerPayloadRoundTrip 验证提交负载（Payload）随 checkpoint 持久化并在
// 恢复后保留：图片任务域用它投影 model/n/size/quality/resolution。
func TestManagerPayloadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	mgr := NewManager()
	mgr.SetCheckpointPath(path)
	payload := map[string]any{
		"prompt":     "a cat",
		"model":      "gpt-image-2",
		"n":          json.Number("2"),
		"size":       "1024x1024",
		"quality":    "hd",
		"resolution": "auto",
	}
	if _, err := mgr.Submit(SubmitOptions{Type: "image_generation", Total: 1, Tier: TierLight, ID: "payload-1", Payload: payload}, nil); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Persist(); err != nil {
		t.Fatal(err)
	}

	recovered := NewManager()
	recovered.SetCheckpointPath(path)
	if _, err := recovered.Recover(); err != nil {
		t.Fatal(err)
	}
	snap, ok := recovered.Get("payload-1")
	if !ok {
		t.Fatal("task missing after recover")
	}
	if snap.Payload["model"] != "gpt-image-2" || snap.Payload["quality"] != "hd" {
		t.Fatalf("payload = %#v", snap.Payload)
	}
	if n, ok := snap.Payload["n"].(json.Number); !ok || n.String() != "2" {
		t.Fatalf("payload n = %#v", snap.Payload["n"])
	}

	// Marshal/Unmarshal 快照也应保留 Payload。
	raw, err := MarshalSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := UnmarshalSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Payload["prompt"] != "a cat" || restored.Payload["resolution"] != "auto" {
		t.Fatalf("restored payload = %#v", restored.Payload)
	}
}
