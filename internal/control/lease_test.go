package control

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/state"
)

// leaseClock 是 control 层租约测试的可推进时钟。
type leaseClock struct {
	now time.Time
}

func (c *leaseClock) Now() time.Time { return c.now }

func (c *leaseClock) advance(d time.Duration) { c.now = c.now.Add(d) }

// TestManagerLeaseDefaultTTL 验证默认 TTL 生效并应用到所有 owner；
// SetLeaseTTL 只改 TTL 不碰已有 leaseExpiresAt；负值钳制为 0（禁用）。
func TestManagerLeaseDefaultTTL(t *testing.T) {
	t.Parallel()
	mgr := NewManager(DefaultDomains, allOff(DefaultDomains))
	if got := mgr.LeaseTTL(); got != DefaultLeaseTTL {
		t.Fatalf("default lease ttl = %v, want %v", got, DefaultLeaseTTL)
	}
	if got := mgr.Owner(DomainSettings).LeaseTTL(); got != DefaultLeaseTTL {
		t.Fatalf("owner lease ttl = %v, want %v", got, DefaultLeaseTTL)
	}

	mgr.SetLeaseTTL(2 * time.Minute)
	if got := mgr.Owner(DomainSettings).LeaseTTL(); got != 2*time.Minute {
		t.Fatalf("updated owner lease ttl = %v, want 2m", got)
	}

	mgr.SetLeaseTTL(-1)
	if mgr.LeaseTTL() != 0 || mgr.Owner(DomainSettings).LeaseTTL() != 0 {
		t.Fatal("negative ttl must clamp to 0 (lease disabled)")
	}
}

// TestManagerLeaseExpiryDeniesWrite 验证租约过期时 manager 级 CanWrite/WithWrite
// 拒绝，回调不执行，错误仍为 *state.WriteDeniedError（Reason 含 lease），
// DomainStatus 观察为 expired。
func TestManagerLeaseExpiryDeniesWrite(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &leaseClock{now: t0}
	flags := staticFlags{DomainSettings: true}
	mgr := NewManager([]string{DomainSettings}, flags)
	mgr.SetClock(clock.Now)
	mgr.SetLeaseTTL(time.Hour)
	ctrl := NewController(mgr, nil)
	if err := ctrl.Switch(DomainSettings, "snap-lease", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainSettings)
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("precondition: fresh active owner with lease must be writable")
	}
	ds := mgr.DomainStatus(DomainSettings)
	if ds.LeaseTTLSeconds != 3600 {
		t.Fatalf("status lease ttl seconds = %d, want 3600", ds.LeaseTTLSeconds)
	}
	if want := t0.Add(time.Hour); !ds.LeaseExpiresAt.Equal(want) {
		t.Fatalf("status lease expires at = %v, want %v", ds.LeaseExpiresAt, want)
	}
	if ds.LeaseExpired {
		t.Fatal("fresh lease must not be expired in status")
	}

	// 推进到过期：manager gate 拒写。
	clock.advance(2 * time.Hour)
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("expired lease must deny manager CanWrite")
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
	if !strings.Contains(denied.Reason, "lease") {
		t.Fatalf("denied reason = %q, want lease", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run when lease expired")
	}
	ds = mgr.DomainStatus(DomainSettings)
	if !ds.LeaseExpired || ds.CanWrite {
		t.Fatalf("status must observe expired lease: expired=%v canWrite=%v", ds.LeaseExpired, ds.CanWrite)
	}
}

// TestControllerRenewLeaseRestoresWriteWithoutGenerationChange 验证 Controller.RenewLease
// 是唯一恢复路径：续期恢复写权但数据域 generation 不变，审计事件携带新租约过期时刻。
func TestControllerRenewLeaseRestoresWriteWithoutGenerationChange(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	clock := &leaseClock{now: t0}
	flags := staticFlags{DomainSettings: true}
	var events []AuditEvent
	mgr := NewManager([]string{DomainSettings}, flags)
	mgr.SetClock(clock.Now)
	mgr.SetLeaseTTL(time.Hour)
	ctrl := NewController(mgr, func(ev AuditEvent) { events = append(events, ev) })
	if err := ctrl.Switch(DomainSettings, "snap-lease", "operator"); err != nil {
		t.Fatal(err)
	}
	persistActive(t, mgr, DomainSettings)
	gen := mgr.DomainStatus(DomainSettings).Generation

	clock.advance(2 * time.Hour)
	if mgr.CanWrite(DomainSettings) {
		t.Fatal("precondition: lease must be expired")
	}

	if err := ctrl.RenewLease(DomainSettings, "operator"); err != nil {
		t.Fatalf("renew lease failed: %v", err)
	}
	if !mgr.CanWrite(DomainSettings) {
		t.Fatal("renewal must restore write right at manager level")
	}
	if got := mgr.DomainStatus(DomainSettings).Generation; got != gen {
		t.Fatalf("renewal must not advance generation: %d -> %d", gen, got)
	}
	want := t0.Add(2 * time.Hour).Add(time.Hour)
	ds := mgr.DomainStatus(DomainSettings)
	if !ds.LeaseExpiresAt.Equal(want) {
		t.Fatalf("renewed lease expires at = %v, want %v", ds.LeaseExpiresAt, want)
	}
	if ds.LeaseExpired {
		t.Fatal("renewed lease must not be expired")
	}

	// 审计：renew_lease 动作且带新租约过期时刻。
	found := false
	for _, ev := range events {
		if ev.Action == "renew_lease" {
			found = true
			if !ev.LeaseExpiresAt.Equal(want) {
				t.Fatalf("audit lease_expires_at = %v, want %v", ev.LeaseExpiresAt, want)
			}
		}
	}
	if !found {
		t.Fatal("audit must contain a renew_lease event")
	}

	// 续期后写入恢复。
	ran := false
	if err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("post-renewal WithWrite failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run after renewal")
	}
}

// TestControllerRenewLeaseRequiresActiveGo 验证非 active+go 不能续期。
func TestControllerRenewLeaseRequiresActiveGo(t *testing.T) {
	t.Parallel()
	mgr := NewManager([]string{DomainSettings}, allOff(DefaultDomains))
	ctrl := NewController(mgr, nil)
	if err := ctrl.RenewLease(DomainSettings, "operator"); err == nil {
		t.Fatal("renew lease on inactive owner must fail")
	}
}

// TestManagerLoadDirExpiredLeaseFailClosed 验证重启加载过期租约 fail-closed：
// 保持 active/go 状态但拒写，绝无自动续租（时钟推进仍拒写），显式续期是唯一恢复路径。
func TestManagerLoadDirExpiredLeaseFailClosed(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	flags := staticFlags{DomainSettings: true}

	// 源管理器：注入时钟 + TTL，切换 active 后保存。
	src := NewManager([]string{DomainSettings}, flags)
	srcClock := &leaseClock{now: t0}
	src.SetClock(srcClock.Now)
	src.SetLeaseTTL(time.Hour)
	if err := NewController(src, nil).Switch(DomainSettings, "snap-lease", "operator"); err != nil {
		t.Fatal(err)
	}
	src.SetDir(dir)
	if err := src.Save(DomainSettings); err != nil {
		t.Fatal(err)
	}

	// 重启：新管理器时钟在租约过期之后。adoptOwner 只传播时钟，绝不隐式续租。
	reloaded := NewManager([]string{DomainSettings}, flags)
	reClock := &leaseClock{now: t0.Add(2 * time.Hour)}
	reloaded.SetClock(reClock.Now)
	if err := reloaded.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir must succeed with expired lease owner: %v", err)
	}
	ds := reloaded.DomainStatus(DomainSettings)
	if ds.State != state.StateActive || ds.Owner != state.OwnerGo {
		t.Fatalf("restored owner = %s/%s", ds.State, ds.Owner)
	}
	if ds.CanWrite || !ds.LeaseExpired {
		t.Fatalf("expired lease on restart must fail-closed deny write: canWrite=%v expired=%v",
			ds.CanWrite, ds.LeaseExpired)
	}
	if reloaded.CanWrite(DomainSettings) {
		t.Fatal("manager CanWrite must deny on expired restart lease")
	}
	ran := false
	err := reloaded.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		return nil
	})
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if !strings.Contains(denied.Reason, "lease") {
		t.Fatalf("denied reason = %q, want lease", denied.Reason)
	}
	if ran {
		t.Fatal("callback must not run on expired restart lease")
	}

	// 推进时钟后仍拒写：加载路径绝不自动续租。
	reClock.advance(time.Hour)
	if reloaded.CanWrite(DomainSettings) {
		t.Fatal("restarted manager must not auto-renew lease")
	}

	// 显式续期是唯一恢复路径。
	if err := NewController(reloaded, nil).RenewLease(DomainSettings, "operator"); err != nil {
		t.Fatalf("explicit renewal on restarted manager failed: %v", err)
	}
	if !reloaded.CanWrite(DomainSettings) {
		t.Fatal("explicit renewal must restore write right on restarted manager")
	}
	if got := reloaded.DomainStatus(DomainSettings).Generation; got != ds.Generation {
		t.Fatal("renewal on restart must not advance generation")
	}
}
