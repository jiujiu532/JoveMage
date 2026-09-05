// Package usage 实现 Phase C5c Usage 的 owner-gated channel_usage.json 写域
// （UsageDomain）。
//
// 本切片接管 channel_usage.json 的受控管理写：Append（追加一条归一化流水，
// 物理全量原子重写 + cap 50000）、RunRetention（先对过期明细做日聚合落库，
// 再删除过期明细，聚合行永久保留）、Query（严格读已提交视图）。
//   - Python 仍是生产渠道结算/attempt runner 的 type=call 写入 owner；本域只提供
//     owner-gated 管理写边界，flag 默认关闭、跨进程 fencing 未证明前不指向 live
//     data/ 路径。
//   - 唯一 transaction mutex 串行全部写；每次写先 strict reload 最新 channel_usage.json
//     （主文件坏走 `.bak`；主备都不存在才初始化为空；任一存在但主备均不可解码时
//     fail-closed，禁止用空列表覆盖损坏数据）。
//   - 顶层 Append/RunRetention 仅一次进入 control.Manager.WithWrite(control.DomainUsage,
//     ...)（单次 owner permit）。调用方（HTTP handler）不得再用 WithWrite 包裹本域，
//     否则 WriterOwner 非可重入 mutex 会自死锁。
//   - 锁序固定为 owner.mu → UsageDomain.mu。
//
// 安全约束：
//   - 追加条目先经 usage.Normalize 脱敏（note/extra/cost 中 token/cookie/Bearer/
//     base64/secret key 在 Normalize 时已 redact/sanitize）。
//   - idempotency record 只保存 actor、canonical fingerprint、脱敏后的条目 map 与
//     scalar public result，不保存 raw 请求体、绝对路径或 credential。
//   - 真正 no-op（Append 命中已存在 id、retention 无过期明细/无新聚合）不写盘、
//     不推进 generation、不创建 idempotency record。
//   - 主文件替换成功但 `.bak` 失败是 durable committed-degraded：以 primary
//     read-back 为准推进 generation 并标记 degraded，不得错误恢复旧快照覆盖已提交
//     primary。其它写/read-back/checksum 失败用写前快照恢复；恢复失败后本域
//     fail-closed，后续写全部拒绝。
package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// UsageCapLimit 是 channel_usage.json 的上限，与 Python JSONStorageBackend
	// cap_channel_usage_items 的 50000 一致；聚合行永不被挤掉。
	UsageCapLimit = 50000
	// DefaultRetentionDays 是 retention 未指定时的默认保留天数，与 Python
	// DEFAULT_CHANNEL_USAGE_RETENTION_DAYS 一致。
	DefaultRetentionDays = 30
	// MaxRetentionDays 是 retention_days 的上限，避免误配置导致一次性删除过多明细。
	MaxRetentionDays = 3650

	// usageIdemMaxRecords 是 usage 域 idempotency 记录的 FIFO 上界。
	usageIdemMaxRecords = 256
	// usageRestoreTimeout 保证请求取消后仍有一个有界窗口恢复已经被替换的主文件。
	usageRestoreTimeout = 5 * time.Second

	// dailyAggregatePrefix 是 Python 日聚合行 trace_id 的前缀（稳定幂等键）。
	dailyAggregatePrefix = "daily-agg:"
)

// WriteMeta 是 usage 域写请求的控制元信息（不写入 channel_usage.json）。
type WriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// Actor 标识发起写操作的调用方。
type Actor struct {
	ID        string
	RequestID string
	TraceID   string
}

// AuditEvent 是一次已提交 Usage mutation 的脱敏审计投影。Fingerprint 与 SnapshotID
// 均为 checksum，不含 raw entry、绝对路径、请求体或 credential。
type AuditEvent struct {
	Domain             string
	Action             string
	Actor              string
	Fingerprint        string
	Count              int
	Generation         uint64
	CurrentGeneration  uint64
	PreviousGeneration uint64
	SnapshotID         string
	RequestID          string
	TraceID            string
	Degraded           bool
	Result             string
}

// AuditFunc 是可选的审计回调；nil 时不发送事件。
type AuditFunc func(AuditEvent)

// AppendResult 是一次 usage append 的结果投影。Generation 是本次/原提交的域
// generation，CurrentGeneration 是响应时域的当前 generation。
type AppendResult struct {
	Item               map[string]any `json:"item"`
	Generation         uint64         `json:"generation"`
	CurrentGeneration  uint64         `json:"current_generation"`
	PreviousGeneration uint64         `json:"previous_generation"`
	Idempotent         bool           `json:"idempotent"`
	Degraded           bool           `json:"degraded"`
	SnapshotID         string         `json:"snapshot_id,omitempty"`
}

// RetentionResult 是一次 usage retention 的结果投影。
type RetentionResult struct {
	RetentionDays        int     `json:"retention_days"`
	CutoffTS             float64 `json:"cutoff_ts"`
	DaysProcessed        int     `json:"days_processed"`
	AggregateRowsWritten int     `json:"aggregate_rows_written"`
	Deleted              int     `json:"deleted"`
	Generation           uint64  `json:"generation"`
	CurrentGeneration    uint64  `json:"current_generation"`
	PreviousGeneration   uint64  `json:"previous_generation"`
	Idempotent           bool    `json:"idempotent"`
	Degraded             bool    `json:"degraded"`
	SnapshotID           string  `json:"snapshot_id,omitempty"`
}

// UsageRepository 是 C5c 组合根对 HTTP 暴露的 usage 管理写端口。Append/RunRetention
// 已在内部应用 DomainUsage owner gate（单次 permit）；handler 不应再包裹
// control.Manager.WithWrite。Query 是严格读已提交视图（不做 owner gate）。
type UsageRepository interface {
	Generation() uint64
	Append(context.Context, Entry, WriteMeta, Actor) (AppendResult, error)
	RunRetention(context.Context, int, WriteMeta, Actor) (RetentionResult, error)
	Query(context.Context, storage.UsageQuery) ([]map[string]any, error)
}

// UsageGenerationConflictError 表示 expected_generation 与当前 generation 不匹配。
type UsageGenerationConflictError struct {
	Domain   string
	Expected uint64
	Current  uint64
}

func (e *UsageGenerationConflictError) Error() string {
	return fmt.Sprintf("usage generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// UsageIdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type UsageIdempotencyConflictError struct {
	Key string
}

func (e *UsageIdempotencyConflictError) Error() string {
	return fmt.Sprintf("usage idempotency conflict: key %q was already used with a different request", e.Key)
}

// UsageValidationError 表示业务校验失败（对应 Python 400）。
type UsageValidationError struct {
	Message string
}

func (e *UsageValidationError) Error() string { return e.Message }

// UsageUnavailableError 表示 usage 域仓库 fail-closed（恢复失败/数据损坏），后续写
// 全部拒绝，直到恢复。
type UsageUnavailableError struct {
	Err error
}

func (e *UsageUnavailableError) Error() string {
	return fmt.Sprintf("usage unavailable: %v", e.Err)
}

func (e *UsageUnavailableError) Unwrap() error { return e.Err }

// UsageWriteNotEnabledError 表示 usage 域未装配 owner gate（control 为 nil），写入不启用。
type UsageWriteNotEnabledError struct{}

func (e *UsageWriteNotEnabledError) Error() string {
	return "usage write not enabled: control plane not configured"
}

// usageIdemRecord 记录 usage 域 idempotency_key 的绑定信息。只保存脱敏/标量 public
// result（脱敏后的 Item 或 retention 标量、generation、degraded、SnapshotID），
// 绝不保存 raw 请求体、绝对路径或 credential。
type usageIdemRecord struct {
	Actor                string
	Fingerprint          string
	Op                   string // "append_usage"|"retention_usage"
	Item                 map[string]any
	RetentionDays        int
	CutoffTS             float64
	DaysProcessed        int
	AggregateRowsWritten int
	Deleted              int
	Generation           uint64
	PreviousGeneration   uint64
	Degraded             bool
	SnapshotID           string
}

// UsageDomain 是 channel_usage.json 域写的共享事务状态。组合根创建一个实例并注入
// 唯一 control.Manager（DomainUsage owner）；写先经本域 mutex 串行，成功后一次推进
// 共享 generation。
type UsageDomain struct {
	control *control.Manager
	path    string

	// writeFn 是 channel_usage.json 的低层原子写边界；nil 时使用 writeUsageAtomic
	// （primary + `.bak`）。测试通过它注入写故障（BackupError / read-back /
	// checksum 校验路径）。
	writeFn func(ctx context.Context, path string, items []map[string]any) error

	mu             sync.Mutex
	gen            uint64
	idem           map[string]usageIdemRecord
	idemOrder      []string
	unavailableErr error
	fence          *usageFenceMarker
	// audit 是可选审计回调；nil 时不发事件。回调在锁外同步调用，必须快速返回，
	// 且不得再次调用本域任何方法（否则会自死锁或重入）。
	audit AuditFunc
}

// NewUsageDomain 构造 usage 事务域。path 是 channel_usage.json 的实际路径（与只读
// reader 同源）；ctrl 为 nil 时所有写 fail-closed（不创建目录、不猜测路径）。
func NewUsageDomain(ctrl *control.Manager, path string) *UsageDomain {
	domain := &UsageDomain{
		control: ctrl,
		path:    strings.TrimSpace(path),
		idem:    map[string]usageIdemRecord{},
	}
	marker, err := loadUsageFence(domain.path)
	if err == nil {
		marker, err = recoverUsageFence(domain.path, marker)
	}
	if err != nil {
		domain.unavailableErr = err
	} else if marker != nil {
		sum, exists, e := usageFenceChecksum(domain.path)
		if e != nil || !exists || sum != marker.Checksum {
			domain.unavailableErr = errors.New("usage: generation checksum mismatch")
		} else {
			domain.fence, domain.gen = marker, marker.Generation
		}
	}
	return domain
}

// SetAuditFunc 绑定可选审计回调。每个已提交的 mutation（非 no-op、非 replay）恰好
// 触发一次回调，事件只含脱敏标量。回调在锁外同步调用，必须快速返回且不得再次
// 调用本域任何方法。nil 可取消审计。
func (d *UsageDomain) SetAuditFunc(fn AuditFunc) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.audit = fn
	d.mu.Unlock()
}

// emitAudit 在锁外调用可选审计回调；ev 为 nil（no-op/replay/失败路径）时不发送。
func (d *UsageDomain) emitAudit(ev *AuditEvent) {
	if d == nil || ev == nil {
		return
	}
	d.mu.Lock()
	fn := d.audit
	current := d.gen
	d.mu.Unlock()
	if fn != nil {
		emitted := *ev
		emitted.CurrentGeneration = current
		fn(emitted)
	}
}

// Generation 返回当前 usage 域 generation（供错误响应与展示）。nil 返回 0。
func (d *UsageDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// Append 是 POST /api/usage/append 的域入口：追加一条归一化 usage 流水，物理全量
// 原子重写 channel_usage.json。内部应用 DomainUsage owner gate（单次 permit）。
// 非法条目（缺必填字段 / action / result）即使 owner 未激活也返回 400。
// 目标 id 已存在于文件中时是纯 no-op（不写盘、不推进 generation、不占用
// idempotency key）。
func (d *UsageDomain) Append(ctx context.Context, raw Entry, meta WriteMeta, actor Actor) (AppendResult, error) {
	if d == nil {
		return AppendResult{}, &UsageWriteNotEnabledError{}
	}
	if err := ctx.Err(); err != nil {
		return AppendResult{}, err
	}
	normalized, ok := Normalize(raw, time.Now().UTC().Unix())
	if !ok {
		return AppendResult{}, &UsageValidationError{
			Message: "usage entry 缺少必填字段（trace_id/channel/account_id）或 action/result 非法",
		}
	}
	if d.control == nil {
		return AppendResult{}, &UsageWriteNotEnabledError{}
	}
	var result AppendResult
	var auditEv *AuditEvent
	gateErr := d.control.WithWrite(control.DomainUsage, ctx, func(ctx context.Context) error {
		var innerErr error
		result, auditEv, innerErr = d.appendLocked(ctx, normalized, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		return AppendResult{}, gateErr
	}
	d.emitAudit(auditEv)
	return result, nil
}

// appendLocked 执行追加语义。调用方必须已持有 owner gate；本方法内取 d.mu。
func (d *UsageDomain) appendLocked(ctx context.Context, entry Entry, meta WriteMeta, actor Actor) (AppendResult, *AuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return AppendResult{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AppendResult{}, nil, err
	}
	if d.unavailableErr != nil {
		return AppendResult{}, nil, &UsageUnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	path := strings.TrimSpace(d.path)
	if path == "" {
		return AppendResult{}, nil, &UsageUnavailableError{Err: errors.New("usage path is empty")}
	}
	items, prevExists, err := d.reloadUsageLocked()
	if err != nil {
		return AppendResult{}, nil, err
	}
	prevItems := cloneUsageItems(items)
	prevGen := d.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	itemMap := entryToMap(entry)
	fp := usageFingerprint(actor.ID, "append_usage", itemMap)
	if rec, err := d.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AppendResult{}, nil, err
	} else if rec != nil {
		return d.replayAppendIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AppendResult{}, nil, &UsageGenerationConflictError{Domain: "usage", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	// 按 id 去重：同 id 已存在视为成功 no-op（幂等追加）。
	for _, existing := range items {
		if asString(existing["id"]) == entry.ID {
			result := AppendResult{
				Item:               itemMap,
				Generation:         prevGen,
				CurrentGeneration:  prevGen,
				PreviousGeneration: prevGen,
			}
			return result, nil, nil
		}
	}
	next := append(append([]map[string]any{}, items...), itemMap)
	next = capUsageItems(next, UsageCapLimit)
	snapshotID, degraded, err := d.commitUsageLocked(ctx, next, prevItems, prevExists, key, actor.ID, fp)
	if err != nil {
		return AppendResult{}, nil, err
	}
	d.gen = prevGen + 1
	result := AppendResult{
		Item:               itemMap,
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		Degraded:           degraded,
		SnapshotID:         snapshotID,
	}
	auditEv := &AuditEvent{
		Domain:             "usage",
		Action:             "append_usage",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              1,
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
		RequestID:          actor.RequestID,
		TraceID:            actor.TraceID,
		Degraded:           degraded,
		Result:             "ok",
	}
	if key != "" {
		d.storeIdemLocked(key, usageIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "append_usage",
			Item:               itemMap,
			Generation:         prevGen + 1,
			PreviousGeneration: prevGen,
			Degraded:           degraded,
			SnapshotID:         snapshotID,
		})
	}
	return result, auditEv, nil
}

// RunRetention 是 POST /api/usage/retention 的域入口：先对过期明细按 UTC 日做
// 日聚合落库（幂等，已有 daily-agg trace_id 跳过），再删除过期明细，聚合行永久
// 保留。内部应用 DomainUsage owner gate（单次 permit）。
func (d *UsageDomain) RunRetention(ctx context.Context, retentionDays int, meta WriteMeta, actor Actor) (RetentionResult, error) {
	if d == nil {
		return RetentionResult{}, &UsageWriteNotEnabledError{}
	}
	if err := ctx.Err(); err != nil {
		return RetentionResult{}, err
	}
	if d.control == nil {
		return RetentionResult{}, &UsageWriteNotEnabledError{}
	}
	var result RetentionResult
	var auditEv *AuditEvent
	gateErr := d.control.WithWrite(control.DomainUsage, ctx, func(ctx context.Context) error {
		var innerErr error
		result, auditEv, innerErr = d.retentionLocked(ctx, retentionDays, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		return RetentionResult{}, gateErr
	}
	d.emitAudit(auditEv)
	return result, nil
}

// retentionLocked 执行保留语义：聚合先行、明细后删、聚合行永久保留。
func (d *UsageDomain) retentionLocked(ctx context.Context, retentionDays int, meta WriteMeta, actor Actor) (RetentionResult, *AuditEvent, error) {
	if err := ctx.Err(); err != nil {
		return RetentionResult{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return RetentionResult{}, nil, err
	}
	if d.unavailableErr != nil {
		return RetentionResult{}, nil, &UsageUnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	path := strings.TrimSpace(d.path)
	if path == "" {
		return RetentionResult{}, nil, &UsageUnavailableError{Err: errors.New("usage path is empty")}
	}
	days := retentionDays
	if days <= 0 {
		days = DefaultRetentionDays
	}
	if days > MaxRetentionDays {
		days = MaxRetentionDays
	}
	now := time.Now().UTC()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	cutoff := todayStart.AddDate(0, 0, -days)
	cutoffTS := float64(cutoff.Unix())

	items, prevExists, err := d.reloadUsageLocked()
	if err != nil {
		return RetentionResult{}, nil, err
	}
	prevItems := cloneUsageItems(items)
	prevGen := d.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := usageFingerprint(actor.ID, "retention_usage", map[string]any{"retention_days": days})
	if rec, err := d.checkIdemLocked(key, actor.ID, fp); err != nil {
		return RetentionResult{}, nil, err
	} else if rec != nil {
		return d.replayRetentionIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return RetentionResult{}, nil, &UsageGenerationConflictError{Domain: "usage", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}

	// 找最老过期明细，决定从哪一天开始聚合（避免无脑扫空窗）。
	oldest := math.Inf(1)
	for _, item := range items {
		if storage.IsAggregateRow(item) {
			continue
		}
		ts := usageFloat(item["ts"])
		if ts < cutoffTS && ts < oldest {
			oldest = ts
		}
	}

	daysProcessed := 0
	written := 0
	if oldest != math.Inf(1) {
		dayCursor := startOfDayUTC(oldest)
		for dayCursor.Before(cutoff) {
			dayStart := float64(dayCursor.Unix())
			dayEnd := float64(dayCursor.Add(24 * time.Hour).Unix())
			dayKey := dayCursor.Format("2006-01-02")
			rows := aggregateUsageMaps(items, dayStart, dayEnd)
			daysProcessed++
			for _, row := range rows {
				if aggregateTraceIDExists(items, dayKey, row) {
					continue
				}
				agg := entryToMap(aggregateEntry(dayKey, dayStart, row))
				items = append(items, agg)
				written++
			}
			dayCursor = dayCursor.Add(24 * time.Hour)
		}
	}

	pruned, deleted := pruneUsageBefore(items, cutoffTS)
	items = pruned
	capped := capUsageItems(items, UsageCapLimit)

	// 真正 no-op：没有新聚合也没有删除明细（且 cap 未改变内容）→ 不写盘。
	if written == 0 && deleted == 0 {
		origSum, _ := jsonio.Checksum(prevItems)
		candSum, _ := jsonio.Checksum(capped)
		if origSum == candSum {
			result := RetentionResult{
				RetentionDays:        days,
				CutoffTS:             cutoffTS,
				DaysProcessed:        daysProcessed,
				AggregateRowsWritten: 0,
				Deleted:              0,
				Generation:           prevGen,
				CurrentGeneration:    prevGen,
				PreviousGeneration:   prevGen,
			}
			return result, nil, nil
		}
	}

	snapshotID, degraded, err := d.commitUsageLocked(ctx, capped, prevItems, prevExists, key, actor.ID, fp)
	if err != nil {
		return RetentionResult{}, nil, err
	}
	d.gen = prevGen + 1
	result := RetentionResult{
		RetentionDays:        days,
		CutoffTS:             cutoffTS,
		DaysProcessed:        daysProcessed,
		AggregateRowsWritten: written,
		Deleted:              deleted,
		Generation:           prevGen + 1,
		CurrentGeneration:    prevGen + 1,
		PreviousGeneration:   prevGen,
		Degraded:             degraded,
		SnapshotID:           snapshotID,
	}
	auditEv := &AuditEvent{
		Domain:             "usage",
		Action:             "retention_usage",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              deleted,
		Generation:         prevGen + 1,
		CurrentGeneration:  prevGen + 1,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
		RequestID:          actor.RequestID,
		TraceID:            actor.TraceID,
		Degraded:           degraded,
		Result:             "ok",
	}
	if key != "" {
		d.storeIdemLocked(key, usageIdemRecord{
			Actor:                actor.ID,
			Fingerprint:          fp,
			Op:                   "retention_usage",
			RetentionDays:        days,
			CutoffTS:             cutoffTS,
			DaysProcessed:        daysProcessed,
			AggregateRowsWritten: written,
			Deleted:              deleted,
			Generation:           prevGen + 1,
			PreviousGeneration:   prevGen,
			Degraded:             degraded,
			SnapshotID:           snapshotID,
		})
	}
	return result, auditEv, nil
}

// Query 严格读取已提交的 channel_usage.json 视图并按查询条件过滤（newest-first、
// cap 1000）。不做 owner gate（只读）。文件损坏时 fail-closed。
func (d *UsageDomain) Query(ctx context.Context, query storage.UsageQuery) ([]map[string]any, error) {
	if d == nil {
		return []map[string]any{}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	items, _, err := d.reloadUsageLocked()
	if err != nil {
		return nil, err
	}
	return storage.FilterUsage(items, query), nil
}

// commitUsageLocked 执行 channel_usage.json 原子写（含 `.bak`）并 read-back/checksum
// 校验，成功后返回 (snapshotID, degraded)。snapshotID 是提交后内容的 SHA-256 checksum
// （即 read-back 对照的 candidate checksum），用作结果与审计的稳定快照标识。
// degraded 表示 BackupError 语义（主文件替换成功但 `.bak` 失败）。其它写/read-back/
// checksum 失败用写前快照恢复，恢复失败则本域 fail-closed。调用方必须已持有 d.mu。
func (d *UsageDomain) commitUsageLocked(ctx context.Context, next, prev []map[string]any, prevExists bool, idemKey, actorID, fp string) (snapshotID string, degraded bool, err error) {
	path := strings.TrimSpace(d.path)
	if path == "" {
		return "", false, &UsageUnavailableError{Err: errors.New("usage path is empty")}
	}
	base, exists, checkErr := usageFenceChecksum(path)
	if d.fence != nil && (checkErr != nil || !exists || base != d.fence.Checksum) {
		return "", false, &StaleUsageError{}
	}
	if d.fence == nil && checkErr != nil {
		base = ""
	}
	candidate, err := jsonio.Checksum(next)
	if err != nil {
		return "", false, err
	}
	marker := usageFenceMarker{SchemaVersion: usageFenceSchema, Resource: usageFenceResource, Generation: d.gen + 1, Checksum: candidate}
	if err = persistUsageFenceJournal(ctx, path, base, marker); err != nil {
		return "", false, &UsageUnavailableError{Err: err}
	}
	journal := usageFenceJournalPath(path)
	if err = d.writeUsageFile(ctx, path, next); err != nil {
		var backupErr *jsonio.BackupError
		if !errors.As(err, &backupErr) {
			restoreErr := d.restoreUsageLocked(path, prev, prevExists)
			_ = removeUsageFenceJournal(journal)
			return "", false, fmt.Errorf("usage: write failed: %w (restore: %v)", err, restoreErr)
		}
		degraded = true
	}
	readback, err := readUsagePrimary(path)
	if err != nil {
		d.unavailableErr = err
		return "", degraded, &UsageUnavailableError{Err: err}
	}
	actual, err := jsonio.Checksum(readback)
	if err != nil || actual != candidate {
		if !degraded {
			d.restoreUsageLocked(path, prev, prevExists)
		}
		_ = removeUsageFenceJournal(journal)
		return "", degraded, errors.New("usage: read-back checksum mismatch")
	}
	if err = persistUsageFenceMarker(ctx, path, marker); err != nil {
		d.unavailableErr = err
		return "", degraded, &UsageUnavailableError{Err: err}
	}
	if err = removeUsageFenceJournal(journal); err != nil {
		d.unavailableErr = err
		return "", degraded, &UsageUnavailableError{Err: err}
	}
	d.fence = &marker
	return candidate, degraded, nil
}

// restoreUsageLocked 使用独立的有界 context 恢复写前快照；恢复失败会持久标记仓库
// unavailable，后续写全部 fail-closed。调用方必须已持有 d.mu。
func (d *UsageDomain) restoreUsageLocked(path string, prev []map[string]any, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), usageRestoreTimeout)
	defer cancel()
	err := restoreUsage(restoreCtx, path, prev, prevExists)
	if err != nil {
		d.unavailableErr = fmt.Errorf("usage snapshot restore failed: %w", err)
	}
	return err
}

// writeUsageFile 是 channel_usage.json 的低层原子写边界；writeFn 非 nil 时使用注入的
// 写函数（测试故障注入），否则走 writeUsageAtomic（primary + `.bak`）。
func (d *UsageDomain) writeUsageFile(ctx context.Context, path string, items []map[string]any) error {
	if d.writeFn != nil {
		return d.writeFn(ctx, path, items)
	}
	return writeUsageAtomic(ctx, path, items)
}

// writeUsageAtomic 以原子 primary + `.bak` 重写 channel_usage.json（裸 JSON list）。
// 与 jsonio.WriteJSON 的语义对齐：primary 替换成功但 `.bak` 失败返回 *BackupError，
// 调用方据此报告 committed-degraded，而不是假装整体写失败。
func writeUsageAtomic(ctx context.Context, path string, items []map[string]any) error {
	if items == nil {
		items = []map[string]any{}
	}
	return jsonio.WriteJSON(ctx, path, items, jsonio.WithBackup())
}

// restoreUsage 用写前快照回写 channel_usage 主文件；prevExists=false 表示写前文件与
// 备份均不存在，恢复为不存在（删除本次写产生的主文件与 .bak）。
func restoreUsage(ctx context.Context, path string, prev []map[string]any, prevExists bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !prevExists {
		primaryErr := os.Remove(path)
		if primaryErr != nil && !errors.Is(primaryErr, os.ErrNotExist) {
			return fmt.Errorf("remove primary: %w", primaryErr)
		}
		backupErr := os.Remove(jsonio.BackupPath(path))
		if backupErr != nil && !errors.Is(backupErr, os.ErrNotExist) {
			return fmt.Errorf("remove backup: %w", backupErr)
		}
		return nil
	}
	if prev == nil {
		prev = []map[string]any{}
	}
	return jsonio.WriteJSON(ctx, path, prev, jsonio.WithBackup())
}

// reloadUsageLocked 每次写前严格读取最新 channel_usage.json（保留 unknown 字段与
// json.Number 精度）。主文件损坏时从 `.bak` 恢复读取；两者都不存在表示首次初始化，
// 返回空列表；任一文件存在但两者均不可解码时返回 UnavailableError 并 fail-closed，
// 禁止把损坏数据静默当成空列表覆盖。调用方必须已持有 d.mu。
func (d *UsageDomain) reloadUsageLocked() ([]map[string]any, bool, error) {
	if d.unavailableErr != nil {
		return nil, false, &UsageUnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	path := strings.TrimSpace(d.path)
	if path == "" {
		return nil, false, &UsageUnavailableError{Err: errors.New("usage path is empty")}
	}
	items, exists, err := readUsageSnapshot(path)
	if err != nil {
		return nil, false, &UsageUnavailableError{Err: fmt.Errorf("usage snapshot reload failed: %w", err)}
	}
	return items, exists, nil
}

// checkIdemLocked 检查幂等键：命中同 actor 同 fingerprint 返回命中记录，否则返回
// IdempotencyConflictError；key 为空返回 nil。调用方必须已持有 d.mu。
func (d *UsageDomain) checkIdemLocked(key, actorID, fp string) (*usageIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copy := rec
			return &copy, nil
		}
		return nil, &UsageIdempotencyConflictError{Key: key}
	}
	return nil, nil
}

// storeIdemLocked 写入一条 idempotency 记录并按 FIFO 上界裁剪。调用方必须已持有 d.mu。
func (d *UsageDomain) storeIdemLocked(key string, rec usageIdemRecord) {
	if d.idem == nil {
		d.idem = map[string]usageIdemRecord{}
	}
	d.idem[key] = rec
	d.idemOrder = append(d.idemOrder, key)
	d.trimIdem()
}

func (d *UsageDomain) trimIdem() {
	if len(d.idem) <= usageIdemMaxRecords {
		return
	}
	for len(d.idem) > usageIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

// replayAppendIdemLocked 重建一次 append 幂等重放的 public result。replay 不产生审计。
func (d *UsageDomain) replayAppendIdemLocked(rec *usageIdemRecord) (AppendResult, *AuditEvent, error) {
	if rec == nil {
		return AppendResult{}, nil, errors.New("usage: nil idempotency record")
	}
	result := AppendResult{
		Item:               rec.Item,
		Generation:         rec.Generation,
		PreviousGeneration: rec.PreviousGeneration,
		Idempotent:         true,
		Degraded:           rec.Degraded,
		SnapshotID:         rec.SnapshotID,
	}
	result.CurrentGeneration = d.gen
	return result, nil, nil
}

// replayRetentionIdemLocked 重建一次 retention 幂等重放的 public result。
func (d *UsageDomain) replayRetentionIdemLocked(rec *usageIdemRecord) (RetentionResult, *AuditEvent, error) {
	if rec == nil {
		return RetentionResult{}, nil, errors.New("usage: nil idempotency record")
	}
	result := RetentionResult{
		RetentionDays:        rec.RetentionDays,
		CutoffTS:             rec.CutoffTS,
		DaysProcessed:        rec.DaysProcessed,
		AggregateRowsWritten: rec.AggregateRowsWritten,
		Deleted:              rec.Deleted,
		Generation:           rec.Generation,
		PreviousGeneration:   rec.PreviousGeneration,
		Idempotent:           true,
		Degraded:             rec.Degraded,
		SnapshotID:           rec.SnapshotID,
	}
	result.CurrentGeneration = d.gen
	return result, nil, nil
}

// EntryToMap 把归一化后的 Entry 投影为 Python 兼容的 durable JSON map。
func EntryToMap(entry Entry) map[string]any { return entryToMap(entry) }

// entryToMap 把归一化后的 Entry 投影为 Python 兼容的 durable JSON map。note/extra
// 在 Normalize 时已脱敏；ts 尽量保持整型观感（Python 1.0 → 1）。
func entryToMap(entry Entry) map[string]any {
	payload := map[string]any{
		"id":          entry.ID,
		"ts":          compactNumber(entry.TS),
		"trace_id":    entry.TraceID,
		"channel":     entry.Channel,
		"account_id":  entry.AccountID,
		"action":      entry.Action,
		"model":       entry.Model,
		"cost":        entry.Cost.Map(),
		"result":      entry.Result,
		"upstream_id": nullIfEmpty(entry.UpstreamID),
		"note":        nullIfEmpty(entry.Note),
	}
	if entry.AttemptSeq != nil {
		payload["attempt_seq"] = *entry.AttemptSeq
	}
	if entry.ElapsedMS != nil {
		payload["elapsed_ms"] = *entry.ElapsedMS
	}
	if len(entry.Extra) > 0 {
		payload["extra"] = entry.Extra
	}
	return payload
}

func nullIfEmpty(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

// aggregateTraceID 返回 Python 稳定的日聚合 trace_id：daily-agg:YYYY-MM-DD:channel:account:action:result。
func aggregateTraceID(dayKey string, row AggregateRow) string {
	return fmt.Sprintf("%s%s:%s:%s:%s:%s", dailyAggregatePrefix, dayKey, row.Channel, row.AccountID, row.Action, row.Result)
}

// aggregateTraceIDExists 判断给定日/维度是否已有聚合行（幂等跳过）。
func aggregateTraceIDExists(items []map[string]any, dayKey string, row AggregateRow) bool {
	target := aggregateTraceID(dayKey, row)
	for _, item := range items {
		if asString(item["trace_id"]) == target {
			return true
		}
	}
	return false
}

// aggregateEntry 构造 Python 兼容的日聚合行 Entry：ts 锚定当天中午、
// note=daily_aggregate、cost 带 aggregated/count/credits/quota/day。不额外写
// extra 字段——Python 聚合行没有 extra，保持形状一致；注意本函数只用于
// channel_usage.json 持久化，不用于内存 ledger 的 AsEntry。
func aggregateEntry(dayKey string, dayStart float64, row AggregateRow) Entry {
	costRaw := map[string]any{
		"aggregated": true,
		"count":      row.Count,
		"credits":    compactNumber(row.Credits),
		"quota":      compactNumber(row.Quota),
		"day":        dayKey,
	}
	return Entry{
		ID:        newID(),
		TS:        dayStart + 12*3600,
		TraceID:   aggregateTraceID(dayKey, row),
		Channel:   row.Channel,
		AccountID: row.AccountID,
		Action:    row.Action,
		Result:    row.Result,
		Note:      DailyAggregateNote,
		Cost: Cost{
			Aggregated: true,
			Credits:    row.Credits,
			Quota:      row.Quota,
			Raw:        costRaw,
		},
	}
}

// aggregateUsageMaps 对 raw channel_usage 列表做日聚合（对齐 Python
// aggregate_channel_usage_rows）：跳过聚合行与 ts 不在 [dayStart, dayEnd) 的明细，
// 按 (channel, account_id, action, result) 分组求和 credits/quota。
func aggregateUsageMaps(items []map[string]any, dayStart, dayEnd float64) []AggregateRow {
	type key struct {
		channel   string
		accountID string
		action    string
		result    string
	}
	buckets := map[key]*AggregateRow{}
	for _, item := range items {
		if item == nil || storage.IsAggregateRow(item) {
			continue
		}
		ts := usageFloat(item["ts"])
		if ts < dayStart || ts >= dayEnd {
			continue
		}
		channel := asString(item["channel"])
		accountID := asString(item["account_id"])
		action := strings.ToLower(asString(item["action"]))
		result := strings.ToLower(asString(item["result"]))
		if channel == "" || accountID == "" || action == "" || result == "" {
			continue
		}
		k := key{channel, accountID, action, result}
		bucket := buckets[k]
		if bucket == nil {
			bucket = &AggregateRow{Channel: channel, AccountID: accountID, Action: action, Result: result}
			buckets[k] = bucket
		}
		bucket.Count++
		if cost, ok := item["cost"].(map[string]any); ok {
			bucket.Credits += usageFloat(cost["credits"])
			bucket.Quota += usageFloat(cost["quota"])
		}
	}
	rows := make([]AggregateRow, 0, len(buckets))
	for _, bucket := range buckets {
		rows = append(rows, *bucket)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}
		if a.AccountID != b.AccountID {
			return a.AccountID < b.AccountID
		}
		if a.Action != b.Action {
			return a.Action < b.Action
		}
		return a.Result < b.Result
	})
	return rows
}

// pruneUsageBefore 删除 ts < cutoff 的明细行，聚合行永久保留，保持原顺序。
// 返回 (保留行, 删除条数)。
func pruneUsageBefore(items []map[string]any, cutoff float64) ([]map[string]any, int) {
	kept := make([]map[string]any, 0, len(items))
	deleted := 0
	for _, item := range items {
		if item == nil {
			continue
		}
		if storage.IsAggregateRow(item) || usageFloat(item["ts"]) >= cutoff {
			kept = append(kept, item)
			continue
		}
		deleted++
	}
	return kept, deleted
}

// capUsageItems 把列表截断到 limit 条，但聚合行永不被挤掉（对齐 Python
// cap_channel_usage_items）。仅当超限时 reorder 为「聚合行在前 + 最新明细」。
func capUsageItems(items []map[string]any, limit int) []map[string]any {
	if limit <= 0 || len(items) <= limit {
		return items
	}
	aggregates := make([]map[string]any, 0)
	details := make([]map[string]any, 0)
	for _, item := range items {
		if item == nil {
			continue
		}
		if storage.IsAggregateRow(item) {
			aggregates = append(aggregates, item)
			continue
		}
		details = append(details, item)
	}
	sort.SliceStable(details, func(i, j int) bool {
		if usageFloat(details[i]["ts"]) == usageFloat(details[j]["ts"]) {
			return asString(details[i]["id"]) < asString(details[j]["id"])
		}
		return usageFloat(details[i]["ts"]) < usageFloat(details[j]["ts"])
	})
	keep := limit - len(aggregates)
	if keep < 0 {
		keep = 0
	}
	if keep < len(details) {
		details = details[len(details)-keep:]
	}
	return append(aggregates, details...)
}

// usageFingerprint 计算 usage 域写 idempotency 的 canonical fingerprint。
func usageFingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

// startOfDayUTC 返回 ts（秒）所在 UTC 日的 00:00。
func startOfDayUTC(ts float64) time.Time {
	sec := int64(ts)
	t := time.Unix(sec, 0).UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// readUsageSnapshot 严格读取 channel_usage.json。主文件有效时使用主文件；主文件损坏
// 或 JSON 可解码但域形状非法、且 `.bak` 有效时使用备份；两者都不存在表示首次初始化
// （exists=false）。任何其它错误或「两者均坏」都必须 fail-closed。
func readUsageSnapshot(path string) ([]map[string]any, bool, error) {
	var payload any
	status, readErr := jsonio.ReadJSON(path, &payload)
	if readErr == nil {
		items, decodeErr := decodeUsageItems(payload)
		if decodeErr != nil {
			if status.Recovered {
				return nil, false, decodeErr
			}
			bak, bakOK, bakErr := readBackupUsageList(path)
			if bakErr != nil {
				return nil, false, bakErr
			}
			if bakOK {
				return bak, true, nil
			}
			return nil, false, decodeErr
		}
		return items, true, nil
	}
	if jsonio.IsReadNotExist(readErr) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("usage: snapshot failed: %w", readErr)
}

// readBackupUsageList 只读取 `.bak` 文件并做域形状校验；返回 ok=false 表示备份
// 缺失/不可解码/形状非法（调用方保留主文件形状错误并 fail-closed）。
func readBackupUsageList(path string) ([]map[string]any, bool, error) {
	bakPath := jsonio.BackupPath(path)
	raw, readErr := os.ReadFile(bakPath)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, readErr
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, false, nil
	}
	items, decodeErr := decodeUsageItems(payload)
	if decodeErr != nil {
		return nil, false, nil
	}
	return items, true, nil
}

// readUsagePrimary 只读 channel_usage.json 主文件（不做 `.bak` 兜底），用于
// read-back/checksum 校验。
func readUsagePrimary(path string) ([]map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return decodeUsageItems(payload)
}

// decodeUsageItems 校验并解码 channel_usage 根为 object 列表（裸 JSON list）。
func decodeUsageItems(payload any) ([]map[string]any, error) {
	raw, ok := payload.([]any)
	if !ok {
		return nil, errors.New("usage: channel_usage root must be an array")
	}
	out := make([]map[string]any, 0, len(raw))
	for index, item := range raw {
		object, ok := item.(map[string]any)
		if !ok || object == nil {
			return nil, fmt.Errorf("usage: channel_usage item %d must be an object", index)
		}
		out = append(out, cloneUsageMap(object))
	}
	return out, nil
}

// cloneUsageMap 深拷贝单条 raw channel_usage map（保留 unknown 字段与 json.Number 精度）。
func cloneUsageMap(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[key] = item
		}
		return out
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func cloneUsageItems(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, cloneUsageMap(item))
	}
	return out
}

// usageFloat 返回值的 float64 表示；无法解析时返回 0（供 raw map 聚合/裁剪使用，
// 与 storage.asFloat 语义一致）。
func usageFloat(value any) float64 {
	n, _ := asFloat(value)
	return n
}

// asString 返回值的非空白字符串表示（与 storage.asString 语义一致，供本包使用）。
func asString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	default:
		text := strings.TrimSpace(fmt.Sprint(typed))
		if text == "<nil>" {
			return ""
		}
		return text
	}
}

var _ UsageRepository = (*UsageDomain)(nil)
