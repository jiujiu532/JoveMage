// Package state 提供 Phase B 的持久化/恢复公共底座：版本化快照 Envelope 与
// 单 writer owner 状态机。
//
// Envelope 用于 snapshot 制品，不用于 live 数据文件 —— live 文件由
// internal/jsonio 直接写裸 payload。WriterOwner 描述一个数据域在迁移期的
// writer 归属：inactive → draining → active → rollback，切换 fail-closed，
// 只有 active + go 才能写。
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// SchemaVersion 是当前快照 envelope 的 schema 版本。
const SchemaVersion = 1

// 迁移期 writer 身份常量。
const (
	OwnerPython = "python"
	OwnerGo     = "go"
)

// WriterState 是单个数据域的 writer owner 状态机。
type WriterState string

const (
	StateInactive WriterState = "inactive"
	StateDraining WriterState = "draining"
	StateActive   WriterState = "active"
	StateRollback WriterState = "rollback"
)

// Envelope 是版本化快照包装：payload 是业务数据，checksum 是对 payload 的
// canonical 紧凑 JSON 的 SHA-256 hex 摘要，Verify 重新计算并比对。
// 数字字段经 json.Number/UseNumber 保留 JSON 数字字面量，>2^53 大整数在
// jsonio round-trip 后不丢精度；checksum 基于进程内 payload 的 encoding/json
// 编码（map 键排序、json.Number 按字面量），同一表示下摘要稳定。跨 Go 类型
// 表示（int 与 float64 等）的编码可能不同，但经 jsonio 读写 round-trip 的
// payload 保持一致，因此 Verify 对持久化后的 Envelope 恒成立。
type Envelope struct {
	SchemaVersion int            `json:"schema_version"`
	Generation    uint64         `json:"generation"`
	UpdatedAt     string         `json:"updated_at"`
	Checksum      string         `json:"checksum"`
	Owner         string         `json:"owner"`
	SnapshotID    string         `json:"snapshot_id"`
	Payload       map[string]any `json:"payload"`
}

// NewEnvelope 构造 Envelope 并计算 payload checksum。payload 会做深拷贝，
// 调用方后续修改原 map 不影响快照。
func NewEnvelope(owner, snapshotID string, generation uint64, payload map[string]any) (*Envelope, error) {
	owner = strings.TrimSpace(owner)
	snapshotID = strings.TrimSpace(snapshotID)
	if owner == "" {
		return nil, errors.New("state: envelope owner is required")
	}
	if snapshotID == "" {
		return nil, errors.New("state: envelope snapshot_id is required")
	}
	env := &Envelope{
		SchemaVersion: SchemaVersion,
		Generation:    generation,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		Owner:         owner,
		SnapshotID:    snapshotID,
		Payload:       clonePayload(payload),
	}
	sum, err := jsonio.Checksum(env.Payload)
	if err != nil {
		return nil, fmt.Errorf("state: envelope checksum: %w", err)
	}
	env.Checksum = sum
	return env, nil
}

// Verify 校验 schema 版本、必需字段与 payload checksum。
func (e *Envelope) Verify() error {
	if e == nil {
		return errors.New("state: nil envelope")
	}
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("state: unsupported envelope schema_version %d", e.SchemaVersion)
	}
	if strings.TrimSpace(e.Owner) == "" {
		return errors.New("state: envelope owner is empty")
	}
	if strings.TrimSpace(e.SnapshotID) == "" {
		return errors.New("state: envelope snapshot_id is empty")
	}
	sum, err := jsonio.Checksum(e.Payload)
	if err != nil {
		return fmt.Errorf("state: envelope checksum recompute: %w", err)
	}
	if sum != e.Checksum {
		return fmt.Errorf("state: envelope checksum mismatch for snapshot %q", e.SnapshotID)
	}
	return nil
}

// Clone 返回深拷贝的 Envelope，payload 独立。
func (e *Envelope) Clone() *Envelope {
	if e == nil {
		return nil
	}
	out := *e
	out.Payload = clonePayload(e.Payload)
	return &out
}

func clonePayload(payload map[string]any) map[string]any {
	if payload == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		out := make(map[string]any, len(payload))
		for key, value := range payload {
			out[key] = value
		}
		return out
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

// WriterOwner 是单个数据域的单 writer owner。状态机固定为：
//
//	inactive --Drain--> draining --MarkSnapshot--> draining --Activate--> active
//	          |                                  |                          |
//	          +----------------------------------+---Rollback---> rollback --Reset--> inactive
//
// Activate 是 fail-closed 的：旧 writer 未停止（未 Drain）或快照未完成
// （未 MarkSnapshot）时拒绝切换，状态保持不变。CanWrite 只在 active + go 且
// 写权租约未过期时为真（C6.1）。
//
// 写权租约（lease）是 active+go 的运行时所有权闸门：Activate 时建立
// （now + leaseTTL），RenewLease 显式续期。租约过期后 CanWrite/WithWrite 一律
// fail-closed，必须由运维通过 Controller.RenewLease 显式恢复，绝不在重启加载时
// 自动续租。leaseTTL<=0 表示不启用租约（state 层默认；control.Manager 在创建/
// 加载 owner 时按配置应用默认 TTL）。
type WriterOwner struct {
	mu           sync.Mutex
	domain       string
	state        WriterState
	owner        string
	oldStopped   bool
	snapshotDone bool
	snapshotID   string
	generation   uint64
	updatedAt    time.Time
	// leaseTTL 是 active+go 写权租约的有效时长；<=0 表示不启用租约。
	leaseTTL time.Duration
	// leaseExpiresAt 是租约的绝对过期时刻（UTC）。inactive/draining/rollback 下恒为
	// 零；active+go 下为最近一次 Activate/RenewLease 设置的 now+TTL。过期后写权
	// fail-closed，需显式 RenewLease 恢复。
	leaseExpiresAt time.Time
	// now 是可注入时钟（测试用）；nil 时用 time.Now。所有状态机时间戳与租约判断
	// 都经过它，使 fake-clock 测试能统一推进时间。
	now func() time.Time
	// persisted 表示当前 owner 状态是否已可靠落盘（Save 成功）。它是 owner/data
	// 原子切换的耐久性闸门：Activate 只把状态机推进到内存 active+go，数据写入必须
	// 等 Save 成功持久化 active+go 快照后才允许（CanWrite/CanWriteOwner/
	// WithWriteContext 均要求 persisted）。由此崩溃窗口被关闭——不可能出现"Go 已
	// 提交数据但 owner 快照仍允许错误 writer"的状态：若进程在 Save 前崩溃，owner
	// 文件仍是旧状态且没有任何 Go 数据写入；若 Save 后崩溃，重启从文件恢复
	// active+go，Go 是唯一 writer。LoadOwner（从磁盘加载）置为 true；内存
	// Activate/Restore 置为 false，必须显式 Save。
	persisted bool
}

// NewWriterOwner 创建 inactive 状态的 owner；迁移前归属 Python writer。
// 默认不启用写权租约（leaseTTL=0）；control.Manager 在创建/加载时按配置应用 TTL。
func NewWriterOwner(domain string) *WriterOwner {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		domain = "default"
	}
	o := &WriterOwner{
		domain: domain,
		state:  StateInactive,
		owner:  OwnerPython,
		now:    time.Now,
	}
	o.updatedAt = o.now().UTC()
	return o
}

func (o *WriterOwner) Domain() string {
	if o == nil {
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.domain
}

func (o *WriterOwner) State() WriterState {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.state
}

func (o *WriterOwner) Owner() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.owner
}

func (o *WriterOwner) Generation() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.generation
}

func (o *WriterOwner) SnapshotID() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.snapshotID
}

func (o *WriterOwner) UpdatedAt() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.updatedAt
}

// SetNow 注入时钟；now 为 nil 时恢复默认 time.Now。测试用它推进租约过期边界。
func (o *WriterOwner) SetNow(now func() time.Time) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if now == nil {
		now = time.Now
	}
	o.now = now
}

// SetLeaseTTL 设置该 owner 的写权租约有效时长。ttl<=0 表示不启用租约（写权不受
// 租约限制）。控制面在创建/加载 owner 时按配置应用；不影响已存在的 leaseExpiresAt
// （绝不借改 TTL 隐式续租）。
func (o *WriterOwner) SetLeaseTTL(ttl time.Duration) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ttl < 0 {
		ttl = 0
	}
	o.leaseTTL = ttl
}

// LeaseTTL 返回写权租约有效时长。
func (o *WriterOwner) LeaseTTL() time.Duration {
	if o == nil {
		return 0
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.leaseTTL
}

// LeaseExpiresAt 返回租约绝对过期时刻；未建立租约或非 active 状态为零值。
func (o *WriterOwner) LeaseExpiresAt() time.Time {
	if o == nil {
		return time.Time{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.leaseExpiresAt
}

// LeaseExpired 报告写权租约是否已过期（仅 active+go 且 leaseTTL>0 时有意义）。
// 边界语义：now 到达或超过 leaseExpiresAt 即视为过期（fail-closed）。
func (o *WriterOwner) LeaseExpired() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.leaseExpiredLocked(o.now())
}

// Persisted 报告当前 owner 状态是否已可靠落盘（Save 成功）。非 active 状态下
// persisted 无写权语义，但仍投影供控制面观察。重启加载（LoadOwner）恒为 true；
// 内存 Activate/Restore 后为 false，必须显式 Save 才允许数据写入。
func (o *WriterOwner) Persisted() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.persisted
}

// leaseExpiredLocked 报告租约是否已过期；调用方必须持有 o.mu。
func (o *WriterOwner) leaseExpiredLocked(now time.Time) bool {
	if o.leaseTTL <= 0 {
		return false
	}
	if o.leaseExpiresAt.IsZero() {
		return false
	}
	return !now.Before(o.leaseExpiresAt)
}

// Drain 停止旧 writer 并确认 bounded drain 完成。只能在 inactive 状态调用；
// 成功后 oldStopped=true，表示旧 writer 已确认停止，这是 Activate 的前置条件。
func (o *WriterOwner) Drain() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.state != StateInactive {
		return fmt.Errorf("state: %s drain requires inactive, current=%s", o.domain, o.state)
	}
	o.state = StateDraining
	o.oldStopped = true
	o.leaseExpiresAt = time.Time{} // 离开 inactive 时清除租约（仅 active 有意义）
	o.updatedAt = o.now().UTC()
	return nil
}

// MarkSnapshot 记录一次快照，推进 generation 作为该次切换的 fencing 标识。
// 只能在 draining 状态调用；快照完成后 Activate 才被允许。
func (o *WriterOwner) MarkSnapshot(snapshotID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.state != StateDraining {
		return fmt.Errorf("state: %s snapshot requires draining, current=%s", o.domain, o.state)
	}
	snapshotID = strings.TrimSpace(snapshotID)
	if snapshotID == "" {
		return errors.New("state: snapshot id is required")
	}
	o.snapshotID = snapshotID
	o.snapshotDone = true
	o.generation++
	o.updatedAt = o.now().UTC()
	return nil
}

// Activate 启用 go writer。fail-closed：旧 writer 未停止或快照未完成时拒绝，
// 状态保持不变。成功时若启用租约（leaseTTL>0）则建立写权租约（now+TTL）；
// 之后租约过期写权自动 fail-closed，需显式 RenewLease。
//
// Activate 只推进内存状态：persisted 被清为 false，数据写入必须等显式 Save
// 成功持久化 active+go 快照后才允许（见 persisted 字段注释）。
func (o *WriterOwner) Activate() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.state != StateDraining {
		return fmt.Errorf("state: %s activate requires draining, current=%s", o.domain, o.state)
	}
	if !o.oldStopped {
		return errors.New("state: fail-closed: old writer has not stopped")
	}
	if !o.snapshotDone {
		return errors.New("state: fail-closed: snapshot not completed")
	}
	o.state = StateActive
	o.owner = OwnerGo
	o.persisted = false // 内存激活不等于耐久：数据写入前必须 Save
	if o.leaseTTL > 0 {
		o.leaseExpiresAt = o.now().UTC().Add(o.leaseTTL)
	} else {
		o.leaseExpiresAt = time.Time{}
	}
	o.updatedAt = o.now().UTC()
	return nil
}

// CanWrite 报告 go writer 当前是否可写：只有 active + go、写权租约未过期且当前
// owner 状态已可靠落盘（persisted）时为真。persisted 要求确保 owner/data 原子
// 切换：内存 active+go 但未 Save 时禁止数据写入，杜绝"Go 已提交数据但 owner
// 快照仍允许错误 writer"的崩溃窗口。
func (o *WriterOwner) CanWrite() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.state == StateActive && o.owner == OwnerGo && !o.leaseExpiredLocked(o.now()) && o.persisted
}

// CanWriteOwner 报告指定身份是否可写，供测试/审计使用。
func (o *WriterOwner) CanWriteOwner(owner string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.state == StateActive && strings.TrimSpace(owner) == o.owner && !o.leaseExpiredLocked(o.now()) && o.persisted
}

// WriteDeniedError 表示写入被 owner 状态机拒绝（当前不是 active+go、写权租约过期，
// 或跨进程停止证明缺失/损坏/过期）。Reason 说明具体拒写原因，仅诊断用途，不改变
// typed envelope。
type WriteDeniedError struct {
	Domain string
	State  WriterState
	Owner  string
	// Reason 说明拒写原因（如 feature flag 关闭、owner 未激活、写权租约过期、停止证明
	// 缺失/过期/损坏）。
	Reason string
}

func (e *WriteDeniedError) Error() string {
	base := fmt.Sprintf("state: write denied for domain %q (state=%s owner=%s)", e.Domain, e.State, e.Owner)
	if e.Reason != "" {
		return base + ": " + e.Reason
	}
	return base
}

// WithWriteContext 在持有 owner 互斥锁的同一临界区内检查 active+go、写权租约与
// owner 状态已落盘（persisted），检查通过后执行 fn。fn 在锁内执行，因此并发
// Rollback/Drain 会等待 fn 返回；若已处于 rollback/draining/inactive、租约已过期
// 或状态尚未持久化，则返回 *WriteDeniedError 且不执行 fn。租约过期的 Reason 说明
// "owner lease expired"，未落盘的 Reason 说明 "owner state not persisted"，均与
// HTTP 503 write_not_enabled envelope 兼容。
// 注意：fn 内不得再调用本 owner 的加锁方法（如 CanWrite/Rollback/State），否则
// 会死锁；fn 只应执行需要 owner 门控的写入动作。
func (o *WriterOwner) WithWriteContext(ctx context.Context, fn func(context.Context) error) error {
	if o == nil {
		return errors.New("state: nil WriterOwner")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.state != StateActive || o.owner != OwnerGo {
		return &WriteDeniedError{Domain: o.domain, State: o.state, Owner: o.owner}
	}
	if o.leaseExpiredLocked(o.now()) {
		return &WriteDeniedError{Domain: o.domain, State: o.state, Owner: o.owner, Reason: "owner lease expired"}
	}
	if !o.persisted {
		return &WriteDeniedError{Domain: o.domain, State: o.state, Owner: o.owner, Reason: "owner state not persisted"}
	}
	return fn(ctx)
}

// WithWrite 是 WithWriteContext 的 context.Background() 便捷形式。
func (o *WriterOwner) WithWrite(fn func() error) error {
	return o.WithWriteContext(context.Background(), func(context.Context) error { return fn() })
}

// RenewLease 显式续期 active+go 写权租约。只更新 leaseExpiresAt，不改变
// state/owner/generation/snapshot，也不移动 updatedAt（回滚窗口与状态机时间不受
// 续期影响）。非 active+go 返回错误；leaseTTL<=0（未启用租约）时为空操作。
// 绝不在重启/加载路径自动调用：过期租约必须由运维显式续期才能恢复写权。
func (o *WriterOwner) RenewLease() error {
	if o == nil {
		return errors.New("state: nil WriterOwner cannot renew lease")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.state != StateActive || o.owner != OwnerGo {
		return fmt.Errorf("state: %s renew lease requires active+go, current=%s/%s", o.domain, o.state, o.owner)
	}
	if o.leaseTTL <= 0 {
		return nil
	}
	o.leaseExpiresAt = o.now().UTC().Add(o.leaseTTL)
	return nil
}

// saveWriteHook 是测试用的写入钩子：Save 在持有 owner 锁、即将把快照落盘前调用。
// 并发测试用它卡住 Save 的临界区，验证 Rollback/Activate 不会与落盘交错，从而
// 不会把"已回滚的 active+go"或"未激活的 draining"错误持久化。
var saveWriteHook = func() {}

// Rollback 禁用 go writer 并把域带回 rollback 状态；已有快照保持可读用于恢复。
func (o *WriterOwner) Rollback() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch o.state {
	case StateDraining, StateActive:
		o.state = StateRollback
		o.persisted = false            // 回滚后的状态必须重新 Save 才能作为下次切换基准确认
		o.leaseExpiresAt = time.Time{} // 离开 active 即清除租约
		o.updatedAt = o.now().UTC()
		return nil
	default:
		return fmt.Errorf("state: %s rollback requires draining or active, current=%s", o.domain, o.state)
	}
}

// Reset 在回滚窗口结束后把域重置为 inactive，允许重新切换；generation 不倒退。
func (o *WriterOwner) Reset() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.state != StateRollback {
		return fmt.Errorf("state: %s reset requires rollback, current=%s", o.domain, o.state)
	}
	o.state = StateInactive
	o.owner = OwnerPython
	o.oldStopped = false
	o.snapshotDone = false
	o.snapshotID = ""
	o.persisted = false // inactive 下无写权语义；下次激活仍需新的 Save
	o.leaseExpiresAt = time.Time{}
	o.updatedAt = o.now().UTC()
	return nil
}

// Validate 检查 owner 状态机不变量。
func (o *WriterOwner) Validate() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch o.state {
	case StateActive:
		if !o.oldStopped || !o.snapshotDone {
			return fmt.Errorf("state: %s active requires stopped+snapshot", o.domain)
		}
		if o.owner != OwnerGo {
			return fmt.Errorf("state: %s active owner must be go, got %q", o.domain, o.owner)
		}
	case StateDraining:
		if !o.oldStopped {
			return fmt.Errorf("state: %s draining requires old writer stopped", o.domain)
		}
	}
	return nil
}

// OwnerStatus 是 owner 的线程安全只读投影，用于观察与审计。
type OwnerStatus struct {
	Domain          string      `json:"domain"`
	State           WriterState `json:"state"`
	Owner           string      `json:"owner"`
	Generation      uint64      `json:"generation"`
	SnapshotID      string      `json:"snapshot_id"`
	OldStopped      bool        `json:"old_stopped"`
	SnapshotDone    bool        `json:"snapshot_done"`
	UpdatedAt       time.Time   `json:"updated_at"`
	LeaseTTLSeconds int64       `json:"lease_ttl_seconds,omitempty"`
	LeaseExpiresAt  time.Time   `json:"lease_expires_at,omitempty"`
	LeaseExpired    bool        `json:"lease_expired,omitempty"`
	Persisted       bool        `json:"persisted"`
}

// Status 返回 owner 的只读投影。
func (o *WriterOwner) Status() OwnerStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	return OwnerStatus{
		Domain:          o.domain,
		State:           o.state,
		Owner:           o.owner,
		Generation:      o.generation,
		SnapshotID:      o.snapshotID,
		OldStopped:      o.oldStopped,
		SnapshotDone:    o.snapshotDone,
		UpdatedAt:       o.updatedAt,
		LeaseTTLSeconds: int64(o.leaseTTL / time.Second),
		LeaseExpiresAt:  o.leaseExpiresAt,
		LeaseExpired:    o.leaseExpiredLocked(o.now()),
		Persisted:       o.persisted,
	}
}

// OwnerSnapshot 是 WriterOwner 的可持久化投影，用于进程重启后的恢复。
type OwnerSnapshot struct {
	SchemaVersion   int         `json:"schema_version"`
	Domain          string      `json:"domain"`
	State           WriterState `json:"state"`
	Owner           string      `json:"owner"`
	Generation      uint64      `json:"generation"`
	SnapshotID      string      `json:"snapshot_id"`
	OldStopped      bool        `json:"old_stopped"`
	SnapshotDone    bool        `json:"snapshot_done"`
	UpdatedAt       time.Time   `json:"updated_at"`
	LeaseTTLSeconds int64       `json:"lease_ttl_seconds,omitempty"`
	LeaseExpiresAt  time.Time   `json:"lease_expires_at,omitempty"`
}

// snapshotLocked 返回 owner 的可持久化投影；调用方必须持有 o.mu。
func (o *WriterOwner) snapshotLocked() OwnerSnapshot {
	return OwnerSnapshot{
		SchemaVersion:   SchemaVersion,
		Domain:          o.domain,
		State:           o.state,
		Owner:           o.owner,
		Generation:      o.generation,
		SnapshotID:      o.snapshotID,
		OldStopped:      o.oldStopped,
		SnapshotDone:    o.snapshotDone,
		UpdatedAt:       o.updatedAt,
		LeaseTTLSeconds: int64(o.leaseTTL / time.Second),
		LeaseExpiresAt:  o.leaseExpiresAt,
	}
}

// Snapshot 返回 owner 的可持久化投影。
func (o *WriterOwner) Snapshot() OwnerSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.snapshotLocked()
}

// Save 把 owner 状态原子持久化到 path（含 `.bak` 恢复副本）。
//
// 快照捕获、序列化与落盘都在持有 o.mu 的同一临界区内完成：并发 Rollback /
// Activate / Reset / WithWrite 会等待 Save 完成，反过来 Save 也绝不会把某个
// 仅短暂存在、随后已被回滚的状态（例如已经 Rollback 的 active+go，或尚未
// Activate 的 draining）持久化到磁盘。代价是落盘期间短暂持有 owner 锁；Save
// 是控制面低频操作，安全性优先于避免锁内小文件 I/O。
func (o *WriterOwner) Save(path string) error {
	if o == nil {
		return errors.New("state: nil WriterOwner cannot Save")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	snap := o.snapshotLocked()
	saveWriteHook() // 测试接缝：仍持有 owner 锁，避免与 Rollback/Activate 交错
	if err := jsonio.WriteJSON(context.Background(), path, snap, jsonio.WithBackup()); err != nil {
		return err
	}
	// 只有落盘成功才标记持久化：此后 active+go 的数据写入才被 CanWrite/
	// WithWriteContext 允许（owner/data 原子切换的耐久性证明）。
	o.persisted = true
	return nil
}

// Restore 从快照恢复 owner 状态。先严格校验状态不变量（ValidateOwnerSnapshot），
// 并拒绝 generation 回退（snap.Generation 必须 >= 当前 generation）；校验通过后
// 才整体替换当前状态。同 generation 只允许"完全一致的幂等恢复"——任何把状态/owner
// 在同一个 generation 内倒退（例如用 active 覆盖已 rollback 的 owner，或用
// inactive 覆盖 active）的恢复都 fail-closed，必须走新的 drain→snapshot→activate
// 或 reset 周期，防止不换 generation 就改写 writer 归属。
func (o *WriterOwner) Restore(snap OwnerSnapshot) error {
	if o == nil {
		return errors.New("state: nil WriterOwner cannot Restore")
	}
	if err := ValidateOwnerSnapshot(snap); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.domain != "" && o.domain != snap.Domain {
		return fmt.Errorf("state: restore domain mismatch: existing %q != snapshot %q rejected", o.domain, snap.Domain)
	}
	if snap.Generation < o.generation {
		return fmt.Errorf("state: %s generation rollback %d -> %d rejected", o.domain, o.generation, snap.Generation)
	}
	// 幂等恢复：同 generation 且语义一致（sameOwnerSemantics 为真）。这种恢复不改变
	// 任何可持久化字段，磁盘上的 owner 快照仍与内存一致，耐久性证明（persisted）
	// 继续有效；任何其它恢复都会让磁盘状态过期，必须重新 Save 才允许数据写入。
	idempotent := snap.Generation == o.generation && sameOwnerSemantics(snap, o.snapshotLocked())
	if !idempotent && snap.Generation == o.generation {
		return fmt.Errorf("state: %s same-generation restore %s/%s gen %d -> %s/%s gen %d rejected (fail-closed); reset or a new drain/snapshot cycle is required",
			o.domain, o.state, o.owner, o.generation, snap.State, snap.Owner, snap.Generation)
	}
	o.domain = snap.Domain
	o.state = snap.State
	o.owner = snap.Owner
	o.generation = snap.Generation
	o.snapshotID = snap.SnapshotID
	o.oldStopped = snap.OldStopped
	o.snapshotDone = snap.SnapshotDone
	o.updatedAt = snap.UpdatedAt
	o.leaseTTL = time.Duration(snap.LeaseTTLSeconds) * time.Second
	o.leaseExpiresAt = snap.LeaseExpiresAt
	if !idempotent {
		// 内存 Restore（非幂等）不构成耐久性证明：恢复后的状态必须显式 Save
		// 才允许数据写入。幂等恢复不改变任何可持久化字段，保留原有 persisted。
		o.persisted = false
	}
	return nil
}

// sameOwnerSemantics 比较两个 owner 快照的语义字段（忽略 UpdatedAt 与
// SchemaVersion），用于判断同 generation 恢复是否只是幂等恢复。
func sameOwnerSemantics(a, b OwnerSnapshot) bool {
	return a.State == b.State &&
		a.Owner == b.Owner &&
		a.Generation == b.Generation &&
		a.SnapshotID == b.SnapshotID &&
		a.OldStopped == b.OldStopped &&
		a.SnapshotDone == b.SnapshotDone
}

// LoadOwner 从 path 读取 owner 快照并恢复为新的 WriterOwner；坏状态 fail-closed，
// 不返回部分恢复的 owner。
func LoadOwner(path string) (*WriterOwner, error) {
	var snap OwnerSnapshot
	if _, err := jsonio.ReadJSON(path, &snap); err != nil {
		return nil, err
	}
	if err := ValidateOwnerSnapshot(snap); err != nil {
		return nil, err
	}
	owner := &WriterOwner{
		domain:         snap.Domain,
		state:          snap.State,
		owner:          snap.Owner,
		generation:     snap.Generation,
		snapshotID:     snap.SnapshotID,
		oldStopped:     snap.OldStopped,
		snapshotDone:   snap.SnapshotDone,
		updatedAt:      snap.UpdatedAt,
		leaseTTL:       time.Duration(snap.LeaseTTLSeconds) * time.Second,
		leaseExpiresAt: snap.LeaseExpiresAt,
		now:            time.Now,
		persisted:      true, // 从磁盘加载的状态已可靠落盘，构成耐久性证明
	}
	return owner, nil
}

// ValidateOwnerSnapshot 校验 owner 快照的状态不变量；非法状态返回错误，
// 供 Restore / LoadOwner 在应用前 fail-closed。除基本形状外，还拒绝不可达的
// owner/state 组合（draining+go、inactive+snapshot_done、active gen 0 等），
// 保证只有状态机实际可到达的配置能恢复。
func ValidateOwnerSnapshot(snap OwnerSnapshot) error {
	if snap.SchemaVersion != SchemaVersion {
		return fmt.Errorf("state: owner snapshot schema_version %d unsupported", snap.SchemaVersion)
	}
	if strings.TrimSpace(snap.Domain) == "" {
		return errors.New("state: owner snapshot domain is required")
	}
	if snap.Owner != OwnerPython && snap.Owner != OwnerGo {
		return fmt.Errorf("state: owner snapshot has unknown owner %q", snap.Owner)
	}
	// MarkSnapshot 同时置 snapshotDone 与 snapshotID，Reset 同时清两者；因此
	// snapshotDone 与 snapshot_id 必须保持一致。
	if snap.SnapshotDone && strings.TrimSpace(snap.SnapshotID) == "" {
		return errors.New("state: fail-closed: snapshot_done requires snapshot_id")
	}
	if !snap.SnapshotDone && strings.TrimSpace(snap.SnapshotID) != "" {
		return errors.New("state: fail-closed: snapshot_id set but snapshot_done false")
	}
	switch snap.State {
	case StateActive:
		if !snap.OldStopped || !snap.SnapshotDone {
			return errors.New("state: fail-closed: active snapshot requires stopped+snapshot")
		}
		if snap.Owner != OwnerGo {
			return fmt.Errorf("state: fail-closed: active snapshot owner must be go, got %q", snap.Owner)
		}
		if snap.Generation == 0 {
			return errors.New("state: fail-closed: active snapshot requires generation >= 1")
		}
		// 启用租约的 active owner 必须有已建立的 lease_expires_at（Activate/RenewLease
		// 设置）。已过期的租约是合法的 fail-closed 重启状态，不在此拒绝，也不自动续租。
		if snap.LeaseTTLSeconds > 0 && snap.LeaseExpiresAt.IsZero() {
			return errors.New("state: fail-closed: active snapshot with lease ttl requires lease_expires_at")
		}
	case StateDraining:
		if !snap.OldStopped {
			return errors.New("state: fail-closed: draining snapshot requires old writer stopped")
		}
		// Drain 不改变 owner（仍为 python）；draining+go 是状态机不可达组合。
		if snap.Owner != OwnerPython {
			return fmt.Errorf("state: fail-closed: draining snapshot owner must be python, got %q", snap.Owner)
		}
	case StateInactive:
		if snap.Owner != OwnerPython {
			return fmt.Errorf("state: inactive snapshot owner must be python, got %q", snap.Owner)
		}
		if snap.SnapshotDone {
			return errors.New("state: fail-closed: inactive snapshot must not be snapshot_done")
		}
	case StateRollback:
		// rollback 允许 owner 为 python（drain 中回滚）或 go（active 后回滚），
		// 但两条可达路径都要求旧 writer 已停止。
		if !snap.OldStopped {
			return errors.New("state: fail-closed: rollback snapshot requires old writer stopped")
		}
	default:
		return fmt.Errorf("state: unknown owner state %q", snap.State)
	}
	// 租约只在 active 状态有意义：Drain/Rollback/Reset 都会清除 lease_expires_at，
	// 因此非 active 快照携带非零过期时刻是不一致状态。
	if snap.State != StateActive && !snap.LeaseExpiresAt.IsZero() {
		return errors.New("state: fail-closed: non-active snapshot must not carry lease_expires_at")
	}
	return nil
}
