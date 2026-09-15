package control

// owner/data 原子切换验收测试。
//
// 这些用例锁定 C6.2 的耐久性 gate：Controller.Switch 只推进内存 active+go，
// 数据写入必须先显式 Save 持久化 owner 快照。由此崩溃窗口被关闭——不可能出现
// "Go 已提交数据但 owner 快照仍允许错误 writer"的状态：
//
//   - 未 Save 就崩溃：重启从 owner 目录恢复旧状态（无文件→inactive/python 或上一个
//     持久化状态），Go 无写权，Python 仍权威，不会有孤儿 Go 写入。
//   - Save 后才写：owner 文件已含 active+go，重启加载后 Go 是唯一 writer。
//
// 本文件只依赖本地 TempDir / 内存 manager，不触网、不碰数据库。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/state"
)

// TestAtomicSwitchWithoutSaveDeniesWrite 验证 Switch 后未 Save：owner 是 active+go
// 但 CanWrite/WithWrite 一律拒写，Reason 指明"not persisted"，DomainStatus.Persisted
// 为 false。这是 owner/data 原子切换的第一道门。
func TestAtomicSwitchWithoutSaveDeniesWrite(t *testing.T) {
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	mgr.SetDir(t.TempDir()) // dir 已配置，但尚无 Save
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-nosave", "operator"); err != nil {
		t.Fatal(err)
	}
	ds := mgr.DomainStatus(DomainSettings)
	if ds.State != state.StateActive || ds.Owner != state.OwnerGo {
		t.Fatalf("switch must reach active+go, got %s/%s", ds.State, ds.Owner)
	}
	if ds.Persisted {
		t.Fatal("before Save, DomainStatus.Persisted must be false")
	}
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("active+go without durable Save must not be writable")
	}
	ran := false
	err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		return nil
	})
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if !strings.Contains(denied.Reason, "not persisted") {
		t.Fatalf("denied reason = %q, want not-persisted", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run before durable Save")
	}
}

// TestAtomicSwitchSaveThenWriteAllows 验证 Switch → Save 后 CanWrite/WithWrite 放行，
// 回调执行。这是运维"activate 后显式 Save"的标准路径。
func TestAtomicSwitchSaveThenWriteAllows(t *testing.T) {
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-saved", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainSettings)
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("active+go after durable Save must be writable")
	}
	if !mgr.DomainStatus(DomainSettings).Persisted {
		t.Fatal("DomainStatus.Persisted must be true after Save")
	}
	ran := false
	if err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("post-Save WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run after durable Save")
	}
}

// TestAtomicSwitchCrashBeforeSaveKeepsOldOwner 验证崩溃窗口关闭：Switch 后未 Save 就
// "崩溃"（丢弃该 manager），新 manager 从同一 owner 目录重启。因为从未 Save，目录里
// 没有 owner 文件，恢复为默认 inactive/python——Go 无写权，Python 仍是权威 writer，
// 绝不可能出现"Go 已写数据但 owner 快照仍允许错误 writer"。
func TestAtomicSwitchCrashBeforeSaveKeepsOldOwner(t *testing.T) {
	ownerDir := t.TempDir()
	flags := staticFlags{DomainSettings: true}

	mgr := NewManager([]string{DomainSettings}, flags)
	mgr.SetDir(ownerDir)
	if err := NewController(mgr, nil).Switch(DomainSettings, "snap-crash", "operator"); err != nil {
		t.Fatal(err)
	}
	// 未 Save：内存 active+go，但任何数据写入都被拒（耐久性 gate）。
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("active+go without Save must not be writable")
	}

	// 模拟进程崩溃：丢弃 mgr，用全新 manager 从同一 owner 目录重启。
	reloaded := NewManager([]string{DomainSettings}, flags)
	if err := reloaded.LoadDir(ownerDir); err != nil {
		t.Fatalf("restart LoadDir must succeed: %v", err)
	}
	ds := reloaded.DomainStatus(DomainSettings)
	if ds.State != state.StateInactive || ds.Owner != state.OwnerPython || ds.CanWrite {
		t.Fatalf("restart after crash-before-save = %s/%s canWrite=%v, want inactive/python",
			ds.State, ds.Owner, ds.CanWrite)
	}
}

// TestAtomicSwitchPersistThenRestartRecoversWrite 验证耐久性证明：Switch → Save 后
// 崩溃重启，新 manager 从磁盘恢复 active+go，Go 是唯一 writer（写入可继续）。
func TestAtomicSwitchPersistThenRestartRecoversWrite(t *testing.T) {
	ownerDir := t.TempDir()
	flags := staticFlags{DomainSettings: true}

	src := NewManager([]string{DomainSettings}, flags)
	src.SetDir(ownerDir)
	ctrl := NewController(src, nil)
	if err := ctrl.Switch(DomainSettings, "snap-durable", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Save(DomainSettings); err != nil {
		t.Fatal(err)
	}
	if !src.CanWrite(DomainSettings) {
		t.Fatal("active+go after durable Save must be writable")
	}

	reloaded := NewManager([]string{DomainSettings}, flags)
	if err := reloaded.LoadDir(ownerDir); err != nil {
		t.Fatalf("restart LoadDir must succeed: %v", err)
	}
	ds := reloaded.DomainStatus(DomainSettings)
	if ds.State != state.StateActive || ds.Owner != state.OwnerGo || !ds.CanWrite {
		t.Fatalf("restart after durable Save = %s/%s canWrite=%v, want active/go", ds.State, ds.Owner, ds.CanWrite)
	}
	if !ds.Persisted {
		t.Fatal("loaded owner must be Persisted (loaded from disk)")
	}
}

// TestAtomicSwitchRestoreOfNewerStateRequiresResave 验证非幂等 Restore 会清除耐久性
// 证明：更高 generation 的 active 快照恢复后必须重新 Save 才允许写入。
func TestAtomicSwitchRestoreOfNewerStateRequiresResave(t *testing.T) {
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-v1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainSettings)
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("precondition: persisted active+go must be writable")
	}

	// 更高 generation 的恢复（模拟采纳其它进程/决策周期写出的新快照）。
	owner := mgr.Owner(DomainSettings)
	newer := owner.Snapshot()
	newer.Generation++
	if err := owner.Restore(newer); err != nil {
		t.Fatalf("higher-generation restore must succeed: %v", err)
	}
	// 非幂等 Restore 只改内存：耐久性证明失效，必须重新 Save。
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("non-idempotent restore must clear the durable-write right until re-Save")
	}
	persistActive(t, mgr, DomainSettings)
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("re-Save after restore must restore write right")
	}
}
