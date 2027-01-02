// Package logs 提供基于共享 *storage.SQLStore 的调用日志关系仓储与 Q6 异步有界批量写入器（SQLLogsDomain）。
//
// Q6 异步批处理设计边界：
//   - AppendCall 同步完成严格脱敏（SanitizeCallRecord）与单条体积封顶（默认 16 KiB），随后以非阻塞方式
//     入队有界内存队列；绝不让生图主链路等待数据库写入，也绝不因队列满或写库失败改变业务结果；
//   - 单工作协程按批次条数（BatchSize）、最老记录等待时间（FlushInterval）或显式 Flush/PauseAndDrain/Close
//     触发刷盘；按三库参数安全上限拆批（<= 100 行/批），使用独立超时上下文（WriteTimeout），绝不复用已结束
//     的 HTTP 请求上下文；
//   - 通过 log_id_hash 唯一索引与 OnConflict DoNothing 保证重试幂等不重复插入；有限指数退避耗尽后按实际
//     未写入行数累计 DroppedWriteFailed，超时/提交不明额外计入 UncertainCommits，并经独立 OnAlert 限频告警
//     （严禁回调 AppendCall 造成日志递归）；
//   - 协调 Q4 原地覆盖恢复：PauseAndDrain 立即停止入队并排空所有在途/排队批次直至旧工作协程彻底退出，
//     超时返回错误阻止恢复继续；Resume 在恢复后同步刷新 generation 与幂等缓存再重启新工作协程；
//   - 普通调用日志不是结算或业务恢复依据。
package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// DefaultLogQueueCapacity 是 Q6 有界内存队列默认容量。
	DefaultLogQueueCapacity = 8192
	// DefaultLogBatchSize 是单次触发批量刷盘的默认记录条数阈值。
	DefaultLogBatchSize = 128
	// DefaultLogFlushInterval 是最老未刷记录的最大等待时间默认值。
	DefaultLogFlushInterval = 500 * time.Millisecond
	// DefaultLogWriteTimeout 是后台单批写库的独立超时上限（不复用请求上下文）。
	DefaultLogWriteTimeout = 5 * time.Second
	// DefaultLogMaxRetries 是单批写库失败后的有限重试次数默认值。
	DefaultLogMaxRetries = 3
	// DefaultLogBaseRetryBackoff 是指数退避重试的基础间隔。
	DefaultLogBaseRetryBackoff = 100 * time.Millisecond
	// DefaultLogMaxRecordBytes 是单条调用日志 detail_json 序列化体积上限（16 KiB）。
	DefaultLogMaxRecordBytes = 16 * 1024
	// DefaultLogAlertInterval 是独立告警汇的默认限频周期。
	DefaultLogAlertInterval = 30 * time.Second

	// maxSQLInsertChunkRows 限制单条多行 INSERT 的最大行数，保证 SQLite/MySQL/PostgreSQL
	// 均远低于占位符上限（16 列 × 100 行 = 1600 参数）。
	maxSQLInsertChunkRows = 100
	// sqlLogsDeleteChunkSize 限制按 log_id_hash 批量删除的单批参数数量。
	sqlLogsDeleteChunkSize = 500

	defaultLogsQueryLimit = 200
	maxLogsQueryLimit     = 20000
	maxRetryBackoffCap    = 5 * time.Second
)

// LogQuery 描述管理员查询 jm_call_logs 的索引筛选与分页参数。
type LogQuery struct {
	Type           string
	Channel        string
	StartDate      string
	EndDate        string
	Status         string
	Endpoint       string
	Model          string
	Account        string
	ConversationID string
	Search         string
	Limit          int
	Offset         int
}

// LogPageResult 是 QueryLogs 的分页投影结果，保持与旧 /api/logs 完全一致的 items/facets/stats 形状。
type LogPageResult struct {
	Items   []map[string]any
	Total   int
	HasMore bool
	Facets  map[string]map[string]int
	Stats   map[string]int
}

// LogQueryRepository 是 SQL 调用日志的只读分页与聚合查询端口。
type LogQueryRepository interface {
	QueryLogs(ctx context.Context, q LogQuery) (LogPageResult, error)
}

// AsyncLogAlert 是 Q6 异步调用日志队列触发限频告警时发往独立告警汇（OnAlert）的脱敏事件。
// OnAlert 必须写向独立输出（stderr / 运维告警汇），严禁回写 AppendCall。
type AsyncLogAlert struct {
	Time               time.Time
	Reason             string // "queue_full" | "write_failed" | "commit_uncertain"
	DroppedDelta       int64
	QueueDepth         int
	QueueCapacity      int
	DroppedFull        int64
	DroppedWriteFailed int64
	UncertainCommits   int64
	LastError          string
}

// AsyncLogStats 暴露 Q6 异步队列实时深度与累计写入/重试/丢弃/提交不明观测计数。
type AsyncLogStats struct {
	QueueDepth         int   `json:"queue_depth"`
	QueueCapacity      int   `json:"queue_capacity"`
	Enqueued           int64 `json:"enqueued"`
	Flushed            int64 `json:"flushed"`
	Batches            int64 `json:"batches"`
	Retries            int64 `json:"retries"`
	DroppedFull        int64 `json:"dropped_full"`
	DroppedWriteFailed int64 `json:"dropped_write_failed"`
	UncertainCommits   int64 `json:"uncertain_commits"`
}

// BatchWriteFunc 是批量写入 jm_call_logs 的底层钩子；默认走 SQLStore.WithTx + OnConflict DoNothing，
// 测试可注入慢写入、故障或超时提交不明等确定性行为。
type BatchWriteFunc func(ctx context.Context, rows []storage.CallLogRow) error

// SQLLogsConfig 控制 Q6 异步有界批量队列参数与测试钩子。
// 零值字段自动回退默认基线；MaxRetries / BaseRetryBackoff / AlertInterval 设为负数时显式关闭对应等待或重试。
type SQLLogsConfig struct {
	QueueCapacity    int
	BatchSize        int
	FlushInterval    time.Duration
	WriteTimeout     time.Duration
	MaxRetries       int
	BaseRetryBackoff time.Duration
	MaxRecordBytes   int
	AlertInterval    time.Duration
	OnAlert          func(AsyncLogAlert)
	Clock            func() time.Time
	BatchWriter      BatchWriteFunc
}

type queueLifecycleState uint8

const (
	queueStateRunning queueLifecycleState = iota
	queueStateDraining
	queueStatePaused
	queueStateClosed
)

type queuedCallLog struct {
	row        storage.CallLogRow
	enqueuedAt time.Time
}

type flushWaiter struct {
	target uint64
	ch     chan struct{}
}

// SQLLogsDomain 实现基于 SQLStore 的调用日志异步批写（CallAppender）、管理删除（LogRepository）
// 与索引查询（LogQueryRepository）。
type SQLLogsDomain struct {
	store *storage.SQLStore
	cfg   SQLLogsConfig

	// 队列状态机与单工作协程协调（qMu 绝不在数据库 I/O 期间持有）。
	qMu          sync.Mutex
	state        queueLifecycleState
	queue        []queuedCallLog
	enqueueSeq   uint64
	processedSeq uint64
	forceFlush   bool
	flushWaiters []flushWaiter
	notifyCh     chan struct{}
	workerDone   chan struct{}
	stopSleepCh  chan struct{}

	// 管理删除串行锁与 generation/幂等元数据锁。
	deleteMu       sync.Mutex
	metaMu         sync.Mutex
	gen            uint64
	idem           map[string]logsIdemRecord
	idemOrder      []string
	audit          AuditFunc
	onBatchFlushed func()

	// 独立限频告警状态锁。
	alertMu           sync.Mutex
	lastAlertAt       time.Time
	pendingAlertDrops int64

	// 无锁观测计数器。
	enqueued           atomic.Int64
	flushed            atomic.Int64
	batches            atomic.Int64
	retries            atomic.Int64
	droppedFull        atomic.Int64
	droppedWriteFailed atomic.Int64
	uncertainCommits   atomic.Int64
}

// NewSQLLogsDomain 构造并启动 SQLLogsDomain 后台单工作协程。
// store 为 nil 时仅允许配合自定义 BatchWriter（用于纯队列单元测试），否则返回 *LogsWriteNotEnabledError。
func NewSQLLogsDomain(ctx context.Context, store *storage.SQLStore, cfg SQLLogsConfig) (*SQLLogsDomain, error) {
	if (store == nil || store.DB() == nil) && cfg.BatchWriter == nil {
		return nil, &LogsWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalizedCfg := normalizeSQLLogsConfig(cfg)

	var initGen uint64
	if store != nil && store.DB() != nil {
		gen, err := store.GetDomainGeneration(ctx, storage.DomainLogs)
		if err != nil {
			return nil, fmt.Errorf("logs sql init: %w", err)
		}
		initGen = gen
	}

	d := &SQLLogsDomain{
		store:    store,
		cfg:      normalizedCfg,
		queue:    make([]queuedCallLog, 0, minInt(normalizedCfg.QueueCapacity, normalizedCfg.BatchSize*2)),
		notifyCh: make(chan struct{}, 1),
		gen:      initGen,
		idem:     map[string]logsIdemRecord{},
	}

	d.qMu.Lock()
	d.startWorkerLocked()
	d.qMu.Unlock()

	return d, nil
}

func normalizeSQLLogsConfig(cfg SQLLogsConfig) SQLLogsConfig {
	out := cfg
	if out.QueueCapacity <= 0 {
		out.QueueCapacity = DefaultLogQueueCapacity
	}
	if out.BatchSize <= 0 {
		out.BatchSize = DefaultLogBatchSize
	}
	if out.BatchSize > out.QueueCapacity {
		out.BatchSize = out.QueueCapacity
	}
	if out.FlushInterval <= 0 {
		out.FlushInterval = DefaultLogFlushInterval
	}
	if out.WriteTimeout <= 0 {
		out.WriteTimeout = DefaultLogWriteTimeout
	}
	if out.MaxRetries == 0 {
		out.MaxRetries = DefaultLogMaxRetries
	} else if out.MaxRetries < 0 {
		out.MaxRetries = 0
	}
	if out.BaseRetryBackoff == 0 {
		out.BaseRetryBackoff = DefaultLogBaseRetryBackoff
	} else if out.BaseRetryBackoff < 0 {
		out.BaseRetryBackoff = 0
	}
	if out.MaxRecordBytes <= 0 {
		out.MaxRecordBytes = DefaultLogMaxRecordBytes
	}
	if out.AlertInterval == 0 {
		out.AlertInterval = DefaultLogAlertInterval
	} else if out.AlertInterval < 0 {
		out.AlertInterval = 0
	}
	if out.Clock == nil {
		out.Clock = time.Now
	}
	return out
}

// SetAuditFunc 绑定管理员删除操作的可选审计回调（在锁与事务外同步触发）。
func (d *SQLLogsDomain) SetAuditFunc(fn AuditFunc) {
	if d == nil {
		return
	}
	d.metaMu.Lock()
	d.audit = fn
	d.metaMu.Unlock()
}

func (d *SQLLogsDomain) emitAudit(ev *AuditEvent) {
	if d == nil || ev == nil {
		return
	}
	d.metaMu.Lock()
	fn := d.audit
	current := d.gen
	d.metaMu.Unlock()
	if fn != nil {
		emitted := *ev
		emitted.CurrentGeneration = current
		fn(emitted)
	}
}

func (d *SQLLogsDomain) now() time.Time {
	if d != nil && d.cfg.Clock != nil {
		return d.cfg.Clock()
	}
	return time.Now()
}

// Generation 返回当前缓存的 logs 域单调 generation。
func (d *SQLLogsDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.metaMu.Lock()
	defer d.metaMu.Unlock()
	return d.gen
}

// Reload 从 jm_domain_meta 重新读取 logs 域 generation 并清空旧幂等缓存（用于 Q4 恢复切换后）。
func (d *SQLLogsDomain) Reload(ctx context.Context) error {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return &LogsWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gen, err := d.store.GetDomainGeneration(ctx, storage.DomainLogs)
	if err != nil {
		return fmt.Errorf("logs sql reload: %w", err)
	}
	d.metaMu.Lock()
	d.gen = gen
	d.idem = map[string]logsIdemRecord{}
	d.idemOrder = nil
	d.metaMu.Unlock()
	return nil
}

// SetOnBatchFlushed 绑定异步日志批次落库提交后的非阻塞唤醒回调（如唤醒派生调用统计引擎）。
// 回调在数据库事务提交之后且不持有任何内部锁时调用；调用方实现必须保持非阻塞。
func (d *SQLLogsDomain) SetOnBatchFlushed(fn func()) {
	if d == nil {
		return
	}
	d.metaMu.Lock()
	d.onBatchFlushed = fn
	d.metaMu.Unlock()
}

func (d *SQLLogsDomain) notifyBatchFlushed() {
	if d == nil {
		return
	}
	d.metaMu.Lock()
	fn := d.onBatchFlushed
	d.metaMu.Unlock()
	if fn != nil {
		fn()
	}
}

// StatsDiagnostics 返回异步日志队列累计丢弃行数（队列满 + 写库重试耗尽）与提交不明行数，
// 供概览派生统计接口在 coverage 中诚实透出可解释告警。
func (d *SQLLogsDomain) StatsDiagnostics() (dropped int64, uncertain int64) {
	if d == nil {
		return 0, 0
	}
	return d.droppedFull.Load() + d.droppedWriteFailed.Load(), d.uncertainCommits.Load()
}

// Stats 返回当前 Q6 异步批写队列的深度与累计统计快照。
func (d *SQLLogsDomain) Stats() AsyncLogStats {
	if d == nil {
		return AsyncLogStats{}
	}
	d.qMu.Lock()
	depth := len(d.queue)
	capacity := d.cfg.QueueCapacity
	d.qMu.Unlock()

	return AsyncLogStats{
		QueueDepth:         depth,
		QueueCapacity:      capacity,
		Enqueued:           d.enqueued.Load(),
		Flushed:            d.flushed.Load(),
		Batches:            d.batches.Load(),
		Retries:            d.retries.Load(),
		DroppedFull:        d.droppedFull.Load(),
		DroppedWriteFailed: d.droppedWriteFailed.Load(),
		UncertainCommits:   d.uncertainCommits.Load(),
	}
}

// AppendCall 同步执行脱敏与体积裁剪并尝试非阻塞入队有界内存队列。
// 遵循 Q6 约束：绝不阻塞调用方等待数据库写盘；队列已满、维护暂停或已停机时递增 DroppedFull、
// 触发限频告警并返回 nil，确保调用日志故障绝不改变图片业务结果。
func (d *SQLLogsDomain) AppendCall(_ context.Context, record map[string]any) error {
	if d == nil {
		return &LogsWriteNotEnabledError{}
	}
	if record == nil {
		return &LogsValidationError{Message: "call log record is nil"}
	}

	now := d.now()
	sanitized := SanitizeCallRecord(record)
	if rawTime, ok := record["time"].(string); !ok || strings.TrimSpace(rawTime) == "" {
		sanitized["time"] = now.In(callLogZone).Format("2006-01-02 15:04:05")
	}
	row := buildCallLogRow(sanitized, now, d.cfg.MaxRecordBytes)

	d.qMu.Lock()
	if d.state != queueStateRunning {
		depth := len(d.queue)
		d.qMu.Unlock()
		d.droppedFull.Add(1)
		d.maybeEmitAlert("queue_full", 1, depth, "async call log queue is paused or closed")
		return nil
	}
	if len(d.queue) >= d.cfg.QueueCapacity {
		depth := len(d.queue)
		d.qMu.Unlock()
		d.droppedFull.Add(1)
		d.maybeEmitAlert("queue_full", 1, depth, "async call log queue capacity reached")
		return nil
	}
	d.queue = append(d.queue, queuedCallLog{
		row:        row,
		enqueuedAt: time.Now(),
	})
	d.enqueueSeq++
	d.enqueued.Add(1)
	d.signalWorkerLocked()
	d.qMu.Unlock()
	return nil
}

// Flush 主动触发刷盘并等待当前已入队（含正在写库）的全部调用日志处理完毕，或直至 ctx 结束。
func (d *SQLLogsDomain) Flush(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	d.qMu.Lock()
	target := d.enqueueSeq
	if d.processedSeq >= target {
		d.qMu.Unlock()
		return nil
	}
	doneCh := d.workerDone
	if d.state == queueStatePaused || doneCh == nil {
		d.qMu.Unlock()
		return nil
	}
	waiter := flushWaiter{
		target: target,
		ch:     make(chan struct{}),
	}
	d.flushWaiters = append(d.flushWaiters, waiter)
	d.forceFlush = true
	d.signalWorkerLocked()
	d.qMu.Unlock()

	select {
	case <-waiter.ch:
		return nil
	case <-doneCh:
		return nil
	case <-ctx.Done():
		d.removeFlushWaiter(waiter.ch)
		return ctx.Err()
	}
}

// PauseAndDrain 协调 Q4 原地覆盖恢复：
//   - 立即停止接收新的入队请求；
//   - 立即刷空队列中全部积压与在途批次，并等待后台工作协程完全退出；
//   - 若在 ctx 超时前无法确认工作协程已退出，返回 ctx.Err() 使恢复安全中止，绝不放行带在途写者的覆盖。
func (d *SQLLogsDomain) PauseAndDrain(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	d.qMu.Lock()
	var doneCh chan struct{}
	switch d.state {
	case queueStatePaused, queueStateClosed:
		doneCh = d.workerDone
	case queueStateRunning:
		d.state = queueStateDraining
		d.forceFlush = true
		doneCh = d.workerDone
		d.signalWorkerLocked()
	case queueStateDraining:
		d.forceFlush = true
		doneCh = d.workerDone
		d.signalWorkerLocked()
	}
	d.qMu.Unlock()

	if doneCh == nil {
		return nil
	}
	// 先做非阻塞完成检查，避免 doneCh 与 ctx.Done() 同时就绪时产生非确定性分支。
	select {
	case <-doneCh:
		return nil
	default:
	}
	select {
	case <-doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Resume 在覆盖恢复结束（或中止）后重新开放入队：
//   - 若先前超时的 PauseAndDrain 尚有旧工作协程正在收尾，先等待其完全退出确保单写者不变量；
//   - 重新从 jm_domain_meta 加载 generation 并清空旧幂等缓存，随后启动全新工作协程；
//   - 若域已 Close，则 Resume 为安全空操作。
func (d *SQLLogsDomain) Resume() {
	if d == nil {
		return
	}

	d.qMu.Lock()
	if d.state == queueStateClosed || d.state == queueStateRunning {
		d.qMu.Unlock()
		return
	}
	prevDone := d.workerDone
	d.qMu.Unlock()

	if prevDone != nil {
		<-prevDone
	}

	if d.store != nil && d.store.DB() != nil {
		_ = d.Reload(context.Background())
	}

	d.qMu.Lock()
	defer d.qMu.Unlock()
	if d.state != queueStatePaused {
		return
	}
	d.startWorkerLocked()
}

// Close 幂等执行正常停机：立即关闭入队、在有界 ctx 内排空剩余队列并等待工作协程退出（零协程泄漏）。
func (d *SQLLogsDomain) Close(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	d.qMu.Lock()
	prevState := d.state
	d.state = queueStateClosed
	d.forceFlush = true
	doneCh := d.workerDone
	stopSleepCh := d.stopSleepCh
	if prevState != queueStatePaused {
		d.signalWorkerLocked()
	}
	d.qMu.Unlock()

	if doneCh == nil {
		return nil
	}
	select {
	case <-doneCh:
		return nil
	default:
	}
	select {
	case <-doneCh:
		return nil
	case <-ctx.Done():
		// 停机等待超时：唤醒可能处于重试退避中的工作协程使其尽快结束，避免后台协程泄漏。
		d.closeStopSleep(stopSleepCh)
		return ctx.Err()
	}
}

func (d *SQLLogsDomain) closeStopSleep(ch chan struct{}) {
	if ch == nil {
		return
	}
	d.qMu.Lock()
	if d.stopSleepCh == ch {
		close(ch)
		d.stopSleepCh = nil
	}
	d.qMu.Unlock()
}

func (d *SQLLogsDomain) startWorkerLocked() {
	doneCh := make(chan struct{})
	stopSleepCh := make(chan struct{})
	d.workerDone = doneCh
	d.stopSleepCh = stopSleepCh
	d.state = queueStateRunning
	d.forceFlush = false
	go d.runWorker(doneCh, stopSleepCh)
}

func (d *SQLLogsDomain) signalWorkerLocked() {
	select {
	case d.notifyCh <- struct{}{}:
	default:
	}
}

func (d *SQLLogsDomain) removeFlushWaiter(ch chan struct{}) {
	d.qMu.Lock()
	for i := range d.flushWaiters {
		if d.flushWaiters[i].ch == ch {
			d.flushWaiters = append(d.flushWaiters[:i], d.flushWaiters[i+1:]...)
			break
		}
	}
	d.qMu.Unlock()
}

func (d *SQLLogsDomain) closeWaitersLocked(upTo uint64) {
	if len(d.flushWaiters) == 0 {
		return
	}
	kept := d.flushWaiters[:0]
	for _, w := range d.flushWaiters {
		if w.target <= upTo {
			close(w.ch)
			continue
		}
		kept = append(kept, w)
	}
	d.flushWaiters = kept
}

func (d *SQLLogsDomain) runWorker(doneCh chan struct{}, stopSleepCh chan struct{}) {
	defer func() {
		d.qMu.Lock()
		if d.state == queueStateDraining {
			d.state = queueStatePaused
		}
		d.forceFlush = false
		d.processedSeq = d.enqueueSeq
		d.closeWaitersLocked(d.processedSeq)
		d.qMu.Unlock()
		close(doneCh)
	}()

	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
	}
	defer stopTimer()

	timerFired := false
	for {
		batch, waitFor, shouldExit := d.popOrPlan(timerFired)
		timerFired = false
		if shouldExit {
			return
		}
		if len(batch) > 0 {
			stopTimer()
			d.flushBatch(batch, stopSleepCh)
			d.markBatchProcessed(uint64(len(batch)))
			continue
		}
		stopTimer()
		if waitFor > 0 {
			timer = time.NewTimer(waitFor)
			timerCh = timer.C
		}
		select {
		case <-d.notifyCh:
		case <-timerCh:
			timerFired = true
		}
	}
}

func (d *SQLLogsDomain) popOrPlan(timerFired bool) (batch []storage.CallLogRow, waitFor time.Duration, shouldExit bool) {
	d.qMu.Lock()
	defer d.qMu.Unlock()

	if len(d.queue) == 0 {
		d.forceFlush = false
		if d.state == queueStateDraining || d.state == queueStateClosed {
			return nil, 0, true
		}
		return nil, 0, false
	}

	draining := d.state == queueStateDraining || d.state == queueStateClosed
	shouldFlushNow := draining || d.forceFlush || timerFired || len(d.queue) >= d.cfg.BatchSize
	if !shouldFlushNow {
		elapsed := time.Since(d.queue[0].enqueuedAt)
		if elapsed >= d.cfg.FlushInterval {
			shouldFlushNow = true
		} else {
			return nil, d.cfg.FlushInterval - elapsed, false
		}
	}

	n := len(d.queue)
	if n > d.cfg.BatchSize {
		n = d.cfg.BatchSize
	}
	batch = make([]storage.CallLogRow, n)
	for i := 0; i < n; i++ {
		batch[i] = d.queue[i].row
	}
	// 清空已弹出槽位，避免大字符串滞留切片底层数组。
	clear(d.queue[:n])
	remaining := len(d.queue) - n
	if remaining == 0 {
		d.queue = d.queue[:0]
		d.forceFlush = false
	} else {
		copy(d.queue, d.queue[n:])
		clear(d.queue[remaining:])
		d.queue = d.queue[:remaining]
	}
	return batch, 0, false
}

func (d *SQLLogsDomain) markBatchProcessed(count uint64) {
	d.qMu.Lock()
	d.processedSeq += count
	d.closeWaitersLocked(d.processedSeq)
	d.qMu.Unlock()
}

func (d *SQLLogsDomain) flushBatch(batch []storage.CallLogRow, stopSleepCh chan struct{}) {
	// 按数据库安全参数上限拆批（<= 100 行/多行 INSERT）。
	for start := 0; start < len(batch); start += maxSQLInsertChunkRows {
		end := start + maxSQLInsertChunkRows
		if end > len(batch) {
			end = len(batch)
		}
		d.writeChunkWithRetry(batch[start:end], stopSleepCh)
	}
}

func (d *SQLLogsDomain) writeChunkWithRetry(chunk []storage.CallLogRow, stopSleepCh chan struct{}) {
	maxAttempts := 1 + d.cfg.MaxRetries
	var (
		lastErr       error
		uncertainSeen bool
	)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-stopSleepCh:
				// 停机强中止等待：立即结束剩余重试并记入实际未写入行数。
				d.recordWriteDrop(chunk, lastErr, uncertainSeen)
				return
			default:
			}
			d.retries.Add(1)
			backoff := retryBackoffDuration(d.cfg.BaseRetryBackoff, attempt-1)
			if backoff > 0 {
				t := time.NewTimer(backoff)
				select {
				case <-t.C:
				case <-stopSleepCh:
					if !t.Stop() {
						select {
						case <-t.C:
						default:
						}
					}
					d.recordWriteDrop(chunk, lastErr, uncertainSeen)
					return
				}
			}
		}

		// 独立有界写库上下文：绝不复用 HTTP 请求上下文。
		writeCtx, cancel := context.WithTimeout(context.Background(), d.cfg.WriteTimeout)
		err := d.writeBatch(writeCtx, chunk)
		cancel()

		if err == nil {
			d.flushed.Add(int64(len(chunk)))
			d.batches.Add(1)
			d.notifyBatchFlushed()
			return
		}
		lastErr = err
		if isCommitUncertainError(err) {
			uncertainSeen = true
		}
	}

	d.recordWriteDrop(chunk, lastErr, uncertainSeen)
}

func (d *SQLLogsDomain) recordWriteDrop(chunk []storage.CallLogRow, lastErr error, uncertain bool) {
	delta := int64(len(chunk))
	d.droppedWriteFailed.Add(delta)
	reason := "write_failed"
	if uncertain || isCommitUncertainError(lastErr) {
		d.uncertainCommits.Add(delta)
		reason = "commit_uncertain"
	}
	d.qMu.Lock()
	depth := len(d.queue)
	d.qMu.Unlock()

	errMsg := ""
	if lastErr != nil {
		errMsg = observability.RedactAuth(lastErr.Error(), 500)
	}
	d.maybeEmitAlert(reason, delta, depth, errMsg)
}

func (d *SQLLogsDomain) writeBatch(ctx context.Context, rows []storage.CallLogRow) error {
	if d.cfg.BatchWriter != nil {
		return d.cfg.BatchWriter(ctx, rows)
	}
	if d.store == nil || d.store.DB() == nil {
		return &LogsWriteNotEnabledError{}
	}
	if len(rows) == 0 {
		return nil
	}
	return d.store.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "log_id_hash"}},
			DoNothing: true,
		}).Create(&rows).Error
	})
}

func (d *SQLLogsDomain) maybeEmitAlert(reason string, droppedDelta int64, queueDepth int, lastErr string) {
	if d.cfg.OnAlert == nil {
		return
	}
	now := d.now()

	d.alertMu.Lock()
	d.pendingAlertDrops += droppedDelta
	if !d.lastAlertAt.IsZero() && d.cfg.AlertInterval > 0 && now.Sub(d.lastAlertAt) < d.cfg.AlertInterval {
		d.alertMu.Unlock()
		return
	}
	d.lastAlertAt = now
	reportDelta := d.pendingAlertDrops
	d.pendingAlertDrops = 0
	d.alertMu.Unlock()

	alert := AsyncLogAlert{
		Time:               now,
		Reason:             reason,
		DroppedDelta:       reportDelta,
		QueueDepth:         queueDepth,
		QueueCapacity:      d.cfg.QueueCapacity,
		DroppedFull:        d.droppedFull.Load(),
		DroppedWriteFailed: d.droppedWriteFailed.Load(),
		UncertainCommits:   d.uncertainCommits.Load(),
		LastError:          lastErr,
	}
	// 在全部锁外触发独立告警回调，避免锁重入与日志递归阻塞。
	d.cfg.OnAlert(alert)
}

// Delete 按 log_id_hash 在短事务中删除匹配的调用日志行，校验 expected_generation 与幂等键，
// 仅在真实删除行数 > 0 时推进 jm_domain_meta generation。
// 删除前若异步队列处于运行态会先排空当前已入队批次，避免“先删后刷”竞态。
func (d *SQLLogsDomain) Delete(ctx context.Context, ids []string, meta WriteMeta, actor Actor) (DeleteResult, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return DeleteResult{}, &LogsWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return DeleteResult{}, err
	}
	targets := normalizeLogIDs(ids)
	if len(targets) == 0 {
		gen := d.Generation()
		return DeleteResult{
			Removed:            0,
			Generation:         gen,
			CurrentGeneration:  gen,
			PreviousGeneration: gen,
		}, nil
	}

	// 先排空此前已入队的异步日志批次，避免目标 ID 仍在队列中并在 DELETE 后才落库。
	if err := d.Flush(ctx); err != nil {
		return DeleteResult{}, err
	}

	sortedIDs := idsMapToList(targets)
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := logsFingerprint(actor.ID, "delete_logs", map[string]any{"ids": sortedIDs})

	d.deleteMu.Lock()
	defer d.deleteMu.Unlock()

	if err := ctx.Err(); err != nil {
		return DeleteResult{}, err
	}

	d.metaMu.Lock()
	if rec, idemErr := d.checkIdemLocked(key, actor.ID, fp); idemErr != nil {
		d.metaMu.Unlock()
		return DeleteResult{}, idemErr
	} else if rec != nil {
		res := DeleteResult{
			Removed:            rec.Removed,
			Generation:         rec.Generation,
			CurrentGeneration:  d.gen,
			PreviousGeneration: rec.PreviousGeneration,
			Idempotent:         true,
			Degraded:           rec.Degraded,
			SnapshotID:         rec.SnapshotID,
		}
		d.metaMu.Unlock()
		return res, nil
	}
	d.metaMu.Unlock()

	hashes := make([]string, 0, len(sortedIDs))
	for _, id := range sortedIDs {
		hashes = append(hashes, storage.HashKeySHA256(id))
	}

	var (
		prevGen             uint64
		nextGen             uint64
		removed             int
		conflictErr         *LogsGenerationConflictError
		deletedCallAffected bool
	)

	nowMs := d.now().UTC().UnixMilli()
	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		curGen, readErr := readLogsDomainGenerationInTx(tx)
		if readErr != nil {
			return readErr
		}
		prevGen = curGen
		nextGen = curGen
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != curGen {
			conflictErr = &LogsGenerationConflictError{
				Domain:   "logs",
				Expected: *meta.ExpectedGeneration,
				Current:  curGen,
			}
			return conflictErr
		}

		// 删除前在同事务内抓取实际命中的 log_type='call' 行（超阈值后仅置位失效标记，避免大批量重算与内存膨胀）。
		var (
			deletedCallRows []callLogStatsSourceRow
			forceInvalidate bool
		)
		for start := 0; start < len(hashes); start += sqlLogsDeleteChunkSize {
			end := start + sqlLogsDeleteChunkSize
			if end > len(hashes) {
				end = len(hashes)
			}
			chunk := hashes[start:end]
			if !forceInvalidate {
				var matched []callLogStatsSourceRow
				if qErr := tx.Table(storage.TableCallLogs).
					Select(callLogStatsSelectCols).
					Where("log_id_hash IN ? AND log_type = ?", chunk, "call").
					Scan(&matched).Error; qErr != nil {
					return qErr
				}
				if len(matched) > 0 {
					deletedCallAffected = true
					if len(deletedCallRows)+len(matched) > callStatsDeleteDirectLimit {
						forceInvalidate = true
						deletedCallRows = nil
					} else {
						deletedCallRows = append(deletedCallRows, matched...)
					}
				}
			}

			res := tx.Where("log_id_hash IN ?", chunk).Delete(&storage.CallLogRow{})
			if res.Error != nil {
				return res.Error
			}
			removed += int(res.RowsAffected)
		}

		if removed > 0 {
			if forceInvalidate {
				if _, invErr := d.store.InvalidateCallStatsTx(tx, nowMs); invErr != nil {
					return invErr
				}
			} else if len(deletedCallRows) > 0 {
				if statsErr := reconcileCallStatsOnDeleteTx(d.store, tx, deletedCallRows, nowMs); statsErr != nil {
					return statsErr
				}
			}

			p, n, genErr := d.store.NextDomainGeneration(tx, storage.DomainLogs, nowMs)
			if genErr != nil {
				return genErr
			}
			prevGen, nextGen = p, n
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "call_logs",
			TargetLabel: fmt.Sprintf("清理调用日志 %d 条", removed),
			ScopeKind:   "ids",
			Scope: map[string]any{
				"requested_count":       len(sortedIDs),
				"removed_count":         removed,
				"deleted_call_affected": deletedCallAffected,
			},
			Diff: map[string]any{
				"removed": removed,
			},
			Summary:            fmt.Sprintf("主动清理日志：请求 %d 条，实际删除 %d 条", len(sortedIDs), removed),
			SkipIdempotencyKey: removed == 0,
		})
	})
	if conflictErr != nil {
		d.metaMu.Lock()
		d.gen = conflictErr.Current
		d.metaMu.Unlock()
		return DeleteResult{}, conflictErr
	}
	if txErr != nil {
		return DeleteResult{}, txErr
	}

	d.metaMu.Lock()
	d.gen = nextGen
	if removed == 0 {
		d.metaMu.Unlock()
		return DeleteResult{
			Removed:            0,
			Generation:         prevGen,
			CurrentGeneration:  prevGen,
			PreviousGeneration: prevGen,
		}, nil
	}

	snapshotID := storage.HashKeySHA256(fmt.Sprintf("logs-delete:%d:%d:%s", nextGen, removed, fp))
	if key != "" {
		d.storeIdemLocked(key, logsIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "delete_logs",
			Removed:            removed,
			Generation:         nextGen,
			PreviousGeneration: prevGen,
			SnapshotID:         snapshotID,
		})
	}
	d.metaMu.Unlock()

	result := DeleteResult{
		Removed:            removed,
		Generation:         nextGen,
		CurrentGeneration:  nextGen,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
	}
	if deletedCallAffected {
		d.notifyBatchFlushed()
	}
	d.emitAudit(&AuditEvent{
		Domain:             "logs",
		Action:             "delete_logs",
		Actor:              actor.ID,
		Fingerprint:        fp,
		Count:              removed,
		Generation:         nextGen,
		CurrentGeneration:  nextGen,
		PreviousGeneration: prevGen,
		SnapshotID:         snapshotID,
		RequestID:          actor.RequestID,
		TraceID:            actor.TraceID,
		Result:             "ok",
	})
	return result, nil
}

// QueryLogs 基于 jm_call_logs 索引执行分页查询，按 created_at_ms DESC, seq_id DESC 排序，
// 并以 SQL GROUP BY 计算筛选窗口内的 facets 与 stats（不加载整表 detail_json）。
// 数据库故障时如实返回错误，绝不静默掩盖为空列表。
func (d *SQLLogsDomain) QueryLogs(ctx context.Context, q LogQuery) (LogPageResult, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return LogPageResult{}, &LogsWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return LogPageResult{}, err
	}

	limit := q.Limit
	if limit <= 0 {
		limit = defaultLogsQueryLimit
	}
	if limit > maxLogsQueryLimit {
		limit = maxLogsQueryLimit
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	baseQuery := func() *gorm.DB {
		return applyLogQueryFilters(d.store.DB().WithContext(ctx).Model(&storage.CallLogRow{}), q)
	}

	var total int64
	if err := baseQuery().Count(&total).Error; err != nil {
		return LogPageResult{}, fmt.Errorf("logs sql query count: %w", err)
	}

	facets := map[string]map[string]int{
		"statuses":  {},
		"endpoints": {},
		"models":    {},
		"accounts":  {},
	}
	stats := map[string]int{
		"total":   int(total),
		"success": 0,
		"failed":  0,
		"limited": 0,
		"image":   0,
	}

	if total == 0 {
		return LogPageResult{
			Items:   []map[string]any{},
			Total:   0,
			HasMore: false,
			Facets:  facets,
			Stats:   stats,
		}, nil
	}

	var rows []storage.CallLogRow
	if int64(offset) < total {
		if err := baseQuery().
			Order("created_at_ms DESC, seq_id DESC").
			Limit(limit).
			Offset(offset).
			Find(&rows).Error; err != nil {
			return LogPageResult{}, fmt.Errorf("logs sql query page: %w", err)
		}
	}

	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, callLogRowToMap(row))
	}

	// Facets 与 Stats 走 SQL GROUP BY，避免全表读取 detail_json。
	type facetRow struct {
		Val string `gorm:"column:val"`
		Cnt int64  `gorm:"column:cnt"`
	}

	var statusFacets []facetRow
	if err := baseQuery().
		Select("status_bucket AS val, COUNT(*) AS cnt").
		Group("status_bucket").
		Scan(&statusFacets).Error; err != nil {
		return LogPageResult{}, fmt.Errorf("logs sql query status facets: %w", err)
	}
	for _, r := range statusFacets {
		bucket := strings.TrimSpace(r.Val)
		if bucket == "" {
			bucket = "unknown"
		}
		cnt := int(r.Cnt)
		facets["statuses"][bucket] += cnt
		switch bucket {
		case "success":
			stats["success"] += cnt
		case "failed":
			stats["failed"] += cnt
		case "limited":
			stats["limited"] += cnt
		}
	}

	var endpointFacets []facetRow
	if err := baseQuery().
		Select("endpoint AS val, COUNT(*) AS cnt").
		Where("endpoint <> ?", "").
		Group("endpoint").
		Scan(&endpointFacets).Error; err != nil {
		return LogPageResult{}, fmt.Errorf("logs sql query endpoint facets: %w", err)
	}
	for _, r := range endpointFacets {
		if r.Val != "" {
			facets["endpoints"][r.Val] += int(r.Cnt)
		}
	}

	var modelFacets []facetRow
	if err := baseQuery().
		Select("model AS val, COUNT(*) AS cnt").
		Where("model <> ?", "").
		Group("model").
		Scan(&modelFacets).Error; err != nil {
		return LogPageResult{}, fmt.Errorf("logs sql query model facets: %w", err)
	}
	for _, r := range modelFacets {
		if r.Val != "" {
			facets["models"][r.Val] += int(r.Cnt)
		}
	}

	var accountFacets []facetRow
	if err := baseQuery().
		Select("account_id AS val, COUNT(*) AS cnt").
		Where("account_id <> ?", "").
		Group("account_id").
		Scan(&accountFacets).Error; err != nil {
		return LogPageResult{}, fmt.Errorf("logs sql query account facets: %w", err)
	}
	for _, r := range accountFacets {
		if r.Val != "" {
			facets["accounts"][r.Val] += int(r.Cnt)
		}
	}

	var imageCount int64
	if err := baseQuery().
		Where("LOWER(endpoint) LIKE ? OR (LOWER(endpoint) LIKE ? AND LOWER(model) LIKE ?)",
			"%/images/%", "%/v1/chat%", "%image%").
		Count(&imageCount).Error; err != nil {
		return LogPageResult{}, fmt.Errorf("logs sql query image stat: %w", err)
	}
	stats["image"] = int(imageCount)

	return LogPageResult{
		Items:   items,
		Total:   int(total),
		HasMore: int64(offset+len(items)) < total,
		Facets:  facets,
		Stats:   stats,
	}, nil
}

func applyLogQueryFilters(tx *gorm.DB, q LogQuery) *gorm.DB {
	if v := strings.TrimSpace(q.Type); v != "" {
		tx = tx.Where("log_type = ?", v)
	}
	if v := strings.ToLower(strings.TrimSpace(q.Channel)); v != "" && v != "all" {
		tx = tx.Where("LOWER(channel_id) = ?", v)
	}
	if v := strings.TrimSpace(q.StartDate); v != "" {
		tx = tx.Where("date_str >= ?", v)
	}
	if v := strings.TrimSpace(q.EndDate); v != "" {
		tx = tx.Where("date_str <= ?", v)
	}
	if v := strings.ToLower(strings.TrimSpace(q.Status)); v != "" {
		tx = tx.Where("status_bucket = ?", v)
	}
	if v := strings.TrimSpace(q.Endpoint); v != "" {
		tx = tx.Where("endpoint = ?", v)
	}
	if v := strings.TrimSpace(q.Model); v != "" {
		tx = tx.Where("model = ?", v)
	}
	if v := strings.TrimSpace(q.Account); v != "" {
		tx = tx.Where("account_id = ?", v)
	}
	if v := strings.TrimSpace(q.ConversationID); v != "" {
		tx = tx.Where("conversation_id = ?", v)
	}
	if v := strings.ToLower(strings.TrimSpace(q.Search)); v != "" {
		// 使用感叹号 '!' 作为 ESCAPE 字符，确保 SQLite / MySQL / PostgreSQL 语义完全一致。
		like := "%" + escapeSQLLike(v) + "%"
		tx = tx.Where(
			"(LOWER(log_id) LIKE ? ESCAPE '!' OR LOWER(summary) LIKE ? ESCAPE '!' OR LOWER(endpoint) LIKE ? ESCAPE '!' OR LOWER(model) LIKE ? ESCAPE '!' OR LOWER(account_id) LIKE ? ESCAPE '!' OR LOWER(conversation_id) LIKE ? ESCAPE '!' OR LOWER(trace_id) LIKE ? ESCAPE '!' OR LOWER(detail_json) LIKE ? ESCAPE '!')",
			like, like, like, like, like, like, like, like,
		)
	}
	return tx
}

func (d *SQLLogsDomain) checkIdemLocked(key, actorID, fp string) (*logsIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copied := rec
			return &copied, nil
		}
		return nil, &LogsIdempotencyConflictError{Key: key}
	}
	return nil, nil
}

func (d *SQLLogsDomain) storeIdemLocked(key string, rec logsIdemRecord) {
	if d.idem == nil {
		d.idem = map[string]logsIdemRecord{}
	}
	d.idem[key] = rec
	d.idemOrder = append(d.idemOrder, key)
	if len(d.idem) <= logsIdemMaxRecords {
		return
	}
	for len(d.idem) > logsIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

func readLogsDomainGenerationInTx(tx *gorm.DB) (uint64, error) {
	var row storage.DomainMetaRow
	err := tx.Where("domain = ?", storage.DomainLogs).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.Generation, nil
}

func buildCallLogRow(sanitized map[string]any, fallbackNow time.Time, maxRecordBytes int) storage.CallLogRow {
	fullID := strings.TrimSpace(asLogMapString(sanitized["id"]))
	if fullID == "" {
		fullID = newCallLogID()
	}
	// 先按列宽截断至 128 runes 再计算哈希，确保库内 log_id_hash 与返回给调用方的 log_id 严格一致（可被 Delete 精确命中）。
	logID := truncateUTF8Log(fullID, 128)
	logType := firstNonEmptyString(strings.TrimSpace(asLogMapString(sanitized["type"])), "call")
	timeStr := strings.TrimSpace(asLogMapString(sanitized["time"]))
	if timeStr == "" {
		timeStr = fallbackNow.In(callLogZone).Format("2006-01-02 15:04:05")
	}
	dateStr := fallbackNow.In(callLogZone).Format("2006-01-02")
	if len(timeStr) >= 10 && timeStr[4] == '-' && timeStr[7] == '-' {
		dateStr = timeStr[:10]
	}
	createdAtMs := parseCallLogTimeMs(timeStr, fallbackNow)

	detail, _ := sanitized["detail"].(map[string]any)
	if detail == nil {
		detail = map[string]any{}
	}

	statusCode := firstNonZeroInt(
		parseLogInt(detail["http_status"]),
		parseLogInt(detail["status_code"]),
	)
	statusBucket := deriveLogStatusBucket(detail, statusCode)
	endpoint := detailString(detail, "endpoint")
	model := detailString(detail, "model")
	channelID := strings.ToLower(strings.TrimSpace(firstNonEmptyString(
		detailString(detail, "channel"),
		detailString(detail, "channel_id"),
		asLogMapString(sanitized["channel"]),
		asLogMapString(sanitized["channel_id"]),
	)))
	accountID := firstNonEmptyString(
		detailString(detail, "account_email"),
		detailString(detail, "account_id"),
		detailString(detail, "key_id"),
		detailString(detail, "identity_id"),
	)
	conversationID := detailString(detail, "conversation_id")
	traceID := detailString(detail, "trace_id")

	summaryLimit := 512
	if maxRecordBytes > 0 && maxRecordBytes/4 < summaryLimit && maxRecordBytes/4 >= 32 {
		summaryLimit = maxRecordBytes / 4
	}
	summary := truncateUTF8Log(strings.TrimSpace(asLogMapString(sanitized["summary"])), summaryLimit)
	detailJSON := boundDetailJSON(detail, maxRecordBytes)

	return storage.CallLogRow{
		LogID:          logID,
		LogIDHash:      storage.HashKeySHA256(logID),
		LogType:        truncateUTF8Log(logType, 32),
		TimeStr:        truncateUTF8Log(timeStr, 32),
		DateStr:        truncateUTF8Log(dateStr, 16),
		CreatedAtMs:    createdAtMs,
		StatusCode:     statusCode,
		StatusBucket:   truncateUTF8Log(statusBucket, 32),
		Endpoint:       truncateUTF8Log(endpoint, 128),
		Model:          truncateUTF8Log(model, 128),
		ChannelID:      truncateUTF8Log(channelID, 32),
		AccountID:      truncateUTF8Log(accountID, 128),
		ConversationID: truncateUTF8Log(conversationID, 128),
		TraceID:        truncateUTF8Log(traceID, 128),
		Summary:        summary,
		DetailJSON:     storage.JSONText(detailJSON),
	}
}

func callLogRowToMap(row storage.CallLogRow) map[string]any {
	detail := map[string]any{}
	if strings.TrimSpace(string(row.DetailJSON)) != "" {
		var parsed map[string]any
		if err := jsonio.Unmarshal([]byte(row.DetailJSON), &parsed); err == nil && parsed != nil {
			detail = parsed
		}
	}
	if _, ok := detail["endpoint"]; !ok && row.Endpoint != "" {
		detail["endpoint"] = row.Endpoint
	}
	if _, ok := detail["model"]; !ok && row.Model != "" {
		detail["model"] = row.Model
	}
	if _, ok := detail["status"]; !ok && row.StatusBucket != "" {
		detail["status"] = row.StatusBucket
	}
	if _, ok := detail["http_status"]; !ok && row.StatusCode != 0 {
		detail["http_status"] = row.StatusCode
	}
	if _, ok := detail["channel"]; !ok && row.ChannelID != "" {
		detail["channel"] = row.ChannelID
	}
	if _, ok := detail["account_id"]; !ok && row.AccountID != "" {
		detail["account_id"] = row.AccountID
	}
	if _, ok := detail["conversation_id"]; !ok && row.ConversationID != "" {
		detail["conversation_id"] = row.ConversationID
	}
	if _, ok := detail["trace_id"]; !ok && row.TraceID != "" {
		detail["trace_id"] = row.TraceID
	}

	// 二次脱敏兜底（保留安全元数据如 api_key_id / token:<10hex> 不透明账号标识）。
	return sanitizeLogMap(map[string]any{
		"id":      row.LogID,
		"time":    row.TimeStr,
		"type":    firstNonEmptyString(row.LogType, "call"),
		"summary": row.Summary,
		"detail":  detail,
	})
}

// boundDetailJSON 将脱敏后的 detail 编码为合法 JSON 并严格封顶至 maxBytes 以内，
// 防止超长错误栈或大文本撑爆异步日志队列与数据库行体积。
func boundDetailJSON(detail map[string]any, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = DefaultLogMaxRecordBytes
	}
	if len(detail) == 0 {
		return "{}"
	}
	if raw, err := json.Marshal(detail); err == nil && len(raw) <= maxBytes {
		return string(raw)
	}

	// 逐级收紧 detail 内长字符串字段并标注 _truncated。
	for _, capLen := range []int{512, 256, 128, 64} {
		trimmed := truncateLogValueStrings(detail, capLen).(map[string]any)
		trimmed["_truncated"] = true
		if raw, err := json.Marshal(trimmed); err == nil && len(raw) <= maxBytes {
			return string(raw)
		}
	}

	// 仍超限时仅保留核心排障元数据字段并封顶字符串长度。
	coreKeys := []string{
		"endpoint", "status", "http_status", "status_code", "error_code", "error",
		"channel", "line", "model", "operation", "account_id", "account_email",
		"api_key_id", "key_id", "task_id", "request_id", "trace_id", "conversation_id",
		"duration_ms", "elapsed_ms", "proxy_source",
	}
	compact := map[string]any{"_truncated": true}
	for _, key := range coreKeys {
		if val, ok := detail[key]; ok {
			compact[key] = truncateLogValueStrings(val, 64)
		}
	}
	if raw, err := json.Marshal(compact); err == nil && len(raw) <= maxBytes {
		return string(raw)
	}

	// 极端小上限兜底：只保留 _truncated 标记，保证合法 JSON 且 <= maxBytes。
	minimal := `{"_truncated":true}`
	if len(minimal) <= maxBytes {
		return minimal
	}
	return "{}"
}

func truncateLogValueStrings(val any, maxRunes int) any {
	switch typed := val.(type) {
	case string:
		if utf8.RuneCountInString(typed) <= maxRunes {
			return typed
		}
		if maxRunes <= 12 {
			return truncateUTF8Log(typed, maxRunes)
		}
		return truncateUTF8Log(typed, maxRunes-12) + "...[trimmed]"
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = truncateLogValueStrings(v, maxRunes)
		}
		return out
	case []any:
		limit := len(typed)
		if limit > 16 {
			limit = 16
		}
		out := make([]any, limit)
		for i := 0; i < limit; i++ {
			out[i] = truncateLogValueStrings(typed[i], maxRunes)
		}
		return out
	case []string:
		limit := len(typed)
		if limit > 16 {
			limit = 16
		}
		out := make([]string, limit)
		for i := 0; i < limit; i++ {
			out[i] = truncateLogValueStrings(typed[i], maxRunes).(string)
		}
		return out
	default:
		return val
	}
}

func deriveLogStatusBucket(detail map[string]any, statusCode int) string {
	status := strings.ToLower(detailString(detail, "status"))
	errorCode := strings.ToLower(detailString(detail, "error_code"))
	failureCode := strings.ToLower(detailString(detail, "failure_code"))
	if isLogLimitedToken(status, errorCode, failureCode) || statusCode == 429 {
		return "limited"
	}
	if status == "success" {
		return "success"
	}
	if status == "text_review" && errorCode == "" && failureCode == "" {
		return "unknown"
	}
	if status != "" || detailString(detail, "error") != "" || errorCode != "" || failureCode != "" {
		return "failed"
	}
	if statusCode >= 200 && statusCode < 300 {
		return "success"
	}
	if statusCode >= 400 {
		return "failed"
	}
	return "unknown"
}

func isLogLimitedToken(values ...string) bool {
	for _, value := range values {
		if value == "429" ||
			strings.Contains(value, "rate_limit") ||
			strings.Contains(value, "quota") ||
			strings.Contains(value, "limited") ||
			strings.Contains(value, "限流") {
			return true
		}
	}
	return false
}

func isCommitUncertainError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset")
}

func retryBackoffDuration(base time.Duration, shift int) time.Duration {
	if base <= 0 {
		return 0
	}
	if shift < 0 {
		shift = 0
	}
	if shift > 10 {
		shift = 10
	}
	d := base << uint(shift)
	if d > maxRetryBackoffCap {
		return maxRetryBackoffCap
	}
	return d
}

func parseCallLogTimeMs(timeStr string, fallback time.Time) int64 {
	s := strings.TrimSpace(timeStr)
	if s != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC().UnixMilli()
			}
		}
		for _, layout := range []string{"2006-01-02 15:04:05.000", "2006-01-02 15:04:05", "2006-01-02"} {
			if t, err := time.ParseInLocation(layout, s, callLogZone); err == nil {
				return t.UTC().UnixMilli()
			}
		}
	}
	return fallback.UTC().UnixMilli()
}

func detailString(detail map[string]any, key string) string {
	if detail == nil {
		return ""
	}
	return strings.TrimSpace(asLogMapString(detail[key]))
}

func asLogMapString(val any) string {
	switch typed := val.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		text := fmt.Sprint(typed)
		if text == "<nil>" {
			return ""
		}
		return text
	}
}

func parseLogInt(val any) int {
	switch typed := val.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return n
		}
	}
	return 0
}

func firstNonZeroInt(values ...int) int {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func escapeSQLLike(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}

func truncateUTF8Log(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var (
	_ LogRepository      = (*SQLLogsDomain)(nil)
	_ CallAppender       = (*SQLLogsDomain)(nil)
	_ LogQueryRepository = (*SQLLogsDomain)(nil)
)
