package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// DefaultCallStatsBatchSize 是每批读取并聚合 jm_call_logs 的默认行数上限。
	DefaultCallStatsBatchSize = 500
	// DefaultCallStatsTickInterval 是后台低优先级统计工作协程的默认轮询周期。
	DefaultCallStatsTickInterval = 1 * time.Second
	// DefaultCallStatsBackfillBudgetPerTick 限制每轮在优先追新之后用于补历史的最大批次数。
	DefaultCallStatsBackfillBudgetPerTick = 2
	// DefaultCallStatsMinuteRetentionHours 是派生分钟桶默认保留时长（>=25h 留 1h 安全余量，用于滚动 24h 边界）。
	DefaultCallStatsMinuteRetentionHours = 26
	// MinCallStatsMinuteRetentionHours 强制派生分钟桶至少保留 25 小时（1500 分钟）。
	MinCallStatsMinuteRetentionHours = 25
	// DefaultCallStatsMaxReadConcurrency 是概览统计查询的最大并发数据库读取数。
	DefaultCallStatsMaxReadConcurrency = 8
	// DefaultCallStatsQueryTimeout 是单次概览统计查询的默认超时上限。
	DefaultCallStatsQueryTimeout = 5 * time.Second
	// DefaultCallStatsWriteTimeout 是后台单批写派生统计表的独立超时上限。
	DefaultCallStatsWriteTimeout = 5 * time.Second
	// DefaultCallStatsLagRowThreshold 判定 live_cursor 落后超过该序号差为 lagging。
	DefaultCallStatsLagRowThreshold uint64 = 2000
	// DefaultCallStatsLagAgeThreshold 判定仍有未消费日志且水位落后超过该时长为 lagging。
	DefaultCallStatsLagAgeThreshold = 2 * time.Minute
	// DefaultCallStatsCleanupBatchSize 限制每次后台小批删除过期派生分钟桶或旧代桶的行数。
	DefaultCallStatsCleanupBatchSize = 500

	// callStatsMaxValidDurationMs 限制单条日志有效耗时的合理上界（24 小时 = 86,400,000 ms）。
	callStatsMaxValidDurationMs int64 = 86_400_000
	// callStatsDeleteDirectLimit 超过该数量调用日志同事务删除时直接切换失效代次重建，避免长写锁。
	callStatsDeleteDirectLimit = 200

	callStatsMinBackoff = 200 * time.Millisecond
	callStatsMaxBackoff = 30 * time.Second
	callStatsCASRetries = 2
)

var (
	// ErrCallStatsNotReady 表示派生调用统计存储尚未初始化或不可用。
	ErrCallStatsNotReady = errors.New("logs: call stats not ready")
	// ErrCallStatsPaused 表示派生调用统计正因维护/恢复处于暂停状态。
	ErrCallStatsPaused = errors.New("logs: call stats paused")
	// ErrCallStatsBusy 表示并发概览统计查询已满或修订号持续高频变更。
	ErrCallStatsBusy = errors.New("logs: call stats query busy")
	// ErrCallStatsUnavailable 表示底层数据库暂时不可用导致统计查询失败。
	ErrCallStatsUnavailable = errors.New("logs: call stats unavailable")

	errCallStatsCASConflict = errors.New("logs: call stats cas conflict")
)

// CallStatsConfig 控制历史调用统计增量聚合与查询引擎的有界运行参数。
type CallStatsConfig struct {
	BatchSize             int
	TickInterval          time.Duration
	BackfillBudgetPerTick int
	MinuteRetentionHours  int
	MaxReadConcurrency    int
	QueryTimeout          time.Duration
	WriteTimeout          time.Duration
	LagRowThreshold       uint64
	LagAgeThreshold       time.Duration
	CleanupBatchSize      int
	Now                   func() time.Time
}

func normalizeCallStatsConfig(cfg CallStatsConfig) CallStatsConfig {
	out := cfg
	if out.BatchSize <= 0 {
		out.BatchSize = DefaultCallStatsBatchSize
	}
	if out.TickInterval <= 0 {
		out.TickInterval = DefaultCallStatsTickInterval
	}
	if out.BackfillBudgetPerTick <= 0 {
		out.BackfillBudgetPerTick = DefaultCallStatsBackfillBudgetPerTick
	}
	if out.MinuteRetentionHours <= 0 {
		out.MinuteRetentionHours = DefaultCallStatsMinuteRetentionHours
	} else if out.MinuteRetentionHours < MinCallStatsMinuteRetentionHours {
		out.MinuteRetentionHours = MinCallStatsMinuteRetentionHours
	}
	if out.MaxReadConcurrency <= 0 {
		out.MaxReadConcurrency = DefaultCallStatsMaxReadConcurrency
	}
	if out.QueryTimeout <= 0 {
		out.QueryTimeout = DefaultCallStatsQueryTimeout
	}
	if out.WriteTimeout <= 0 {
		out.WriteTimeout = DefaultCallStatsWriteTimeout
	}
	if out.LagRowThreshold == 0 {
		out.LagRowThreshold = DefaultCallStatsLagRowThreshold
	}
	if out.LagAgeThreshold <= 0 {
		out.LagAgeThreshold = DefaultCallStatsLagAgeThreshold
	}
	if out.CleanupBatchSize <= 0 {
		out.CleanupBatchSize = DefaultCallStatsCleanupBatchSize
	}
	if out.Now == nil {
		out.Now = time.Now
	}
	return out
}

// callLogStatsSourceRow 仅投影增量聚合与删除联动必需的 jm_call_logs 列，避免全列扫描。
type callLogStatsSourceRow struct {
	SeqID        uint64           `gorm:"column:seq_id"`
	LogType      string           `gorm:"column:log_type"`
	CreatedAtMs  int64            `gorm:"column:created_at_ms"`
	TimeStr      string           `gorm:"column:time_str"`
	StatusBucket string           `gorm:"column:status_bucket"`
	ChannelID    string           `gorm:"column:channel_id"`
	Model        string           `gorm:"column:model"`
	DetailJSON   storage.JSONText `gorm:"column:detail_json"`
}

const callLogStatsSelectCols = "seq_id, log_type, created_at_ms, time_str, status_bucket, channel_id, model, detail_json"

type callStatsBucketKey struct {
	Granularity    string
	BucketStartMin int64
	DimKeyHash     string
}

type callStatsBucketDelta struct {
	Key            callStatsBucketKey
	ChannelPresent bool
	ChannelID      string
	ModelPresent   bool
	Model          string
	TotalCount     int64
	SuccessCount   int64
	FailedCount    int64
	LimitedCount   int64
	UnknownCount   int64
	DurationSumMs  int64
	DurationCount  int64
}

type callLogDurationProbe struct {
	DurationMs any `json:"duration_ms"`
	ElapsedMs  any `json:"elapsed_ms"`
}

type overviewStatsInflight struct {
	done chan struct{}
	resp OverviewStatsResponse
	err  error
}

// CallStatsEngine 维护 jm_call_stats / jm_call_stats_state 的可重建增量聚合（优先追新、再补历史）、
// 过期派生分钟桶清理，以及面向管理端概览查询的一致性单飞读视图。
type CallStatsEngine struct {
	store      *storage.SQLStore
	logsDomain *SQLLogsDomain
	cfg        CallStatsConfig

	mu         sync.Mutex
	running    bool
	paused     bool
	stopped    bool
	cancel     context.CancelFunc
	doneCh     chan struct{}
	notifyCh   chan struct{}
	readCtx    context.Context
	readCancel context.CancelFunc
	readWG     *sync.WaitGroup

	// stepMu 串行化后台推进、RunOnce 与 PauseAndDrain，保证进程内单写者。
	stepMu sync.Mutex

	consecutiveErrs int
	nextRetryAt     time.Time

	readSem  chan struct{}
	sfMu     sync.Mutex
	inflight map[string]*overviewStatsInflight

	// testBeforeReadQuery 仅供包内单测注入只读查询阻塞点，生产默认 nil。
	testBeforeReadQuery func(ctx context.Context) error
}

// NewCallStatsEngine 创建派生调用统计增量聚合与概览查询引擎。
func NewCallStatsEngine(store *storage.SQLStore, logsDomain *SQLLogsDomain, cfg CallStatsConfig) (*CallStatsEngine, error) {
	if store == nil || store.DB() == nil {
		return nil, ErrCallStatsNotReady
	}
	norm := normalizeCallStatsConfig(cfg)
	readCtx, readCancel := context.WithCancel(context.Background())
	return &CallStatsEngine{
		store:      store,
		logsDomain: logsDomain,
		cfg:        norm,
		notifyCh:   make(chan struct{}, 1),
		readCtx:    readCtx,
		readCancel: readCancel,
		readWG:     &sync.WaitGroup{},
		readSem:    make(chan struct{}, norm.MaxReadConcurrency),
		inflight:   make(map[string]*overviewStatsInflight),
	}, nil
}

func (e *CallStatsEngine) now() time.Time {
	if e != nil && e.cfg.Now != nil {
		return e.cfg.Now()
	}
	return time.Now()
}

// Start 幂等启动后台低优先级统计工作协程；不阻塞调用方也不阻塞生图/日志写入。
func (e *CallStatsEngine) Start(ctx context.Context) {
	if e == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	if e.running || e.stopped {
		e.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	e.cancel = cancel
	e.doneCh = doneCh
	e.running = true
	e.mu.Unlock()

	// 启动后立即唤醒一次以尽快初始化新代或追平游标。
	e.NotifyNewLogs()
	go e.runLoop(runCtx, doneCh)
}

// NotifyNewLogs 以非阻塞方式唤醒后台统计工作协程消费最新落库的日志批次。
func (e *CallStatsEngine) NotifyNewLogs() {
	if e == nil {
		return
	}
	select {
	case e.notifyCh <- struct{}{}:
	default:
	}
}

// PauseAndDrain 暂停统计读写推进、取消并等待所有在途单飞只读查询与当前后台统计步骤彻底退出（供 Q4 维护/恢复切换调用）。
func (e *CallStatsEngine) PauseAndDrain(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	e.paused = true
	readCancel := e.readCancel
	readWG := e.readWG
	e.mu.Unlock()

	// 立即取消全部在途单飞只读查询上下文，促使其尽快退出。
	if readCancel != nil {
		readCancel()
	}

	// 等待正在执行中的单轮统计写入步骤安全退出（尊重 ctx 取消）。
	acquired := make(chan struct{})
	go func() {
		e.stepMu.Lock()
		close(acquired)
	}()
	select {
	case <-acquired:
		e.stepMu.Unlock()
	case <-ctx.Done():
		// 后台获取完成后立即释放锁，避免锁泄漏。
		go func() {
			<-acquired
			e.stepMu.Unlock()
		}()
		return ctx.Err()
	}

	// 等待全部在途单飞只读查询协程排空退出（受 ctx 截止约束）。
	if readWG != nil {
		readsDone := make(chan struct{})
		go func() {
			readWG.Wait()
			close(readsDone)
		}()
		select {
		case <-readsDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Resume 解除维护暂停、重建读生命周期上下文并唤醒后台工作协程按最新数据库状态（含失效重建）继续推进。
func (e *CallStatsEngine) Resume() {
	if e == nil {
		return
	}
	e.mu.Lock()
	wasPaused := e.paused
	e.paused = false
	if !e.stopped && (wasPaused || e.readCtx == nil || e.readCtx.Err() != nil) {
		e.readCtx, e.readCancel = context.WithCancel(context.Background())
		e.readWG = &sync.WaitGroup{}
	}
	e.mu.Unlock()

	e.stepMu.Lock()
	e.consecutiveErrs = 0
	e.nextRetryAt = time.Time{}
	e.stepMu.Unlock()

	e.NotifyNewLogs()
}

// Stop 优雅停止后台工作协程与在途单飞只读查询并等待其彻底退出。
func (e *CallStatsEngine) Stop(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Lock()
	e.stopped = true
	cancel := e.cancel
	readCancel := e.readCancel
	readWG := e.readWG
	doneCh := e.doneCh
	running := e.running
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if readCancel != nil {
		readCancel()
	}
	if running && doneCh != nil {
		select {
		case <-doneCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if readWG != nil {
		readsDone := make(chan struct{})
		go func() {
			readWG.Wait()
			close(readsDone)
		}()
		select {
		case <-readsDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (e *CallStatsEngine) isPaused() bool {
	if e == nil {
		return true
	}
	e.mu.Lock()
	p := e.paused
	e.mu.Unlock()
	return p
}

func (e *CallStatsEngine) isStopped() bool {
	if e == nil {
		return true
	}
	e.mu.Lock()
	s := e.stopped
	e.mu.Unlock()
	return s
}

func (e *CallStatsEngine) runLoop(ctx context.Context, doneCh chan struct{}) {
	defer func() {
		e.mu.Lock()
		e.running = false
		e.mu.Unlock()
		close(doneCh)
	}()

	ticker := time.NewTicker(e.cfg.TickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-e.notifyCh:
		case <-ticker.C:
		}
		if e.isPaused() || e.isStopped() {
			continue
		}

		e.stepMu.Lock()
		if !e.nextRetryAt.IsZero() && time.Now().Before(e.nextRetryAt) {
			e.stepMu.Unlock()
			continue
		}
		stepCtx, cancel := context.WithTimeout(ctx, e.cfg.WriteTimeout*4)
		err := e.runTickLocked(stepCtx)
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			e.consecutiveErrs++
			backoff := callStatsBackoffDuration(e.consecutiveErrs)
			e.nextRetryAt = time.Now().Add(backoff)
			e.recordLastErrorBestEffort(err)
		} else if err == nil {
			e.consecutiveErrs = 0
			e.nextRetryAt = time.Time{}
		}
		e.stepMu.Unlock()
	}
}

// RunOnce 同步执行一轮统计推进（初始化/优先追新/有界回填/状态评估与派生分钟桶清理），供确定性单测驱动。
func (e *CallStatsEngine) RunOnce(ctx context.Context) error {
	if e == nil || e.store == nil || e.store.DB() == nil {
		return ErrCallStatsNotReady
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if e.isPaused() {
		return ErrCallStatsPaused
	}
	e.stepMu.Lock()
	defer e.stepMu.Unlock()
	if e.isPaused() {
		return ErrCallStatsPaused
	}
	return e.runTickLocked(ctx)
}

func (e *CallStatsEngine) runTickLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	state, found, err := e.readState(ctx)
	if err != nil {
		return err
	}
	if !found || needsGenerationInit(state) {
		if err := e.initializeGeneration(ctx); err != nil {
			return err
		}
		state, found, err = e.readState(ctx)
		if err != nil {
			return err
		}
		if !found {
			return ErrCallStatsNotReady
		}
	}

	// Step 1：优先追新（seq_id > live_cursor），遇 CAS 冲突有界重读绝不盲加。
	for attempt := 0; attempt <= callStatsCASRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		nextState, err := e.advanceLiveOnce(ctx, state)
		if errors.Is(err, errCallStatsCASConflict) {
			state, found, err = e.readState(ctx)
			if err != nil {
				return err
			}
			if !found || needsGenerationInit(state) {
				return nil
			}
			continue
		}
		if err != nil {
			return err
		}
		state = nextState
		break
	}

	// Step 2：使用本轮剩余预算补历史（seq_id > backfill_cursor AND seq_id <= boundary_seq_id）。
	for i := 0; i < e.cfg.BackfillBudgetPerTick && !state.BackfillDone; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if needsGenerationInit(state) {
			return nil
		}
		var advanced bool
		for attempt := 0; attempt <= callStatsCASRetries; attempt++ {
			nextState, err := e.advanceBackfillOnce(ctx, state)
			if errors.Is(err, errCallStatsCASConflict) {
				state, found, err = e.readState(ctx)
				if err != nil {
					return err
				}
				if !found || needsGenerationInit(state) || state.BackfillDone {
					advanced = true
					break
				}
				continue
			}
			if err != nil {
				return err
			}
			state = nextState
			advanced = true
			break
		}
		if !advanced {
			break
		}
	}

	// Step 3：评估 lagging/ready 状态，并推进与小批清理过期派生分钟桶及残余旧代桶。
	if !needsGenerationInit(state) {
		if err := e.refreshStatusAndCleanup(ctx, state); err != nil && !errors.Is(err, errCallStatsCASConflict) {
			return err
		}
	}
	return nil
}

func needsGenerationInit(st storage.CallStatsStateRow) bool {
	if st.Status == storage.CallStatsStatusInvalidated {
		return true
	}
	if st.Status == storage.CallStatsStatusBuilding && st.BoundarySeqID == 0 && !st.BackfillDone {
		return true
	}
	return false
}

func (e *CallStatsEngine) readState(ctx context.Context) (storage.CallStatsStateRow, bool, error) {
	var row storage.CallStatsStateRow
	err := e.store.DB().WithContext(ctx).Where("id = ?", storage.CallStatsStateRowID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return storage.CallStatsStateRow{}, false, nil
	}
	if err != nil {
		return storage.CallStatsStateRow{}, false, wrapCallStatsDBErr(e.store, "read call_stats_state", err)
	}
	return row, true, nil
}

// initializeGeneration 建立新统计代次的互斥边界 H = COALESCE(MAX(seq_id), 0)：
//   - 先对串行日志写入器执行 Flush 串行屏障，确保取得 H 前无在途更小 seq_id 未提交；
//   - H == 0（空库/清空后无历史日志）：直接置 ready、backfill_done=true 并发布当前分钟水位；
//   - H > 0（存在历史日志）：置 building、boundary_seq_id=H、backfill_cursor=0、live_cursor=H，绝不谎称 ready。
func (e *CallStatsEngine) initializeGeneration(ctx context.Context) error {
	if e.logsDomain != nil {
		if err := e.logsDomain.Flush(ctx); err != nil {
			return err
		}
	}

	nowTime := e.now()
	nowMs := nowTime.UTC().UnixMilli()
	nowFloorMin := floorDivInt64(nowMs, 60_000)
	nowWatermarkMs := nowFloorMin * 60_000
	retentionMins := int64(e.cfg.MinuteRetentionHours) * 60
	initRetentionMin := nowFloorMin - retentionMins
	if initRetentionMin < 0 {
		initRetentionMin = 0
	}

	writeCtx, cancel := withBoundedTimeout(ctx, e.cfg.WriteTimeout)
	defer cancel()

	return e.store.WithTx(writeCtx, func(tx *gorm.DB) error {
		seed := storage.CallStatsStateRow{
			ID:                 storage.CallStatsStateRowID,
			Generation:         1,
			Revision:           1,
			Status:             storage.CallStatsStatusBuilding,
			BoundarySeqID:      0,
			BackfillCursor:     0,
			BackfillDone:       false,
			LiveCursor:         0,
			WatermarkMs:        0,
			MinuteRetentionMin: 0,
			LastSuccessAtMs:    0,
			LastError:          "",
			UpdatedAtMs:        nowMs,
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			DoNothing: true,
		}).Create(&seed).Error; err != nil {
			return err
		}

		var st storage.CallStatsStateRow
		if err := tx.Where("id = ?", storage.CallStatsStateRowID).First(&st).Error; err != nil {
			return err
		}
		if !needsGenerationInit(st) {
			return nil
		}

		maxSeq, err := readMaxCallLogSeqIDTx(e.store, tx)
		if err != nil {
			return err
		}

		updates := map[string]any{
			"revision":             st.Revision + 1,
			"boundary_seq_id":      maxSeq,
			"backfill_cursor":      uint64(0),
			"live_cursor":          maxSeq,
			"minute_retention_min": initRetentionMin,
			"last_error":           "",
			"updated_at_ms":        nowMs,
		}
		if maxSeq == 0 {
			updates["status"] = storage.CallStatsStatusReady
			updates["backfill_done"] = true
			updates["watermark_ms"] = nowWatermarkMs
			updates["last_success_at_ms"] = nowMs
		} else {
			updates["status"] = storage.CallStatsStatusBuilding
			updates["backfill_done"] = false
			updates["watermark_ms"] = int64(0)
		}

		res := tx.Model(&storage.CallStatsStateRow{}).
			Where("id = ? AND generation = ? AND revision = ?", storage.CallStatsStateRowID, st.Generation, st.Revision).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errCallStatsCASConflict
		}
		return nil
	})
}

func (e *CallStatsEngine) advanceLiveOnce(ctx context.Context, state storage.CallStatsStateRow) (storage.CallStatsStateRow, error) {
	readCtx, cancelRead := withBoundedTimeout(ctx, e.cfg.QueryTimeout)
	var rows []callLogStatsSourceRow
	err := e.store.DB().WithContext(readCtx).
		Table(storage.TableCallLogs).
		Select(callLogStatsSelectCols).
		Where("seq_id > ?", state.LiveCursor).
		Order("seq_id ASC").
		Limit(e.cfg.BatchSize).
		Scan(&rows).Error
	cancelRead()
	if err != nil {
		return state, wrapCallStatsDBErr(e.store, "scan live call logs", err)
	}

	nowMs := e.now().UTC().UnixMilli()
	nowFloorMin := floorDivInt64(nowMs, 60_000)
	nowWatermarkMs := nowFloorMin * 60_000

	// 队列空且无新行：若水位可推进或原状态为 lagging/带旧错误，则短事务推进水位并刷新状态。
	if len(rows) == 0 {
		nextWatermarkMs := state.WatermarkMs
		if nowWatermarkMs > nextWatermarkMs {
			nextWatermarkMs = nowWatermarkMs
		}
		nextStatus := state.Status
		if state.BackfillDone && nextStatus != storage.CallStatsStatusReady {
			nextStatus = storage.CallStatsStatusReady
		}
		if nextWatermarkMs == state.WatermarkMs && nextStatus == state.Status && state.LastError == "" {
			return state, nil
		}
		return e.commitStateOnlyUpdate(ctx, state, map[string]any{
			"status":             nextStatus,
			"watermark_ms":       nextWatermarkMs,
			"last_success_at_ms": nowMs,
			"last_error":         "",
			"revision":           state.Revision + 1,
			"updated_at_ms":      nowMs,
		})
	}

	// 在事务外完成 JSON 解析与内存维度聚合。
	deltas, maxValidTsMs, err := aggregateCallLogRows(rows, state.MinuteRetentionMin)
	if err != nil {
		return state, err
	}
	nextLiveCursor := rows[len(rows)-1].SeqID

	nextWatermarkMs := state.WatermarkMs
	if len(rows) < e.cfg.BatchSize {
		// 本批已追平库尾：发布当前已结束的完整分钟右开端点。
		if nowWatermarkMs > nextWatermarkMs {
			nextWatermarkMs = nowWatermarkMs
		}
	} else if maxValidTsMs > 0 {
		// 仍有积压：水位至多保守推进至本批已处理日志的完整分钟下界，且不超过当前分钟。
		batchFloorMs := floorDivInt64(maxValidTsMs, 60_000) * 60_000
		if batchFloorMs > nowWatermarkMs {
			batchFloorMs = nowWatermarkMs
		}
		if batchFloorMs > nextWatermarkMs {
			nextWatermarkMs = batchFloorMs
		}
	}

	nextStatus := state.Status
	if !state.BackfillDone {
		nextStatus = storage.CallStatsStatusBuilding
	} else if len(rows) < e.cfg.BatchSize {
		nextStatus = storage.CallStatsStatusReady
	}

	return e.commitDeltaAndAdvance(ctx, state, deltas, map[string]any{
		"live_cursor":        nextLiveCursor,
		"status":             nextStatus,
		"watermark_ms":       nextWatermarkMs,
		"last_success_at_ms": nowMs,
		"last_error":         "",
		"revision":           state.Revision + 1,
		"updated_at_ms":      nowMs,
	}, "id = ? AND generation = ? AND revision = ? AND live_cursor = ?",
		[]any{storage.CallStatsStateRowID, state.Generation, state.Revision, state.LiveCursor}, nowMs)
}

func (e *CallStatsEngine) advanceBackfillOnce(ctx context.Context, state storage.CallStatsStateRow) (storage.CallStatsStateRow, error) {
	if state.BackfillDone {
		return state, nil
	}
	readCtx, cancelRead := withBoundedTimeout(ctx, e.cfg.QueryTimeout)
	var rows []callLogStatsSourceRow
	err := e.store.DB().WithContext(readCtx).
		Table(storage.TableCallLogs).
		Select(callLogStatsSelectCols).
		Where("seq_id > ? AND seq_id <= ?", state.BackfillCursor, state.BoundarySeqID).
		Order("seq_id ASC").
		Limit(e.cfg.BatchSize).
		Scan(&rows).Error
	cancelRead()
	if err != nil {
		return state, wrapCallStatsDBErr(e.store, "scan backfill call logs", err)
	}

	nowMs := e.now().UTC().UnixMilli()
	nowFloorMin := floorDivInt64(nowMs, 60_000)
	nowWatermarkMs := nowFloorMin * 60_000

	deltas, _, err := aggregateCallLogRows(rows, state.MinuteRetentionMin)
	if err != nil {
		return state, err
	}

	nextCursor := state.BackfillCursor
	if len(rows) > 0 {
		nextCursor = rows[len(rows)-1].SeqID
	}
	done := len(rows) < e.cfg.BatchSize || nextCursor >= state.BoundarySeqID
	if done {
		nextCursor = state.BoundarySeqID
	}

	nextStatus := storage.CallStatsStatusBuilding
	nextWatermarkMs := state.WatermarkMs
	if done {
		maxSeq, maxErr := e.readMaxCallLogSeqID(ctx)
		if maxErr == nil && maxSeq > state.LiveCursor && maxSeq-state.LiveCursor >= e.cfg.LagRowThreshold {
			nextStatus = storage.CallStatsStatusLagging
		} else {
			nextStatus = storage.CallStatsStatusReady
			if maxErr == nil && maxSeq <= state.LiveCursor && nowWatermarkMs > nextWatermarkMs {
				nextWatermarkMs = nowWatermarkMs
			}
		}
	}

	return e.commitDeltaAndAdvance(ctx, state, deltas, map[string]any{
		"backfill_cursor":    nextCursor,
		"backfill_done":      done,
		"status":             nextStatus,
		"watermark_ms":       nextWatermarkMs,
		"last_success_at_ms": nowMs,
		"last_error":         "",
		"revision":           state.Revision + 1,
		"updated_at_ms":      nowMs,
	}, "id = ? AND generation = ? AND revision = ? AND backfill_cursor = ? AND backfill_done = ?",
		[]any{storage.CallStatsStateRowID, state.Generation, state.Revision, state.BackfillCursor, false}, nowMs)
}

func (e *CallStatsEngine) commitStateOnlyUpdate(
	ctx context.Context,
	state storage.CallStatsStateRow,
	updates map[string]any,
) (storage.CallStatsStateRow, error) {
	writeCtx, cancel := withBoundedTimeout(ctx, e.cfg.WriteTimeout)
	defer cancel()

	var updated storage.CallStatsStateRow
	err := e.store.WithTx(writeCtx, func(tx *gorm.DB) error {
		res := tx.Model(&storage.CallStatsStateRow{}).
			Where("id = ? AND generation = ? AND revision = ?", storage.CallStatsStateRowID, state.Generation, state.Revision).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errCallStatsCASConflict
		}
		return tx.Where("id = ?", storage.CallStatsStateRowID).First(&updated).Error
	})
	if err != nil {
		return state, err
	}
	return updated, nil
}

// commitDeltaAndAdvance 在短事务内按确定键序累加派生统计桶，再通过 CAS 更新控制行；
// 锁序与 InvalidateCallStatsTx / Delete 严格同向（先 jm_call_stats 后 jm_call_stats_state），
// 任一 CAS 冲突自动回滚整个事务并由调用方重读，绝不产生重复累加或跨库死锁。
func (e *CallStatsEngine) commitDeltaAndAdvance(
	ctx context.Context,
	state storage.CallStatsStateRow,
	deltas []*callStatsBucketDelta,
	stateUpdates map[string]any,
	whereClause string,
	whereArgs []any,
	nowMs int64,
) (storage.CallStatsStateRow, error) {
	writeCtx, cancel := withBoundedTimeout(ctx, e.cfg.WriteTimeout)
	defer cancel()

	var updated storage.CallStatsStateRow
	err := e.store.WithTx(writeCtx, func(tx *gorm.DB) error {
		if err := applyCallStatsDeltasTx(tx, state.Generation, deltas, nowMs); err != nil {
			return err
		}
		res := tx.Model(&storage.CallStatsStateRow{}).
			Where(whereClause, whereArgs...).
			Updates(stateUpdates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errCallStatsCASConflict
		}
		return tx.Where("id = ?", storage.CallStatsStateRowID).First(&updated).Error
	})
	if err != nil {
		return state, err
	}
	return updated, nil
}

func (e *CallStatsEngine) refreshStatusAndCleanup(ctx context.Context, state storage.CallStatsStateRow) error {
	nowMs := e.now().UTC().UnixMilli()
	maxSeq, err := e.readMaxCallLogSeqID(ctx)
	if err != nil {
		return err
	}

	desiredStatus := state.Status
	if !state.BackfillDone {
		desiredStatus = storage.CallStatsStatusBuilding
	} else {
		unprocessed := uint64(0)
		if maxSeq > state.LiveCursor {
			unprocessed = maxSeq - state.LiveCursor
		}
		ageLagging := unprocessed > 0 && state.WatermarkMs > 0 && (nowMs-state.WatermarkMs) >= e.cfg.LagAgeThreshold.Milliseconds()
		if unprocessed >= e.cfg.LagRowThreshold || ageLagging {
			desiredStatus = storage.CallStatsStatusLagging
		} else {
			desiredStatus = storage.CallStatsStatusReady
		}
	}

	desiredRetentionMin := state.MinuteRetentionMin
	if state.WatermarkMs > 0 {
		wmMin := floorDivInt64(state.WatermarkMs, 60_000)
		target := wmMin - int64(e.cfg.MinuteRetentionHours)*60
		if target > desiredRetentionMin {
			desiredRetentionMin = target
		}
	}

	if desiredStatus != state.Status || desiredRetentionMin != state.MinuteRetentionMin {
		updated, err := e.commitStateOnlyUpdate(ctx, state, map[string]any{
			"status":               desiredStatus,
			"minute_retention_min": desiredRetentionMin,
			"revision":             state.Revision + 1,
			"updated_at_ms":        nowMs,
		})
		if err != nil {
			return err
		}
		state = updated
	}

	// 小批清理过期派生分钟桶（绝不触碰源日志表 jm_call_logs）。
	if state.MinuteRetentionMin > 0 {
		if err := e.cleanupExpiredMinuteBuckets(ctx, state.Generation, state.MinuteRetentionMin); err != nil {
			return err
		}
	}
	// 小批回收可能残留的旧代派生桶。
	return e.cleanupStaleGenerationBuckets(ctx, state.Generation)
}

func (e *CallStatsEngine) cleanupExpiredMinuteBuckets(ctx context.Context, generation uint64, retentionMin int64) error {
	writeCtx, cancel := withBoundedTimeout(ctx, e.cfg.WriteTimeout)
	defer cancel()

	var ids []uint64
	if err := e.store.DB().WithContext(writeCtx).
		Model(&storage.CallStatRow{}).
		Where("generation = ? AND granularity = ? AND bucket_start_min < ?",
			generation, storage.CallStatsGranularityMinute, retentionMin).
		Order("seq_id ASC").
		Limit(e.cfg.CleanupBatchSize).
		Pluck("seq_id", &ids).Error; err != nil {
		return wrapCallStatsDBErr(e.store, "select expired minute stat rows", err)
	}
	if len(ids) == 0 {
		return nil
	}
	return e.store.WithTx(writeCtx, func(tx *gorm.DB) error {
		return tx.Where("seq_id IN ?", ids).Delete(&storage.CallStatRow{}).Error
	})
}

func (e *CallStatsEngine) cleanupStaleGenerationBuckets(ctx context.Context, currentGen uint64) error {
	writeCtx, cancel := withBoundedTimeout(ctx, e.cfg.WriteTimeout)
	defer cancel()

	var ids []uint64
	if err := e.store.DB().WithContext(writeCtx).
		Model(&storage.CallStatRow{}).
		Where("generation <> ?", currentGen).
		Order("seq_id ASC").
		Limit(e.cfg.CleanupBatchSize).
		Pluck("seq_id", &ids).Error; err != nil {
		return wrapCallStatsDBErr(e.store, "select stale generation stat rows", err)
	}
	if len(ids) == 0 {
		return nil
	}
	return e.store.WithTx(writeCtx, func(tx *gorm.DB) error {
		return tx.Where("seq_id IN ?", ids).Delete(&storage.CallStatRow{}).Error
	})
}

func (e *CallStatsEngine) readMaxCallLogSeqID(ctx context.Context) (uint64, error) {
	readCtx, cancel := withBoundedTimeout(ctx, e.cfg.QueryTimeout)
	defer cancel()
	return readMaxCallLogSeqIDTx(e.store, e.store.DB().WithContext(readCtx))
}

func readMaxCallLogSeqIDTx(store *storage.SQLStore, db *gorm.DB) (uint64, error) {
	var maxSeq int64
	if err := db.Raw("SELECT COALESCE(MAX(seq_id), 0) FROM " + storage.TableCallLogs).Scan(&maxSeq).Error; err != nil {
		return 0, wrapCallStatsDBErr(store, "read max call_logs seq_id", err)
	}
	if maxSeq < 0 {
		return 0, nil
	}
	return uint64(maxSeq), nil
}

func (e *CallStatsEngine) recordLastErrorBestEffort(err error) {
	if e == nil || e.store == nil || e.store.DB() == nil || err == nil {
		return
	}
	safeErr := truncateUTF8Log(observability.RedactAuth(e.store.SanitizeError(err), 512), 512)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = e.store.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Model(&storage.CallStatsStateRow{}).
			Where("id = ?", storage.CallStatsStateRowID).
			Updates(map[string]any{
				"last_error":    safeErr,
				"updated_at_ms": e.now().UTC().UnixMilli(),
			}).Error
	})
}

func callStatsBackoffDuration(consecutiveErrs int) time.Duration {
	if consecutiveErrs <= 1 {
		return callStatsMinBackoff
	}
	shift := consecutiveErrs - 1
	if shift > 10 {
		shift = 10
	}
	d := callStatsMinBackoff << uint(shift)
	if d > callStatsMaxBackoff {
		return callStatsMaxBackoff
	}
	return d
}

// aggregateCallLogRows 在事务外解析日志行，按确定键序返回待累加的 (granularity, bucket_start_min, dim_key_hash) 列表。
// 仅统计 log_type == "call" 的有效行；minute 桶仅当 bucketStartMin >= minuteRetentionMin 时生成。
func aggregateCallLogRows(rows []callLogStatsSourceRow, minuteRetentionMin int64) ([]*callStatsBucketDelta, int64, error) {
	if len(rows) == 0 {
		return nil, 0, nil
	}
	agg := make(map[callStatsBucketKey]*callStatsBucketDelta, len(rows))
	var maxValidTsMs int64

	for _, row := range rows {
		if strings.TrimSpace(row.LogType) != "call" {
			continue
		}
		tsMs, ok := resolveCallLogTimestampMs(row.CreatedAtMs, row.TimeStr)
		if !ok {
			continue
		}
		if tsMs > maxValidTsMs {
			maxValidTsMs = tsMs
		}

		channelID, channelPresent := normalizeStatsChannel(row.ChannelID)
		model, modelPresent := normalizeStatsModel(row.Model)
		dimHash := buildCallStatsDimKeyHash(channelPresent, channelID, modelPresent, model)
		statusBucket := normalizeStatsStatusBucket(row.StatusBucket)
		durMs, hasDur := extractValidDurationMs(string(row.DetailJSON))

		utcSec := floorDivInt64(tsMs, 1000)
		hourStartMin := floorDivInt64(utcSec, 3600) * 60
		minuteStartMin := floorDivInt64(utcSec, 60)

		if err := addBucketDelta(agg, callStatsBucketKey{
			Granularity:    storage.CallStatsGranularityHour,
			BucketStartMin: hourStartMin,
			DimKeyHash:     dimHash,
		}, channelPresent, channelID, modelPresent, model, statusBucket, durMs, hasDur); err != nil {
			return nil, 0, err
		}

		if minuteStartMin >= minuteRetentionMin {
			if err := addBucketDelta(agg, callStatsBucketKey{
				Granularity:    storage.CallStatsGranularityMinute,
				BucketStartMin: minuteStartMin,
				DimKeyHash:     dimHash,
			}, channelPresent, channelID, modelPresent, model, statusBucket, durMs, hasDur); err != nil {
				return nil, 0, err
			}
		}
	}

	return sortBucketDeltas(agg), maxValidTsMs, nil
}

func addBucketDelta(
	agg map[callStatsBucketKey]*callStatsBucketDelta,
	key callStatsBucketKey,
	channelPresent bool,
	channelID string,
	modelPresent bool,
	model string,
	statusBucket string,
	durMs int64,
	hasDur bool,
) error {
	d, ok := agg[key]
	if !ok {
		d = &callStatsBucketDelta{
			Key:            key,
			ChannelPresent: channelPresent,
			ChannelID:      channelID,
			ModelPresent:   modelPresent,
			Model:          model,
		}
		agg[key] = d
	}
	var err error
	if d.TotalCount, err = safeAddInt64(d.TotalCount, 1); err != nil {
		return err
	}
	switch statusBucket {
	case "success":
		d.SuccessCount, err = safeAddInt64(d.SuccessCount, 1)
	case "failed":
		d.FailedCount, err = safeAddInt64(d.FailedCount, 1)
	case "limited":
		d.LimitedCount, err = safeAddInt64(d.LimitedCount, 1)
	default:
		d.UnknownCount, err = safeAddInt64(d.UnknownCount, 1)
	}
	if err != nil {
		return err
	}
	if hasDur {
		if d.DurationSumMs, err = safeAddInt64(d.DurationSumMs, durMs); err != nil {
			return err
		}
		if d.DurationCount, err = safeAddInt64(d.DurationCount, 1); err != nil {
			return err
		}
	}
	return nil
}

func sortBucketDeltas(agg map[callStatsBucketKey]*callStatsBucketDelta) []*callStatsBucketDelta {
	if len(agg) == 0 {
		return nil
	}
	list := make([]*callStatsBucketDelta, 0, len(agg))
	for _, d := range agg {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i].Key, list[j].Key
		if a.Granularity != b.Granularity {
			return a.Granularity < b.Granularity
		}
		if a.BucketStartMin != b.BucketStartMin {
			return a.BucketStartMin < b.BucketStartMin
		}
		return a.DimKeyHash < b.DimKeyHash
	})
	return list
}

// applyCallStatsDeltasTx 在短事务内批量预取已有桶、分批插入新桶并按主键更新已有桶：
//   - 较逐行 SELECT+INSERT 大幅减少 SQL 往返（700 桶从 ~1400 次降至 ~16 次），显著缩短 SQLite 单连接写锁持有时间；
//   - 不依赖方言专属 ON CONFLICT UPDATE 语法，三库（SQLite / MySQL / PostgreSQL）行为完全一致且保留 int64 溢出检查；
//   - 批量插入遇极罕见唯一键冲突（RowsAffected != len(chunk)）时返回 errCallStatsCASConflict 回滚整个短事务，由外层重读安全重试。
func applyCallStatsDeltasTx(tx *gorm.DB, generation uint64, deltas []*callStatsBucketDelta, nowMs int64) error {
	if len(deltas) == 0 {
		return nil
	}

	type granBounds struct {
		minBucket int64
		maxBucket int64
		hashSet   map[string]struct{}
	}
	boundsByGran := make(map[string]*granBounds, 2)
	validDeltas := make([]*callStatsBucketDelta, 0, len(deltas))
	for _, d := range deltas {
		if d == nil || d.TotalCount == 0 {
			continue
		}
		validDeltas = append(validDeltas, d)
		gb, ok := boundsByGran[d.Key.Granularity]
		if !ok {
			gb = &granBounds{
				minBucket: d.Key.BucketStartMin,
				maxBucket: d.Key.BucketStartMin,
				hashSet:   make(map[string]struct{}, 32),
			}
			boundsByGran[d.Key.Granularity] = gb
		} else {
			if d.Key.BucketStartMin < gb.minBucket {
				gb.minBucket = d.Key.BucketStartMin
			}
			if d.Key.BucketStartMin > gb.maxBucket {
				gb.maxBucket = d.Key.BucketStartMin
			}
		}
		gb.hashSet[d.Key.DimKeyHash] = struct{}{}
	}
	if len(validDeltas) == 0 {
		return nil
	}

	// 按粒度与维度哈希分片（每片 <= 100）批量预取已存在的统计桶，命中复合索引且远低于 SQLite 999 绑定变量上限。
	const prefetchHashChunk = 100
	existingMap := make(map[callStatsBucketKey]storage.CallStatRow, len(validDeltas))
	for _, gran := range []string{storage.CallStatsGranularityHour, storage.CallStatsGranularityMinute} {
		gb, ok := boundsByGran[gran]
		if !ok || len(gb.hashSet) == 0 {
			continue
		}
		hashes := make([]string, 0, len(gb.hashSet))
		for h := range gb.hashSet {
			hashes = append(hashes, h)
		}
		sort.Strings(hashes)
		for start := 0; start < len(hashes); start += prefetchHashChunk {
			end := start + prefetchHashChunk
			if end > len(hashes) {
				end = len(hashes)
			}
			var fetched []storage.CallStatRow
			if err := tx.Where(
				"generation = ? AND granularity = ? AND bucket_start_min >= ? AND bucket_start_min <= ? AND dim_key_hash IN ?",
				generation, gran, gb.minBucket, gb.maxBucket, hashes[start:end],
			).Find(&fetched).Error; err != nil {
				return err
			}
			for _, row := range fetched {
				key := callStatsBucketKey{
					Granularity:    row.Granularity,
					BucketStartMin: row.BucketStartMin,
					DimKeyHash:     row.DimKeyHash,
				}
				existingMap[key] = row
			}
		}
	}

	type updatePair struct {
		existing storage.CallStatRow
		delta    *callStatsBucketDelta
	}
	toInsert := make([]storage.CallStatRow, 0, len(validDeltas))
	toUpdate := make([]updatePair, 0, len(validDeltas))
	for _, d := range validDeltas {
		if existing, ok := existingMap[d.Key]; ok {
			toUpdate = append(toUpdate, updatePair{existing: existing, delta: d})
			continue
		}
		toInsert = append(toInsert, storage.CallStatRow{
			Generation:     generation,
			Granularity:    d.Key.Granularity,
			BucketStartMin: d.Key.BucketStartMin,
			DimKeyHash:     d.Key.DimKeyHash,
			ChannelPresent: d.ChannelPresent,
			ChannelID:      d.ChannelID,
			ModelPresent:   d.ModelPresent,
			Model:          d.Model,
			TotalCount:     d.TotalCount,
			SuccessCount:   d.SuccessCount,
			FailedCount:    d.FailedCount,
			LimitedCount:   d.LimitedCount,
			UnknownCount:   d.UnknownCount,
			DurationSumMs:  d.DurationSumMs,
			DurationCount:  d.DurationCount,
			UpdatedAtMs:    nowMs,
		})
	}

	// 新桶按每批 50 行（16 列 × 50 = 800 绑定参数 < 999）批量写入，OnConflict DoNothing 免疫 PG 25P02；
	// 若发生并发插入冲突导致写入行数不等，直接返回 CAS 冲突触发整个事务回滚重试，严防部分重复计数。
	const insertBatchSize = 50
	for start := 0; start < len(toInsert); start += insertBatchSize {
		end := start + insertBatchSize
		if end > len(toInsert) {
			end = len(toInsert)
		}
		chunk := toInsert[start:end]
		res := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "generation"},
				{Name: "granularity"},
				{Name: "bucket_start_min"},
				{Name: "dim_key_hash"},
			},
			DoNothing: true,
		}).Create(&chunk)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != int64(len(chunk)) {
			return errCallStatsCASConflict
		}
	}

	for _, pair := range toUpdate {
		existing := pair.existing
		d := pair.delta

		total, err := safeAddInt64(existing.TotalCount, d.TotalCount)
		if err != nil {
			return err
		}
		success, err := safeAddInt64(existing.SuccessCount, d.SuccessCount)
		if err != nil {
			return err
		}
		failed, err := safeAddInt64(existing.FailedCount, d.FailedCount)
		if err != nil {
			return err
		}
		limited, err := safeAddInt64(existing.LimitedCount, d.LimitedCount)
		if err != nil {
			return err
		}
		unknown, err := safeAddInt64(existing.UnknownCount, d.UnknownCount)
		if err != nil {
			return err
		}
		durSum, err := safeAddInt64(existing.DurationSumMs, d.DurationSumMs)
		if err != nil {
			return err
		}
		durCnt, err := safeAddInt64(existing.DurationCount, d.DurationCount)
		if err != nil {
			return err
		}

		if err := tx.Model(&storage.CallStatRow{}).
			Where("seq_id = ?", existing.SeqID).
			Updates(map[string]any{
				"total_count":     total,
				"success_count":   success,
				"failed_count":    failed,
				"limited_count":   limited,
				"unknown_count":   unknown,
				"duration_sum_ms": durSum,
				"duration_count":  durCnt,
				"updated_at_ms":   nowMs,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}

// reconcileCallStatsOnDeleteTx 在 SQLLogsDomain.Delete 的同一事务内完成派生统计扣减或失效切换：
//   - 若删除的调用日志超过阈值（> 200 条），直接切换失效代次重建，避免长写锁重算；
//   - 按两段游标判定每条被删调用日志是否已应用；已应用的按相同归桶规则原子扣减，
//     若目标桶缺失、扣减后任一计数或耗时为负、或控制行 revision 并发冲突，均在同一事务内切换失效代次重建；
//   - 即使没有任何已应用行受影响，也递增控制行 revision 以使并发正在读旧行的统计批次 CAS 冲突重读。
func reconcileCallStatsOnDeleteTx(store *storage.SQLStore, tx *gorm.DB, deletedCallRows []callLogStatsSourceRow, nowMs int64) error {
	if tx == nil || len(deletedCallRows) == 0 {
		return nil
	}
	var st storage.CallStatsStateRow
	err := tx.Where("id = ?", storage.CallStatsStateRowID).First(&st).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
		return invErr
	}
	if err != nil {
		return err
	}

	// 已处于失效态或尚未初始化边界（无任何已应用行）：以 generation + revision CAS 递增 revision 防并发写冲突；
	// 若控制行已被并发推进（例如统计协程刚初始化边界并应用了待删行），立即切换失效代次兜底。
	if st.Status == storage.CallStatsStatusInvalidated || (st.BoundarySeqID == 0 && !st.BackfillDone) {
		res := tx.Model(&storage.CallStatsStateRow{}).
			Where("id = ? AND generation = ? AND revision = ?", storage.CallStatsStateRowID, st.Generation, st.Revision).
			Updates(map[string]any{
				"revision":      st.Revision + 1,
				"updated_at_ms": nowMs,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
			return invErr
		}
		return nil
	}

	// 大批量删除直接走失效重建，避免长写锁重算。
	if len(deletedCallRows) > callStatsDeleteDirectLimit {
		_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
		return invErr
	}

	appliedRows := make([]callLogStatsSourceRow, 0, len(deletedCallRows))
	for _, row := range deletedCallRows {
		if isSeqAppliedInCallStats(row.SeqID, st) {
			appliedRows = append(appliedRows, row)
		}
	}

	if len(appliedRows) > 0 {
		// 仅扣减实际存在的小时桶，以及 >= minute_retention_min 的分钟桶。
		minuteCutoff := st.MinuteRetentionMin
		if st.MinuteRetentionMin == 0 && st.WatermarkMs <= 0 {
			minuteCutoff = math.MaxInt64
		}
		deltas, _, aggErr := aggregateCallLogRows(appliedRows, minuteCutoff)
		if aggErr != nil {
			_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
			return invErr
		}
		for _, d := range deltas {
			var existing storage.CallStatRow
			findErr := tx.Where(
				"generation = ? AND granularity = ? AND bucket_start_min = ? AND dim_key_hash = ?",
				st.Generation, d.Key.Granularity, d.Key.BucketStartMin, d.Key.DimKeyHash,
			).First(&existing).Error
			if errors.Is(findErr, gorm.ErrRecordNotFound) {
				_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
				return invErr
			}
			if findErr != nil {
				return findErr
			}
			newTotal := existing.TotalCount - d.TotalCount
			newSuccess := existing.SuccessCount - d.SuccessCount
			newFailed := existing.FailedCount - d.FailedCount
			newLimited := existing.LimitedCount - d.LimitedCount
			newUnknown := existing.UnknownCount - d.UnknownCount
			newDurSum := existing.DurationSumMs - d.DurationSumMs
			newDurCnt := existing.DurationCount - d.DurationCount
			if newTotal < 0 || newSuccess < 0 || newFailed < 0 || newLimited < 0 || newUnknown < 0 || newDurSum < 0 || newDurCnt < 0 {
				_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
				return invErr
			}
			if newTotal == 0 && newDurCnt == 0 && newDurSum == 0 {
				if err := tx.Where("seq_id = ?", existing.SeqID).Delete(&storage.CallStatRow{}).Error; err != nil {
					return err
				}
				continue
			}
			if err := tx.Model(&storage.CallStatRow{}).
				Where("seq_id = ?", existing.SeqID).
				Updates(map[string]any{
					"total_count":     newTotal,
					"success_count":   newSuccess,
					"failed_count":    newFailed,
					"limited_count":   newLimited,
					"unknown_count":   newUnknown,
					"duration_sum_ms": newDurSum,
					"duration_count":  newDurCnt,
					"updated_at_ms":   nowMs,
				}).Error; err != nil {
				return err
			}
		}
	}

	// 递增控制行 revision 使在途统计批次 CAS 失效；若本事务内发生并发改动，直接切换失效代次兜底。
	res := tx.Model(&storage.CallStatsStateRow{}).
		Where("id = ? AND generation = ? AND revision = ?", storage.CallStatsStateRowID, st.Generation, st.Revision).
		Updates(map[string]any{
			"revision":      st.Revision + 1,
			"updated_at_ms": nowMs,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		_, invErr := store.InvalidateCallStatsTx(tx, nowMs)
		return invErr
	}
	return nil
}

func isSeqAppliedInCallStats(seqID uint64, st storage.CallStatsStateRow) bool {
	if seqID == 0 {
		return false
	}
	if st.BoundarySeqID == 0 {
		if !st.BackfillDone {
			return false
		}
		return seqID <= st.LiveCursor
	}
	if seqID <= st.BoundarySeqID {
		return st.BackfillDone || seqID <= st.BackfillCursor
	}
	return seqID <= st.LiveCursor
}

func normalizeStatsChannel(raw string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", false
	}
	return truncateUTF8Log(trimmed, 64), true
}

func normalizeStatsModel(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	// 模型名严格保留原大小写，绝不做大小写折叠。
	return truncateUTF8Log(trimmed, 128), true
}

func buildCallStatsDimKeyHash(channelPresent bool, channelID string, modelPresent bool, model string) string {
	return storage.HashKeySHA256(fmt.Sprintf("c:%d:%s\x00m:%d:%s", b2i(channelPresent), channelID, b2i(modelPresent), model))
}

func b2i(v bool) int {
	if v {
		return 1
	}
	return 0
}

func normalizeStatsStatusBucket(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "success":
		return "success"
	case "failed":
		return "failed"
	case "limited":
		return "limited"
	default:
		return "unknown"
	}
}

// extractValidDurationMs 从 detail_json 中提取单条有效耗时样本（毫秒）：
// 优先 duration_ms，其次 elapsed_ms；仅接受正有限数值（>0 且 <= 86400000ms），缺失或非法不补零。
func extractValidDurationMs(detailJSON string) (int64, bool) {
	trimmed := strings.TrimSpace(detailJSON)
	if trimmed == "" || trimmed == "{}" {
		return 0, false
	}
	var probe callLogDurationProbe
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&probe); err != nil {
		return 0, false
	}
	if ms, ok := parseValidDurationValue(probe.DurationMs); ok {
		return ms, true
	}
	if ms, ok := parseValidDurationValue(probe.ElapsedMs); ok {
		return ms, true
	}
	return 0, false
}

func parseValidDurationValue(val any) (int64, bool) {
	if val == nil {
		return 0, false
	}
	var f float64
	switch v := val.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			if i > 0 && i <= callStatsMaxValidDurationMs {
				return i, true
			}
			return 0, false
		}
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		f = parsed
	case float64:
		f = v
	case int64:
		if v > 0 && v <= callStatsMaxValidDurationMs {
			return v, true
		}
		return 0, false
	case int:
		i := int64(v)
		if i > 0 && i <= callStatsMaxValidDurationMs {
			return i, true
		}
		return 0, false
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			if i > 0 && i <= callStatsMaxValidDurationMs {
				return i, true
			}
			return 0, false
		}
		parsed, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > float64(callStatsMaxValidDurationMs) {
		return 0, false
	}
	if f < 1 {
		return 1, true
	}
	rounded := int64(math.Round(f))
	if rounded <= 0 {
		return 1, true
	}
	if rounded > callStatsMaxValidDurationMs {
		return callStatsMaxValidDurationMs, true
	}
	return rounded, true
}

func resolveCallLogTimestampMs(createdAtMs int64, timeStr string) (int64, bool) {
	if createdAtMs > 0 {
		return createdAtMs, true
	}
	s := strings.TrimSpace(timeStr)
	if s == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			ms := t.UTC().UnixMilli()
			if ms > 0 {
				return ms, true
			}
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05.000", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, callLogZone); err == nil {
			ms := t.UTC().UnixMilli()
			if ms > 0 {
				return ms, true
			}
		}
	}
	return 0, false
}

func floorDivInt64(a, b int64) int64 {
	q := a / b
	r := a % b
	if r != 0 && ((r < 0) != (b < 0)) {
		q--
	}
	return q
}

func safeAddInt64(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, errors.New("logs: int64 overflow in call stats accumulator")
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, errors.New("logs: int64 underflow in call stats accumulator")
	}
	return a + b, nil
}

func withBoundedTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if d <= 0 {
		return context.WithCancel(ctx)
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= d {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func wrapCallStatsDBErr(store *storage.SQLStore, op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %s: %s", ErrCallStatsUnavailable, op, store.SanitizeError(err))
}
