package state

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

func TestEnvelopeChecksumAndVerify(t *testing.T) {
	t.Parallel()
	payload := map[string]any{
		"accounts": []any{
			map[string]any{"id": "a1", "status": "正常"},
			map[string]any{"id": "a2"},
		},
		"note": "中文 快照",
	}
	env, err := NewEnvelope(OwnerGo, "snap-001", 3, payload)
	if err != nil {
		t.Fatal(err)
	}
	if env.Generation != 3 || env.SchemaVersion != SchemaVersion ||
		env.SnapshotID != "snap-001" || env.Owner != OwnerGo {
		t.Fatalf("envelope fields = %#v", env)
	}
	if len(env.Checksum) != 64 {
		t.Fatalf("checksum = %q", env.Checksum)
	}
	if err := env.Verify(); err != nil {
		t.Fatal(err)
	}
	// 篡改 payload 后 Verify 必须失败；调用方改动原 map 不影响快照。
	payload["accounts"] = []any{map[string]any{"id": "hacked"}}
	if err := env.Verify(); err != nil {
		t.Fatal("original payload mutation must not affect envelope copy")
	}
	env.Payload["accounts"] = []any{map[string]any{"id": "hacked"}}
	if err := env.Verify(); err == nil {
		t.Fatal("tampered envelope payload must fail verification")
	}
}

func TestNewEnvelopeRequiresOwnerAndSnapshotID(t *testing.T) {
	t.Parallel()
	if _, err := NewEnvelope("", "s1", 1, nil); err == nil {
		t.Fatal("empty owner must fail")
	}
	if _, err := NewEnvelope("go", "", 1, nil); err == nil {
		t.Fatal("empty snapshot_id must fail")
	}
	env, err := NewEnvelope("go", "s1", 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if env.Payload == nil || len(env.Payload) != 0 {
		t.Fatalf("nil payload should normalize to empty object: %#v", env.Payload)
	}
}

func TestEnvelopeCloneIsIndependent(t *testing.T) {
	t.Parallel()
	env, err := NewEnvelope("go", "s1", 1, map[string]any{"items": []any{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	clone := env.Clone()
	clone.Payload["items"] = []any{9}
	items, _ := env.Payload["items"].([]any)
	if len(items) != 2 {
		t.Fatal("clone must not share payload with original")
	}
	if err := env.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestEnvelopePersistsAndVerifies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	env, err := NewEnvelope(OwnerGo, "snap-x", 2, map[string]any{"quota": 5, "ok": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := jsonio.WriteJSON(context.Background(), path, env); err != nil {
		t.Fatal(err)
	}
	var loaded Envelope
	status, err := jsonio.ReadJSON(path, &loaded)
	if err != nil {
		t.Fatal(err)
	}
	if status.Recovered {
		t.Fatal("primary should be read")
	}
	if loaded.Generation != 2 || loaded.SnapshotID != "snap-x" || loaded.Owner != OwnerGo {
		t.Fatalf("loaded = %#v", loaded)
	}
	if err := loaded.Verify(); err != nil {
		t.Fatalf("persisted envelope failed verify: %v", err)
	}
}

func TestWriterOwnerStateMachine(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	if owner.State() != StateInactive || owner.Owner() != OwnerPython {
		t.Fatalf("initial = state %s owner %q", owner.State(), owner.Owner())
	}
	if owner.CanWrite() || owner.CanWriteOwner(OwnerGo) {
		t.Fatal("inactive must not allow writes")
	}

	// 未 drain 就 Activate：fail-closed，状态不变。
	if err := owner.Activate(); err == nil {
		t.Fatal("activate from inactive must fail closed")
	}
	if owner.State() != StateInactive {
		t.Fatalf("failed activate must not change state: %s", owner.State())
	}

	// Drain：旧 writer 停止。
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if owner.State() != StateDraining || owner.CanWrite() {
		t.Fatalf("draining = %s canWrite=%v", owner.State(), owner.CanWrite())
	}
	if !owner.Status().OldStopped {
		t.Fatal("drain must mark old writer stopped")
	}

	// 未快照就 Activate：仍 fail-closed。
	if err := owner.Activate(); err == nil {
		t.Fatal("activate without snapshot must fail closed")
	}
	if owner.State() != StateDraining {
		t.Fatalf("failed activate must keep draining: %s", owner.State())
	}

	// 快照完成后 Activate 成功，CanWrite 只允许 active+go。
	if err := owner.MarkSnapshot("snap-a1"); err != nil {
		t.Fatal(err)
	}
	if owner.SnapshotID() != "snap-a1" || owner.Generation() != 1 {
		t.Fatalf("snapshot = %q gen=%d", owner.SnapshotID(), owner.Generation())
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：内存 active+go 必须先持久化，CanWrite 才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if owner.State() != StateActive || owner.Owner() != OwnerGo || !owner.CanWrite() {
		t.Fatalf("active = %s owner=%q canWrite=%v", owner.State(), owner.Owner(), owner.CanWrite())
	}
	if !owner.CanWriteOwner(OwnerGo) || owner.CanWriteOwner(OwnerPython) {
		t.Fatal("CanWriteOwner must only allow the active go owner")
	}
	if err := owner.Validate(); err != nil {
		t.Fatal(err)
	}

	// Rollback 后禁止写。
	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	if owner.State() != StateRollback || owner.CanWrite() {
		t.Fatalf("rollback = %s canWrite=%v", owner.State(), owner.CanWrite())
	}

	// Reset 允许重新切换；generation 不倒退。
	gen := owner.Generation()
	if err := owner.Reset(); err != nil {
		t.Fatal(err)
	}
	if owner.State() != StateInactive || owner.Owner() != OwnerPython || owner.Generation() != gen {
		t.Fatalf("reset = %s owner=%q gen=%d", owner.State(), owner.Owner(), owner.Generation())
	}
	if owner.SnapshotID() != "" {
		t.Fatalf("reset must clear snapshot id: %q", owner.SnapshotID())
	}
}

func TestWriterOwnerInvalidTransitions(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("config")
	if err := owner.MarkSnapshot("s"); err == nil {
		t.Fatal("snapshot before drain must fail")
	}
	if err := owner.Rollback(); err == nil {
		t.Fatal("rollback from inactive must fail")
	}
	if err := owner.Reset(); err == nil {
		t.Fatal("reset from inactive must fail")
	}
	_ = owner.Drain()
	_ = owner.MarkSnapshot("s")
	_ = owner.Activate()
	if err := owner.Drain(); err == nil {
		t.Fatal("drain from active must fail")
	}
	if err := owner.MarkSnapshot("s2"); err == nil {
		t.Fatal("snapshot from active must fail")
	}
	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Drain(); err == nil {
		t.Fatal("drain from rollback must fail")
	}
}

func TestWriterOwnerDefaultDomain(t *testing.T) {
	t.Parallel()
	if got := NewWriterOwner("  ").Domain(); got != "default" {
		t.Fatalf("default domain = %q", got)
	}
	if got := NewWriterOwner("accounts").Domain(); got != "accounts" {
		t.Fatalf("domain = %q", got)
	}
}

func TestEnvelopeRoundTripPreservesBigIntegers(t *testing.T) {
	t.Parallel()
	big := "123456789012345678901234567890"
	payload := map[string]any{
		"big":   json.Number(big),
		"quota": json.Number("9007199254740993"), // 2^53+1，float64 会丢精度
		"note":  "中文",
	}
	env, err := NewEnvelope(OwnerGo, "snap-big", 1, payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Verify(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	if err := jsonio.WriteJSON(context.Background(), path, env); err != nil {
		t.Fatal(err)
	}
	var loaded Envelope
	if _, err := jsonio.ReadJSON(path, &loaded); err != nil {
		t.Fatal(err)
	}
	if err := loaded.Verify(); err != nil {
		t.Fatalf("persisted envelope failed verify: %v", err)
	}
	if got, ok := loaded.Payload["big"].(json.Number); !ok || string(got) != big {
		t.Fatalf("big integer lost precision in envelope: %#v (%T)", loaded.Payload["big"], loaded.Payload["big"])
	}
	if got, ok := loaded.Payload["quota"].(json.Number); !ok || string(got) != "9007199254740993" {
		t.Fatalf("quota lost precision in envelope: %#v (%T)", loaded.Payload["quota"], loaded.Payload["quota"])
	}
}

func TestOwnerSnapshotPersistAndLoadRoundTrip(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	_ = owner.Drain()
	_ = owner.MarkSnapshot("snap-1")
	_ = owner.Activate()
	path := filepath.Join(t.TempDir(), "owner.json")
	// owner/data 原子切换：先持久化 active+go 快照，CanWrite 才允许数据写入。
	if err := owner.Save(path); err != nil {
		t.Fatal(err)
	}
	if !owner.CanWrite() {
		t.Fatal("precondition: owner should be active")
	}
	loaded, err := LoadOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State() != StateActive || loaded.Owner() != OwnerGo || !loaded.CanWrite() {
		t.Fatalf("restored owner = %s owner=%q canWrite=%v", loaded.State(), loaded.Owner(), loaded.CanWrite())
	}
	if loaded.Generation() != owner.Generation() || loaded.SnapshotID() != "snap-1" {
		t.Fatalf("restored fields = gen %d snap %q", loaded.Generation(), loaded.SnapshotID())
	}
	if err := loaded.Validate(); err != nil {
		t.Fatalf("restored owner invalid: %v", err)
	}
}

func TestOwnerActiveRestartRecovery(t *testing.T) {
	t.Parallel()
	// 模拟 active 状态下进程退出：保存快照后再"重启"加载，恢复后仍可写。
	owner := NewWriterOwner("config")
	_ = owner.Drain()
	_ = owner.MarkSnapshot("snap-restart")
	_ = owner.Activate()
	path := filepath.Join(t.TempDir(), "owner.json")
	if err := owner.Save(path); err != nil {
		t.Fatal(err)
	}
	recovered, err := LoadOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	if !recovered.CanWrite() {
		t.Fatal("active owner must remain writable after restart recovery")
	}
	if err := recovered.Rollback(); err != nil {
		t.Fatalf("recovered active owner should support rollback: %v", err)
	}
}

func TestOwnerRestoreBadStateFailClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		snap OwnerSnapshot
	}{
		{
			name: "unknown state",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: "limbo", Owner: OwnerPython},
		},
		{
			name: "active without snapshot",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateActive, Owner: OwnerGo, OldStopped: true},
		},
		{
			name: "active with python owner",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateActive, Owner: OwnerPython, OldStopped: true, SnapshotDone: true},
		},
		{
			name: "draining without stopped",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateDraining, Owner: OwnerGo},
		},
		{
			name: "inactive with go owner",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateInactive, Owner: OwnerGo},
		},
		{
			name: "empty domain",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, State: StateInactive, Owner: OwnerPython},
		},
		{
			name: "wrong schema",
			snap: OwnerSnapshot{SchemaVersion: 99, Domain: "x", State: StateInactive, Owner: OwnerPython},
		},
		{
			name: "unknown owner",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateInactive, Owner: "someone"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner := NewWriterOwner("x")
			if err := owner.Restore(tc.snap); err == nil {
				t.Fatalf("Restore(%q) must fail closed", tc.name)
			}
			if err := ValidateOwnerSnapshot(tc.snap); err == nil {
				t.Fatalf("ValidateOwnerSnapshot(%q) must fail", tc.name)
			}
		})
	}
}

func TestOwnerRestoreGenerationNoRollback(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	_ = owner.Drain()
	_ = owner.MarkSnapshot("snap-1") // gen 1
	_ = owner.MarkSnapshot("snap-2") // gen 2
	_ = owner.Activate()
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if owner.Generation() != 2 {
		t.Fatalf("generation = %d", owner.Generation())
	}
	older := owner.Snapshot()
	older.Generation = 1
	if err := owner.Restore(older); err == nil {
		t.Fatal("restore with lower generation must be rejected")
	}
	if owner.Generation() != 2 || !owner.CanWrite() {
		t.Fatalf("owner must be unchanged after rejected restore: gen=%d canWrite=%v", owner.Generation(), owner.CanWrite())
	}
	// 相同或更高 generation 允许。
	equal := owner.Snapshot()
	if err := owner.Restore(equal); err != nil {
		t.Fatalf("restore with equal generation must succeed: %v", err)
	}
	if !owner.CanWrite() {
		t.Fatal("owner should remain active after equal-generation restore")
	}
}

func TestLoadOwnerBadFileFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "owner.json")
	if err := jsonio.WriteJSON(context.Background(), path, map[string]any{
		"schema_version": SchemaVersion,
		"domain":         "x",
		"state":          "active",
		"owner":          OwnerGo,
		"generation":     1,
		"old_stopped":    true,
		"snapshot_done":  false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOwner(path); err == nil {
		t.Fatal("LoadOwner of bad active state must fail closed")
	}
}

func TestWriterOwnerWithWriteGated(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	ran := false
	fn := func() error { ran = true; return nil }

	// inactive → denied，callback 不执行。
	if err := owner.WithWrite(fn); err == nil {
		t.Fatal("inactive WithWrite must be denied")
	}
	if ran {
		t.Fatal("callback must not run when denied")
	}
	var denied *WriteDeniedError
	if err := owner.WithWrite(fn); !errors.As(err, &denied) {
		t.Fatalf("expected *WriteDeniedError, got %T: %v", err, err)
	}
	if denied.Domain != "accounts" || denied.State != StateInactive || denied.Owner != OwnerPython {
		t.Fatalf("denied = %#v", denied)
	}

	// draining → denied。
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.WithWrite(fn); err == nil {
		t.Fatal("draining WithWrite must be denied")
	}

	// active → callback 执行。
	if err := owner.MarkSnapshot("s"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：active+go 必须持久化后才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if err := owner.WithWrite(fn); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("callback must run when active")
	}

	// rollback → denied。
	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	ran = false
	if err := owner.WithWrite(fn); err == nil {
		t.Fatal("rollback WithWrite must be denied")
	}
	if ran {
		t.Fatal("callback must not run after rollback")
	}
}

func TestWriterOwnerWithWriteBlocksRollback(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("s"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：active+go 必须持久化后才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}

	inLock := make(chan struct{})
	release := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- owner.WithWrite(func() error {
			close(inLock)
			<-release
			return nil
		})
	}()
	<-inLock // callback 已进入锁内

	rollbackDone := make(chan error, 1)
	go func() { rollbackDone <- owner.Rollback() }()

	// callback 仍持锁，Rollback 必须等待，不能提前返回。
	select {
	case err := <-rollbackDone:
		t.Fatalf("rollback should wait for in-flight write, returned early: %v", err)
	default:
	}

	close(release)
	if err := <-writeDone; err != nil {
		t.Fatalf("write callback failed: %v", err)
	}
	if err := <-rollbackDone; err != nil {
		t.Fatalf("rollback after write failed: %v", err)
	}
	if owner.State() != StateRollback || owner.CanWrite() {
		t.Fatalf("owner should be rolled back: %s canWrite=%v", owner.State(), owner.CanWrite())
	}
}

func TestWriterOwnerWithWriteContextCancelled(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("s"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	if err := owner.WithWriteContext(ctx, func(context.Context) error { ran = true; return nil }); err == nil {
		t.Fatal("cancelled ctx must fail before running callback")
	}
	if ran {
		t.Fatal("callback must not run for cancelled ctx")
	}
}

func TestOwnerRestoreDomainMismatchFailsClosed(t *testing.T) {
	t.Parallel()
	owner := NewWriterOwner("accounts")
	other := NewWriterOwner("config")
	if err := other.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := other.MarkSnapshot("s"); err != nil {
		t.Fatal(err)
	}
	if err := other.Activate(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Restore(other.Snapshot()); err == nil {
		t.Fatal("restore with different domain must fail closed")
	}
	if owner.State() != StateInactive || owner.Domain() != "accounts" {
		t.Fatalf("owner must be unchanged: %s %q", owner.State(), owner.Domain())
	}
	// 相同 domain 允许。
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("s-own"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Restore(owner.Snapshot()); err != nil {
		t.Fatalf("same-domain restore should succeed: %v", err)
	}
}

func TestValidateOwnerSnapshotRejectsUnreachableCombos(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		snap OwnerSnapshot
	}{
		{
			name: "draining with go owner",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateDraining, Owner: OwnerGo, OldStopped: true},
		},
		{
			name: "inactive snapshot_done",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateInactive, Owner: OwnerPython, SnapshotDone: true, SnapshotID: "s"},
		},
		{
			name: "active generation zero",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateActive, Owner: OwnerGo, OldStopped: true, SnapshotDone: true},
		},
		{
			name: "snapshot_done without id",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateDraining, Owner: OwnerPython, OldStopped: true, SnapshotDone: true},
		},
		{
			name: "snapshot_id without done",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateDraining, Owner: OwnerPython, OldStopped: true, SnapshotID: "s"},
		},
		{
			name: "rollback without stopped",
			snap: OwnerSnapshot{SchemaVersion: SchemaVersion, Domain: "x", State: StateRollback, Owner: OwnerGo},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateOwnerSnapshot(tc.snap); err == nil {
				t.Fatalf("ValidateOwnerSnapshot(%q) must fail", tc.name)
			}
		})
	}
}

func TestRestoreSameGenerationDangerousStateRejected(t *testing.T) {
	t.Parallel()

	// active 覆盖已 rollback 的 owner（同 generation）：撤销回滚，危险。
	rollbackOwner := NewWriterOwner("accounts")
	_ = rollbackOwner.Drain()
	_ = rollbackOwner.MarkSnapshot("snap-1")
	_ = rollbackOwner.Activate()
	_ = rollbackOwner.Rollback()
	if rollbackOwner.Generation() != 1 || rollbackOwner.State() != StateRollback {
		t.Fatalf("precondition: state=%s gen=%d", rollbackOwner.State(), rollbackOwner.Generation())
	}
	preRollback := OwnerSnapshot{
		SchemaVersion: SchemaVersion,
		Domain:        "accounts",
		State:         StateActive,
		Owner:         OwnerGo,
		Generation:    1,
		SnapshotID:    "snap-1",
		OldStopped:    true,
		SnapshotDone:  true,
	}
	if err := rollbackOwner.Restore(preRollback); err == nil {
		t.Fatal("same-generation restore of active over rollback must fail closed")
	}
	if rollbackOwner.State() != StateRollback || rollbackOwner.CanWrite() {
		t.Fatalf("owner must stay rolled back: %s canWrite=%v", rollbackOwner.State(), rollbackOwner.CanWrite())
	}

	// inactive 覆盖 active（同 generation）：关停正在写入的 owner，危险。
	activeOwner := NewWriterOwner("accounts")
	_ = activeOwner.Drain()
	_ = activeOwner.MarkSnapshot("snap-2")
	_ = activeOwner.Activate()
	if err := activeOwner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if activeOwner.Generation() != 1 || activeOwner.State() != StateActive {
		t.Fatalf("precondition: state=%s gen=%d", activeOwner.State(), activeOwner.Generation())
	}
	inactiveSnap := OwnerSnapshot{
		SchemaVersion: SchemaVersion,
		Domain:        "accounts",
		State:         StateInactive,
		Owner:         OwnerPython,
		Generation:    1,
	}
	if err := activeOwner.Restore(inactiveSnap); err == nil {
		t.Fatal("same-generation restore of inactive over active must fail closed")
	}
	if activeOwner.State() != StateActive || !activeOwner.CanWrite() {
		t.Fatalf("owner must stay active: %s canWrite=%v", activeOwner.State(), activeOwner.CanWrite())
	}

	// draining 覆盖 active（同 generation）：回退激活，危险。
	drainingSnap := OwnerSnapshot{
		SchemaVersion: SchemaVersion,
		Domain:        "accounts",
		State:         StateDraining,
		Owner:         OwnerPython,
		Generation:    1,
		OldStopped:    true,
		SnapshotDone:  true,
		SnapshotID:    "snap-2",
	}
	if err := activeOwner.Restore(drainingSnap); err == nil {
		t.Fatal("same-generation restore of draining over active must fail closed")
	}
	if activeOwner.State() != StateActive || !activeOwner.CanWrite() {
		t.Fatalf("owner must stay active after rejected draining restore: %s canWrite=%v", activeOwner.State(), activeOwner.CanWrite())
	}

	// 更高 generation 的恢复仍是合法路径（新的决策周期），不受此限制。
	newerActive := OwnerSnapshot{
		SchemaVersion: SchemaVersion,
		Domain:        "accounts",
		State:         StateActive,
		Owner:         OwnerGo,
		Generation:    3,
		SnapshotID:    "snap-3",
		OldStopped:    true,
		SnapshotDone:  true,
	}
	if err := activeOwner.Restore(newerActive); err != nil {
		t.Fatalf("higher-generation restore must still succeed: %v", err)
	}
	// 更高 generation 的恢复改变了可持久化字段，耐久性证明失效；重新 Save 后
	// active+go 才允许数据写入（owner/data 原子切换）。
	if err := activeOwner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatalf("persist restored owner: %v", err)
	}
	if activeOwner.Generation() != 3 || !activeOwner.CanWrite() {
		t.Fatalf("owner should adopt newer active snapshot: gen=%d canWrite=%v", activeOwner.Generation(), activeOwner.CanWrite())
	}
}

func TestSaveDoesNotPersistRolledBackActiveSnapshot(t *testing.T) {
	owner := NewWriterOwner("accounts")
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-1"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "owner.json")
	// 首次持久化后 CanWrite 才为真（owner/data 原子切换前置）。
	if err := owner.Save(path); err != nil {
		t.Fatal(err)
	}
	if !owner.CanWrite() {
		t.Fatal("precondition: owner must be active+go")
	}

	inSave := make(chan struct{})
	release := make(chan struct{})
	oldHook := saveWriteHook
	saveWriteHook = func() {
		close(inSave)
		<-release
	}
	defer func() { saveWriteHook = oldHook }()

	saveDone := make(chan error, 1)
	go func() { saveDone <- owner.Save(path) }()
	<-inSave // Save 已持 owner 锁，即将落盘

	rollbackDone := make(chan error, 1)
	go func() { rollbackDone <- owner.Rollback() }()

	select {
	case err := <-rollbackDone:
		t.Fatalf("rollback must wait for in-flight save, returned early: %v", err)
	default:
	}

	close(release)
	if err := <-saveDone; err != nil {
		t.Fatalf("save failed: %v", err)
	}
	if err := <-rollbackDone; err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	if owner.State() != StateRollback || owner.CanWrite() {
		t.Fatalf("owner should be rolled back: %s canWrite=%v", owner.State(), owner.CanWrite())
	}
	// 落盘内容反映 Save 持锁时刻的真实状态（active+go），Rollback 在 Save 之后生效；
	// Save 绝不可能写出"已回滚后的 active+go"。
	loaded, err := LoadOwner(path)
	if err != nil {
		t.Fatalf("persisted snapshot must be loadable: %v", err)
	}
	if loaded.State() != StateActive || loaded.Owner() != OwnerGo || !loaded.CanWrite() {
		t.Fatalf("persisted snapshot = %s/%s canWrite=%v, want active+go", loaded.State(), loaded.Owner(), loaded.CanWrite())
	}
}

func TestSaveAfterRollbackPersistsRollbackState(t *testing.T) {
	owner := NewWriterOwner("accounts")
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-1"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "owner.json")
	if err := owner.Save(path); err != nil {
		t.Fatalf("save after rollback: %v", err)
	}
	loaded, err := LoadOwner(path)
	if err != nil {
		t.Fatalf("persisted rollback snapshot must be loadable: %v", err)
	}
	if loaded.State() != StateRollback {
		t.Fatalf("persisted state = %s, want rollback", loaded.State())
	}
	if loaded.CanWrite() {
		t.Fatal("rolled-back owner must not be writable after restore")
	}
}

func TestSaveConcurrentActivatePersistsConsistentState(t *testing.T) {
	owner := NewWriterOwner("accounts")
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-1"); err != nil {
		t.Fatal(err)
	}
	if owner.State() != StateDraining {
		t.Fatalf("precondition: state = %s", owner.State())
	}
	path := filepath.Join(t.TempDir(), "owner.json")

	inSave := make(chan struct{})
	release := make(chan struct{})
	oldHook := saveWriteHook
	saveWriteHook = func() {
		close(inSave)
		<-release
	}
	defer func() { saveWriteHook = oldHook }()

	saveDone := make(chan error, 1)
	go func() { saveDone <- owner.Save(path) }()
	<-inSave // Save 已持锁，即将落盘

	activateDone := make(chan error, 1)
	go func() { activateDone <- owner.Activate() }()

	select {
	case err := <-activateDone:
		t.Fatalf("activate must wait for in-flight save, returned early: %v", err)
	default:
	}

	close(release)
	if err := <-saveDone; err != nil {
		t.Fatalf("save failed: %v", err)
	}
	if err := <-activateDone; err != nil {
		t.Fatalf("activate failed: %v", err)
	}
	// owner/data 原子切换：Save 捕获的是 draining（持锁时刻），Activate 之后内存
	// active+go 尚未重新持久化，数据写入必须等新的 Save（耐久性证明）。
	if owner.State() != StateActive {
		t.Fatalf("owner should be active after save: %s", owner.State())
	}
	if owner.CanWrite() {
		t.Fatal("active+go after concurrent save must not be writable until a post-activate Save persists active+go")
	}
	// 落盘内容是 draining（Save 持锁时刻的真实状态），不是激活后的 active。
	loaded, err := LoadOwner(path)
	if err != nil {
		t.Fatalf("persisted snapshot must be loadable: %v", err)
	}
	if loaded.State() != StateDraining || loaded.Owner() != OwnerPython {
		t.Fatalf("persisted snapshot = %s/%s, want draining/python", loaded.State(), loaded.Owner())
	}
	if loaded.SnapshotID() != "snap-1" || !loaded.Status().SnapshotDone {
		t.Fatalf("persisted draining snapshot must keep snapshot record: %+v", loaded.Status())
	}
}
