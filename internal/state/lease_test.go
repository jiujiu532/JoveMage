package state

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// fakeClock 是 state 层租约测试的可推进时钟。
type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func leaseActiveOwner(t *testing.T, clock *fakeClock, ttl time.Duration) *WriterOwner {
	t.Helper()
	owner := NewWriterOwner("accounts")
	owner.SetLeaseTTL(ttl)
	owner.SetNow(clock.Now)
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-lease"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：active+go 必须持久化后才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if !owner.CanWrite() {
		t.Fatal("precondition: fresh active+go owner must be writable")
	}
	return owner
}

// TestOwnerLeaseNotExpiredAllowsWrite 验证租约未过期时 active+go 可写，且租约
// 投影正确（lease_expires_at = now + TTL）。
func TestOwnerLeaseNotExpiredAllowsWrite(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	owner := leaseActiveOwner(t, clock, time.Hour)

	if got := owner.LeaseTTL(); got != time.Hour {
		t.Fatalf("lease ttl = %v, want 1h", got)
	}
	if want := t0.Add(time.Hour); !owner.LeaseExpiresAt().Equal(want) {
		t.Fatalf("lease expires at = %v, want %v", owner.LeaseExpiresAt(), want)
	}
	if owner.LeaseExpired() {
		t.Fatal("fresh lease must not be expired")
	}

	// 未过期：CanWrite/CanWriteOwner 为真，WithWrite 回调执行。
	clock.advance(30 * time.Minute)
	if !owner.CanWrite() || !owner.CanWriteOwner(OwnerGo) {
		t.Fatal("owner must remain writable before lease expiry")
	}
	ran := false
	if err := owner.WithWrite(func() error { ran = true; return nil }); err != nil {
		t.Fatalf("pre-expiry WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run before lease expiry")
	}
	if owner.Status().LeaseExpired {
		t.Fatal("status must not report expired before lease expiry")
	}
}

// TestOwnerLeaseBoundaryAndExpiryDenyWrite 验证租约到达边界/过期即拒写，且回调不执行，
// 错误仍为 *WriteDeniedError（Reason 说明 lease 过期），HTTP envelope 不变。
func TestOwnerLeaseBoundaryAndExpiryDenyWrite(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	owner := leaseActiveOwner(t, clock, time.Hour)

	// 边界：now == lease_expires_at 即视为过期（fail-closed）。
	clock.advance(time.Hour)
	if owner.CanWrite() {
		t.Fatal("lease boundary (now == expires_at) must deny write")
	}
	if !owner.LeaseExpired() {
		t.Fatal("lease must be reported expired at boundary")
	}
	ran := false
	err := owner.WithWrite(func() error { ran = true; return nil })
	var denied *WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *WriteDeniedError, got %T: %v", err, err)
	}
	if denied.Domain != "accounts" || denied.State != StateActive || denied.Owner != OwnerGo {
		t.Fatalf("denied = %#v", denied)
	}
	if !contains(denied.Reason, "lease") {
		t.Fatalf("denied reason = %q, want lease", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run when lease expired")
	}
	if owner.CanWriteOwner(OwnerGo) {
		t.Fatal("CanWriteOwner must respect lease expiry")
	}
	if !owner.Status().LeaseExpired {
		t.Fatal("status must report lease expired at boundary")
	}

	// 继续推进：仍拒写。
	clock.advance(time.Hour)
	if owner.CanWrite() {
		t.Fatal("owner must stay denied after lease expiry")
	}
	ran = false
	if err := owner.WithWrite(func() error { ran = true; return nil }); err == nil {
		t.Fatal("expired lease WithWrite must be denied")
	}
	if ran {
		t.Fatal("callback must not run after lease expiry")
	}
}

// TestOwnerLeaseRenewalRestoresWriteWithoutGenerationChange 验证显式续期只更新
// 租约，恢复写权但不推进数据域 generation，也不移动状态机 updatedAt。
func TestOwnerLeaseRenewalRestoresWriteWithoutGenerationChange(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	owner := leaseActiveOwner(t, clock, time.Hour)
	gen := owner.Generation()
	updatedAt := owner.UpdatedAt()

	clock.advance(2 * time.Hour)
	if owner.CanWrite() {
		t.Fatal("precondition: lease must be expired")
	}

	// 续期：只改租约，不改 generation/state/owner/updatedAt。
	if err := owner.RenewLease(); err != nil {
		t.Fatalf("renew lease failed: %v", err)
	}
	if !owner.CanWrite() {
		t.Fatal("renewal must restore write right")
	}
	if owner.Generation() != gen {
		t.Fatalf("renewal must not advance generation: %d -> %d", gen, owner.Generation())
	}
	if want := t0.Add(2 * time.Hour).Add(time.Hour); !owner.LeaseExpiresAt().Equal(want) {
		t.Fatalf("renewed lease expires at = %v, want %v", owner.LeaseExpiresAt(), want)
	}
	if !owner.UpdatedAt().Equal(updatedAt) {
		t.Fatal("renewal must not move state-machine updatedAt (rollback window independent)")
	}
	if owner.Status().LeaseExpired {
		t.Fatal("renewed lease must not be expired")
	}

	// 续期后写入恢复。
	ran := false
	if err := owner.WithWrite(func() error { ran = true; return nil }); err != nil {
		t.Fatalf("post-renewal WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run after renewal")
	}
}

// TestOwnerLeaseRenewalRequiresActiveGo 验证非 active+go 不能续期。
func TestOwnerLeaseRenewalRequiresActiveGo(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	owner := leaseActiveOwner(t, clock, time.Hour)

	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := owner.RenewLease(); err == nil {
		t.Fatal("renew lease on rolled-back owner must fail")
	}
	if err := owner.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := owner.RenewLease(); err == nil {
		t.Fatal("renew lease on inactive owner must fail")
	}
}

// TestOwnerLeasePersistenceRestartFailClosed 验证持久化租约在重启加载时：
// 未过期租约恢复写权；过期租约 fail-closed 拒写，且绝无自动续租，必须显式续期恢复。
func TestOwnerLeasePersistenceRestartFailClosed(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	path := filepath.Join(dir, "owner.json")

	// 1) 未过期重启：恢复写权。LoadOwner 默认用真实时钟；注入 fakeClock 保持确定性
	//    （生产由 control.Manager.adoptOwner 把管理器时钟传播到加载的 owner）。
	clock := &fakeClock{now: t0}
	fresh := leaseActiveOwner(t, clock, time.Hour)
	if err := fresh.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded.SetNow(clock.Now)
	if !loaded.CanWrite() || loaded.LeaseExpired() {
		t.Fatalf("fresh persisted lease must restore write right: canWrite=%v expired=%v",
			loaded.CanWrite(), loaded.LeaseExpired())
	}
	if got := loaded.LeaseTTL(); got != time.Hour {
		t.Fatalf("restored lease ttl = %v, want 1h", got)
	}

	// 2) 过期重启：fail-closed，CanWrite 为假，且不自动续租（时钟推进后仍拒写）。
	clock.advance(2 * time.Hour) // now > t0+1h，租约已过期
	expired, err := LoadOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	expired.SetNow(clock.Now)
	if expired.State() != StateActive || expired.Owner() != OwnerGo {
		t.Fatalf("restored owner = %s/%s", expired.State(), expired.Owner())
	}
	if expired.CanWrite() {
		t.Fatal("expired lease on restart must fail-closed deny write")
	}
	if !expired.LeaseExpired() {
		t.Fatal("restart must observe the expired lease as expired")
	}
	ran := false
	err = expired.WithWrite(func() error { ran = true; return nil })
	var denied *WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *WriteDeniedError, got %T: %v", err, err)
	}
	if !contains(denied.Reason, "lease") {
		t.Fatalf("denied reason = %q, want lease", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run on expired restart lease")
	}

	// 推进时钟后仍然拒写：加载路径绝不自动续租。
	clock.advance(time.Hour)
	if expired.CanWrite() {
		t.Fatal("restarted owner must not auto-renew its lease")
	}

	// 3) 显式续期是唯一恢复路径。
	if err := expired.RenewLease(); err != nil {
		t.Fatalf("explicit renewal on restarted owner failed: %v", err)
	}
	if !expired.CanWrite() {
		t.Fatal("explicit renewal must restore write right on restarted owner")
	}
	if expired.Generation() != fresh.Generation() {
		t.Fatal("renewal must not advance generation on restart")
	}
}

// TestValidateOwnerSnapshotLeaseInvariants 验证租约快照不变量：active+TTL>0 必须有
// 非零过期时刻；非 active 状态不得携带过期时刻；过期时刻本身是合法 fail-closed 状态。
func TestValidateOwnerSnapshotLeaseInvariants(t *testing.T) {
	t.Parallel()
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	base := OwnerSnapshot{
		SchemaVersion: SchemaVersion,
		Domain:        "x",
		State:         StateActive,
		Owner:         OwnerGo,
		Generation:    1,
		SnapshotID:    "s",
		OldStopped:    true,
		SnapshotDone:  true,
	}
	if err := ValidateOwnerSnapshot(base); err != nil {
		t.Fatalf("active without lease must be valid (legacy): %v", err)
	}

	withTTL := base
	withTTL.LeaseTTLSeconds = 300
	if err := ValidateOwnerSnapshot(withTTL); err == nil {
		t.Fatal("active with lease ttl but zero lease_expires_at must fail closed")
	}

	expired := withTTL
	expired.LeaseExpiresAt = past
	if err := ValidateOwnerSnapshot(expired); err != nil {
		t.Fatalf("active with expired lease must be a legal fail-closed restart state: %v", err)
	}

	nonActive := OwnerSnapshot{
		SchemaVersion:  SchemaVersion,
		Domain:         "x",
		State:          StateInactive,
		Owner:          OwnerPython,
		LeaseExpiresAt: past,
	}
	if err := ValidateOwnerSnapshot(nonActive); err == nil {
		t.Fatal("non-active snapshot carrying lease_expires_at must fail closed")
	}

	drainingTTL := OwnerSnapshot{
		SchemaVersion:   SchemaVersion,
		Domain:          "x",
		State:           StateDraining,
		Owner:           OwnerPython,
		OldStopped:      true,
		LeaseTTLSeconds: 300,
	}
	if err := ValidateOwnerSnapshot(drainingTTL); err != nil {
		t.Fatalf("draining with lease ttl but zero expiry must be valid: %v", err)
	}
}

// TestOwnerLeaseClearedOnRollbackReset 验证离开 active 时租约过期时刻被清除，
// 重新切换后租约重新建立。
func TestOwnerLeaseClearedOnRollbackReset(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	owner := leaseActiveOwner(t, clock, time.Hour)

	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !owner.LeaseExpiresAt().IsZero() {
		t.Fatal("rollback must clear lease_expires_at")
	}
	if err := owner.Reset(); err != nil {
		t.Fatal(err)
	}
	if !owner.LeaseExpiresAt().IsZero() {
		t.Fatal("reset must clear lease_expires_at")
	}

	// 重新切换重新建立租约。
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-2"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：重新激活后必须先持久化，CanWrite 才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if want := t0.Add(time.Hour); !owner.LeaseExpiresAt().Equal(want) {
		t.Fatalf("re-activated lease expires at = %v, want %v", owner.LeaseExpiresAt(), want)
	}
	if !owner.CanWrite() {
		t.Fatal("re-activated owner must be writable")
	}
}

// TestOwnerLeaseDisabledWhenTTLZero 验证 leaseTTL<=0 时租约不限制写权（state 层默认），
// 但续期调用仍要求 active+go。
func TestOwnerLeaseDisabledWhenTTLZero(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: t0}
	owner := leaseActiveOwner(t, clock, 0)
	if owner.LeaseTTL() != 0 {
		t.Fatalf("lease ttl = %v, want 0", owner.LeaseTTL())
	}
	clock.advance(365 * 24 * time.Hour)
	if !owner.CanWrite() {
		t.Fatal("TTL<=0 must not gate writes")
	}
	if owner.LeaseExpired() {
		t.Fatal("TTL<=0 must never report lease expired")
	}
	ran := false
	if err := owner.WithWrite(func() error { ran = true; return nil }); err != nil {
		t.Fatalf("TTL<=0 WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run when lease disabled")
	}
	if err := owner.RenewLease(); err != nil {
		t.Fatalf("renew with disabled lease must be a no-op: %v", err)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

var _ = context.Background
