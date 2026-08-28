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
// C6.1 起，CanWrite/WithWrite 还受跨进程停止证明 gate 约束（见 stop_proof.go）：
// 安装了 StopProof 提供者时，owner 必须 active+go、该域 flag 开启、且存在有效未
// 过期的停止证明（Python 已为该域停机），三者缺一即拒写。nil StopProof 提供者表示
// permissive（跳过停止证明检查），仅测试/兼容路径使用；生产组合根必须安装
// FileStopProof。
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
}

// DefaultRollbackWindow 是激活后默认回滚窗口长度。
const DefaultRollbackWindow = 24 * time.Hour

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
	// stopProof 是跨进程停止证明提供者；nil 表示 permissive（跳过停止证明检查，
	// 仅测试/兼容路径）。生产组合根必须通过 SetStopProof 安装 FileStopProof。
	stopProof StopProof
}

// NewManager 按 domains 创建每域默认 inactive/python owner。flags 可为 nil
// （所有域 flag 关闭，保持只读）。
func NewManager(domains []string, flags FlagProvider) *Manager {
	m := &Manager{
		owners:         map[string]*state.WriterOwner{},
		flags:          flags,
		rollbackWindow: DefaultRollbackWindow,
		degraded:       map[string]error{},
	}
	for _, domain := range domains {
		domain = strings.TrimSpace(domain)
		if domain == "" {
			continue
		}
		if _, exists := m.owners[domain]; !exists {
			m.owners[domain] = state.NewWriterOwner(domain)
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

// CanWrite 是 C1~C5 写 handler 的统一写入 gate：owner 必须 active+go、该域 flag
// 开启，且（安装了停止证明提供者时）该域存在有效未过期的跨进程停止证明。任一条件
// 不满足即拒写，保持默认只读。nil StopProof 提供者 permissive（跳过停止证明检查）。
func (m *Manager) CanWrite(domain string) bool {
	return m.writeGateReason(domain) == ""
}

// writeGateReason 返回阻止写入的原因；空串表示 gate 全部通过（flag + stop proof +
// owner active+go）。按序检查 flag、停止证明、owner；owner 状态快照非权威，权威
// 检查在 state.WriterOwner.WithWriteContext 内原子完成。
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

// WithWrite 在 owner 锁内执行 fn，但仅当该域 flag 开启、owner 为 active+go 且停止
// 证明有效时执行。未满足条件时返回 *state.WriteDeniedError（Reason 说明具体原因）
// 且不执行 fn；这是 C1~C5 写入口的公共 owner gate。flag 与停止证明检查在 owner 锁
// 外（均为低频配置/文件级检查），owner 状态检查由 state.WriterOwner.WithWriteContext
// 在锁内原子完成。
func (m *Manager) WithWrite(domain string, ctx context.Context, fn func(context.Context) error) error {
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
	if reason := m.writeGateReason(domain); reason != "" {
		st := owner.Status()
		return &state.WriteDeniedError{Domain: domain, State: st.State, Owner: st.Owner, Reason: reason}
	}
	return owner.WithWriteContext(ctx, fn)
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

func (m *Manager) resetOwner(domain string) {
	m.replaceOwner(domain, state.NewWriterOwner(domain))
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
// （含停止证明 gate）；StopProof 是该域停止证明校验状态（permissive 表示未安装
// 提供者）。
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
	RollbackDeadline time.Time         `json:"rollback_deadline,omitempty"`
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
	return domainStatus(owner, flag, degraded, rollbackWindow, m.stopProofLabel(domain), m.CanWrite(domain))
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
				m.stopProofLabel(domain), m.CanWrite(domain)))
	}
	return report
}

type domainStatusInput struct {
	owner          *state.WriterOwner
	flag           bool
	degraded       error
	rollbackWindow time.Duration
}

func domainStatus(owner *state.WriterOwner, flag bool, degraded error, rollbackWindow time.Duration, stopProof StopProofStatus, canWrite bool) DomainStatus {
	st := owner.Status()
	ds := DomainStatus{
		Domain:       st.Domain,
		State:        st.State,
		Owner:        st.Owner,
		Generation:   st.Generation,
		SnapshotID:   st.SnapshotID,
		OldStopped:   st.OldStopped,
		SnapshotDone: st.SnapshotDone,
		FlagEnabled:  flag,
		StopProof:    stopProof,
		CanWrite:     canWrite,
		UpdatedAt:    st.UpdatedAt,
	}
	if ds.State == state.StateActive && rollbackWindow > 0 {
		ds.RollbackDeadline = st.UpdatedAt.Add(rollbackWindow)
	}
	if degraded != nil {
		ds.Degraded = degraded.Error()
	}
	return ds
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

// Save 持久化该域 owner 状态。
func (c *Controller) Save(domain string) error {
	if c == nil || c.mgr == nil {
		return errors.New("control: nil Controller")
	}
	return c.mgr.Save(domain)
}

// Switch 执行完整切换协议：Drain → MarkSnapshot → Activate。任何一步失败立即
// 返回，状态停在已推进到的那一步（fail-closed，不会进入双写状态）。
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
		Event:      "control_owner_audit",
		Domain:     domain,
		Action:     action,
		Actor:      actor,
		State:      st.State,
		Owner:      st.Owner,
		Generation: st.Generation,
		SnapshotID: st.SnapshotID,
		Timestamp:  c.now().UTC(),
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
