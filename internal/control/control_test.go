package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/state"
)

// staticFlags 是测试用的 FlagProvider。
type staticFlags map[string]bool

func (f staticFlags) DomainEnabled(domain string) bool {
	return f[domain]
}

func allOff(domains []string) staticFlags {
	flags := staticFlags{}
	for _, domain := range domains {
		flags[domain] = false
	}
	return flags
}

// persistActive 持久化刚 Switch 的域。owner/data 原子切换：Switch 只推进内存
// active+go，必须显式 Save 后 CanWrite/WithWrite 才允许数据写入。生产由运维在
// activate 后显式调用；测试模拟该步骤。
func persistActive(t *testing.T, mgr *Manager, domain string) {
	t.Helper()
	mgr.SetDir(t.TempDir())
	if err := mgr.Save(domain); err != nil {
		t.Fatal(err)
	}
}

func TestNewManagerRegistersDefaultDomainsReadOnly(t *testing.T) {
	t.Parallel()
	mgr := NewManager(DefaultDomains, allOff(DefaultDomains))
	domains := mgr.Domains()
	if len(domains) != len(DefaultDomains) {
		t.Fatalf("domains = %v, want %d", domains, len(DefaultDomains))
	}
	report := mgr.Status()
	if len(report.Domains) != len(DefaultDomains) {
		t.Fatalf("report domains = %d, want %d", len(report.Domains), len(DefaultDomains))
	}
	for _, ds := range report.Domains {
		if ds.State != state.StateInactive || ds.Owner != state.OwnerPython {
			t.Fatalf("%s = state %s owner %q, want inactive/python", ds.Domain, ds.State, ds.Owner)
		}
		if ds.CanWrite {
			t.Fatalf("%s must not be writable by default", ds.Domain)
		}
		if ds.RollbackDeadline != (time.Time{}) {
			t.Fatalf("%s must not project rollback deadline when inactive", ds.Domain)
		}
	}
	if mgr.Owner("settings") == nil || mgr.Owner("unknown") != nil {
		t.Fatal("Owner lookup must return per-domain owner and nil for unknown")
	}
}

func TestManagerCanWriteRequiresActiveAndFlag(t *testing.T) {
	t.Parallel()
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	ctrl := NewController(mgr, nil)

	// owner inactive + flag on：仍不可写。
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("inactive owner must not be writable even with flag on")
	}
	if err := ctrl.Switch(DomainSettings, "snap-1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainSettings)
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("active+go with flag on must be writable")
	}

	// active+go + flag off：不可写（双门控第二道）。
	flags[DomainSettings] = false
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("active owner with flag off must not be writable")
	}
	flags[DomainSettings] = true
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("active owner with flag on must be writable again")
	}
}

func TestManagerCanWriteUnknownDomainFalse(t *testing.T) {
	t.Parallel()
	mgr := NewManager(DefaultDomains, allOff(DefaultDomains))
	if mgr.CanWrite("does-not-exist") {
		t.Fatal("unknown domain must never be writable")
	}
	if mgr.FlagEnabled("does-not-exist") {
		t.Fatal("unknown domain flag must be off")
	}
}

func TestManagerWithWriteGate(t *testing.T) {
	t.Parallel()
	flags := staticFlags{DomainAccounts: true}
	mgr := NewManager([]string{DomainAccounts}, flags)
	ctrl := NewController(mgr, nil)

	ran := false
	write := func() error {
		return mgr.WithWrite(DomainAccounts, context.Background(), func(context.Context) error {
			ran = true
			return nil
		})
	}

	// inactive：拒绝，callback 不执行。
	if err := write(); err == nil {
		t.Fatal("inactive WithWrite must be denied")
	}
	if ran {
		t.Fatal("callback must not run when denied")
	}
	var denied *state.WriteDeniedError
	if err := write(); !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if denied.Domain != DomainAccounts {
		t.Fatalf("denied domain = %q", denied.Domain)
	}

	// active+go + flag on：执行。
	if err := ctrl.Switch(DomainAccounts, "snap-a", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainAccounts)
	if err := write(); err != nil {
		t.Fatalf("active WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run when active+go with flag on")
	}

	// rollback：拒绝。
	if err := ctrl.Rollback(DomainAccounts, "operator"); err != nil {
		t.Fatal(err)
	}
	ran = false
	if err := write(); err == nil {
		t.Fatal("rollback WithWrite must be denied")
	}
	if ran {
		t.Fatal("callback must not run after rollback")
	}

	// active+go 但 flag 关闭：拒绝。
	if err := ctrl.Reset(DomainAccounts, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Switch(DomainAccounts, "snap-b", "operator"); err != nil {
		t.Fatal(err)
	}
	flags[DomainAccounts] = false
	ran = false
	if err := write(); err == nil {
		t.Fatal("flag-off WithWrite must be denied even when owner active")
	}
	if ran {
		t.Fatal("callback must not run when flag off")
	}
}

func TestControllerSwitchAndRollbackCycle(t *testing.T) {
	t.Parallel()
	flags := staticFlags{DomainProxy: true}
	mgr := NewManager([]string{DomainProxy}, flags)
	ctrl := NewController(mgr, nil)

	// 完整切换：drain → snapshot → activate。
	if err := ctrl.Switch(DomainProxy, "snap-p1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainProxy)
	ds := mgr.DomainStatus(DomainProxy)
	if ds.State != state.StateActive || ds.Owner != state.OwnerGo || !ds.CanWrite {
		t.Fatalf("after switch = %s/%s canWrite=%v", ds.State, ds.Owner, ds.CanWrite)
	}
	if ds.Generation != 1 || ds.SnapshotID != "snap-p1" {
		t.Fatalf("generation/snapshot = %d/%q", ds.Generation, ds.SnapshotID)
	}
	if ds.RollbackDeadline.IsZero() {
		t.Fatal("active domain must project a rollback deadline")
	}

	// 已激活后再次 Switch：fail-closed，不进入双写。
	if err := ctrl.Switch(DomainProxy, "snap-p2", "operator"); err == nil {
		t.Fatal("switch on active domain must fail closed")
	}

	// Rollback：写关闭，状态保留 snapshot 供恢复。
	if err := ctrl.Rollback(DomainProxy, "operator"); err != nil {
		t.Fatal(err)
	}
	ds = mgr.DomainStatus(DomainProxy)
	if ds.State != state.StateRollback || ds.CanWrite {
		t.Fatalf("after rollback = %s canWrite=%v", ds.State, ds.CanWrite)
	}
	if ds.Generation != 1 || ds.SnapshotID != "snap-p1" {
		t.Fatalf("rollback must retain snapshot/generation: gen=%d snap=%q", ds.Generation, ds.SnapshotID)
	}

	// Reset：回到 inactive/python，generation 不倒退。
	if err := ctrl.Reset(DomainProxy, "operator"); err != nil {
		t.Fatal(err)
	}
	ds = mgr.DomainStatus(DomainProxy)
	if ds.State != state.StateInactive || ds.Owner != state.OwnerPython || ds.CanWrite {
		t.Fatalf("after reset = %s/%s canWrite=%v", ds.State, ds.Owner, ds.CanWrite)
	}
	if ds.Generation != 1 {
		t.Fatalf("reset must keep generation: %d", ds.Generation)
	}
}

func TestControllerActivateFailsClosedWithoutSnapshot(t *testing.T) {
	t.Parallel()
	mgr := NewManager([]string{DomainLogs}, allOff(DefaultDomains))
	ctrl := NewController(mgr, nil)
	if err := ctrl.Drain(DomainLogs, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Activate(DomainLogs, "operator"); err == nil {
		t.Fatal("activate without snapshot must fail closed")
	}
	if mgr.DomainStatus(DomainLogs).State != state.StateDraining {
		t.Fatal("failed activate must keep draining state")
	}
}

func TestManagerSaveLoadRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	flags := staticFlags{DomainGallery: true}
	mgr := NewManager([]string{DomainGallery}, flags)
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainGallery, "snap-g1", "operator"); err != nil {
		t.Fatal(err)
	}
	mgr.SetDir(dir)
	if err := ctrl.Save(DomainGallery); err != nil {
		t.Fatal(err)
	}
	path := mgr.Path(DomainGallery)
	if path == "" {
		t.Fatal("path must be set after SetDir")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("owner file missing: %v", err)
	}

	// 新管理器从同一目录加载，恢复 active。
	reloaded := NewManager([]string{DomainGallery}, flags)
	if err := reloaded.LoadDir(dir); err != nil {
		t.Fatal(err)
	}
	ds := reloaded.DomainStatus(DomainGallery)
	if ds.State != state.StateActive || ds.Owner != state.OwnerGo || !ds.CanWrite {
		t.Fatalf("reloaded = %s/%s canWrite=%v", ds.State, ds.Owner, ds.CanWrite)
	}
	if ds.Generation != 1 || ds.SnapshotID != "snap-g1" {
		t.Fatalf("reloaded generation/snapshot = %d/%q", ds.Generation, ds.SnapshotID)
	}
}

func TestManagerLoadDirBadStateFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 写入不可解析的 owner 文件。
	bad := filepath.Join(dir, DomainSettings+".json")
	if err := os.WriteFile(bad, []byte("{ not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager([]string{DomainSettings}, allOff(DefaultDomains))
	if err := mgr.LoadDir(dir); err == nil {
		t.Fatal("LoadDir must report corrupt owner file")
	}
	ds := mgr.DomainStatus(DomainSettings)
	if ds.State != state.StateInactive || ds.Owner != state.OwnerPython || ds.CanWrite {
		t.Fatalf("corrupt owner must stay inactive/python, got %s/%s canWrite=%v", ds.State, ds.Owner, ds.CanWrite)
	}
	if !strings.Contains(ds.Degraded, "corrupt") && !strings.Contains(ds.Degraded, "invalid") {
		t.Fatalf("degraded must be observable: %q", ds.Degraded)
	}
	if got := mgr.Degraded()[DomainSettings]; got == "" {
		t.Fatal("Degraded() must include the corrupt domain")
	}
}

func TestManagerLoadDirValidActiveRestoresWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	flags := staticFlags{DomainUsage: true}
	src := NewManager([]string{DomainUsage}, flags)
	ctrl := NewController(src, nil)
	if err := ctrl.Switch(DomainUsage, "snap-u1", "operator"); err != nil {
		t.Fatal(err)
	}
	src.SetDir(dir)
	if err := src.Save(DomainUsage); err != nil {
		t.Fatal(err)
	}

	// 第二次加载为目录（配置错误）→ fail-closed degraded。
	mgr := NewManager([]string{DomainUsage}, flags)
	if err := mgr.LoadDir(dir); err != nil {
		t.Fatalf("valid LoadDir must succeed: %v", err)
	}
	if mgr.DomainStatus(DomainUsage).State != state.StateActive {
		t.Fatal("valid owner file must restore active state")
	}
}

func TestManagerLoadDirCorruptReloadFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-valid", "operator"); err != nil {
		t.Fatal(err)
	}
	mgr.SetDir(dir)
	if err := mgr.Save(DomainSettings); err != nil {
		t.Fatal(err)
	}
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("precondition: owner should be writable before reload")
	}
	if err := os.WriteFile(filepath.Join(dir, DomainSettings+".json"), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DomainSettings+".json.bak"), []byte("{corrupt backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.LoadDir(dir); err == nil {
		t.Fatal("corrupt reload must report an error")
	}
	status := mgr.DomainStatus(DomainSettings)
	if status.State != state.StateInactive || status.Owner != state.OwnerPython || status.CanWrite {
		t.Fatalf("corrupt reload must reset owner fail-closed, got %s/%s canWrite=%v", status.State, status.Owner, status.CanWrite)
	}
	if status.Degraded == "" {
		t.Fatal("corrupt reload must remain observable as degraded")
	}
}

func TestManagerLoadDirRejectsOwnerDomainMismatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := NewManager([]string{DomainAccounts}, nil)
	if err := NewController(source, nil).Switch(DomainAccounts, "snap-accounts", "operator"); err != nil {
		t.Fatal(err)
	}
	source.SetDir(dir)
	if err := source.Save(DomainAccounts); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(filepath.Join(dir, DomainAccounts+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DomainSettings+".json"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager([]string{DomainSettings}, staticFlags{DomainSettings: true})
	if err := mgr.LoadDir(dir); err == nil {
		t.Fatal("LoadDir must reject an owner snapshot under the wrong domain filename")
	}
	status := mgr.DomainStatus(DomainSettings)
	if status.State != state.StateInactive || status.Owner != state.OwnerPython || status.CanWrite {
		t.Fatalf("domain mismatch must remain fail-closed, got %s/%s canWrite=%v", status.State, status.Owner, status.CanWrite)
	}
	if !strings.Contains(status.Degraded, "does not match") {
		t.Fatalf("domain mismatch must be observable: %q", status.Degraded)
	}
	if got := mgr.Dir(); got != dir {
		t.Fatalf("LoadDir must configure manager dir, got %q", got)
	}
}

func TestManagerSaveRequiresDir(t *testing.T) {
	t.Parallel()
	mgr := NewManager(DefaultDomains, allOff(DefaultDomains))
	if err := mgr.Save(DomainSettings); err == nil {
		t.Fatal("Save without dir must fail")
	}
	if err := mgr.Save("unknown"); err == nil {
		t.Fatal("Save of unknown domain must fail")
	}
}

func TestControllerAuditEvents(t *testing.T) {
	t.Parallel()
	var events []AuditEvent
	audit := func(ev AuditEvent) { events = append(events, ev) }
	mgr := NewManager([]string{DomainAuthUsers}, staticFlags{DomainAuthUsers: true})
	ctrl := NewController(mgr, audit)

	if err := ctrl.Switch(DomainAuthUsers, "snap-u1", "ops-user"); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("audit events = %d, want 3", len(events))
	}
	for _, ev := range events {
		if ev.Event != "control_owner_audit" {
			t.Fatalf("event name = %q", ev.Event)
		}
		if ev.Domain != DomainAuthUsers || ev.Actor != "ops-user" || ev.Result != "ok" {
			t.Fatalf("audit = %#v", ev)
		}
	}
	activate := events[2]
	if activate.Action != "activate" || activate.State != state.StateActive || activate.Owner != state.OwnerGo {
		t.Fatalf("activate audit = %#v", activate)
	}
	if activate.RollbackDeadline.IsZero() {
		t.Fatal("activate audit must project rollback deadline")
	}

	// 非法动作发出 error 审计，状态不变。
	if err := ctrl.Activate(DomainAuthUsers, "ops-user"); err == nil {
		t.Fatal("second activate must fail")
	}
	last := events[len(events)-1]
	if last.Action != "activate" || last.Result != "error" || last.Error == "" {
		t.Fatalf("error audit = %#v", last)
	}
	if mgr.DomainStatus(DomainAuthUsers).State != state.StateActive {
		t.Fatal("failed activate must not change owner state")
	}
}

func TestControllerNilSafety(t *testing.T) {
	t.Parallel()
	var nilCtrl *Controller
	if err := nilCtrl.Drain(DomainSettings, "x"); err == nil {
		t.Fatal("nil controller must fail")
	}
	mgr := NewManager(DefaultDomains, allOff(DefaultDomains))
	if err := NewController(mgr, nil).Save("unknown"); err == nil {
		t.Fatal("unknown domain save must fail")
	}
}

func TestStatusReportJSONSafe(t *testing.T) {
	t.Parallel()
	mgr := NewManager([]string{DomainSettings}, staticFlags{DomainSettings: true})
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-json", "op"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(mgr.Status())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "token") || strings.Contains(text, "password") {
		t.Fatalf("status must not leak sensitive fields: %s", text)
	}
}

func TestDefaultRollbackWindowIsSane(t *testing.T) {
	t.Parallel()
	mgr := NewManager(DefaultDomains, nil)
	if mgr.RollbackWindow() != DefaultRollbackWindow {
		t.Fatalf("rollback window = %v", mgr.RollbackWindow())
	}
	mgr.SetRollbackWindow(0)
	if mgr.RollbackWindow() != 0 {
		t.Fatal("SetRollbackWindow(0) must persist")
	}
}

// TestManagerStopProofPermissiveWhenNilProvider 验证 nil StopProof 提供者保持
// 既有 permissive 行为（兼容测试路径）：active+go + flag 即可写。
func TestManagerStopProofPermissiveWhenNilProvider(t *testing.T) {
	t.Parallel()
	flags := staticFlags{DomainUsage: true}
	mgr := NewManager([]string{DomainUsage}, flags)
	if mgr.StopProof() != nil {
		t.Fatal("default StopProof must be nil (permissive)")
	}
	if got := mgr.DomainStatus(DomainUsage).StopProof; got != StopProofPermissive {
		t.Fatalf("status stop_proof = %q, want permissive", got)
	}
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainUsage, "snap-perm", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainUsage)
	if !mgr.CanWrite(DomainUsage) {
		t.Fatal("nil provider must be permissive (writable after active+go+flag)")
	}
	if !mgr.DomainStatus(DomainUsage).CanWrite {
		t.Fatal("DomainStatus.CanWrite must agree with Manager.CanWrite under nil provider")
	}
}

// TestManagerStopProofGateDeniesWithoutMarker 验证安装了 FileStopProof 后，
// active+go + flag 但无 marker 仍拒写且 callback 无副作用，Reason 说明停止证明状态。
func TestManagerStopProofGateDeniesWithoutMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	mgr.SetStopProof(NewFileStopProof(dir))
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-sp1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainSettings)
	if !mgr.Owner(DomainSettings).CanWrite() || !mgr.FlagEnabled(DomainSettings) {
		t.Fatal("precondition: owner active+go and flag on")
	}
	// 无 marker：CanWrite 为假，DomainStatus 与 Manager 一致。
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("CanWrite must be false without a stop proof marker")
	}
	if got := mgr.DomainStatus(DomainSettings).StopProof; got != StopProofMissing {
		t.Fatalf("status stop_proof = %q, want missing", got)
	}
	if mgr.DomainStatus(DomainSettings).CanWrite {
		t.Fatal("DomainStatus.CanWrite must be false without a marker")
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
	if !strings.Contains(denied.Reason, "stop proof") {
		t.Fatalf("denied reason = %q, want stop proof", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run when stop proof is missing")
	}
}

// TestManagerStopProofGateAllowsWithValidMarker 验证有效未过期 marker 才允许
// WithWrite 在临时路径执行（含过期 marker 重新拒写）。
func TestManagerStopProofGateAllowsWithValidMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	flags := staticFlags{DomainAccounts: true}
	mgr := NewManager([]string{DomainAccounts}, flags)
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	mgr.SetStopProof(proof)
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainAccounts, "snap-sp2", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainAccounts)

	// 写入有效 marker：CanWrite 为真，callback 执行。
	writeProofMarker(t, dir, DomainAccounts, "2026-08-28T11:00:00Z", 3600)
	if !mgr.CanWrite(DomainAccounts) {
		t.Fatal("valid marker must allow CanWrite")
	}
	if got := mgr.DomainStatus(DomainAccounts).StopProof; got != StopProofValid {
		t.Fatalf("status stop_proof = %q, want valid", got)
	}
	ran := false
	if err := mgr.WithWrite(DomainAccounts, context.Background(), func(context.Context) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("valid marker WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run with a valid marker")
	}

	// marker 过期：拒写，callback 不再执行。
	writeProofMarker(t, dir, DomainAccounts, "2026-08-28T10:00:00Z", 3600)
	if mgr.CanWrite(DomainAccounts) {
		t.Fatal("expired marker must deny CanWrite")
	}
	if got := mgr.DomainStatus(DomainAccounts).StopProof; got != StopProofExpired {
		t.Fatalf("status stop_proof = %q, want expired", got)
	}
	ran = false
	err := mgr.WithWrite(DomainAccounts, context.Background(), func(context.Context) error {
		ran = true
		return nil
	})
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if !strings.Contains(denied.Reason, "expired") {
		t.Fatalf("denied reason = %q, want expired", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run when stop proof is expired")
	}
}

// TestManagerWithWriteCarriesDenyReason 验证拒写错误携带具体 Reason，同时保持
// *state.WriteDeniedError envelope 兼容。
func TestManagerWithWriteCarriesDenyReason(t *testing.T) {
	t.Parallel()
	flags := staticFlags{DomainProxy: true}
	mgr := NewManager([]string{DomainProxy}, flags)
	// flag 关 → Reason 指向 feature flag。
	flags[DomainProxy] = false
	err := mgr.WithWrite(DomainProxy, context.Background(), func(context.Context) error { return nil })
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if !strings.Contains(denied.Reason, "feature flag") {
		t.Fatalf("flag-off reason = %q", denied.Reason)
	}
	// flag 开但 owner inactive → Reason 指向 owner 状态。
	flags[DomainProxy] = true
	err = mgr.WithWrite(DomainProxy, context.Background(), func(context.Context) error { return nil })
	if !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if !strings.Contains(denied.Reason, "owner") {
		t.Fatalf("inactive owner reason = %q", denied.Reason)
	}
	// 未知域保持非 envelope 错误。
	if err := mgr.WithWrite("does-not-exist", context.Background(), func(context.Context) error { return nil }); err == nil {
		t.Fatal("unknown domain WithWrite must fail")
	}
}
