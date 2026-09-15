// Package control 提供 Phase C0 的控制面 owner 接线：为 Settings、Proxy、Accounts、
// Auth Users、Gallery、Logs、Usage 各数据域持有唯一 WriterOwner、独立 feature flag、
// owner 状态持久化与只读投影，并提供不面向普通用户的内部控制器
// （drain → snapshot → activate → rollback → reset）。
//
// Go 写入默认关闭：owner 必须 active+go 且该域 flag 同时开启时 CanWrite 才为真。
// 默认启动保持既有只读与 Python 生产 owner 行为，不创建或修改生产 data 文件；
// owner 状态文件仅在运维显式 Save 时写入。坏状态（owner 文件损坏/校验失败）时
// 该域留在 inactive 并记录 degraded，绝不因为坏状态而获得写权限（fail-closed）。
//
// C6.1 起，CanWrite/WithWrite 还受跨进程停止证明 gate 与写权租约约束（见
// stop_proof.go）：安装了 StopProof 提供者时，owner 必须 active+go、该域 flag 开启、
// 存在有效未过期的停止证明（Python 已为该域停机）、且 owner 写权租约未过期，四者
// 缺一即拒写。nil StopProof 提供者表示 permissive（跳过停止证明检查），仅测试/兼容
// 路径使用；生产组合根必须安装 FileStopProof。
//
// 写权租约（owner lease）是 active+go 的运行时所有权闸门：Activate 时建立
// （now + leaseTTL），过期后 CanWrite/WithWrite 一律 fail-closed，必须由运维通过
// Controller.RenewLease 显式续期恢复，绝不自动续租或重启后自动延长。租约过期与
// 停止证明/flag/owner 状态互不替代：任何一道不满足都拒写。
package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/state"
)

// 数据域常量。这些域对应 Phase C1~C5 的低风险控制面写入切片。
const (
	DomainSettings  = "settings"
	DomainProxy     = "proxy"
	DomainAccounts  = "accounts"
	DomainAuthUsers = "auth_users"
	DomainGallery   = "gallery"
	DomainLogs      = "logs"
	DomainUsage     = "usage"
	// DomainImageTasks 是异步任务提交/取消的独立 owner 域；默认仍由 Python owner
	// 持有，Go 任务写入必须显式激活并开启 flag。
	DomainImageTasks = "image_tasks"
	DomainMedia      = "media"
)

// DefaultDomains 是 Phase C0 全部控制面域，顺序稳定。
var DefaultDomains = []string{
	DomainSettings,
	DomainProxy,
	DomainAccounts,
	DomainAuthUsers,
	DomainGallery,
	DomainLogs,
	DomainUsage,
	DomainImageTasks,
	DomainMedia,
}

// DefaultRollbackWindow 是激活后默认回滚窗口长度。
const DefaultRollbackWindow = 24 * time.Hour

// DefaultLeaseTTL 是 active+go owner 写权租约的默认有效时长。租约过期后写权
// fail-closed，需显式 Controller.RenewLease 续期。生产组合根可经
// go_migrate.lease_ttl_seconds / CHATGPT2API_GO_LEASE_TTL_SECONDS 覆盖；
// 配置保持 flag-off 与 Python owner 行为不变（flag 关/python owner 本就拒写）。
const DefaultLeaseTTL = 5 * time.Minute

// FlagProvider 解析每个域的 Go 写入 feature flag；nil 安全（返回 false）。
// 默认所有域 flag 关闭，即使 owner 状态机处于 active+go，CanWrite 仍为 false。
type FlagProvider interface {
	DomainEnabled(domain string) bool
}

// AuditEvent 是一次 owner 生命周期动作的脱敏审计事件。所有字段均为非敏感
// 观察信息，禁止携带 token/cookie/raw credential。
type AuditEvent struct {
	Event            string            `json:"event"`
	Domain           string            `json:"domain"`
	Action           string            `json:"action"`
	Actor            string            `json:"actor"`
	State            state.WriterState `json:"state"`
	Owner            string            `json:"owner"`
	Generation       uint64            `json:"generation"`
	SnapshotID       string            `json:"snapshot_id"`
	RollbackDeadline time.Time         `json:"rollback_deadline,omitempty"`
	LeaseExpiresAt   time.Time         `json:"lease_expires_at,omitempty"`
	Result           string            `json:"result"`
	Error            string            `json:"error,omitempty"`
	Timestamp        time.Time         `json:"timestamp"`
}

// AuditFunc 是审计回调；nil 表示不审计。实现应经 observability 日志或脱敏存储
// 落盘，不得把原始凭据写入事件。
type AuditFunc func(AuditEvent)

// Manager 持有全部控制面域的 WriterOwner、feature flag、owner 状态持久化目录与
// 跨进程停止证明提供者。组合根创建唯一 Manager 并注入 HTTP server；handler 不得
// 自行创建第二个 owner。
type Manager struct {
	mu             sync.RWMutex
	owners         map[string]*state.WriterOwner
	flags          FlagProvider
	dir            string
	rollbackWindow time.Duration
	degraded       map[string]error
	// leaseTTL 是各域 active+go 写权租约的有效时长（默认 DefaultLeaseTTL）。
	// SetLeaseTTL 修改后立即应用到所有已注册 owner；<=0 表示不启用租约。
	leaseTTL time.Duration
	// now 是可注入时钟（测试用）；nil 时用 time.Now。SetClock 会传播到所有 owner，
	// 使 fake-clock 能统一推进租约过期边界。
	now func() time.Time
	// stopProof 是跨进程停止证明提供者；nil 表示 permissive（跳过停止证明检查，
	// 仅测试/兼容路径）。生产组合根必须通过 SetStopProof 安装 FileStopProof。
	stopProof StopProof
	// processLock 是跨进程排他写锁提供者（C6）；nil 表示 permissive（跳过跨进程锁，
	// 仅测试/兼容路径）。生产组合根必须通过 SetProcessLock 安装 *FileProcessLock。
	processLock ProcessLock
}

// NewManager 按 domains 创建每域默认 inactive/python owner。flags 可为 nil
// （所有域 flag 关闭，保持只读）。每个 owner 默认应用 DefaultLeaseTTL 写权租约
// （可在创建后经 SetLeaseTTL 覆盖）。
func NewManager(domains []string, flags FlagProvider) *Manager {
	m := &Manager{
		owners:         map[string]*state.WriterOwner{},
		flags:          flags,
		rollbackWindow: DefaultRollbackWindow,
		degraded:       map[string]error{},
		leaseTTL:       DefaultLeaseTTL,
		now:            time.Now,
	}
	for _, domain := range domains {
		domain = strings.TrimSpace(domain)
		if domain == "" {
			continue
		}
		if _, exists := m.owners[domain]; !exists {
			owner := state.NewWriterOwner(domain)
			owner.SetLeaseTTL(m.leaseTTL)
			owner.SetNow(m.now)
			m.owners[domain] = owner
		}
	}
	return m
}

// Domains 返回已注册的控制面域，顺序稳定。
func (m *Manager) Domains() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.domainsLocked()
}

func (m *Manager) domainsLocked() []string {
	out := make([]string, 0, len(m.owners))
	for domain := range m.owners {
		out = append(out, domain)
	}
	sort.Strings(out)
	return out
}

// Owner 返回指定域的 WriterOwner；未知域返回 nil。
func (m *Manager) Owner(domain string) *state.WriterOwner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.owners[domain]
}

// FlagEnabled 报告该域的 Go 写入 feature flag 是否开启。
func (m *Manager) FlagEnabled(domain string) bool {
	if m.flags == nil {
		return false
	}
	return m.flags.DomainEnabled(domain)
}

// StopProof 返回配置的跨进程停止证明提供者；nil 表示 permissive（跳过检查）。
func (m *Manager) StopProof() StopProof {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.stopProof
}

// SetStopProof 设置跨进程停止证明提供者；nil 表示 permissive（跳过停止证明检查，
// 仅测试/兼容路径）。
func (m *Manager) SetStopProof(p StopProof) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopProof = p
}

// ProcessLock 返回配置的跨进程排他写锁提供者；nil 表示 permissive（跳过跨进程锁）。
func (m *Manager) ProcessLock() ProcessLock {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.processLock
}

// SetProcessLock 设置跨进程排他写锁提供者；nil 表示 permissive（跳过跨进程锁，仅
// 测试/兼容路径）。生产组合根安装 *FileProcessLock，使 WithWrite 在 owner gate 预检
// 通过后、写 closure 前获取该域跨进程排他锁。
func (m *Manager) SetProcessLock(p ProcessLock) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.processLock = p
}

// LeaseTTL 返回各域 active+go 写权租约的有效时长。
func (m *Manager) LeaseTTL() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.leaseTTL
}

// SetLeaseTTL 设置各域写权租约有效时长并应用到所有已注册 owner。ttl<=0 表示不启用
// 租约。只改变租约 TTL，绝不触碰任何 owner 的 leaseExpiresAt（不借改 TTL 隐式续租）。
func (m *Manager) SetLeaseTTL(ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ttl < 0 {
		ttl = 0
	}
	m.leaseTTL = ttl
	for _, owner := range m.owners {
		owner.SetLeaseTTL(ttl)
	}
}

// SetClock 注入时钟并传播到所有已注册 owner；now 为 nil 时恢复默认 time.Now。
// 测试用它统一推进租约过期边界。
func (m *Manager) SetClock(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if now == nil {
		now = time.Now
	}
	m.now = now
	for _, owner := range m.owners {
		owner.SetNow(now)
	}
}

// Now 返回管理器当前时钟；未注入时为 time.Now。
func (m *Manager) Now() func() time.Time {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.now == nil {
		return time.Now
	}
	return m.now
}

// CanWrite 是 C1~C5 写 handler 的统一写入 gate：owner 必须 active+go、该域 flag
// 开启、（安装了停止证明提供者时）该域存在有效未过期的跨进程停止证明、且 owner 写权
// 租约未过期。任一条件不满足即拒写，保持默认只读。nil StopProof 提供者 permissive
// （跳过停止证明检查）。
func (m *Manager) CanWrite(domain string) bool {
	return m.writeGateReason(domain) == ""
}

// writeGateReason 返回阻止写入的原因；空串表示 gate 全部通过（flag + stop proof +
// owner active+go + 写权租约未过期）。按序检查 flag、停止证明、owner；owner 状态与
// 租约快照非权威，权威检查在 state.WriterOwner.WithWriteContext 内原子完成。
func (m *Manager) writeGateReason(domain string) string {
	owner := m.Owner(domain)
	if owner == nil {
		return "unknown domain"
	}
	if !m.FlagEnabled(domain) {
		return "feature flag disabled"
	}
	if result := m.stopProofResult(domain); !result.OK() {
		return "stop proof " + string(result.Status)
	}
	if !owner.CanWrite() {
		if owner.LeaseExpired() {
			return "owner lease expired"
		}
		if !owner.Persisted() {
			return "owner state not persisted"
		}
		return "owner not active+go"
	}
	return ""
}

// stopProofResult 返回该域的停止证明校验结果；nil 提供者视为通过（permissive）。
func (m *Manager) stopProofResult(domain string) StopProofResult {
	provider := m.StopProof()
	if provider == nil {
		return StopProofResult{Status: StopProofValid}
	}
	return provider.Check(domain)
}

// stopProofLabel 返回该域停止证明状态的只读标签；未安装提供者为 permissive。
func (m *Manager) stopProofLabel(domain string) StopProofStatus {
	provider := m.StopProof()
	if provider == nil {
		return StopProofPermissive
	}
	return provider.Check(domain).Status
}

// WithWrite 在 owner 锁内执行 fn，但仅当该域 flag 开启、owner 为 active+go、停止
// 证明有效且写权租约未过期时执行。未满足条件时返回 *state.WriteDeniedError
// （Reason 说明具体原因）且不执行 fn；这是 C1~C5 写入口的公共 owner gate。
//
// C6 跨进程排他锁：若配置了 ProcessLock 提供者，则在 owner gate 预检通过后、写
// closure 前获取该域跨进程排他锁，closure 返回后释放。锁获取、owner gate 复查与
// 业务 closure 处于同一受控临界区（跨进程锁内），避免 TOCTOU。锁获取失败
// fail-closed（返回 *state.WriteDeniedError，不执行 fn）。
//
// flag 与停止证明检查在 owner 锁外（均为低频配置/文件级检查），owner 状态与租约
// 检查由 state.WriterOwner.WithWriteContext 在锁内原子完成。
func (m *Manager) WithWrite(domain string, ctx context.Context, fn func(context.Context) error) error {
	return m.WithWriteResource(domain, domain, ctx, fn)
}

// WithWriteResource 在指定共享资源锁内执行域写入。多个逻辑域若修改同一文件，
// 必须传入相同 resource；resource 仅用于锁键，错误与审计不得回显其原文。
func (m *Manager) WithWriteResource(domain, resource string, ctx context.Context, fn func(context.Context) error) error {
	owner := m.Owner(domain)
	if owner == nil {
		return fmt.Errorf("control: unknown domain %q", domain)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// 预检（不加锁）：明显不满足 gate 时直接拒写，避免为被拒的写获取跨进程锁并产生
	// 锁目录副作用。权威 gate 复查在跨进程锁内完成（TOCTOU-safe）。
	if reason := m.writeGateReason(domain); reason != "" {
		st := owner.Status()
		return &state.WriteDeniedError{Domain: domain, State: st.State, Owner: st.Owner, Reason: reason}
	}
	// 先兼容获取旧 domain 锁，再获取共享 resource 锁；失败 fail-closed。
	release, lockErr := m.acquireProcessLocks(ctx, domain, resource)
	if lockErr != nil {
		return lockErr
	}
	if release != nil {
		defer release()
	}
	// 锁内复查 gate：预检到获取锁之间 gate 可能变化（租约过期/回滚/停止证明撤销/
	// flag 关闭），复查通过才执行 closure。
	if reason := m.writeGateReason(domain); reason != "" {
		st := owner.Status()
		return &state.WriteDeniedError{Domain: domain, State: st.State, Owner: st.Owner, Reason: reason}
	}
	return owner.WithWriteContext(ctx, fn)
}

// acquireProcessLock 获取跨进程排他锁。未配置提供者（nil）时返回 (nil, nil) 表示
// permissive（跳过）。获取失败把非上下文错误归一化为 *state.WriteDeniedError，使
// 写路由统一映射 503 write_not_enabled（fail-closed）。
func (m *Manager) acquireProcessLocks(ctx context.Context, domain, resource string) (func(), error) {
	provider := m.ProcessLock()
	if provider == nil {
		return nil, nil
	}
	first, err := provider.Acquire(ctx, domain)
	if err != nil {
		return nil, m.normalizeProcessLockError(domain, err)
	}
	if strings.TrimSpace(resource) == "" || resource == domain {
		return first, nil
	}
	second, err := provider.Acquire(ctx, resource)
	if err != nil {
		if first != nil {
			first()
		}
		return nil, m.normalizeProcessLockError(domain, err)
	}
	return func() {
		if second != nil {
			second()
		}
		if first != nil {
			first()
		}
	}, nil
}

func (m *Manager) normalizeProcessLockError(domain string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var denied *state.WriteDeniedError
	if errors.As(err, &denied) {
		return err
	}
	st := m.Owner(domain).Status()
	return &state.WriteDeniedError{Domain: domain, State: st.State, Owner: st.Owner, Reason: "process lock unavailable"}
}

// RollbackWindow 返回激活后的回滚窗口长度。
func (m *Manager) RollbackWindow() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rollbackWindow
}

// SetRollbackWindow 设置回滚窗口长度（<=0 表示不投影 deadline）。
func (m *Manager) SetRollbackWindow(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollbackWindow = d
}

// Dir 返回 owner 状态持久化目录；空表示未配置持久化。
func (m *Manager) Dir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dir
}

// SetDir 设置 owner 状态持久化目录。仅改变路径，不创建目录、不读取文件。
func (m *Manager) SetDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dir = strings.TrimSpace(dir)
}

// Path 返回指定域 owner 状态文件的完整路径；未配置目录时返回空字符串。
func (m *Manager) Path(domain string) string {
	dir := m.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, strings.TrimSpace(domain)+".json")
}

// Save 把指定域 owner 状态原子持久化到 <dir>/<domain>.json（含 `.bak`）。
// 目录不存在时由 jsonio 创建。仅运维/控制器调用，只读路径不得调用。
func (m *Manager) Save(domain string) error {
	owner := m.Owner(domain)
	if owner == nil {
		return fmt.Errorf("control: unknown domain %q", domain)
	}
	path := m.Path(domain)
	if path == "" {
		return errors.New("control: owner dir not set; cannot save")
	}
	return owner.Save(path)
}

// LoadDir 读取每个域的 owner 状态文件并恢复：
//   - 文件不存在：保持默认 inactive（首次初始化）。
//   - 文件有效：整体恢复（含 active 重启恢复；写入仍受 flag 双门控）。
//   - 文件损坏/校验失败：该域留在 inactive 并记录 degraded（fail-closed，
//     绝不因坏状态获得写权限）。
//
// 返回遇到的第一个错误供调用方观察；每域错误也会进入 Degraded()/Status()。
func (m *Manager) LoadDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	m.SetDir(dir)
	var firstErr error
	for _, domain := range m.Domains() {
		m.resetOwner(domain)
		m.clearDegraded(domain)
		path := filepath.Join(dir, domain+".json")
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			m.setDegraded(domain, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if info.IsDir() {
			loadErr := fmt.Errorf("control: owner path is a directory: %s", path)
			m.setDegraded(domain, loadErr)
			if firstErr == nil {
				firstErr = loadErr
			}
			continue
		}
		owner, loadErr := state.LoadOwner(path)
		if loadErr != nil {
			m.resetOwner(domain)
			m.setDegraded(domain, loadErr)
			if firstErr == nil {
				firstErr = loadErr
			}
			continue
		}
		if ownerDomain := owner.Domain(); ownerDomain != domain {
			loadErr = fmt.Errorf("control: owner domain %q does not match file domain %q", ownerDomain, domain)
			m.resetOwner(domain)
			m.setDegraded(domain, loadErr)
			if firstErr == nil {
				firstErr = loadErr
			}
			continue
		}
		// 加载只应用管理器时钟；持久化的租约 TTL/leaseExpiresAt 保持原样，过期租约
		// 加载后仍 fail-closed，不做任何自动续租。
		m.adoptOwner(owner)
		m.replaceOwner(domain, owner)
		m.clearDegraded(domain)
	}
	return firstErr
}

// Degraded 返回加载失败的域及其错误信息（脱敏只读投影）。
func (m *Manager) Degraded() map[string]string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]string, len(m.degraded))
	for domain, err := range m.degraded {
		out[domain] = err.Error()
	}
	return out
}

func (m *Manager) replaceOwner(domain string, owner *state.WriterOwner) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.owners[domain] = owner
}

// adoptOwner 把新装载/新创建的 owner 纳入管理器的时钟。注意：加载路径只应用时钟，
// 不重写持久化的租约 TTL 与 leaseExpiresAt——重启加载过期租约必须 fail-closed，
// 绝不因重应用 TTL 或时钟而隐式续租。
func (m *Manager) adoptOwner(owner *state.WriterOwner) {
	owner.SetNow(m.Now())
}

func (m *Manager) resetOwner(domain string) {
	owner := state.NewWriterOwner(domain)
	owner.SetLeaseTTL(m.LeaseTTL())
	m.adoptOwner(owner)
	m.replaceOwner(domain, owner)
}

func (m *Manager) setDegraded(domain string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		delete(m.degraded, domain)
		return
	}
	m.degraded[domain] = err
}

func (m *Manager) clearDegraded(domain string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.degraded, domain)
}

// DomainStatus 是单个域 owner 的只读投影。CanWrite 与 Manager.CanWrite 一致
// （含停止证明、写权租约与 owner 持久化 gate）；StopProof 是该域停止证明校验状态
// （permissive 表示未安装提供者）。LeaseExpired 反映 owner 写权租约是否已过期
// （fail-closed 观察点）。ProcessLock 是跨进程排他锁提供者标签
// （permissive|file|custom），不含路径。Persisted 表示 owner 状态已可靠落盘
// （owner/data 原子切换的耐久性观察点）。
type DomainStatus struct {
	Domain           string            `json:"domain"`
	State            state.WriterState `json:"state"`
	Owner            string            `json:"owner"`
	Generation       uint64            `json:"generation"`
	SnapshotID       string            `json:"snapshot_id"`
	OldStopped       bool              `json:"old_stopped"`
	SnapshotDone     bool              `json:"snapshot_done"`
	FlagEnabled      bool              `json:"flag_enabled"`
	CanWrite         bool              `json:"can_write"`
	StopProof        StopProofStatus   `json:"stop_proof"`
	ProcessLock      string            `json:"process_lock,omitempty"`
	RollbackDeadline time.Time         `json:"rollback_deadline,omitempty"`
	LeaseTTLSeconds  int64             `json:"lease_ttl_seconds,omitempty"`
	LeaseExpiresAt   time.Time         `json:"lease_expires_at,omitempty"`
	LeaseExpired     bool              `json:"lease_expired,omitempty"`
	Persisted        bool              `json:"persisted"`
	Degraded         string            `json:"degraded,omitempty"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// Report 是全部控制面域的只读状态报告。
type Report struct {
	Dir     string         `json:"dir"`
	Domains []DomainStatus `json:"domains"`
}

// DomainStatus 返回单个域的只读投影；未知域返回零值。
func (m *Manager) DomainStatus(domain string) DomainStatus {
	m.mu.RLock()
	owner := m.owners[domain]
	degraded := m.degraded[domain]
	flag := m.flags != nil && m.flags.DomainEnabled(domain)
	rollbackWindow := m.rollbackWindow
	m.mu.RUnlock()
	if owner == nil {
		return DomainStatus{Domain: domain}
	}
	return domainStatus(owner, flag, degraded, rollbackWindow, m.stopProofLabel(domain), m.processLockLabel(), m.CanWrite(domain))
}

// Status 返回全部控制面域的只读报告。
func (m *Manager) Status() Report {
	m.mu.RLock()
	report := Report{Dir: m.dir}
	entries := make([]domainStatusInput, 0, len(m.owners))
	for _, domain := range m.domainsLocked() {
		entries = append(entries, domainStatusInput{
			owner:          m.owners[domain],
			flag:           m.flags != nil && m.flags.DomainEnabled(domain),
			degraded:       m.degraded[domain],
			rollbackWindow: m.rollbackWindow,
		})
	}
	m.mu.RUnlock()
	for _, entry := range entries {
		domain := entry.owner.Domain()
		report.Domains = append(report.Domains,
			domainStatus(entry.owner, entry.flag, entry.degraded, entry.rollbackWindow,
				m.stopProofLabel(domain), m.processLockLabel(), m.CanWrite(domain)))
	}
	return report
}

type domainStatusInput struct {
	owner          *state.WriterOwner
	flag           bool
	degraded       error
	rollbackWindow time.Duration
}

func domainStatus(owner *state.WriterOwner, flag bool, degraded error, rollbackWindow time.Duration, stopProof StopProofStatus, processLock string, canWrite bool) DomainStatus {
	st := owner.Status()
	ds := DomainStatus{
		Domain:          st.Domain,
		State:           st.State,
		Owner:           st.Owner,
		Generation:      st.Generation,
		SnapshotID:      st.SnapshotID,
		OldStopped:      st.OldStopped,
		SnapshotDone:    st.SnapshotDone,
		FlagEnabled:     flag,
		StopProof:       stopProof,
		ProcessLock:     processLock,
		CanWrite:        canWrite,
		LeaseTTLSeconds: st.LeaseTTLSeconds,
		LeaseExpiresAt:  st.LeaseExpiresAt,
		LeaseExpired:    st.LeaseExpired,
		Persisted:       st.Persisted,
		UpdatedAt:       st.UpdatedAt,
	}
	if ds.State == state.StateActive && rollbackWindow > 0 {
		ds.RollbackDeadline = st.UpdatedAt.Add(rollbackWindow)
	}
	if degraded != nil {
		ds.Degraded = degraded.Error()
	}
	return ds
}

// processLockLabel 返回跨进程锁提供者的只读标签：permissive（未安装）、file
// （*FileProcessLock）、custom（自定义实现）。不含路径，供控制面状态投影。
func (m *Manager) processLockLabel() string {
	provider := m.ProcessLock()
	if provider == nil {
		return "permissive"
	}
	if _, ok := provider.(*FileProcessLock); ok {
		return "file"
	}
	return "custom"
}

// Controller 是内部/运维控制器，驱动单域 owner 状态机。它不是面向普通用户的
// API；组合根持有它执行切换协议与测试 harness。每次动作发出脱敏审计事件。
type Controller struct {
	mgr   *Manager
	audit AuditFunc
	now   func() time.Time
}

// NewController 构造控制器。audit 可为 nil（不审计）。
func NewController(mgr *Manager, audit AuditFunc) *Controller {
	return &Controller{
		mgr:   mgr,
		audit: audit,
		now:   time.Now,
	}
}

// Manager 返回控制器持有的 owner 管理器。
func (c *Controller) Manager() *Manager {
	if c == nil {
		return nil
	}
	return c.mgr
}

func (c *Controller) owner(domain string) (*state.WriterOwner, error) {
	if c == nil || c.mgr == nil {
		return nil, errors.New("control: nil Controller")
	}
	owner := c.mgr.Owner(domain)
	if owner == nil {
		return nil, fmt.Errorf("control: unknown domain %q", domain)
	}
	return owner, nil
}

// Drain 停止该域旧 writer 并确认 bounded drain 完成（前置：inactive）。
func (c *Controller) Drain(domain, actor string) error {
	owner, err := c.owner(domain)
	if err != nil {
		return err
	}
	err = owner.Drain()
	c.auditEvent(domain, "drain", actor, owner, err)
	return err
}

// MarkSnapshot 记录该域写前快照完成并推进 generation（前置：draining）。
func (c *Controller) MarkSnapshot(domain, snapshotID, actor string) error {
	owner, err := c.owner(domain)
	if err != nil {
		return err
	}
	err = owner.MarkSnapshot(snapshotID)
	c.auditEvent(domain, "mark_snapshot", actor, owner, err)
	return err
}

// Activate 启用该域 Go writer 状态（前置：draining + oldStopped + snapshotDone）。
// 注意：owner 状态为 active+go 后，仍需该域 flag 开启，CanWrite 才为真。
func (c *Controller) Activate(domain, actor string) error {
	owner, err := c.owner(domain)
	if err != nil {
		return err
	}
	err = owner.Activate()
	c.auditEvent(domain, "activate", actor, owner, err)
	return err
}

// Rollback 禁用该域 Go writer 并进入 rollback 状态（前置：draining/active）。
func (c *Controller) Rollback(domain, actor string) error {
	owner, err := c.owner(domain)
	if err != nil {
		return err
	}
	err = owner.Rollback()
	c.auditEvent(domain, "rollback", actor, owner, err)
	return err
}

// Reset 在回滚窗口结束后把该域重置为 inactive，允许重新切换；generation 不倒退。
func (c *Controller) Reset(domain, actor string) error {
	owner, err := c.owner(domain)
	if err != nil {
		return err
	}
	err = owner.Reset()
	c.auditEvent(domain, "reset", actor, owner, err)
	return err
}

// RenewLease 显式续期该域 active+go 写权租约（内部/运维 API，不面向普通用户）。
// 只更新 owner lease 并发出脱敏审计，不推进任何数据域 generation，也不移动状态机
// updatedAt/回滚窗口。非 active+go 返回错误；重启加载的过期租约必须经它显式续期，
// 绝无自动续租路径。
func (c *Controller) RenewLease(domain, actor string) error {
	owner, err := c.owner(domain)
	if err != nil {
		return err
	}
	err = owner.RenewLease()
	c.auditEvent(domain, "renew_lease", actor, owner, err)
	return err
}

// Save 持久化该域 owner 状态。
func (c *Controller) Save(domain string) error {
	if c == nil || c.mgr == nil {
		return errors.New("control: nil Controller")
	}
	return c.mgr.Save(domain)
}

// Switch 执行完整切换协议：Drain → MarkSnapshot → Activate。任何一步失败立即
// 返回，状态停在已推进到的那一步（fail-closed，不会进入双写状态）。
//
// 注意：Switch 只推进内存状态。owner/data 原子切换要求运维在 Switch 成功后显式
// 调用 Save 持久化 active+go 快照，CanWrite/WithWrite 才允许数据写入；未 Save 的
// active+go 一律拒写（见 state.WriterOwner.persisted）。
func (c *Controller) Switch(domain, snapshotID, actor string) error {
	if err := c.Drain(domain, actor); err != nil {
		return err
	}
	if err := c.MarkSnapshot(domain, snapshotID, actor); err != nil {
		return err
	}
	return c.Activate(domain, actor)
}

func (c *Controller) auditEvent(domain, action, actor string, owner *state.WriterOwner, err error) {
	if c == nil || c.audit == nil {
		return
	}
	st := owner.Status()
	ev := AuditEvent{
		Event:          "control_owner_audit",
		Domain:         domain,
		Action:         action,
		Actor:          actor,
		State:          st.State,
		Owner:          st.Owner,
		Generation:     st.Generation,
		SnapshotID:     st.SnapshotID,
		LeaseExpiresAt: st.LeaseExpiresAt,
		Timestamp:      c.now().UTC(),
	}
	if st.State == state.StateActive && c.mgr.RollbackWindow() > 0 {
		ev.RollbackDeadline = st.UpdatedAt.Add(c.mgr.RollbackWindow())
	}
	if err != nil {
		ev.Result = "error"
		ev.Error = err.Error()
	} else {
		ev.Result = "ok"
	}
	c.audit(ev)
}
