// Package control 的 C6 跨进程排他写锁（最小安全切片）。
//
// 停止证明（stop proof）只证明部署侧 Python 已为该域停机，不提供跨进程互斥或陈旧
// writer fencing。本文件提供一个可注入的跨进程排他锁 port（ProcessLock）与基于
// 文件系统锁目录的标准库实现（FileProcessLock），用于在多个 Go 进程共享同一批
// data/ 文件时保证单 permit：
//
//   - 获取：对每个域原子创建 <lock-root>/<domain>.lock 目录（os.Mkdir 在 Unix 与
//     Windows 上都是进程间原子的），并写入 owner marker（schema/domain/nonce/
//     pid/hostname/acquired_at/ttl）。
//   - 持有：锁目录存在且 marker 未过期即视为被存活 writer 持有；等待方按轮询间隔
//     重试，直到 ctx 取消/超时（fail-closed）。
//   - 释放：仅当 marker 的 nonce 仍属于本次获取时才删除 marker 与锁目录，绝不删除
//     被 TTL 过期后抢走的其它进程的锁。
//   - 陈旧恢复：marker 存在但已超 TTL / 域不匹配 / schema 不匹配时立即抢占；marker
//     缺失/不可读/损坏时先观察 staleGrace（默认 250ms），持续缺失才抢占，避免误删
//     刚创建锁目录、尚未写入 marker 的存活持有者。崩溃进程由此不会永久阻塞后续写入。
//
// 局限（deferred）：TTL 锁没有 fencing token，超长写跨越 TTL 时可能被新 writer
// 抢锁；本切片依赖 owner lease（C6.1）与 stop-proof 共同把写窗口约束到远小于 TTL，
// 不作为真正的分布式互斥锁。拒绝“不配合锁协议的外部改写”需要跨进程持久化的
// generation/checksum fencing，本切片未实现（见控制面 spec C6.1 的 deferred 项）。
package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// lockMarkerSchemaVersion 是锁 owner marker 的 schema 版本。
	lockMarkerSchemaVersion = 1
	// lockOwnerMarkerName 是锁目录内的 owner marker 文件名。
	lockOwnerMarkerName = "owner.json"
	// LockSuffix 是锁目录后缀。
	LockSuffix = ".lock"
)

// 默认锁参数。锁是跨进程互斥的部署 gate：TTL 需远大于单次写窗口（owner lease 默认
// 5 分钟，单次 JSON 原子写毫秒级），timeout 是有界等待上限（写失败就 503，不无限
// 等待）。
const (
	// DefaultLockTTL 是锁被认定为陈旧前的有效时长；写入方通常在毫秒级完成，
	// 默认 5 分钟足以覆盖异常慢写且不会频繁抢锁。
	DefaultLockTTL = 5 * time.Minute
	// DefaultLockTimeout 是获取锁的最长等待时间；超过即 fail-closed。
	DefaultLockTimeout = 5 * time.Second
	// DefaultLockPollInterval 是等待锁时的轮询间隔。
	DefaultLockPollInterval = 25 * time.Millisecond
	// DefaultLockStaleGrace 是"marker 缺失/不可读/损坏"状态下抢占陈旧的观察期。
	// 存活持有者在创建锁目录后极短时间内写入 marker；观察期内缺失只说明正在写入，
	// 不视为陈旧，避免误删刚创建的锁目录（获取与 marker 写入之间的竞争窗口）。
	DefaultLockStaleGrace = 250 * time.Millisecond
)

// ProcessLock 是跨进程排他写锁 port（C6 最小切片）。Manager.WithWrite 在 owner
// gate 预检通过后、执行写 closure 前调用 Acquire，并在 closure 返回后调用 release。
// resource 是稳定的资源键（不得直接使用可泄漏的绝对路径）；共享文件的多个域必须
// 传入相同 resource，独立文件则使用不同 resource。
//
// nil provider 表示 permissive（跳过跨进程锁，仅测试/兼容路径）；生产组合根必须
// 安装 *FileProcessLock。实现不得依赖 internal/state（避免与 jsonio 形成环），
// 错误返回 *ProcessLockError 或 ctx.Err()。
type ProcessLock interface {
	// Acquire 获取指定资源的跨进程排他锁。成功返回 release 函数；获取失败
	// （目录未配置、锁被存活进程持有超时、上下文取消/超时）返回错误，调用方
	// fail-closed，绝不执行写 closure。release 幂等：锁已被 TTL 过期抢走时
	// 不删除他人的锁。
	Acquire(ctx context.Context, resource string) (release func(), err error)
}

// ProcessLockError 表示跨进程锁获取失败。Reason 只含脱敏诊断文本（域与语义），
// 不含绝对路径或 credential。
type ProcessLockError struct {
	Domain string
	Reason string
}

func (e *ProcessLockError) Error() string {
	return fmt.Sprintf("process lock %q: %s", e.Domain, e.Reason)
}

// processLockErr 构造 *ProcessLockError。
func processLockErr(domain, reason string) error {
	return &ProcessLockError{Domain: domain, Reason: reason}
}

// lockOwnerMarker 是锁目录内的 owner marker。Nonce 是本次获取的随机身份，release
// 只释放 nonce 匹配的锁，避免 TTL 过期抢锁后误删他人的锁。
type lockOwnerMarker struct {
	SchemaVersion int    `json:"schema_version"`
	Domain        string `json:"domain"`
	Nonce         string `json:"nonce"`
	PID           int    `json:"pid"`
	Hostname      string `json:"hostname"`
	AcquiredAt    string `json:"acquired_at"`
	TTLSeconds    int64  `json:"ttl_seconds"`
}

// FileProcessLock 是基于文件系统锁目录的跨进程排他锁。跨平台（Unix 与 Windows）
// 只使用标准库 os.Mkdir/os.Remove，不依赖 syscall.Flock。锁目录 <root>/<domain>.lock
// 的创建是进程间原子的：只有一个进程能成功创建，即获得锁。
//
// 陈旧锁抢占采用两段判定：marker 存在但已超 TTL / 域不匹配 / schema 不匹配 →
// 立即抢占；marker 缺失、不可读或损坏 → 仅在 staleGrace 观察期持续缺失后才抢占，
// 避免误删"刚创建锁目录、尚未写入 marker"的存活持有者（消除获取与 marker 写入
// 之间窗口的竞争）。
type FileProcessLock struct {
	dir        string
	ttl        time.Duration
	timeout    time.Duration
	poll       time.Duration
	staleGrace time.Duration
	now        func() time.Time
}

// NewFileProcessLock 构造基于锁目录的跨进程锁。dir 为空时任何域都返回
// ProcessLockError（fail-closed）。默认 TTL/timeout/poll 见常量，测试可用
// SetTTL/SetTimeout/SetPoll/SetNow 覆盖。
func NewFileProcessLock(dir string) *FileProcessLock {
	return &FileProcessLock{
		dir:        strings.TrimSpace(dir),
		ttl:        DefaultLockTTL,
		timeout:    DefaultLockTimeout,
		poll:       DefaultLockPollInterval,
		staleGrace: DefaultLockStaleGrace,
		now:        time.Now,
	}
}

// SetTTL 设置锁陈旧判定 TTL；<=0 时使用 DefaultLockTTL。
func (p *FileProcessLock) SetTTL(ttl time.Duration) {
	if p == nil {
		return
	}
	if ttl <= 0 {
		ttl = DefaultLockTTL
	}
	p.ttl = ttl
}

// SetTimeout 设置获取锁的最长等待时间；<=0 时使用 DefaultLockTimeout。
func (p *FileProcessLock) SetTimeout(timeout time.Duration) {
	if p == nil {
		return
	}
	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}
	p.timeout = timeout
}

// SetPoll 设置等待锁的轮询间隔；<=0 时使用 DefaultLockPollInterval。
func (p *FileProcessLock) SetPoll(poll time.Duration) {
	if p == nil {
		return
	}
	if poll <= 0 {
		poll = DefaultLockPollInterval
	}
	p.poll = poll
}

// SetStaleGrace 设置"marker 缺失/不可读/损坏"状态的陈旧观察期；<=0 时使用
// DefaultLockStaleGrace。观察期内缺失只说明持有者正在写入 marker，不抢占。
func (p *FileProcessLock) SetStaleGrace(grace time.Duration) {
	if p == nil {
		return
	}
	if grace <= 0 {
		grace = DefaultLockStaleGrace
	}
	p.staleGrace = grace
}

// SetNow 注入时钟（测试用）；now 为 nil 时恢复默认 time.Now。
func (p *FileProcessLock) SetNow(now func() time.Time) {
	if p == nil {
		return
	}
	if now == nil {
		now = time.Now
	}
	p.now = now
}

// Dir 返回锁根目录；nil 返回空串。
func (p *FileProcessLock) Dir() string {
	if p == nil {
		return ""
	}
	return p.dir
}

// Path 返回指定域锁目录的完整路径，保留旧测试/运维诊断兼容；新资源键请使用
// ResourcePath，避免把绝对路径写入文件名。
func (p *FileProcessLock) Path(domain string) string {
	if p == nil || strings.TrimSpace(p.dir) == "" {
		return ""
	}
	return filepath.Join(p.dir, strings.TrimSpace(domain)+LockSuffix)
}

// ResourcePath 返回资源键对应的 opaque 锁路径。
func (p *FileProcessLock) ResourcePath(resource string) string {
	if p == nil || strings.TrimSpace(p.dir) == "" {
		return ""
	}
	return filepath.Join(p.dir, resourceLockName(resource)+LockSuffix)
}

func resourceLockPath(p *FileProcessLock, resource string) string {
	// 保留 C6 旧 domain 锁目录，确保已有 marker/运维工具兼容；跨文件资源
	// （通常为绝对路径或 config resource key）统一使用 opaque 名称。
	if isLegacyDomain(resource) {
		return p.Path(resource)
	}
	return p.ResourcePath(resource)
}

func isLegacyDomain(resource string) bool {
	switch strings.TrimSpace(resource) {
	case DomainSettings, DomainProxy, DomainAccounts, DomainAuthUsers, DomainGallery, DomainLogs, DomainUsage:
		return true
	default:
		return false
	}
}

func resourceLockName(resource string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(resource)))
	return hex.EncodeToString(sum[:])
}

func resourceIdentity(resource string) string {
	resource = strings.TrimSpace(resource)
	if isLegacyDomain(resource) {
		return resource
	}
	return resourceLockName(resource)
}

// Acquire 实现 ProcessLock。详见类型注释。
func (p *FileProcessLock) Acquire(ctx context.Context, resource string) (func(), error) {
	resource = strings.TrimSpace(resource)
	if resource == "" {
		return nil, processLockErr("resource", "empty resource")
	}
	if p == nil || strings.TrimSpace(p.dir) == "" {
		return nil, processLockErr("resource", "lock dir not configured")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		return nil, processLockErr(resource, fmt.Sprintf("create lock root failed: %v", err))
	}
	lockDir := resourceLockPath(p, resource)
	nonce := newLockNonce()
	deadline := p.acquireDeadline(ctx)
	// missingSince 记录"marker 缺失/不可读/损坏"首次观察到的时间；持续超过
	// staleGrace 才抢占，避免误删刚创建锁目录、尚未写入 marker 的存活持有者。
	var missingSince time.Time
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !deadline.IsZero() && !p.now().Before(deadline) {
			return nil, processLockErr(resource, "lock held by another writer (timeout)")
		}
		err := os.Mkdir(lockDir, 0o755)
		if err == nil {
			if markerErr := p.writeMarker(lockDir, resource, nonce); markerErr != nil {
				_ = os.Remove(filepath.Join(lockDir, lockOwnerMarkerName))
				_ = os.Remove(lockDir)
				return nil, markerErr
			}
			return func() { p.release(lockDir, nonce) }, nil
		}
		if !os.IsExist(err) {
			return nil, processLockErr(resource, fmt.Sprintf("acquire lock failed: %v", err))
		}
		// 锁目录已存在：按陈旧判定结果决定抢占或等待。
		switch p.lockStaleness(lockDir, resource) {
		case lockStaleNow:
			removeLockDir(lockDir)
			continue // 立即重试创建
		case lockStaleAfterGrace:
			if missingSince.IsZero() {
				missingSince = p.now()
			}
			if !p.now().Before(missingSince.Add(p.staleGrace)) {
				removeLockDir(lockDir)
				missingSince = time.Time{}
				continue
			}
		case lockFresh:
			missingSince = time.Time{}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(p.poll):
		}
	}
}

// lockStaleness 是锁目录陈旧判定的三态结果。
type lockStaleness int

const (
	// lockFresh 表示锁被存活持有者有效持有，等待重试。
	lockFresh lockStaleness = iota
	// lockStaleNow 表示可立即抢占：marker 存在但已超 TTL，或 domain/schema 不匹配。
	lockStaleNow
	// lockStaleAfterGrace 表示可能正在被创建：marker 缺失/不可读/损坏，需观察
	// staleGrace 后仍缺失才抢占。
	lockStaleAfterGrace
)

// lockStaleness 判定锁目录是否陈旧可抢占。见 lockStaleness 类型注释。
func (p *FileProcessLock) lockStaleness(lockDir, resource string) lockStaleness {
	markerResource := resourceIdentity(resource)
	markerPath := filepath.Join(lockDir, lockOwnerMarkerName)
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		// 缺失/不可读：可能是刚创建锁目录、marker 尚未写入，也可能是崩溃残留。
		// 归入 afterGrace，避免误删存活持有者的锁目录。
		return lockStaleAfterGrace
	}
	var marker lockOwnerMarker
	if json.Unmarshal(raw, &marker) != nil {
		// 损坏/半写 marker：同样可能来自正在写入的持有者，归入 afterGrace。
		return lockStaleAfterGrace
	}
	if marker.SchemaVersion != lockMarkerSchemaVersion {
		return lockStaleNow
	}
	if strings.TrimSpace(marker.Domain) != markerResource {
		return lockStaleNow
	}
	if strings.TrimSpace(marker.AcquiredAt) == "" || marker.TTLSeconds <= 0 {
		return lockStaleNow
	}
	acquiredAt, err := time.Parse(time.RFC3339, strings.TrimSpace(marker.AcquiredAt))
	if err != nil {
		return lockStaleNow
	}
	ttl := time.Duration(marker.TTLSeconds) * time.Second
	if !p.now().Before(acquiredAt.Add(ttl)) {
		return lockStaleNow
	}
	return lockFresh
}

// removeLockDir 尽力移除锁目录及其 marker；任一步失败都不影响调用方（下一次循环
// 会重新判定陈旧性）。目录可能已被其它进程移除/重建，因此只做 best-effort。
func removeLockDir(lockDir string) {
	_ = os.Remove(filepath.Join(lockDir, lockOwnerMarkerName))
	_ = os.Remove(lockDir)
}

// acquireDeadline 返回本次获取的最早截止时刻：取 ctx 自身 deadline 与锁 timeout
// 两者中较早者；两者都没有时返回零值（不设超时）。
func (p *FileProcessLock) acquireDeadline(ctx context.Context) time.Time {
	var deadline time.Time
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	if p.timeout > 0 {
		d := p.now().Add(p.timeout)
		if deadline.IsZero() || d.Before(deadline) {
			deadline = d
		}
	}
	return deadline
}

// writeMarker 在刚创建的锁目录内写 owner marker。失败时调用方负责清理锁目录。
func (p *FileProcessLock) writeMarker(lockDir, resource, nonce string) error {
	markerResource := resourceIdentity(resource)
	host, _ := os.Hostname()
	marker := lockOwnerMarker{
		SchemaVersion: lockMarkerSchemaVersion,
		Domain:        markerResource,
		Nonce:         nonce,
		PID:           os.Getpid(),
		Hostname:      host,
		AcquiredAt:    p.now().UTC().Format(time.RFC3339),
		TTLSeconds:    int64(p.ttl / time.Second),
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		return processLockErr(resource, fmt.Sprintf("encode lock owner marker: %v", err))
	}
	path := filepath.Join(lockDir, lockOwnerMarkerName)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return processLockErr(resource, fmt.Sprintf("write lock owner marker: %v", err))
	}
	return nil
}

// release 释放本次获取的锁。只删除 nonce 匹配的 marker 与锁目录；若锁已被 TTL
// 过期后抢走（marker 非本 nonce），则静默 no-op，绝不删除他人的锁。幂等。
func (p *FileProcessLock) release(lockDir, nonce string) {
	if lockDir == "" {
		return
	}
	markerPath := filepath.Join(lockDir, lockOwnerMarkerName)
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		// marker 缺失：锁目录可能是本次获取前就被清理，或已被抢走；不删除目录。
		return
	}
	var marker lockOwnerMarker
	if json.Unmarshal(raw, &marker) != nil || marker.Nonce != nonce {
		return // 不属于本次获取，绝不释放他人的锁
	}
	_ = os.Remove(markerPath)
	_ = os.Remove(lockDir)
}

// nonceSeq 是 newLockNonce 的兜底原子计数（crypto/rand 失败时）。
var nonceSeq atomic.Uint64

// newLockNonce 生成本次获取的随机 nonce。
func newLockNonce() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err == nil {
		return fmt.Sprintf("%x", buf)
	}
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), nonceSeq.Add(1))
}
