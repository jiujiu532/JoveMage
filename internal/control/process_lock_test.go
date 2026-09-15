package control

// C6 跨进程锁的测试范围说明：
//
//   - 第二 writer 拒绝 / 取消释放 / 释放后可重试 / 陈旧锁抢占 / nonce 释放保护：
//     由 FileProcessLock 单元测试与 Manager.WithWrite 集成测试覆盖。
//   - 跨实例单 permit（模拟两个进程共享同一锁根目录）：由
//     TestManagerWithWriteFileProcessLockCrossInstanceSerializes 覆盖。
//   - 拒绝 stale generation / 非配合的外部改写：当前架构**不在锁层实现**。跨进程锁
//     只协调"配合锁协议的 writer"；不配合锁协议的外部进程仍可直接改写 data/ 文件。
//     该边界由既有域层防御承担：各 repository 在锁内写前 reload 最新文件（吸收外部
//     改写、避免丢更新），写后 read-back/checksum 检测并发改动并 fail-closed 恢复
//     （见 internal/config/write_recovery_test.go 的 checksum mismatch 用例）。
//     跨进程持久化的 generation/checksum fencing（要求外部 writer 尊重同一计数）是
//     deferred 项，未在本切片实现，也不伪造完成。

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/state"
)

// newTestFileLock 构造基于 TempDir 的 FileProcessLock，并设置短 timeout/poll 使
// 锁竞争测试快速确定性完成。
func newTestFileLock(t *testing.T) (*FileProcessLock, string) {
	t.Helper()
	dir := t.TempDir()
	lock := NewFileProcessLock(dir)
	lock.SetTimeout(80 * time.Millisecond)
	lock.SetPoll(5 * time.Millisecond)
	lock.SetTTL(30 * time.Second)
	lock.SetStaleGrace(25 * time.Millisecond)
	return lock, dir
}

// TestFileProcessLockAcquireRelease 验证基本获取/释放：获取后锁目录存在，
// 释放后锁目录与 marker 均被移除。
func TestFileProcessLockAcquireRelease(t *testing.T) {
	lock, dir := newTestFileLock(t)
	release, err := lock.Acquire(context.Background(), DomainSettings)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if release == nil {
		t.Fatal("Acquire returned nil release")
	}
	lockPath := filepath.Join(dir, DomainSettings+LockSuffix)
	if info, statErr := os.Stat(lockPath); statErr != nil || !info.IsDir() {
		t.Fatalf("lock dir must exist after acquire: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(lockPath, lockOwnerMarkerName)); statErr != nil {
		t.Fatalf("owner marker must exist: %v", statErr)
	}
	release()
	if _, statErr := os.Stat(lockPath); !os.IsNotExist(statErr) {
		t.Fatalf("lock dir must be removed after release, got %v", statErr)
	}
}

// TestFileProcessLockSecondWriterRejected 验证第二 writer 被拒绝：第一个实例持有
// 锁时，第二个实例（同一目录）Acquire 在超时后失败（fail-closed）。
func TestFileProcessLockSecondWriterRejected(t *testing.T) {
	lock1, dir := newTestFileLock(t)
	lock2 := NewFileProcessLock(dir)
	lock2.SetTimeout(60 * time.Millisecond)
	lock2.SetPoll(5 * time.Millisecond)

	release, err := lock1.Acquire(context.Background(), DomainAccounts)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	defer release()

	start := time.Now()
	_, err = lock2.Acquire(context.Background(), DomainAccounts)
	if err == nil {
		t.Fatal("second writer must be rejected while first holds the lock")
	}
	var lockErr *ProcessLockError
	if !errors.As(err, &lockErr) {
		t.Fatalf("expected *ProcessLockError, got %T: %v", err, err)
	}
	if lockErr.Domain != DomainAccounts {
		t.Fatalf("lock error domain = %q, want %q", lockErr.Domain, DomainAccounts)
	}
	if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
		t.Fatalf("second writer should have waited for a bounded time, elapsed=%v", elapsed)
	}
}

// TestFileProcessLockReleaseThenRetry 验证进程锁释放后可重试：释放后第二个实例能
// 立即获取同一域的锁。
func TestFileProcessLockReleaseThenRetry(t *testing.T) {
	lock1, dir := newTestFileLock(t)
	lock2 := NewFileProcessLock(dir)
	lock2.SetTimeout(200 * time.Millisecond)
	lock2.SetPoll(5 * time.Millisecond)

	release1, err := lock1.Acquire(context.Background(), DomainSettings)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	release1()

	release2, err := lock2.Acquire(context.Background(), DomainSettings)
	if err != nil {
		t.Fatalf("retry after release failed: %v", err)
	}
	release2()
}

// TestFileProcessLockCancellationReleases 验证取消释放：等待锁期间 ctx 取消，
// Acquire 返回 ctx.Err() 且不遗留锁；随后重新获取成功。
func TestFileProcessLockCancellationReleases(t *testing.T) {
	lock1, dir := newTestFileLock(t)
	release1, err := lock1.Acquire(context.Background(), DomainGallery)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	defer release1()

	lock2 := NewFileProcessLock(dir)
	lock2.SetTimeout(2 * time.Second)
	lock2.SetPoll(5 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消
	if _, err := lock2.Acquire(ctx, DomainGallery); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled acquire must return context.Canceled, got %v", err)
	}
	// 取消不遗留锁：第一个实例仍持有，释放后第二实例可获取。
	release1()
	release2, err := lock2.Acquire(context.Background(), DomainGallery)
	if err != nil {
		t.Fatalf("acquire after cancel must succeed: %v", err)
	}
	release2()
}

// TestFileProcessLockStaleTakeover 验证陈旧锁抢占：marker 超过 TTL 后，新 writer
// 能抢占并成功获取。
func TestFileProcessLockStaleTakeover(t *testing.T) {
	lock, dir := newTestFileLock(t)
	lockPath := filepath.Join(dir, DomainLogs+LockSuffix)
	if err := os.MkdirAll(lockPath, 0o755); err != nil {
		t.Fatal(err)
	}
	// 写一个已过期的陈旧 marker（acquired_at 很久之前）。
	stale := lockOwnerMarker{
		SchemaVersion: lockMarkerSchemaVersion,
		Domain:        DomainLogs,
		Nonce:         "stale-nonce",
		PID:           9999,
		AcquiredAt:    time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		TTLSeconds:    int64((30 * time.Second) / time.Second),
	}
	raw, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(lockPath, lockOwnerMarkerName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	release, err := lock.Acquire(context.Background(), DomainLogs)
	if err != nil {
		t.Fatalf("stale lock must be taken over: %v", err)
	}
	defer release()
	if info, statErr := os.Stat(lockPath); statErr != nil || !info.IsDir() {
		t.Fatalf("lock dir must be re-created by takeover: %v", statErr)
	}
	// 抢占后 marker 属于新获取（nonce 非 stale）。
	markerRaw, readErr := os.ReadFile(filepath.Join(lockPath, lockOwnerMarkerName))
	if readErr != nil {
		t.Fatal(readErr)
	}
	var marker lockOwnerMarker
	if err := json.Unmarshal(markerRaw, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.Nonce == "stale-nonce" {
		t.Fatal("takeover must write a new owner marker")
	}
}

// TestFileProcessLockMissingMarkerGrace verifies a lock directory whose marker is
// missing is NOT stolen immediately: the waiting writer observes staleGrace before
// taking over. This covers the acquire/marker-write race where writer A just
// created the lock dir but hasn't written its owner marker yet, and writer B must
// not delete A's freshly-created lock dir.
func TestFileProcessLockMissingMarkerGrace(t *testing.T) {
	lock, dir := newTestFileLock(t)
	lock.SetStaleGrace(120 * time.Millisecond)
	lock.SetTimeout(2 * time.Second) // 必须大于 staleGrace，否则在宽限期结束前就超时
	lockPath := filepath.Join(dir, DomainLogs+LockSuffix)
	if err := os.MkdirAll(lockPath, 0o755); err != nil {
		t.Fatal(err)
	}
	// 锁目录存在但 marker 缺失（如同持有者刚创建目录、尚未写入 marker）。
	start := time.Now()
	release, err := lock.Acquire(context.Background(), DomainLogs)
	if err != nil {
		t.Fatalf("acquire over missing-marker lock must succeed after grace: %v", err)
	}
	defer release()
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("missing-marker lock must be observed for staleGrace before takeover, elapsed=%v", elapsed)
	}
	// 抢占后应写入新的 owner marker。
	if _, statErr := os.Stat(filepath.Join(lockPath, lockOwnerMarkerName)); statErr != nil {
		t.Fatalf("owner marker must exist after takeover: %v", statErr)
	}
}

// TestFileProcessLockCorruptMarkerGrace verifies a corrupt marker is also treated
// with the staleGrace observation window (it may be a half-written marker from a
// live holder), not stolen immediately.
func TestFileProcessLockCorruptMarkerGrace(t *testing.T) {
	lock, dir := newTestFileLock(t)
	lock.SetStaleGrace(120 * time.Millisecond)
	lock.SetTimeout(2 * time.Second)
	lockPath := filepath.Join(dir, DomainLogs+LockSuffix)
	if err := os.MkdirAll(lockPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockPath, lockOwnerMarkerName), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	release, err := lock.Acquire(context.Background(), DomainLogs)
	if err != nil {
		t.Fatalf("acquire over corrupt-marker lock must succeed after grace: %v", err)
	}
	defer release()
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("corrupt-marker lock must be observed for staleGrace before takeover, elapsed=%v", elapsed)
	}
}

// TestFileProcessLockReleaseDoesNotRemoveStolenLock 验证 release 的 nonce 保护：
// 锁被 TTL 过期抢走后，原持有者的 release 不得删除新持有者的锁。
func TestFileProcessLockReleaseDoesNotRemoveStolenLock(t *testing.T) {
	lock, dir := newTestFileLock(t)
	lockPath := filepath.Join(dir, DomainUsage+LockSuffix)
	if err := os.MkdirAll(lockPath, 0o755); err != nil {
		t.Fatal(err)
	}
	// 原持有者 marker。
	oldRaw, _ := json.Marshal(lockOwnerMarker{
		SchemaVersion: lockMarkerSchemaVersion,
		Domain:        DomainUsage,
		Nonce:         "original-nonce",
		PID:           1,
		AcquiredAt:    time.Now().UTC().Format(time.RFC3339),
		TTLSeconds:    30,
	})
	if err := os.WriteFile(filepath.Join(lockPath, lockOwnerMarkerName), oldRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	// 模拟新持有者抢锁后写入自己的 marker。
	newRaw, _ := json.Marshal(lockOwnerMarker{
		SchemaVersion: lockMarkerSchemaVersion,
		Domain:        DomainUsage,
		Nonce:         "thief-nonce",
		PID:           2,
		AcquiredAt:    time.Now().UTC().Format(time.RFC3339),
		TTLSeconds:    30,
	})
	if err := os.WriteFile(filepath.Join(lockPath, lockOwnerMarkerName), newRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	// 原持有者调用 release（其 nonce 已不再匹配）：不得删除锁目录。
	lock.release(lockPath, "original-nonce")
	if _, statErr := os.Stat(lockPath); statErr != nil {
		t.Fatalf("release must not remove a stolen lock: %v", statErr)
	}
}

// TestMarkerNonceMatches 验证 release 二次校验辅助函数 markerNonceMatches 的
// 匹配/不匹配/缺失/损坏判定：marker 属于指定 nonce 才返回 true，读取/解析失败一律
// false（fail-closed，宁可不释放也不误删他人的锁）。该辅助函数是 release 在
// rename 之后防"锁已被抢走并重建"窗口的二次校验核心。
func TestMarkerNonceMatches(t *testing.T) {
	lock, dir := newTestFileLock(t)
	mk := func(nonce string) string {
		d := filepath.Join(dir, "m"+nonce)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(lockOwnerMarker{
			SchemaVersion: lockMarkerSchemaVersion,
			Domain:        DomainUsage,
			Nonce:         nonce,
			PID:           1,
			AcquiredAt:    time.Now().UTC().Format(time.RFC3339),
			TTLSeconds:    30,
		})
		if err := os.WriteFile(filepath.Join(d, lockOwnerMarkerName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(d, lockOwnerMarkerName)
	}
	if !lock.markerNonceMatches(mk("a"), "a") {
		t.Fatal("matching nonce must be true")
	}
	if lock.markerNonceMatches(mk("b"), "a") {
		t.Fatal("non-matching nonce must be false")
	}
	if lock.markerNonceMatches(filepath.Join(dir, "missing", lockOwnerMarkerName), "a") {
		t.Fatal("missing marker must be false")
	}
	corrupt := filepath.Join(dir, "corrupt")
	if err := os.MkdirAll(corrupt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corrupt, lockOwnerMarkerName), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if lock.markerNonceMatches(filepath.Join(corrupt, lockOwnerMarkerName), "a") {
		t.Fatal("corrupt marker must be false")
	}
}

// TestFileProcessLockNotConfiguredFailsClosed 验证未配置锁根目录时 fail-closed。
func TestFileProcessLockNotConfiguredFailsClosed(t *testing.T) {
	lock := NewFileProcessLock("")
	if _, err := lock.Acquire(context.Background(), DomainSettings); err == nil {
		t.Fatal("lock without configured dir must fail closed")
	}
	if _, err := (*FileProcessLock)(nil).Acquire(context.Background(), DomainSettings); err == nil {
		t.Fatal("nil lock must fail closed")
	}
}

// --- Manager.WithWrite 跨进程锁集成测试 ---

// fakeProcessLock 是测试用 ProcessLock：记录获取/释放并可用 failErr 模拟获取失败。
type fakeProcessLock struct {
	mu       sync.Mutex
	held     map[string]bool
	acquired []string
	released []string
	failErr  error
}

func (f *fakeProcessLock) Acquire(ctx context.Context, domain string) (func(), error) {
	if f.failErr != nil {
		return nil, f.failErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held[domain] {
		return nil, &ProcessLockError{Domain: domain, Reason: "held by another writer"}
	}
	f.held[domain] = true
	f.acquired = append(f.acquired, domain)
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.held[domain] = false
		f.released = append(f.released, domain)
	}, nil
}

func (f *fakeProcessLock) acquiredCount(domain string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, d := range f.acquired {
		if d == domain {
			n++
		}
	}
	return n
}

func (f *fakeProcessLock) releasedCount(domain string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, d := range f.released {
		if d == domain {
			n++
		}
	}
	return n
}

func (f *fakeProcessLock) lockHeld(domain string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[domain]
}

// activeManager 构造 flag 开启、owner active+go、stop-proof permissive 的 Manager。
func activeManager(t *testing.T, domains ...string) *Manager {
	t.Helper()
	if len(domains) == 0 {
		domains = []string{DomainSettings}
	}
	flags := staticFlags{}
	for _, d := range domains {
		flags[d] = true
	}
	mgr := NewManager(domains, flags)
	if err := NewController(mgr, nil).Switch(domains[0], "snap-lock", "operator"); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：active+go 必须先持久化才允许数据写入。
	mgr.SetDir(t.TempDir())
	if err := mgr.Save(domains[0]); err != nil {
		t.Fatal(err)
	}
	return mgr
}

// TestManagerWithWriteProcessLockAcquiredAndReleased 验证 WithWrite 在 closure 前
// 获取跨进程锁、closure 内锁被持有、返回后释放。
func TestManagerWithWriteProcessLockAcquiredAndReleased(t *testing.T) {
	mgr := activeManager(t, DomainSettings)
	fake := &fakeProcessLock{held: map[string]bool{}}
	mgr.SetProcessLock(fake)

	ran := false
	inside := false
	err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		inside = fake.lockHeld(DomainSettings)
		return nil
	})
	if err != nil {
		t.Fatalf("WithWrite failed: %v", err)
	}
	if !ran || !inside {
		t.Fatal("closure must run while the process lock is held")
	}
	if fake.acquiredCount(DomainSettings) != 1 || fake.releasedCount(DomainSettings) != 1 {
		t.Fatalf("acquired=%d released=%d, want 1/1", fake.acquiredCount(DomainSettings), fake.releasedCount(DomainSettings))
	}
	if fake.lockHeld(DomainSettings) {
		t.Fatal("process lock must be released after WithWrite returns")
	}
}

// TestManagerWithWriteDeniedDoesNotAcquireLock 验证被 gate 拒写的调用不获取跨进程锁
// （避免被拒的写产生锁副作用）。
func TestManagerWithWriteDeniedDoesNotAcquireLock(t *testing.T) {
	flags := staticFlags{DomainSettings: false} // flag 关闭 → gate 拒绝
	mgr := NewManager([]string{DomainSettings}, flags)
	fake := &fakeProcessLock{held: map[string]bool{}}
	mgr.SetProcessLock(fake)

	ran := false
	err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		return nil
	})
	if err == nil {
		t.Fatal("flag-off write must be denied")
	}
	if ran {
		t.Fatal("denied write must not run closure")
	}
	if fake.acquiredCount(DomainSettings) != 0 {
		t.Fatal("denied write must not acquire the process lock")
	}
}

// TestManagerWithWriteLockFailureFailsClosed 验证锁获取失败时 WithWrite fail-closed：
// 返回 *state.WriteDeniedError 且不执行 closure。
func TestManagerWithWriteLockFailureFailsClosed(t *testing.T) {
	mgr := activeManager(t, DomainSettings)
	fake := &fakeProcessLock{held: map[string]bool{}, failErr: &ProcessLockError{Domain: DomainSettings, Reason: "held"}}
	mgr.SetProcessLock(fake)

	ran := false
	err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
		ran = true
		return nil
	})
	if err == nil {
		t.Fatal("lock failure must fail closed")
	}
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}
	if ran {
		t.Fatal("closure must not run when lock acquisition fails")
	}
}

// TestManagerWithWriteLockCancelReturnsContextErr 验证锁获取期间 ctx 取消时返回
// context 错误（HTTP 映射 503 cancelled）。
func TestManagerWithWriteLockCancelReturnsContextErr(t *testing.T) {
	mgr := activeManager(t, DomainSettings)
	// fake 永远返回 context.Canceled（模拟等待被取消）。
	fake := &fakeProcessLock{held: map[string]bool{}, failErr: context.Canceled}
	mgr.SetProcessLock(fake)

	err := mgr.WithWrite(DomainSettings, context.Background(), func(context.Context) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// TestManagerWithWriteFileProcessLockCrossInstanceSerializes 验证两个独立 Manager
// 实例（各自持有自己的 owner 与 FileProcessLock，指向同一锁根目录）的写 closure
// 不会并发执行——证明跨进程单 permit（互斥）由 FileProcessLock 保证。
func TestManagerWithWriteFileProcessLockCrossInstanceSerializes(t *testing.T) {
	dir := t.TempDir()
	mk := func() *Manager {
		flags := staticFlags{DomainSettings: true}
		mgr := NewManager([]string{DomainSettings}, flags)
		lock := NewFileProcessLock(dir)
		lock.SetTimeout(2 * time.Second)
		lock.SetPoll(5 * time.Millisecond)
		mgr.SetProcessLock(lock)
		if err := NewController(mgr, nil).Switch(DomainSettings, "snap-x", "op"); err != nil {
			t.Fatal(err)
		}
		// owner/data 原子切换：active+go 必须先持久化才允许数据写入。
		mgr.SetDir(t.TempDir())
		if err := mgr.Save(DomainSettings); err != nil {
			t.Fatal(err)
		}
		return mgr
	}
	mgrA := mk()
	mgrB := mk()

	var mu sync.Mutex
	var active, maxActive int
	var wg sync.WaitGroup
	wg.Add(2)
	run := func(m *Manager) {
		defer wg.Done()
		if err := m.WithWrite(DomainSettings, context.Background(), func(context.Context) error {
			mu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
			return nil
		}); err != nil {
			t.Errorf("WithWrite failed: %v", err)
		}
	}
	go run(mgrA)
	go run(mgrB)
	wg.Wait()
	if maxActive != 1 {
		t.Fatalf("cross-instance closures overlapped: maxActive=%d, want 1", maxActive)
	}
}

// TestManagerWithWriteResourceSerializesSharedConfig 验证不同逻辑域使用同一
// resource key 时，即使 domain lock 不同，closure 仍不会并发执行。
func TestManagerWithWriteResourceSerializesSharedConfig(t *testing.T) {
	dir := t.TempDir()
	flags := staticFlags{DomainSettings: true, DomainProxy: true}
	newManager := func(domain string) *Manager {
		mgr := NewManager([]string{DomainSettings, DomainProxy}, flags)
		mgr.SetProcessLock(NewFileProcessLock(dir))
		if err := NewController(mgr, nil).Switch(domain, "snap-shared", "op"); err != nil {
			t.Fatal(err)
		}
		// owner/data 原子切换：active+go 必须先持久化才允许数据写入。
		mgr.SetDir(t.TempDir())
		if err := mgr.Save(domain); err != nil {
			t.Fatal(err)
		}
		return mgr
	}
	mgrA := newManager(DomainSettings)
	mgrB := newManager(DomainProxy)
	resource := filepath.Join(t.TempDir(), "config.json")
	var mu sync.Mutex
	active, maxActive := 0, 0
	var wg sync.WaitGroup
	wg.Add(2)
	run := func(m *Manager, domain string) {
		defer wg.Done()
		err := m.WithWriteResource(domain, resource, context.Background(), func(context.Context) error {
			mu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
			return nil
		})
		if err != nil {
			t.Errorf("WithWriteResource(%s) failed: %v", domain, err)
		}
	}
	go run(mgrA, DomainSettings)
	go run(mgrB, DomainProxy)
	wg.Wait()
	if maxActive != 1 {
		t.Fatalf("shared resource closures overlapped: maxActive=%d, want 1", maxActive)
	}
}

// TestManagerStatusProjectsProcessLock 验证 DomainStatus/Report 投影跨进程锁提供者
// 标签（permissive|file|custom），不含路径。
func TestManagerStatusProjectsProcessLock(t *testing.T) {
	mgr := NewManager([]string{DomainSettings}, allOff(DefaultDomains))
	if got := mgr.DomainStatus(DomainSettings).ProcessLock; got != "permissive" {
		t.Fatalf("default process lock label = %q, want permissive", got)
	}
	lock := NewFileProcessLock(t.TempDir())
	mgr.SetProcessLock(lock)
	if got := mgr.DomainStatus(DomainSettings).ProcessLock; got != "file" {
		t.Fatalf("file process lock label = %q, want file", got)
	}
	mgr.SetProcessLock(&fakeProcessLock{held: map[string]bool{}})
	if got := mgr.DomainStatus(DomainSettings).ProcessLock; got != "custom" {
		t.Fatalf("custom process lock label = %q, want custom", got)
	}
}

// TestFileProcessLockResourceRaceStress 是 C6-P1 的回归测试：两个进程锁实例并发对
// 同一 resource 竞争获取，重复多次，验证：
//
//   - 双方最终都能成功（串行化，先到者持有、后到者等待释放后获取），
//     绝不出现“竞争失败却被误报为持锁错误”的瞬态失败——这正是旧实现 Mkdir→
//     writeMarker 两步竞争 + Windows 上 os.Remove/os.Rename 瞬态共享冲突
//     （Access is denied）造成的抖动；
//   - 任意时刻至多一个持有者（maxActive==1，无并发写）；
//   - 全部释放后锁根目录不残留 .acquire-/.discard- 临时目录（staging/trash 清理
//     兜底生效），避免后续获取被残留目录卡住。
//
// 每次迭代使用独立的锁根目录与资源键，避免迭代间相互影响。
func TestFileProcessLockResourceRaceStress(t *testing.T) {
	const iters = 50
	for iter := 0; iter < iters; iter++ {
		dir := t.TempDir()
		resource := filepath.Join(t.TempDir(), "config.json")
		l1 := NewFileProcessLock(dir)
		l1.SetTimeout(2 * time.Second)
		l1.SetPoll(2 * time.Millisecond)
		l2 := NewFileProcessLock(dir)
		l2.SetTimeout(2 * time.Second)
		l2.SetPoll(2 * time.Millisecond)

		var wg sync.WaitGroup
		var mu sync.Mutex
		active, maxActive := 0, 0
		run := func(l *FileProcessLock) (err error) {
			var rel func()
			rel, err = l.Acquire(context.Background(), resource)
			if err != nil {
				return err
			}
			defer rel()
			mu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
			return nil
		}
		var errA, errB error
		wg.Add(2)
		go func() { defer wg.Done(); errA = run(l1) }()
		go func() { defer wg.Done(); errB = run(l2) }()
		wg.Wait()

		if errA != nil || errB != nil {
			t.Fatalf("iter %d: shared-resource acquire failed: A=%v B=%v", iter, errA, errB)
		}
		if maxActive != 1 {
			t.Fatalf("iter %d: concurrent holds on shared resource: maxActive=%d, want 1", iter, maxActive)
		}
		// 释放后不应残留 staging/trash 临时目录。
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("iter %d: read lock root failed: %v", iter, err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), lockStagingPrefix) || strings.HasPrefix(e.Name(), lockDiscardPrefix) {
				t.Fatalf("iter %d: leftover temp dir %q in lock root", iter, e.Name())
			}
		}
	}
}
