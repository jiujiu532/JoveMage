// Package control 的 C6 跨进程排他写锁（最小安全切片）。
//
// 停止证明（stop proof）只证明部署侧 Python 已为该域停机，不提供跨进程互斥或陈旧
// writer fencing。本文件提供一个可注入的跨进程排他锁 port（ProcessLock）与基于
// 文件系统锁目录的标准库实现（FileProcessLock），用于在多个 Go 进程共享同一批
// data/ 文件时保证单 permit：
//
//   - 获取：先在锁根目录写好带完整 owner marker（schema/domain/nonce/pid/hostname/
//     acquired_at/ttl）的 staging 目录，再以 os.Rename 原子地把它搬到
//     <lock-root>/<name>.lock。锁目录"出现"时 marker 已经完整，杜绝了旧实现
//     os.Mkdir → writeMarker 两步之间"锁目录存在但 marker 未写"的竞争窗口
//     （Windows 上并发读取 owner.json 会让 release/抢占删除失败，导致锁被永久遗留）。
//   - 持有：锁目录存在且 marker 未过期即视为被存活 writer 持有；等待方按轮询间隔
//     重试，直到 ctx 取消/超时（fail-closed）。
//   - 释放：仅当 marker 的 nonce 仍属于本次获取时才删除 marker 与锁目录，绝不删除
//     被 TTL 过期后抢走的其它进程的锁。删除用整体 rename 到 discard 临时名 +
//     重试，规避 Windows 上"文件正被并发读取时无法删除"的共享冲突。
//   - 陈旧恢复：marker 存在但已超 TTL / 域不匹配 / schema 不匹配时立即抢占；marker
//     缺失/不可读/损坏时先观察 staleGrace（默认 250ms），持续缺失才抢占，避免误删
//     崩溃残留或旧协议遗留的空目录。抢占先把整个目录 rename 走并校验不是 fresh 锁，
//     再删除，防止误删其它进程刚获得的锁。崩溃进程由此不会永久阻塞后续写入。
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
	// lockStagingPrefix / lockDiscardPrefix 是获取/释放时用于原子 rename 的临时
	// 目录名前缀（与 <name>.lock 同根，保证同文件系统原子 rename）。仅用于崩溃
	// 残留清理与区分，不作为锁本身。
	lockStagingPrefix = ".acquire-"
	lockDiscardPrefix = ".discard-"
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
	// 存活持有者通过原子 rename 创建锁目录时 marker 已完整；观察期内缺失只说明
	// 是崩溃残留或旧协议遗留，不视为陈旧，避免误删仍在写入的持有者。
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
// 只使用标准库 os.Mkdir/os.Rename/os.Remove，不依赖 syscall.Flock。
//
// 获取采用 staging + 原子 rename：先在 <root>/<name>.lock.acquire-<nonce> 写好带
// 完整 owner marker 的目录，再 os.Rename 到 <root>/<name>.lock。只有 rename 成功
// 的那一方持有锁；锁目录一旦出现即含完整 marker，不存在"目录已创建但 marker 未写"
// 的中间态。这消除了旧 os.Mkdir→writeMarker 两步实现的竞争：Windows 上并发读取
// owner.json 会让删除失败，从而遗留 fresh marker 导致后续获取永久超时。
//
// 陈旧锁抢占采用两段判定：marker 存在但已超 TTL / 域不匹配 / schema 不匹配 →
// 立即抢占；marker 缺失、不可读或损坏 → 仅在 staleGrace 观察期持续缺失后才抢占。
// 抢占先把锁目录整体 rename 到 discard 临时名，并校验挪走的不是 fresh 锁，再删除。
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
	// 原子创建：先在同根目录写好带完整 marker 的 staging 目录，再用 os.Rename 原子
	// 地搬到目标名。锁目录"出现"即含完整 marker，杜绝"目录已建、marker 未写"的
	// 竞争窗口。staging 名带 nonce，只在失败/崩溃时残留为无害目录。
	stagingDir := filepath.Join(p.dir, filepath.Base(lockDir)+lockStagingPrefix+nonce)
	if err := os.Mkdir(stagingDir, 0o755); err != nil {
		return nil, processLockErr(resource, fmt.Sprintf("create lock staging dir failed: %v", err))
	}
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			removeWithRetry(filepath.Join(stagingDir, lockOwnerMarkerName))
			removeWithRetry(stagingDir)
		}
	}()
	if err := p.writeMarker(stagingDir, resource, nonce); err != nil {
		return nil, err
	}

	deadline := p.acquireDeadline(ctx)
	// missingSince 记录"marker 缺失/不可读/损坏"首次观察到的时间；持续超过
	// staleGrace 才抢占，避免误删崩溃残留或旧协议遗留的空目录。
	var missingSince time.Time
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !deadline.IsZero() && !p.now().Before(deadline) {
			return nil, processLockErr(resource, "lock held by another writer (timeout)")
		}
		if !pathIsNotExist(lockDir) {
			// 锁目录已存在：按陈旧判定结果决定抢占或等待。
			switch p.lockStaleness(lockDir, resource) {
			case lockStaleNow:
				p.takeOverStale(lockDir, resource)
				continue // 立即重试原子创建
			case lockStaleAfterGrace:
				if missingSince.IsZero() {
					missingSince = p.now()
				}
				if !p.now().Before(missingSince.Add(p.staleGrace)) {
					p.takeOverStale(lockDir, resource)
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
			continue
		}
		// 目标不存在：尝试原子创建。rename 失败且目标已出现/已消失时重新评估；
		// Windows 上并发目录操作会让 rename 瞬态报 Access is denied，短暂重试。
		if err := renameWithRetry(stagingDir, lockDir); err == nil {
			cleanupStaging = false
			return func() { p.release(lockDir, nonce) }, nil
		} else if !pathIsNotExist(lockDir) {
			// 竞争失败：目标刚被他人创建（Windows rename 可能以 Access denied
			// 掩盖“目标已存在”，os.IsExist 识别不到，需按存在性判定）。
			continue
		} else {
			return nil, processLockErr(resource, fmt.Sprintf("acquire lock failed: %v", err))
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
		// 缺失/不可读：可能是崩溃残留或旧协议遗留，也可能是抢占过程中 marker 刚被
		// 移除。归入 afterGrace，避免误删仍在写入的持有者的锁目录。
		return lockStaleAfterGrace
	}
	var marker lockOwnerMarker
	if json.Unmarshal(raw, &marker) != nil {
		// 损坏/半写 marker：同样归入 afterGrace。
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

// takeOverStale 抢占陈旧/空锁目录：先把整个锁目录原子地 rename 到 discard 临时名，
// 再校验挪走的不是 fresh 锁（避免误删其它进程刚通过原子 rename 获得的锁），确认
// 陈旧后才删除。rename 失败（目录刚被并发处理/瞬态 Access denied）时留给下一次
// 循环重新判定。
func (p *FileProcessLock) takeOverStale(lockDir, resource string) {
	trash := filepath.Join(p.dir, filepath.Base(lockDir)+lockDiscardPrefix+newLockNonce())
	if err := renameWithRetry(lockDir, trash); err != nil {
		return
	}
	if p.markerIsFresh(filepath.Join(trash, lockOwnerMarkerName), resource) {
		// 挪走的是刚并发创建的 fresh 锁：原样放回，不抢占。
		_ = renameWithRetry(trash, lockDir)
		return
	}
	removeWithRetry(filepath.Join(trash, lockOwnerMarkerName))
	removeWithRetry(trash)
}

// markerIsFresh 判定给定 marker 文件是否属于"仍被存活持有者有效持有"的锁：
// schema/domain/时间都有效且未超 TTL。
func (p *FileProcessLock) markerIsFresh(markerPath, resource string) bool {
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return false
	}
	var marker lockOwnerMarker
	if json.Unmarshal(raw, &marker) != nil {
		return false
	}
	if marker.SchemaVersion != lockMarkerSchemaVersion ||
		strings.TrimSpace(marker.Domain) != resourceIdentity(resource) ||
		strings.TrimSpace(marker.AcquiredAt) == "" || marker.TTLSeconds <= 0 {
		return false
	}
	acquiredAt, err := time.Parse(time.RFC3339, strings.TrimSpace(marker.AcquiredAt))
	if err != nil {
		return false
	}
	return p.now().Before(acquiredAt.Add(time.Duration(marker.TTLSeconds) * time.Second))
}

// removeWithRetry 尽力删除路径，并在 Windows 上应对"文件正被并发读取导致删除失败"
// 的瞬态共享冲突：短暂重试，直到成功或达到次数上限。目标已不存在视为成功。
func removeWithRetry(path string) {
	const (
		attempts = 25
		sleep    = 250 * time.Microsecond
	)
	for i := 0; i < attempts; i++ {
		err := os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return
		}
		time.Sleep(sleep)
	}
}

// renameWithRetry 把 src 原子地 rename 到 dst，并对 Windows 上"并发目录操作导致
// Access is denied"的瞬态失败做短暂重试（目录内并发创建/删除/读取会触发这类共享
// 冲突，稍后重试即可成功）。竞争失败（目标已存在/已消失）立即返回，由调用方按
// pathIsNotExist 重新评估；重试耗尽后返回最后一次错误（fail-closed）。
func renameWithRetry(src, dst string) error {
	const (
		attempts = 25
		sleep    = 250 * time.Microsecond
	)
	var lastErr error
	for i := 0; i < attempts; i++ {
		err := os.Rename(src, dst)
		if err == nil {
			return nil
		}
		// Windows 上"把目录 rename 到已存在目录"会返回 Access is denied（而非
		// ERROR_ALREADY_EXISTS），os.IsExist 无法识别；改用 Lstat 判定目标是否已
		// 出现，避免把竞争失败误判为持久错误。目标已消失同样立即返回。
		if os.IsExist(err) || os.IsNotExist(err) || !pathIsNotExist(dst) {
			return err
		}
		lastErr = err
		time.Sleep(sleep)
	}
	return lastErr
}

// pathIsNotExist 报告路径当前是否存在（Lstat 判定）。stat 其它错误一律按"存在"
// 处理，进入陈旧判定并最终 fail-closed，不会误创建。
func pathIsNotExist(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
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

// writeMarker 在锁目录（staging 或最终）内写 owner marker。失败时调用方负责清理。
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
//
// 首选整体 rename 到 discard 临时名（锁在单步内消失，删除只是 best-effort 清理），
// rename 失败（如 marker 正被并发读取）时回退到原地删除；两者都带重试以规避
// Windows 的瞬态共享冲突。
//
// 首次读 marker 与 rename/删除之间存在检查-执行窗口：窗口内锁可能已被 TTL 过期
// 抢走并由新 writer 重建（fresh 锁带新 nonce）。因此在 move/删除前必须二次校验
// marker 仍属于本次获取——不属于则原样放回，绝不删除/挪走他人的锁。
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
	trash := filepath.Join(p.dir, filepath.Base(lockDir)+lockDiscardPrefix+nonce)
	if err := renameWithRetry(lockDir, trash); err == nil {
		// 二次校验：rename 与首次读 marker 之间的窗口内，锁可能已被抢走并重建为其它
		// 进程的锁（被 move 的不一定是我们的锁）。仅当 trash 内 marker 仍属于本次
		// 获取时才删除；否则原样放回。
		if p.markerNonceMatches(filepath.Join(trash, lockOwnerMarkerName), nonce) {
			removeWithRetry(filepath.Join(trash, lockOwnerMarkerName))
			removeWithRetry(trash)
		} else {
			_ = renameWithRetry(trash, lockDir)
		}
		return
	}
	// 原地删除回退：仅在 marker 仍属于本次获取时删除，防止窗口内锁被抢走重建后误删。
	if p.markerNonceMatches(markerPath, nonce) {
		removeWithRetry(markerPath)
		removeWithRetry(lockDir)
	}
}

// markerNonceMatches 判定给定 marker 文件是否属于指定 nonce 的本次获取。读取/解析
// 失败一律视为不匹配（fail-closed，宁可不释放也不误删他人的锁）。
func (p *FileProcessLock) markerNonceMatches(markerPath, nonce string) bool {
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		return false
	}
	var marker lockOwnerMarker
	if json.Unmarshal(raw, &marker) != nil {
		return false
	}
	return marker.Nonce == nonce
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
