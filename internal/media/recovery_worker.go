package media

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

const (
	// P6 进程内恢复工作器默认工程起点（均支持经 ImageRecoveryWorkerConfig 覆盖）。
	DefaultRecoveryBatchLimit            = 32
	DefaultRecoveryMaxConcurrency        = 4
	DefaultRecoveryPerAccountConcurrency = 1
	DefaultRecoveryPollTimeout            = 15 * time.Second
	DefaultRecoveryExtraDownloadPerImage  = 15 * time.Second
	DefaultRecoveryMaxExtraDownloadBudget = 90 * time.Second
	DefaultRecoveryInitialBackoff         = 5 * time.Second
	DefaultRecoveryMaxBackoff            = 5 * time.Minute
	DefaultRecoveryMaxExternalAttempts   = 12
	DefaultRecoveryMaxWindow             = 30 * time.Minute
	DefaultRecoveryMaxLocalAttempts      = 12
	DefaultRecoveryTickInterval          = 2 * time.Second
	DefaultRecoverySweepInterval         = 15 * time.Second
	DefaultRecoveryLocalQueueCapacity    = 512
	DefaultRecoveryStaleSubmittingAge    = 60 * time.Second
)

// ImageRecoveryWorkerConfig 配置进程内单实例有界图片任务恢复工作器。
type ImageRecoveryWorkerConfig struct {
	ImageService          *ImageService
	Ledger                ExecutionLedger
	Upstream              UpstreamRecoveryExecutor
	Pool                  *accounts.Pool
	ProxyResolver         *proxy.Resolver
	ProxyLeaseManager     *proxy.LeaseManager
	Cooldown              *policy.CooldownTracker
	RateBudget            *policy.RateBudget
	MaintenanceCheck      func() bool
	MaintenanceEpoch      func() uint64
	BatchLimit            int
	MaxConcurrency        int
	PerAccountConcurrency int
	PollTimeout           time.Duration
	InitialBackoff        time.Duration
	MaxBackoff            time.Duration
	MaxExternalAttempts   int
	MaxRecoveryWindow     time.Duration
	MaxLocalAttempts      int
	TickInterval          time.Duration
	SweepInterval         time.Duration
	LocalQueueCapacity    int
	StaleSubmittingAge    time.Duration
	Now                   func() time.Time
	RandFloat             func() float64
	Logger                func(format string, args ...any)
}

// ImageRecoveryMetrics 仅暴露脱敏计数与耗时指标，严禁包含任务 ID、上游 ID、代理地址、错误原文或凭据。
type ImageRecoveryMetrics struct {
	Running                bool  `json:"running"`
	Paused                 bool  `json:"paused"`
	InFlight               int64 `json:"in_flight"`
	LocalQueueDepth        int   `json:"local_queue_depth"`
	CandidatesClaimed      int64 `json:"candidates_claimed"`
	ExternalPollsTotal     int64 `json:"external_polls_total"`
	RecoveredUpstreamTotal int64 `json:"recovered_upstream_total"`
	RecoveredLocalTotal    int64 `json:"recovered_local_total"`
	FailedTerminalTotal    int64 `json:"failed_terminal_total"`
	ConflictsTotal         int64 `json:"conflicts_total"`
	ExhaustedTotal         int64 `json:"exhausted_total"`
	ExternalDisabledTotal  int64 `json:"external_disabled_total"`
	LocalRepairErrorsTotal int64 `json:"local_repair_errors_total"`
	LastPollDurationMS     int64 `json:"last_poll_duration_ms"`
	MaxPollDurationMS      int64 `json:"max_poll_duration_ms"`
}

type localRepairEntry struct {
	taskID   string
	nextAtS  int64
	attempts int
}

// ImageRecoveryWorker 是单进程有界图片任务自动恢复工作器：
//   - 本地优先：先核对 Q5 防重结算与完整归属图库，result_saved 绝不查上游；
//   - 外查门禁：校验维护态、截止时间、预算、原账号身份哈希、原提供方配置哈希与强制代理（绝不降级直连或换号）；
//   - 零锁等待：先短事务 ClaimExternalPollCAS（末轮置 LocalRepairNeeded=true 且 leaseUntilS > 0），释放连接后再发单次只读查询；
//   - 有界隔离：单任务单飞、单账号并发受限、总并发有界、支持 PauseAndDrain/Resume/Stop 及维护世代栅栏。
type ImageRecoveryWorker struct {
	svc                   *ImageService
	ledger                ExecutionLedger
	upstream              UpstreamRecoveryExecutor
	pool                  *accounts.Pool
	proxyResolver         *proxy.Resolver
	proxyLease            *proxy.LeaseManager
	cooldown              *policy.CooldownTracker
	rateBudget            *policy.RateBudget
	maintenanceCheck      func() bool
	maintenanceEpochFn    func() uint64
	batchLimit            int
	maxConcurrency        int
	perAccountConcurrency int
	pollTimeout           time.Duration
	initialBackoff        time.Duration
	maxBackoff            time.Duration
	maxExternalAttempts   int
	maxRecoveryWindow     time.Duration
	maxLocalAttempts      int
	tickInterval          time.Duration
	sweepInterval         time.Duration
	localQueueCapacity    int
	staleSubmittingAge    time.Duration
	now                   func() time.Time
	randFloat             func() float64
	logger                func(format string, args ...any)

	paused      atomic.Bool
	workerEpoch atomic.Uint64
	wakeCh      chan struct{}

	runMu      sync.Mutex
	running    bool
	baseCtx    context.Context
	stopCancel context.CancelFunc
	loopWG     sync.WaitGroup

	cycleMu     sync.Mutex
	cycleCtx    context.Context
	cycleCancel context.CancelFunc

	schedMu          sync.Mutex
	schedCond        *sync.Cond
	globalInFlight   int
	dispatchInFlight int
	activeTasks      map[string]struct{}
	accountInFlight  map[string]int

	localQMu     sync.Mutex
	localPending map[string]localRepairEntry

	// 脱敏观测计数
	candidatesClaimed      atomic.Int64
	externalPollsTotal     atomic.Int64
	recoveredUpstreamTotal atomic.Int64
	recoveredLocalTotal    atomic.Int64
	failedTerminalTotal    atomic.Int64
	conflictsTotal         atomic.Int64
	exhaustedTotal         atomic.Int64
	externalDisabledTotal  atomic.Int64
	localRepairErrorsTotal atomic.Int64
	lastPollDurationMS     atomic.Int64
	maxPollDurationMS      atomic.Int64

	// 单元测试确定性屏障钩子（生产恒为 nil）
	beforeCommitOutcomeHook func(taskID string, status UpstreamRecoveryPollStatus)
	afterGalleryPersistHook func(taskID string)
}

// NewImageRecoveryWorker 校验核心依赖并构造进程内恢复工作器，同时自动向 ImageService 注册本地修复唤醒回调。
func NewImageRecoveryWorker(cfg ImageRecoveryWorkerConfig) (*ImageRecoveryWorker, error) {
	if cfg.ImageService == nil {
		return nil, errors.New("media: recovery worker requires non-nil ImageService")
	}
	ledger := cfg.Ledger
	if ledger == nil {
		ledger = cfg.ImageService.store
	}
	if ledger == nil {
		return nil, errors.New("media: recovery worker requires non-nil ExecutionLedger")
	}
	pool := cfg.Pool
	if pool == nil {
		pool = cfg.ImageService.pool
	}
	proxyRes := cfg.ProxyResolver
	if proxyRes == nil {
		proxyRes = cfg.ImageService.proxyResolver
	}
	proxyLease := cfg.ProxyLeaseManager
	if proxyLease == nil {
		proxyLease = cfg.ImageService.proxyLease
	}
	cooldown := cfg.Cooldown
	if cooldown == nil {
		cooldown = cfg.ImageService.cooldown
	}
	rateBudget := cfg.RateBudget
	if rateBudget == nil {
		rateBudget = cfg.ImageService.budget
	}

	maintCheck := cfg.MaintenanceCheck
	if maintCheck == nil {
		if sqlLedger, ok := ledger.(*SQLExecutionStore); ok && sqlLedger.Store() != nil {
			maintCheck = sqlLedger.Store().IsMaintenance
		} else {
			maintCheck = func() bool { return false }
		}
	}
	maintEpoch := cfg.MaintenanceEpoch
	if maintEpoch == nil {
		maintEpoch = cfg.ImageService.MaintenanceEpoch
	}

	batchLimit := cfg.BatchLimit
	if batchLimit <= 0 {
		batchLimit = DefaultRecoveryBatchLimit
	}
	maxConc := cfg.MaxConcurrency
	if maxConc <= 0 {
		maxConc = DefaultRecoveryMaxConcurrency
	}
	perAccConc := cfg.PerAccountConcurrency
	if perAccConc <= 0 {
		perAccConc = DefaultRecoveryPerAccountConcurrency
	}
	pollTimeout := cfg.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = DefaultRecoveryPollTimeout
	}
	initBackoff := cfg.InitialBackoff
	if initBackoff <= 0 {
		initBackoff = DefaultRecoveryInitialBackoff
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = DefaultRecoveryMaxBackoff
	}
	if maxBackoff < initBackoff {
		maxBackoff = initBackoff
	}
	maxExt := cfg.MaxExternalAttempts
	if maxExt <= 0 {
		maxExt = DefaultRecoveryMaxExternalAttempts
	}
	maxWin := cfg.MaxRecoveryWindow
	if maxWin <= 0 {
		maxWin = DefaultRecoveryMaxWindow
	}
	maxLoc := cfg.MaxLocalAttempts
	if maxLoc <= 0 {
		maxLoc = DefaultRecoveryMaxLocalAttempts
	}
	tickInterval := cfg.TickInterval
	if tickInterval <= 0 {
		tickInterval = DefaultRecoveryTickInterval
	}
	sweepInterval := cfg.SweepInterval
	if sweepInterval <= 0 {
		sweepInterval = DefaultRecoverySweepInterval
	}
	localCap := cfg.LocalQueueCapacity
	if localCap <= 0 {
		localCap = DefaultRecoveryLocalQueueCapacity
	}
	staleAge := cfg.StaleSubmittingAge
	if staleAge <= 0 {
		staleAge = DefaultRecoveryStaleSubmittingAge
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = cfg.ImageService.clockNow
	}
	randFn := cfg.RandFloat
	if randFn == nil {
		randFn = rand.Float64
	}

	cycleCtx, cycleCancel := context.WithCancel(context.Background())
	w := &ImageRecoveryWorker{
		svc:                   cfg.ImageService,
		ledger:                ledger,
		upstream:              cfg.Upstream,
		pool:                  pool,
		proxyResolver:         proxyRes,
		proxyLease:            proxyLease,
		cooldown:              cooldown,
		rateBudget:            rateBudget,
		maintenanceCheck:      maintCheck,
		maintenanceEpochFn:    maintEpoch,
		batchLimit:            batchLimit,
		maxConcurrency:        maxConc,
		perAccountConcurrency: perAccConc,
		pollTimeout:           pollTimeout,
		initialBackoff:        initBackoff,
		maxBackoff:            maxBackoff,
		maxExternalAttempts:   maxExt,
		maxRecoveryWindow:     maxWin,
		maxLocalAttempts:      maxLoc,
		tickInterval:          tickInterval,
		sweepInterval:         sweepInterval,
		localQueueCapacity:    localCap,
		staleSubmittingAge:    staleAge,
		now:                   nowFn,
		randFloat:             randFn,
		logger:                cfg.Logger,
		wakeCh:                make(chan struct{}, 1),
		baseCtx:               context.Background(),
		cycleCtx:              cycleCtx,
		cycleCancel:           cycleCancel,
		activeTasks:           make(map[string]struct{}),
		accountInFlight:       make(map[string]int),
		localPending:          make(map[string]localRepairEntry),
	}
	w.schedCond = sync.NewCond(&w.schedMu)
	w.workerEpoch.Store(1)

	cfg.ImageService.SetLocalRepairNotifier(w.NotifyLocalRepair)
	return w, nil
}

func (w *ImageRecoveryWorker) clockNow() time.Time {
	if w == nil || w.now == nil {
		return time.Now().UTC()
	}
	return w.now().UTC()
}

func (w *ImageRecoveryWorker) isMaintenance() bool {
	if w == nil || w.maintenanceCheck == nil {
		return false
	}
	return w.maintenanceCheck()
}

func (w *ImageRecoveryWorker) maintenanceEpoch() uint64 {
	if w == nil || w.maintenanceEpochFn == nil {
		return 1
	}
	ep := w.maintenanceEpochFn()
	if ep == 0 {
		return 1
	}
	return ep
}

func (w *ImageRecoveryWorker) logf(format string, args ...any) {
	if w != nil && w.logger != nil {
		w.logger(format, args...)
	}
}

func (w *ImageRecoveryWorker) signalWake() {
	if w == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *ImageRecoveryWorker) currentCycleContext() context.Context {
	w.cycleMu.Lock()
	ctx := w.cycleCtx
	w.cycleMu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (w *ImageRecoveryWorker) resetCycleContext(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	w.cycleMu.Lock()
	oldCancel := w.cycleCancel
	w.cycleCtx, w.cycleCancel = context.WithCancel(parent)
	w.cycleMu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
}

func (w *ImageRecoveryWorker) cancelCycleContext() {
	w.cycleMu.Lock()
	cancel := w.cycleCancel
	w.cycleMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// NotifyLocalRepair 将指定任务投递至有界去重本地修复队列并唤醒工作器（DB 暂不可写时不丢通知，满时安全降级交兜底巡检）。
// 若队列中已有正在指数退避中的内部重试条目（attempts > 0 且 nextAtS > nowS），保持其退避窗口不被强行重置为 nowS。
func (w *ImageRecoveryWorker) NotifyLocalRepair(taskID string) {
	if w == nil {
		return
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return
	}
	nowS := w.clockNow().Unix()
	shouldWake := false
	w.localQMu.Lock()
	if existing, ok := w.localPending[id]; ok {
		if existing.attempts > 0 && existing.nextAtS > nowS {
			w.localQMu.Unlock()
			return
		}
		if nowS < existing.nextAtS {
			existing.nextAtS = nowS
		}
		w.localPending[id] = existing
		shouldWake = true
	} else if len(w.localPending) < w.localQueueCapacity {
		w.localPending[id] = localRepairEntry{
			taskID:   id,
			nextAtS:  nowS,
			attempts: 0,
		}
		shouldWake = true
	} else {
		w.localRepairErrorsTotal.Add(1)
		w.logf("media recovery: local repair queue full (cap=%d); relying on periodic index sweep", w.localQueueCapacity)
	}
	w.localQMu.Unlock()
	if shouldWake {
		w.signalWake()
	}
}

// Start 启动后台有界恢复调度循环（幂等）。
// 说明：不主动发送 0ms 空唤醒——启动前 RecoverOnStartup 已完成本地恢复；若启动前已有
// NotifyLocalRepair 入队则 wakeCh 已缓冲信号会立即消费，否则按首个 tickInterval / 后续通知平稳启动，
// 避免冷启动瞬间突发扫库争用连接池。
func (w *ImageRecoveryWorker) Start(ctx context.Context) {
	if w == nil {
		return
	}
	w.runMu.Lock()
	if w.running {
		w.runMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	w.baseCtx = runCtx
	w.stopCancel = cancel
	w.running = true
	w.resetCycleContext(runCtx)
	w.loopWG.Add(1)
	go w.runLoop(runCtx)
	w.runMu.Unlock()
}

// PauseAndDrain 停止新领取、立即取消全部在途查询与 DB 候选读并等待所有在途协程排空。
func (w *ImageRecoveryWorker) PauseAndDrain(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.schedMu.Lock()
	w.paused.Store(true)
	w.schedMu.Unlock()
	w.workerEpoch.Add(1)
	w.cancelCycleContext()

	return w.waitInFlightZero(ctx)
}

// Resume 推进工作世代、重置查询取消上下文并恢复后台恢复调度。
func (w *ImageRecoveryWorker) Resume() {
	if w == nil {
		return
	}
	w.runMu.Lock()
	parent := w.baseCtx
	if parent == nil {
		parent = context.Background()
	}
	w.runMu.Unlock()

	w.workerEpoch.Add(1)
	w.resetCycleContext(parent)
	w.schedMu.Lock()
	w.paused.Store(false)
	w.schedMu.Unlock()
	w.signalWake()
}

// Stop 优雅停止调度循环、取消所有在途查询与 DB 候选读并等待排空（受 ctx 限时约束）。
func (w *ImageRecoveryWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.schedMu.Lock()
	w.paused.Store(true)
	w.schedMu.Unlock()
	w.workerEpoch.Add(1)
	w.cancelCycleContext()

	w.runMu.Lock()
	wasRunning := w.running
	cancel := w.stopCancel
	w.running = false
	w.stopCancel = nil
	w.runMu.Unlock()

	if cancel != nil {
		cancel()
	}

	if err := w.waitInFlightZero(ctx); err != nil {
		return err
	}
	if !wasRunning {
		return nil
	}
	done := make(chan struct{})
	go func() {
		w.loopWG.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *ImageRecoveryWorker) waitInFlightZero(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	stopCancel := context.AfterFunc(ctx, func() {
		w.schedMu.Lock()
		w.schedCond.Broadcast()
		w.schedMu.Unlock()
	})
	defer stopCancel()

	w.schedMu.Lock()
	for (w.globalInFlight > 0 || w.dispatchInFlight > 0) && ctx.Err() == nil {
		w.schedCond.Wait()
	}
	w.schedMu.Unlock()
	return ctx.Err()
}

// Metrics 返回脱敏后的工作器运行指标快照。
func (w *ImageRecoveryWorker) Metrics() ImageRecoveryMetrics {
	if w == nil {
		return ImageRecoveryMetrics{}
	}
	w.runMu.Lock()
	running := w.running
	w.runMu.Unlock()

	w.schedMu.Lock()
	inFlight := int64(w.globalInFlight)
	w.schedMu.Unlock()

	w.localQMu.Lock()
	qDepth := len(w.localPending)
	w.localQMu.Unlock()

	return ImageRecoveryMetrics{
		Running:                running,
		Paused:                 w.paused.Load(),
		InFlight:               inFlight,
		LocalQueueDepth:        qDepth,
		CandidatesClaimed:      w.candidatesClaimed.Load(),
		ExternalPollsTotal:     w.externalPollsTotal.Load(),
		RecoveredUpstreamTotal: w.recoveredUpstreamTotal.Load(),
		RecoveredLocalTotal:    w.recoveredLocalTotal.Load(),
		FailedTerminalTotal:    w.failedTerminalTotal.Load(),
		ConflictsTotal:         w.conflictsTotal.Load(),
		ExhaustedTotal:         w.exhaustedTotal.Load(),
		ExternalDisabledTotal:  w.externalDisabledTotal.Load(),
		LocalRepairErrorsTotal: w.localRepairErrorsTotal.Load(),
		LastPollDurationMS:     w.lastPollDurationMS.Load(),
		MaxPollDurationMS:      w.maxPollDurationMS.Load(),
	}
}

func (w *ImageRecoveryWorker) runLoop(ctx context.Context) {
	defer w.loopWG.Done()
	tick := time.NewTicker(w.tickInterval)
	defer tick.Stop()
	sweep := time.NewTicker(w.sweepInterval)
	defer sweep.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wakeCh:
			_, _ = w.dispatchWave(ctx, false, false)
		case <-tick.C:
			_, _ = w.dispatchWave(ctx, false, false)
		case <-sweep.C:
			_, _ = w.dispatchWave(ctx, true, false)
		}
	}
}

// RunOnceForTest 同步执行一轮完整的有界恢复波次（含本地修复队列、到期 pending 候选与兜底索引巡检），
// 严格遵守总并发、单账号并发与单任务单飞约束，等待本波次全部已派发任务完成后返回，便于单测零 sleep 确定性验证。
func (w *ImageRecoveryWorker) RunOnceForTest(ctx context.Context) (int, error) {
	if w == nil {
		return 0, errors.New("media: recovery worker is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return w.dispatchWave(ctx, true, true)
}

// WaitInFlightForTest 等待后台调度循环已派发的在途恢复任务全部收敛至 0（供集成测试在 Start() 后同步收口）。
func (w *ImageRecoveryWorker) WaitInFlightForTest(ctx context.Context) error {
	if w == nil {
		return errors.New("media: recovery worker is nil")
	}
	return w.waitInFlightZero(ctx)
}

func (w *ImageRecoveryWorker) tryReserveSlot(taskID, accountID string) (func(), bool) {
	id := strings.TrimSpace(taskID)
	acc := strings.TrimSpace(accountID)
	if id == "" {
		return nil, false
	}
	w.schedMu.Lock()
	defer w.schedMu.Unlock()

	if w.paused.Load() || w.globalInFlight >= w.maxConcurrency {
		return nil, false
	}
	if _, busy := w.activeTasks[id]; busy {
		return nil, false
	}
	if acc != "" && w.accountInFlight[acc] >= w.perAccountConcurrency {
		return nil, false
	}
	w.globalInFlight++
	w.activeTasks[id] = struct{}{}
	if acc != "" {
		w.accountInFlight[acc]++
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			w.schedMu.Lock()
			delete(w.activeTasks, id)
			if acc != "" {
				w.accountInFlight[acc]--
				if w.accountInFlight[acc] <= 0 {
					delete(w.accountInFlight, acc)
				}
			}
			w.globalInFlight--
			if w.globalInFlight <= 0 {
				w.globalInFlight = 0
			}
			w.schedCond.Broadcast()
			w.schedMu.Unlock()
		})
	}
	return release, true
}

func (w *ImageRecoveryWorker) popDueLocalRepairEntries(nowUnix int64, limit int) []localRepairEntry {
	w.localQMu.Lock()
	defer w.localQMu.Unlock()
	if len(w.localPending) == 0 {
		return nil
	}
	due := make([]localRepairEntry, 0)
	for _, entry := range w.localPending {
		if entry.nextAtS <= nowUnix {
			due = append(due, entry)
		}
	}
	if len(due) == 0 {
		return nil
	}
	sort.SliceStable(due, func(i, j int) bool {
		if due[i].nextAtS != due[j].nextAtS {
			return due[i].nextAtS < due[j].nextAtS
		}
		return due[i].taskID < due[j].taskID
	})
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	for _, e := range due {
		delete(w.localPending, e.taskID)
	}
	return due
}

func (w *ImageRecoveryWorker) requeueLocalRepairOnError(entry localRepairEntry, nowUnix int64) {
	entry.attempts++
	if entry.attempts >= w.maxLocalAttempts {
		w.localRepairErrorsTotal.Add(1)
		w.logf("media recovery: bounded local repair attempts exhausted (attempts=%d); evidence preserved", entry.attempts)
		return
	}
	delay := w.computeBackoff(entry.attempts, 0)
	entry.nextAtS = nowUnix + int64(ceilSeconds(delay))
	w.localQMu.Lock()
	if existing, ok := w.localPending[entry.taskID]; ok {
		if existing.attempts > entry.attempts {
			entry.attempts = existing.attempts
		}
		if existing.nextAtS > entry.nextAtS {
			entry.nextAtS = existing.nextAtS
		}
		w.localPending[entry.taskID] = entry
	} else if len(w.localPending) < w.localQueueCapacity {
		w.localPending[entry.taskID] = entry
	}
	w.localQMu.Unlock()
}

func (w *ImageRecoveryWorker) requeueLocalRepairByTaskIDOnError(taskID string, nowUnix int64) {
	id := strings.TrimSpace(taskID)
	if w == nil || id == "" {
		return
	}
	w.localQMu.Lock()
	existing, ok := w.localPending[id]
	w.localQMu.Unlock()
	if !ok {
		existing = localRepairEntry{taskID: id, attempts: 0}
	}
	w.requeueLocalRepairOnError(existing, nowUnix)
}

func (w *ImageRecoveryWorker) dispatchWave(ctx context.Context, runSweep bool, waitBatch bool) (int, error) {
	if w.paused.Load() || w.isMaintenance() {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	w.schedMu.Lock()
	if w.paused.Load() {
		w.schedMu.Unlock()
		return 0, nil
	}
	w.dispatchInFlight++
	w.schedMu.Unlock()
	defer func() {
		w.schedMu.Lock()
		w.dispatchInFlight--
		if w.dispatchInFlight < 0 {
			w.dispatchInFlight = 0
		}
		w.schedCond.Broadcast()
		w.schedMu.Unlock()
	}()

	if w.isMaintenance() {
		return 0, nil
	}

	// 将同步候选读查询绑定至 currentCycleContext()，确保 PauseAndDrain/Stop 立即取消在途 DB 读查询并等待其退出；
	// 派生 goroutine 仍传入父 ctx（避免 dispatchWave 非阻塞返回时 defer cancelQuery 误取消后台任务）。
	queryCtx, cancelQuery := deriveCycleBoundContext(ctx, w.currentCycleContext())
	defer cancelQuery()
	if w.paused.Load() || w.isMaintenance() {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if queryCtx.Err() != nil {
		return 0, nil
	}

	nowUnix := w.clockNow().Unix()
	var (
		batchWG    sync.WaitGroup
		dispatched int
		firstErr   error
	)

	// 1. 优先消费有界去重本地修复队列（无需访问上游）。
	dueLocal := w.popDueLocalRepairEntries(nowUnix, w.batchLimit)
	for _, entry := range dueLocal {
		if w.paused.Load() || w.isMaintenance() {
			// 未执行的条目放回队列，防止暂停期间丢失唤醒。
			w.localQMu.Lock()
			if _, exists := w.localPending[entry.taskID]; !exists && len(w.localPending) < w.localQueueCapacity {
				w.localPending[entry.taskID] = entry
			}
			w.localQMu.Unlock()
			continue
		}
		if w.svc.IsTaskInFlight(entry.taskID) {
			// 活跃请求尚未结束，稍后复查。
			entry.nextAtS = nowUnix + 1
			w.localQMu.Lock()
			if _, exists := w.localPending[entry.taskID]; !exists && len(w.localPending) < w.localQueueCapacity {
				w.localPending[entry.taskID] = entry
			}
			w.localQMu.Unlock()
			continue
		}
		release, ok := w.tryReserveSlot(entry.taskID, "")
		if !ok {
			w.localQMu.Lock()
			if _, exists := w.localPending[entry.taskID]; !exists && len(w.localPending) < w.localQueueCapacity {
				w.localPending[entry.taskID] = entry
			}
			w.localQMu.Unlock()
			break
		}
		dispatched++
		batchWG.Add(1)
		e := entry
		go func() {
			defer batchWG.Done()
			defer release()
			w.handleLocalRepairEntry(ctx, e)
		}()
	}

	// 2. 按索引 idx_jm_image_tasks_recovery_due 领取到期 pending_verification 候选任务。
	if !w.paused.Load() && !w.isMaintenance() && queryCtx.Err() == nil {
		dueCandidates, err := w.ledger.ClaimDueRecoveryTasks(queryCtx, nowUnix, w.batchLimit)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			for _, cand := range dueCandidates {
				if w.paused.Load() || w.isMaintenance() {
					break
				}
				if w.svc.IsTaskInFlight(cand.TaskID) {
					continue
				}
				// 外查候选需绑定原账号并发上限（默认单账号 1），本地仅修复不占账号外查槽。
				accLimitKey := ""
				if cand.Recovery != nil && cand.Recovery.CanAutoPollUpstream() {
					accLimitKey = strings.TrimSpace(cand.AccountID)
				}
				release, ok := w.tryReserveSlot(cand.TaskID, accLimitKey)
				if !ok {
					// 可能仅是该账号并发满载而全局仍有余量，继续扫描其他账号的候选任务！
					w.schedMu.Lock()
					full := w.globalInFlight >= w.maxConcurrency
					w.schedMu.Unlock()
					if full {
						break
					}
					continue
				}
				dispatched++
				batchWG.Add(1)
				recCopy := cand.clone()
				go func() {
					defer batchWG.Done()
					defer release()
					w.processDuePendingTask(ctx, recCopy)
				}()
			}
		}
	}

	// 3. 定期有界索引兜底巡检：扫描 result_saved 与退出执行的遗留 submitting（排除活跃任务）。
	if runSweep && !w.paused.Load() && !w.isMaintenance() && queryCtx.Err() == nil {
		staleBefore := nowUnix - int64(w.staleSubmittingAge.Seconds())
		sweepCandidates, err := w.ledger.ListLocalRepairCandidates(queryCtx, staleBefore, w.batchLimit)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			for _, cand := range sweepCandidates {
				if w.paused.Load() || w.isMaintenance() {
					break
				}
				if w.svc.IsTaskInFlight(cand.TaskID) {
					continue
				}
				release, ok := w.tryReserveSlot(cand.TaskID, "")
				if !ok {
					break
				}
				dispatched++
				batchWG.Add(1)
				tid := cand.TaskID
				go func() {
					defer batchWG.Done()
					defer release()
					_ = w.processLocalRepairTask(ctx, tid)
				}()
			}
		}
	}

	if waitBatch {
		batchWG.Wait()
	}
	return dispatched, firstErr
}

func (w *ImageRecoveryWorker) handleLocalRepairEntry(ctx context.Context, entry localRepairEntry) {
	if w.paused.Load() || w.isMaintenance() {
		w.localQMu.Lock()
		if _, exists := w.localPending[entry.taskID]; !exists && len(w.localPending) < w.localQueueCapacity {
			w.localPending[entry.taskID] = entry
		}
		w.localQMu.Unlock()
		return
	}
	if err := w.processLocalRepairTask(ctx, entry.taskID); err != nil {
		if w.paused.Load() || w.isMaintenance() || errors.Is(err, context.Canceled) {
			w.localQMu.Lock()
			if _, exists := w.localPending[entry.taskID]; !exists && len(w.localPending) < w.localQueueCapacity {
				w.localPending[entry.taskID] = entry
			}
			w.localQMu.Unlock()
			return
		}
		w.requeueLocalRepairOnError(entry, w.clockNow().Unix())
	}
}

// processLocalRepairTask 对单个非活跃任务执行纯本地核验与结算修复（绝不发起上游生图或外部查询）。
func (w *ImageRecoveryWorker) processLocalRepairTask(ctx context.Context, taskID string) error {
	if w.paused.Load() || w.isMaintenance() {
		return nil
	}
	if w.svc.IsTaskInFlight(taskID) {
		return nil
	}
	startEpoch := w.maintenanceEpoch()
	unlockTask := w.svc.lockTask(taskID)
	defer unlockTask()

	if w.paused.Load() || w.isMaintenance() || w.svc.IsTaskInFlight(taskID) || w.maintenanceEpoch() != startEpoch {
		return nil
	}

	cycleBoundCtx, cancelCycle := deriveCycleBoundContext(ctx, w.currentCycleContext())
	defer cancelCycle()
	if cycleBoundCtx.Err() != nil {
		return context.Canceled
	}

	now := w.clockNow()
	nowUnix := now.Unix()

	rec, ok, err := w.ledger.GetStrict(ctx, taskID)
	if err != nil {
		return err
	}
	if !ok || rec.FromDedupFact {
		return nil
	}

	switch rec.Status {
	case ExecStatusSucceeded, ExecStatusFailed:
		return nil

	case ExecStatusResultSaved:
		// result_saved 绝不再查上游：优先核对 Q5 防重结算，再校验图库并补齐唯一结算。
		reconciled, recErr := w.ledger.ReconcileIfDedupSettled(ctx, rec.TaskID, nowUnix)
		if recErr != nil {
			return recErr
		}
		if reconciled {
			w.recoveredLocalTotal.Add(1)
			return nil
		}
		if catErr := w.svc.ensureCatalogEntriesForSaved(rec, now); catErr != nil {
			return catErr
		}
		via := RecoverySourceLocalRepair
		if rec.Recovery != nil && strings.TrimSpace(rec.Recovery.RecoveredVia) != "" {
			via = strings.TrimSpace(rec.Recovery.RecoveredVia)
		}
		won, settleErr := w.svc.settleResultSavedRecordWithSource(ctx, rec.TaskID, false, via)
		if settleErr != nil {
			return settleErr
		}
		if won {
			w.recoveredLocalTotal.Add(1)
		}
		return nil

	case ExecStatusSubmitting:
		// 仅对已退出执行（非活跃）的遗留 submitting 进行本地修复：
		// 1) 若 Q5 已结算直接推进 succeeded；
		// 2) 若图库已有完整归属一致图片，推进 result_saved 并唯一结算；
		// 3) 否则安全转为 pending_verification（绝不标 failed 释放幂等！）。
		reconciled, recErr := w.ledger.ReconcileIfDedupSettled(ctx, rec.TaskID, nowUnix)
		if recErr != nil {
			return recErr
		}
		if reconciled {
			w.recoveredLocalTotal.Add(1)
			return nil
		}
		insp, inspErr := w.svc.inspectTaskGallery(cycleBoundCtx, rec)
		if inspErr != nil {
			if cycleBoundCtx.Err() != nil {
				return context.Canceled
			}
			return inspErr
		}
		if insp.State == galleryInspectComplete {
			_, transitioned, trErr := w.ledger.TransitionToResultSavedConditional(
				ctx,
				rec.TaskID,
				nil,
				insp.Refs,
				firstNonEmpty(rec.UpstreamID, insp.UpstreamID),
				outboundOrLen(rec.OutboundCount, len(insp.Refs)),
				rec.ElapsedMS,
				nowUnix,
				RecoverySourceLocalRepair,
			)
			if trErr != nil {
				return trErr
			}
			if !transitioned {
				w.conflictsTotal.Add(1)
				return nil
			}
			won, settleErr := w.svc.settleResultSavedRecordWithSource(ctx, rec.TaskID, false, RecoverySourceLocalRepair)
			if settleErr != nil {
				return settleErr
			}
			if won {
				w.recoveredLocalTotal.Add(1)
			}
			return nil
		}

		var pendingMeta *RecoveryMetadata
		var nextAtS int64
		if insp.State == galleryInspectPartial || insp.State == galleryInspectConflict {
			if rec.Recovery != nil {
				pendingMeta = rec.Recovery.Clone()
			} else {
				pendingMeta = &RecoveryMetadata{
					Version: RecoverySchemaVersion,
					Mode:    RecoveryModeLocalOnly,
				}
			}
			pendingMeta.Capability = RecoveryCapabilityNone
			pendingMeta.ExternalDisabled = true
			pendingMeta.LocalRepairNeeded = false
			pendingMeta.ReasonCode = insp.ReasonCode
		} else if rec.Recovery != nil && rec.Recovery.CanAutoPollUpstream() {
			pendingMeta = &RecoveryMetadata{
				ReasonCode: "local_repair_submitting_interrupted",
			}
			nextAtS = nowUnix
		}
		_, _, trErr := w.ledger.TransitionToPendingWithRecovery(
			ctx,
			rec.TaskID,
			rec.UpstreamID,
			"submission interrupted before completion; verification required",
			rec.OutboundCount,
			rec.ElapsedMS,
			nowUnix,
			pendingMeta,
			nextAtS,
		)
		return trErr

	case ExecStatusPendingVerification:
		reconciled, recErr := w.ledger.ReconcileIfDedupSettled(ctx, rec.TaskID, nowUnix)
		if recErr != nil {
			return recErr
		}
		if reconciled {
			w.recoveredLocalTotal.Add(1)
			return nil
		}
		insp, inspErr := w.svc.inspectTaskGallery(cycleBoundCtx, rec)
		if inspErr != nil {
			if cycleBoundCtx.Err() != nil {
				return context.Canceled
			}
			return inspErr
		}
		if insp.State == galleryInspectComplete {
			cond := &ResolutionCondition{
				RequireCondition: true,
				MaintenanceEpoch: startEpoch,
				Source:           PendingSourceImageTask,
				TaskID:           rec.TaskID,
				CallerKind:       rec.CallerKind,
				CallerID:         rec.CallerID,
				ExpectedVersion:  rec.Version,
			}
			_, transitioned, trErr := w.ledger.TransitionToResultSavedConditional(
				ctx,
				rec.TaskID,
				cond,
				insp.Refs,
				firstNonEmpty(rec.UpstreamID, insp.UpstreamID),
				outboundOrLen(rec.OutboundCount, len(insp.Refs)),
				rec.ElapsedMS,
				nowUnix,
				RecoverySourceGalleryLocal,
			)
			if trErr != nil {
				return trErr
			}
			if !transitioned {
				w.conflictsTotal.Add(1)
				return nil
			}
			won, settleErr := w.svc.settleResultSavedRecordWithSource(ctx, rec.TaskID, false, RecoverySourceGalleryLocal)
			if settleErr != nil {
				return settleErr
			}
			if won {
				w.recoveredLocalTotal.Add(1)
			}
			return nil
		}
		if insp.State == galleryInspectPartial || insp.State == galleryInspectConflict {
			w.disableExternalPolling(ctx, rec, insp.ReasonCode, nowUnix)
			return nil
		}
		// 图库确认为空：若原外查已耗尽/禁用且标记了 LocalRepairNeeded，则完成 §4.5 本地复核闭环并清除调度。
		if rec.Recovery != nil && rec.Recovery.LocalRepairNeeded {
			maxExt := rec.Recovery.MaxExternalAttempts
			if maxExt <= 0 {
				maxExt = w.maxExternalAttempts
			}
			expired := rec.Recovery.DeadlineAtS > 0 && nowUnix >= rec.Recovery.DeadlineAtS
			exhausted := rec.Recovery.ExternalAttempts >= maxExt
			if !rec.Recovery.CanAutoPollUpstream() || expired || exhausted {
				nextMeta := rec.Recovery.Clone()
				nextMeta.LocalRepairNeeded = false
				if expired {
					nextMeta.ReasonCode = "recovery_deadline_exceeded"
				} else if exhausted {
					nextMeta.ReasonCode = "recovery_budget_exhausted"
				}
				_, _, updErr := w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, 0, nowUnix)
				if updErr != nil {
					return updErr
				}
				if expired || exhausted {
					w.exhaustedTotal.Add(1)
				}
			}
		}
		return nil

	default:
		return nil
	}
}

// processDuePendingTask 处理到期的 pending_verification 候选任务：
// 严格执行「本地优先 -> 前置安全门禁 -> 短事务 CAS 领取 -> 零锁上游单次查询 -> 二次核验落盘与结算」。
func (w *ImageRecoveryWorker) processDuePendingTask(ctx context.Context, candidate ExecutionRecord) {
	if w.paused.Load() || w.isMaintenance() || w.svc.IsTaskInFlight(candidate.TaskID) {
		return
	}
	startEpoch := w.maintenanceEpoch()
	cycleBoundCtx, cancelCycle := deriveCycleBoundContext(ctx, w.currentCycleContext())
	defer cancelCycle()
	if cycleBoundCtx.Err() != nil {
		return
	}
	now := w.clockNow()
	nowUnix := now.Unix()

	// 步骤 1：复读最新状态，确保不处理孤立 dedup_fact 或已流转任务。
	rec, ok, getErr := w.ledger.GetStrict(ctx, candidate.TaskID)
	if getErr != nil || !ok || rec.Status != ExecStatusPendingVerification || rec.FromDedupFact {
		return
	}

	// 步骤 2：本地优先 —— 交叉核对 Q5 实际结算。
	reconciled, recErr := w.ledger.ReconcileIfDedupSettled(ctx, rec.TaskID, nowUnix)
	if recErr != nil {
		_ = w.advanceLocalRepairBackoff(ctx, rec, nowUnix, "local_dedup_check_error")
		return
	}
	if reconciled {
		w.recoveredLocalTotal.Add(1)
		return
	}

	// 步骤 3：本地优先 —— 严格核验图库完整可读结果（绝不因部分图或读错覆盖写库；绑定 cycleCtx 确保 PauseAndDrain 立即中断慢 WebDAV 拉取）。
	insp, inspErr := w.svc.inspectTaskGallery(cycleBoundCtx, rec)
	if inspErr != nil {
		if cycleBoundCtx.Err() != nil || w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
			return
		}
		_ = w.advanceLocalRepairBackoff(ctx, rec, nowUnix, "local_gallery_read_error")
		return
	}
	switch insp.State {
	case galleryInspectComplete:
		w.recoverPendingFromLocalGallery(ctx, rec.TaskID, startEpoch)
		return
	case galleryInspectPartial, galleryInspectConflict:
		w.disableExternalPolling(ctx, rec, insp.ReasonCode, nowUnix)
		return
	}

	// 步骤 4：图库已确认完全为空；校验自动上游回查元数据、截止时间与剩余预算。
	meta := rec.Recovery
	if meta == nil {
		_, _, _ = w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, RecoveryMetadata{
			Version:          RecoverySchemaVersion,
			Mode:             RecoveryModeLocalOnly,
			Capability:       RecoveryCapabilityNone,
			ExternalDisabled: true,
			ReasonCode:       "no_recovery_checkpoint",
		}, 0, nowUnix)
		return
	}

	maxExt := meta.MaxExternalAttempts
	if maxExt <= 0 {
		maxExt = w.maxExternalAttempts
	}
	expired := meta.DeadlineAtS > 0 && nowUnix >= meta.DeadlineAtS
	exhausted := meta.ExternalAttempts >= maxExt
	if !meta.CanAutoPollUpstream() || expired || exhausted {
		nextMeta := meta.Clone()
		nextMeta.LocalRepairNeeded = false
		if expired {
			nextMeta.ReasonCode = "recovery_deadline_exceeded"
		} else if exhausted {
			nextMeta.ReasonCode = "recovery_budget_exhausted"
		} else if nextMeta.ReasonCode == "" {
			nextMeta.ReasonCode = "external_recovery_disabled"
		}
		_, updated, _ := w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, 0, nowUnix)
		if updated && (expired || exhausted) {
			w.exhaustedTotal.Add(1)
		}
		return
	}

	// 步骤 5：外查前多重安全与一致性门禁（严禁换号、严禁降级直连、严禁忽略配置改址或账号替换）。
	if w.upstream == nil {
		w.disableExternalPolling(ctx, rec, "upstream_recovery_unwired", nowUnix)
		return
	}
	if w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
		return
	}

	// 5.1 配置改址门禁（fail-closed：缺失 ProviderBaseURLHash 或与当前提供方配置摘要不一致一律禁止外查）
	if strings.TrimSpace(meta.ProviderBaseURLHash) == "" {
		w.disableExternalPolling(ctx, rec, "provider_base_url_unverifiable", nowUnix)
		return
	}
	curBaseHash := strings.TrimSpace(w.upstream.CurrentProviderBaseURLHash(rec.ChannelID))
	if curBaseHash == "" || curBaseHash != strings.TrimSpace(meta.ProviderBaseURLHash) {
		w.disableExternalPolling(ctx, rec, "provider_base_url_changed", nowUnix)
		return
	}

	// 5.2 原账号存在性、健康态、渠道/线路与主体哈希门禁（绝不换号！）
	if strings.TrimSpace(rec.AccountID) == "" || w.pool == nil {
		w.disableExternalPolling(ctx, rec, "account_unavailable", nowUnix)
		return
	}
	accSnap, accExists := w.pool.GetAccount(rec.AccountID)
	if !accExists {
		w.disableExternalPolling(ctx, rec, "account_not_found", nowUnix)
		return
	}
	if accounts.IsDisabledAccount(accSnap) {
		w.disableExternalPolling(ctx, rec, "account_disabled", nowUnix)
		return
	}
	if accounts.IsDeadStatus(accSnap.Status) || accSnap.IsVerificationPaused() {
		w.disableExternalPolling(ctx, rec, "account_unavailable", nowUnix)
		return
	}
	accChannel := accounts.ChannelIDOf(accSnap.SourceType, accSnap.ChannelID)
	if !strings.EqualFold(accChannel, rec.ChannelID) {
		w.disableExternalPolling(ctx, rec, "account_channel_mismatch", nowUnix)
		return
	}
	if !accountMatchesChannelLine(accSnap, rec.ChannelID, rec.LineID) {
		w.disableExternalPolling(ctx, rec, "account_line_mismatch", nowUnix)
		return
	}
	if strings.TrimSpace(meta.AccountSubjectHash) == "" {
		w.disableExternalPolling(ctx, rec, "account_subject_unverifiable", nowUnix)
		return
	}
	curSubHash := ComputeAccountSubjectHash(rec.ChannelID, rec.AccountID, accountSubjectView(accSnap))
	if curSubHash == "" {
		w.disableExternalPolling(ctx, rec, "account_subject_unverifiable", nowUnix)
		return
	}
	if curSubHash != strings.TrimSpace(meta.AccountSubjectHash) {
		w.disableExternalPolling(ctx, rec, "account_subject_changed", nowUnix)
		return
	}

	// 5.3 账号与渠道冷却门禁（冷却期内推迟而不消耗外查预算）
	if w.cooldown != nil {
		if gate := w.cooldown.Check(rec.ChannelID, rec.AccountID, "image"); !gate.Allowed {
			if gate.Paused {
				w.disableExternalPolling(ctx, rec, "account_verification_required", nowUnix)
				return
			}
			w.deferWithoutConsumingExternalBudget(ctx, rec, nowUnix+int64(ceilSeconds(gate.RetryAfter)), "account_cooldown_deferred", nowUnix)
			return
		}
	}
	if accSnap.InImageCooldown(now) {
		deferUntil := accSnap.ImageCooldownUntil.Unix()
		if deferUntil <= nowUnix {
			deferUntil = nowUnix + 1
		}
		w.deferWithoutConsumingExternalBudget(ctx, rec, deferUntil, "account_cooldown_deferred", nowUnix)
		return
	}

	// 5.4 强制代理门禁（原 RequireProxy=true 时即使解绑也绝不降级直连！绑定 cycleCtx 确保 PauseAndDrain 立即中断代理租约等待且绝不误禁外查）
	proxyURL, effectiveRequireProxy, skipSSLVerify, releaseProxyLease, proxyTempBusy, proxyCanceled, proxyPermErr := w.resolveRecoveryProxy(cycleBoundCtx, rec, accSnap, meta.RequireProxy)
	if proxyCanceled || cycleBoundCtx.Err() != nil || w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
		return
	}
	if proxyTempBusy {
		delay := w.computeBackoff(1, 0)
		w.deferWithoutConsumingExternalBudget(ctx, rec, nowUnix+int64(ceilSeconds(delay)), "proxy_busy_deferred", nowUnix)
		return
	}
	if proxyPermErr != nil {
		w.disableExternalPolling(ctx, rec, "proxy_unavailable", nowUnix)
		return
	}
	defer releaseProxyLease()

	// 5.5 速率预算门禁（不挤占正常出站预算；繁忙时推迟且不消耗外查次数）
	var rateLease policy.RateLease
	if w.rateBudget != nil {
		lease, ok := w.rateBudget.TryAcquire(rec.ChannelID, circuitResourceKey(rec.LineID))
		if !ok {
			delay := w.computeBackoff(1, 0)
			w.deferWithoutConsumingExternalBudget(ctx, rec, nowUnix+int64(ceilSeconds(delay)), "rate_budget_deferred", nowUnix)
			return
		}
		rateLease = lease
		defer rateLease.Release()
	}

	// 步骤 6：短事务 CAS 领取外查轮次（末轮必须置 LocalRepairNeeded=true 且 leaseUntilS > 0，绝不提前清零！）。
	claimedMeta := meta.Clone()
	claimedMeta.ExternalAttempts++
	claimedMeta.MaxExternalAttempts = maxExt
	if claimedMeta.MaxLocalAttempts <= 0 {
		claimedMeta.MaxLocalAttempts = w.maxLocalAttempts
	}
	if claimedMeta.ExternalAttempts >= maxExt {
		claimedMeta.LocalRepairNeeded = true
	}
	totalPollBudget := w.pollAndDownloadBudget(claimedMeta.ExpectedCount)
	leaseSecs := int64(ceilSeconds(totalPollBudget)) + 30
	if leaseSecs < 30 {
		leaseSecs = 30
	}
	leaseUntilS := nowUnix + leaseSecs

	claimedRec, claimed, claimErr := w.ledger.ClaimExternalPollCAS(ctx, rec.TaskID, rec.Version, *claimedMeta, leaseUntilS, nowUnix)
	if claimErr != nil {
		return
	}
	if !claimed {
		w.conflictsTotal.Add(1)
		return
	}
	w.candidatesClaimed.Add(1)
	claimedVersion := claimedRec.Version

	// 步骤 7：零锁、零事务发起单次只读原任务查询（单轮状态查询在渠道侧有界，多图下载获额外有界预算，且受 cycleCtx 即时取消约束）。
	cycleCtx := w.currentCycleContext()
	pollCtx, cancelPoll := mergePollContext(ctx, cycleCtx, totalPollBudget)
	pollStart := w.clockNow()
	outcome, pollErr := w.upstream.PollAcceptedTask(pollCtx, UpstreamRecoveryQuery{
		ChannelID:           rec.ChannelID,
		LineID:              rec.LineID,
		Mode:                claimedMeta.Mode,
		ExpectedCount:       claimedMeta.ExpectedCount,
		TaskIDs:             append([]string(nil), claimedMeta.TaskIDs...),
		AccountID:           rec.AccountID,
		AccountProviderView: accSnap.ProviderView(),
		ProxyURL:            proxyURL,
		RequireProxy:        effectiveRequireProxy,
		SkipSSLVerify:       skipSSLVerify,
	})
	cancelPoll()
	releaseProxyLease()
	rateLease.Release()

	w.externalPollsTotal.Add(1)
	pollDurMS := elapsedMillis(pollStart, w.clockNow())
	w.lastPollDurationMS.Store(pollDurMS)
	for {
		prevMax := w.maxPollDurationMS.Load()
		if pollDurMS <= prevMax || w.maxPollDurationMS.CompareAndSwap(prevMax, pollDurMS) {
			break
		}
	}

	if w.beforeCommitOutcomeHook != nil {
		w.beforeCommitOutcomeHook(rec.TaskID, outcome.Status)
	}

	// 维护/暂停/世代变更栅栏：立即丢弃迟到结果，绝不写入图库或数据库！
	if w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch || cycleCtx.Err() != nil {
		return
	}

	if pollErr != nil && outcome.Status == "" {
		outcome.Status = UpstreamPollStatusUncertain
		outcome.ReasonCode = firstNonEmpty(outcome.ReasonCode, "upstream_poll_error")
	}

	// 步骤 8：按查询语义推进状态。
	switch outcome.Status {
	case UpstreamPollStatusSucceeded:
		w.commitUpstreamRecoveredSuccess(ctx, claimedRec, claimedVersion, startEpoch, outcome)

	case UpstreamPollStatusFailed:
		w.commitUpstreamTerminalFailure(ctx, claimedRec, claimedVersion, startEpoch, outcome)

	default:
		// Pending / Uncertain / 未知：绝不标 failed、绝不释放防重，按指数退避+抖动（遵守更长 RetryAfter）排期。
		w.scheduleAfterUncertainOrPending(ctx, claimedRec, claimedVersion, outcome.ReasonCode, outcome.RetryAfter)
	}
}

func (w *ImageRecoveryWorker) recoverPendingFromLocalGallery(ctx context.Context, taskID string, startEpoch uint64) {
	cycleBoundCtx, cancelCycle := deriveCycleBoundContext(ctx, w.currentCycleContext())
	defer cancelCycle()

	unlockTask := w.svc.lockTask(taskID)
	requeueOnError := false
	defer func() {
		unlockTask()
		if requeueOnError && !w.paused.Load() && !w.isMaintenance() && cycleBoundCtx.Err() == nil {
			w.requeueLocalRepairByTaskIDOnError(taskID, w.clockNow().Unix())
		}
	}()

	if w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch || cycleBoundCtx.Err() != nil {
		return
	}
	latest, ok, err := w.ledger.GetStrict(ctx, taskID)
	if err != nil {
		requeueOnError = true
		return
	}
	if !ok || latest.Status != ExecStatusPendingVerification {
		return
	}
	nowUnix := w.clockNow().Unix()
	insp, inspErr := w.svc.inspectTaskGallery(cycleBoundCtx, latest)
	if inspErr != nil {
		if cycleBoundCtx.Err() != nil || w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
			return
		}
		if backoffErr := w.advanceLocalRepairBackoff(ctx, latest, nowUnix, "local_gallery_read_error"); backoffErr != nil {
			requeueOnError = true
		}
		return
	}
	if insp.State != galleryInspectComplete {
		return
	}

	cond := &ResolutionCondition{
		RequireCondition: true,
		MaintenanceEpoch: startEpoch,
		Source:           PendingSourceImageTask,
		TaskID:           latest.TaskID,
		CallerKind:       latest.CallerKind,
		CallerID:         latest.CallerID,
		ExpectedVersion:  latest.Version,
	}
	_, transitioned, trErr := w.svc.transitionToResultSavedConditionalWithRetry(
		ctx,
		latest.TaskID,
		cond,
		insp.Refs,
		firstNonEmpty(latest.UpstreamID, insp.UpstreamID),
		outboundOrLen(latest.OutboundCount, len(insp.Refs)),
		latest.ElapsedMS,
		nowUnix,
		RecoverySourceGalleryLocal,
	)
	if trErr != nil {
		// 检查点写失败：绝不删图库图片、绝不耗外查预算；推进 DB 退避与 LocalAttempts（写库不可用时降级入有界退避队列），避免 0ms 紧循环！
		if backoffErr := w.advanceLocalRepairBackoff(ctx, latest, nowUnix, "local_result_saved_write_error"); backoffErr != nil {
			requeueOnError = true
		}
		return
	}
	if !transitioned {
		w.conflictsTotal.Add(1)
		return
	}
	won, settleErr := w.svc.settleResultSavedRecordWithSource(ctx, latest.TaskID, false, RecoverySourceGalleryLocal)
	if settleErr != nil {
		requeueOnError = true
		return
	}
	if won {
		w.recoveredLocalTotal.Add(1)
	}
}

func (w *ImageRecoveryWorker) commitUpstreamRecoveredSuccess(
	ctx context.Context,
	claimedRec ExecutionRecord,
	claimedVersion uint64,
	startEpoch uint64,
	outcome UpstreamRecoveryOutcome,
) {
	expectedCount := claimedRec.RequestedCount
	if claimedRec.Recovery != nil && claimedRec.Recovery.ExpectedCount > 0 {
		expectedCount = claimedRec.Recovery.ExpectedCount
	}
	if expectedCount <= 0 {
		expectedCount = 1
	}

	// 1. 严格核验输出张数与真实图像字节（截断前识别，绝不截断、补张或部分交付）。
	if len(outcome.Images) != expectedCount {
		w.scheduleAfterUncertainOrPending(ctx, claimedRec, claimedVersion, "output_count_mismatch", outcome.RetryAfter)
		return
	}
	validated, valErr := w.svc.validateOutputImages(outcome.Images)
	if valErr != nil {
		w.scheduleAfterUncertainOrPending(ctx, claimedRec, claimedVersion, "output_validation_failed", outcome.RetryAfter)
		return
	}

	// 2. 进入任务级临界区：二次核验维护世代、任务状态与版本，陈旧结果在写图库前即丢弃！
	cycleBoundCtx, cancelCycle := deriveCycleBoundContext(ctx, w.currentCycleContext())
	defer cancelCycle()
	unlockTask := w.svc.lockTask(claimedRec.TaskID)
	needLocalRepair := false
	defer func() {
		unlockTask()
		if needLocalRepair {
			w.NotifyLocalRepair(claimedRec.TaskID)
		}
	}()

	if w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch || cycleBoundCtx.Err() != nil {
		return
	}
	latest, exists, getErr := w.ledger.GetStrict(ctx, claimedRec.TaskID)
	if getErr != nil {
		needLocalRepair = true
		return
	}
	if !exists || latest.Status != ExecStatusPendingVerification || latest.Version != claimedVersion {
		// 并发人工裁决或其他路径已先完成：在写图库前丢弃陈旧结果（0 图库污染）。
		w.conflictsTotal.Add(1)
		return
	}

	now := w.clockNow()
	nowUnix := now.Unix()

	// 再次核对 Q5 防重结算与本地图库，避免并发路径已写完图库或已结算。
	if reconciled, rErr := w.ledger.ReconcileIfDedupSettled(ctx, latest.TaskID, nowUnix); rErr == nil && reconciled {
		w.recoveredLocalTotal.Add(1)
		return
	}
	insp, inspErr := w.svc.inspectTaskGallery(cycleBoundCtx, latest)
	if inspErr != nil {
		if cycleBoundCtx.Err() != nil || w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
			return
		}
		needLocalRepair = true
		return
	}
	if insp.State == galleryInspectComplete {
		// 并发本地已有完整图库：直接结算而不重复写入图库。
		cond := &ResolutionCondition{
			RequireCondition: true,
			MaintenanceEpoch: startEpoch,
			Source:           PendingSourceImageTask,
			TaskID:           latest.TaskID,
			CallerKind:       latest.CallerKind,
			CallerID:         latest.CallerID,
			ExpectedVersion:  claimedVersion,
		}
		_, transitioned, trErr := w.svc.transitionToResultSavedConditionalWithRetry(
			ctx,
			latest.TaskID,
			cond,
			insp.Refs,
			firstNonEmpty(outcome.UpstreamID, latest.UpstreamID, insp.UpstreamID),
			outboundOrLen(latest.OutboundCount, len(insp.Refs)),
			latest.ElapsedMS,
			nowUnix,
			RecoverySourceGalleryLocal,
		)
		if trErr != nil {
			needLocalRepair = true
			return
		}
		if !transitioned {
			w.conflictsTotal.Add(1)
			return
		}
		won, settleErr := w.svc.settleResultSavedRecordWithSource(ctx, latest.TaskID, false, RecoverySourceGalleryLocal)
		if settleErr != nil {
			needLocalRepair = true
			return
		}
		if won {
			w.recoveredLocalTotal.Add(1)
		}
		return
	}
	if insp.State == galleryInspectPartial || insp.State == galleryInspectConflict {
		w.disableExternalPolling(ctx, latest, insp.ReasonCode, nowUnix)
		return
	}

	// 3. 落盘验证通过的全部图片（复用 ImageService.persistImagesToGallery，遵循 P4 快照协调锁规则；
	// 绑定 cycleCtx 确保 PauseAndDrain 能立即取消慢远端 WebDAV 上传准备阶段）。
	upstreamID := firstNonEmpty(strings.TrimSpace(outcome.UpstreamID), latest.UpstreamID)
	savedRefs, unlockPersist, saveErr := w.svc.persistImagesToGallery(
		cycleBoundCtx,
		latest.TaskID,
		latest.CallerKind,
		latest.CallerID,
		latest.ChannelID,
		latest.LineID,
		latest.Model,
		latest.Operation,
		latest.TraceID,
		upstreamID,
		validated,
		outcome.Images,
		"",
		false,
		now,
	)
	if saveErr != nil {
		unlockPersist()
		if cycleBoundCtx.Err() != nil || w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
			return
		}
		// 落盘失败绝不转 failed，按退避或本地复核处理。
		w.scheduleAfterUncertainOrPending(ctx, latest, claimedVersion, "gallery_save_failed", 0)
		return
	}

	if w.afterGalleryPersistHook != nil {
		w.afterGalleryPersistHook(latest.TaskID)
	}

	// 4. 条件 CAS 推进 pending_verification -> result_saved（标注 recovered_via="upstream_poll"）。
	cond := &ResolutionCondition{
		RequireCondition: true,
		MaintenanceEpoch: startEpoch,
		Source:           PendingSourceImageTask,
		TaskID:           latest.TaskID,
		CallerKind:       latest.CallerKind,
		CallerID:         latest.CallerID,
		ExpectedVersion:  claimedVersion,
	}
	_, transitioned, trErr := w.svc.transitionToResultSavedConditionalWithRetry(
		ctx,
		latest.TaskID,
		cond,
		savedRefs,
		upstreamID,
		outboundOrLen(latest.OutboundCount, len(savedRefs)),
		latest.ElapsedMS,
		nowUnix,
		RecoverySourceUpstreamPoll,
	)
	unlockPersist()

	if trErr != nil {
		// 检查点短暂写失败：严禁删除已落盘的合法图库图片！
		// 唤醒本地修复队列（且末轮领取已保留 LocalRepairNeeded=true 与 leaseUntilS > 0），
		// DB 恢复后无需重启、无需重放即可自动完成唯一结算。
		needLocalRepair = true
		return
	}
	if !transitioned {
		// 确定性并发冲突（另一方已抢先改变状态）：仅清理非胜出保护路径，绝不删胜出方图片。
		w.svc.cleanupSavedGalleryItemsForTask(latest.TaskID, savedRefs)
		w.conflictsTotal.Add(1)
		return
	}

	// 5. 唯一结算（不重复记每日配额，使用 recovered_via="upstream_poll" 与 recovered_on_startup 区分）。
	won, settleErr := w.svc.settleResultSavedRecordWithSource(ctx, latest.TaskID, false, RecoverySourceUpstreamPoll)
	if settleErr != nil {
		// 图片与 result_saved 已安全持久化，唤醒本地修复补完结算，绝不删图！
		needLocalRepair = true
		return
	}
	if won {
		w.recoveredUpstreamTotal.Add(1)
	}
}

func (w *ImageRecoveryWorker) commitUpstreamTerminalFailure(
	ctx context.Context,
	claimedRec ExecutionRecord,
	claimedVersion uint64,
	startEpoch uint64,
	outcome UpstreamRecoveryOutcome,
) {
	cycleBoundCtx, cancelCycle := deriveCycleBoundContext(ctx, w.currentCycleContext())
	defer cancelCycle()

	unlockTask := w.svc.lockTask(claimedRec.TaskID)
	defer unlockTask()

	if w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch || cycleBoundCtx.Err() != nil {
		return
	}
	latest, exists, getErr := w.ledger.GetStrict(ctx, claimedRec.TaskID)
	if getErr != nil || !exists || latest.Status != ExecStatusPendingVerification || latest.Version != claimedVersion {
		w.conflictsTotal.Add(1)
		return
	}

	// 确认本地图库确无已保存图片，避免误将已产图任务标失败。
	insp, inspErr := w.svc.inspectTaskGallery(cycleBoundCtx, latest)
	if inspErr != nil {
		if cycleBoundCtx.Err() != nil || w.paused.Load() || w.isMaintenance() || w.maintenanceEpoch() != startEpoch {
			return
		}
		_ = w.advanceLocalRepairBackoff(ctx, latest, w.clockNow().Unix(), "local_gallery_read_error")
		return
	}
	if insp.State != galleryInspectEmpty {
		if insp.State == galleryInspectComplete {
			w.NotifyLocalRepair(latest.TaskID)
		} else {
			w.disableExternalPolling(ctx, latest, insp.ReasonCode, w.clockNow().Unix())
		}
		return
	}

	reason := "upstream confirmed original task terminated without output"
	if strings.TrimSpace(outcome.ReasonCode) != "" {
		reason = fmt.Sprintf("upstream confirmed terminal task failure (%s)", sanitizePublicErrorMessage(outcome.ReasonCode))
	}
	cond := &ResolutionCondition{
		RequireCondition: true,
		MaintenanceEpoch: startEpoch,
		Source:           PendingSourceImageTask,
		TaskID:           latest.TaskID,
		CallerKind:       latest.CallerKind,
		CallerID:         latest.CallerID,
		ExpectedVersion:  claimedVersion,
	}
	failErr := newServiceError(httpStatusBadGateway, ErrCodeUpstreamError, ErrTypeServer, reason)
	_, changed, err := w.ledger.TransitionToFailedConditional(
		ctx,
		latest.TaskID,
		cond,
		failErr,
		firstNonEmpty(strings.TrimSpace(outcome.UpstreamID), latest.UpstreamID),
		latest.OutboundCount,
		latest.ElapsedMS,
		w.clockNow().Unix(),
	)
	if err == nil && changed {
		w.failedTerminalTotal.Add(1)
	} else if err == nil && !changed {
		w.conflictsTotal.Add(1)
	}
}

const httpStatusBadGateway = 502

func (w *ImageRecoveryWorker) scheduleAfterUncertainOrPending(
	ctx context.Context,
	claimedRec ExecutionRecord,
	claimedVersion uint64,
	reasonCode string,
	retryAfter time.Duration,
) {
	nowUnix := w.clockNow().Unix()
	nextMeta := &RecoveryMetadata{
		Version:             RecoverySchemaVersion,
		Mode:                RecoveryModeLocalOnly,
		MaxExternalAttempts: w.maxExternalAttempts,
		MaxLocalAttempts:    w.maxLocalAttempts,
	}
	if claimedRec.Recovery != nil {
		nextMeta = claimedRec.Recovery.Clone()
	}
	maxExt := nextMeta.MaxExternalAttempts
	if maxExt <= 0 {
		maxExt = w.maxExternalAttempts
	}
	if strings.TrimSpace(reasonCode) != "" {
		nextMeta.ReasonCode = strings.TrimSpace(reasonCode)
	}

	expired := nextMeta.DeadlineAtS > 0 && nowUnix >= nextMeta.DeadlineAtS
	exhausted := nextMeta.ExternalAttempts >= maxExt
	if expired || exhausted || !nextMeta.CanAutoPollUpstream() {
		// 本轮未产生可恢复图库产物且外查已耗尽/超期：清零调度并提示人工核验，绝不标 failed。
		nextMeta.LocalRepairNeeded = false
		if expired {
			nextMeta.ReasonCode = "recovery_deadline_exceeded"
		} else if exhausted {
			nextMeta.ReasonCode = "recovery_budget_exhausted"
		}
		_, updated, _ := w.ledger.UpdateRecoveryStateCAS(ctx, claimedRec.TaskID, claimedVersion, *nextMeta, 0, nowUnix)
		if updated && (expired || exhausted) {
			w.exhaustedTotal.Add(1)
		}
		return
	}

	delay := w.computeBackoff(nextMeta.ExternalAttempts, retryAfter)
	nextAtS := nowUnix + int64(ceilSeconds(delay))
	if nextMeta.DeadlineAtS > 0 && nextAtS > nextMeta.DeadlineAtS {
		nextMeta.LocalRepairNeeded = false
		nextMeta.ReasonCode = "recovery_deadline_exceeded"
		_, updated, _ := w.ledger.UpdateRecoveryStateCAS(ctx, claimedRec.TaskID, claimedVersion, *nextMeta, 0, nowUnix)
		if updated {
			w.exhaustedTotal.Add(1)
		}
		return
	}
	_, _, _ = w.ledger.UpdateRecoveryStateCAS(ctx, claimedRec.TaskID, claimedVersion, *nextMeta, nextAtS, nowUnix)
}

func (w *ImageRecoveryWorker) disableExternalPolling(ctx context.Context, rec ExecutionRecord, reasonCode string, nowUnix int64) {
	nextMeta := &RecoveryMetadata{
		Version:          RecoverySchemaVersion,
		Mode:             RecoveryModeLocalOnly,
		Capability:       RecoveryCapabilityNone,
		ExternalDisabled: true,
		MaxLocalAttempts: w.maxLocalAttempts,
	}
	if rec.Recovery != nil {
		nextMeta = rec.Recovery.Clone()
	}
	nextMeta.ExternalDisabled = true
	nextMeta.Capability = RecoveryCapabilityNone
	nextMeta.LocalRepairNeeded = false
	if strings.TrimSpace(reasonCode) != "" {
		nextMeta.ReasonCode = strings.TrimSpace(reasonCode)
	}
	_, updated, _ := w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, 0, nowUnix)
	if updated {
		w.externalDisabledTotal.Add(1)
	}
}

func (w *ImageRecoveryWorker) deferWithoutConsumingExternalBudget(ctx context.Context, rec ExecutionRecord, nextAtS int64, reasonCode string, nowUnix int64) {
	nextMeta := &RecoveryMetadata{
		Version:             RecoverySchemaVersion,
		Mode:                RecoveryModeLocalOnly,
		MaxExternalAttempts: w.maxExternalAttempts,
		MaxLocalAttempts:    w.maxLocalAttempts,
	}
	if rec.Recovery != nil {
		nextMeta = rec.Recovery.Clone()
	}
	if strings.TrimSpace(reasonCode) != "" {
		nextMeta.ReasonCode = strings.TrimSpace(reasonCode)
	}
	if nextMeta.DeadlineAtS > 0 && nextAtS > nextMeta.DeadlineAtS {
		nextMeta.LocalRepairNeeded = false
		nextMeta.ReasonCode = "recovery_deadline_exceeded"
		_, updated, _ := w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, 0, nowUnix)
		if updated {
			w.exhaustedTotal.Add(1)
		}
		return
	}
	if nextAtS <= nowUnix {
		nextAtS = nowUnix + 1
	}
	_, _, _ = w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, nextAtS, nowUnix)
}

func (w *ImageRecoveryWorker) advanceLocalRepairBackoff(ctx context.Context, rec ExecutionRecord, nowUnix int64, reasonCode string) error {
	w.localRepairErrorsTotal.Add(1)
	nextMeta := &RecoveryMetadata{
		Version:          RecoverySchemaVersion,
		Mode:             RecoveryModeLocalOnly,
		Capability:       RecoveryCapabilityNone,
		MaxLocalAttempts: w.maxLocalAttempts,
	}
	if rec.Recovery != nil {
		nextMeta = rec.Recovery.Clone()
	}
	maxLoc := nextMeta.MaxLocalAttempts
	if maxLoc <= 0 {
		maxLoc = w.maxLocalAttempts
	}
	nextMeta.MaxLocalAttempts = maxLoc
	nextMeta.LocalAttempts++
	nextMeta.LocalRepairNeeded = true
	if strings.TrimSpace(reasonCode) != "" {
		nextMeta.ReasonCode = strings.TrimSpace(reasonCode)
	}
	if nextMeta.LocalAttempts >= maxLoc {
		nextMeta.LocalRepairNeeded = false
		nextMeta.ReasonCode = "local_repair_exhausted"
		w.logf("media recovery: bounded local repair attempts exhausted (attempts=%d); evidence preserved", nextMeta.LocalAttempts)
		_, _, err := w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, 0, nowUnix)
		return err
	}
	delay := w.computeBackoff(nextMeta.LocalAttempts, 0)
	nextAtS := nowUnix + int64(ceilSeconds(delay))
	_, _, err := w.ledger.UpdateRecoveryStateCAS(ctx, rec.TaskID, rec.Version, *nextMeta, nextAtS, nowUnix)
	return err
}

// pollAndDownloadBudget 解耦单轮状态查询限时与多图下载总预算：
// 单图任务严格保持 w.pollTimeout；多图任务在状态查询超时基础上按额外张数追加有界下载预算，
// 避免多图高分辨率原图下载被单轮状态查询限时误截断，同时仍受 cycleCtx 即时取消与封顶约束。
func (w *ImageRecoveryWorker) pollAndDownloadBudget(expectedCount int) time.Duration {
	base := w.pollTimeout
	if base <= 0 {
		base = DefaultRecoveryPollTimeout
	}
	if expectedCount <= 1 {
		return base
	}
	perExtra := base
	if perExtra > DefaultRecoveryExtraDownloadPerImage {
		perExtra = DefaultRecoveryExtraDownloadPerImage
	}
	extra := time.Duration(expectedCount-1) * perExtra
	if extra > DefaultRecoveryMaxExtraDownloadBudget {
		extra = DefaultRecoveryMaxExtraDownloadBudget
	}
	return base + extra
}

// computeBackoff 计算带正抖动的指数退避（InitialBackoff 起、封顶 MaxBackoff），并严格遵守更长的上游 Retry-After。
func (w *ImageRecoveryWorker) computeBackoff(attempt int, retryAfter time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	shift := attempt - 1
	if shift > 10 {
		shift = 10
	}
	exp := w.initialBackoff << shift
	if exp <= 0 || exp > w.maxBackoff {
		exp = w.maxBackoff
	}
	r := 0.0
	if w.randFloat != nil {
		r = w.randFloat()
		if r < 0 {
			r = 0
		} else if r >= 1 {
			r = 0.999
		}
	}
	delay := exp + time.Duration(float64(exp)*0.2*r)
	if delay > w.maxBackoff {
		delay = w.maxBackoff
	}
	if retryAfter > delay {
		delay = retryAfter
	}
	if delay <= 0 {
		delay = time.Second
	}
	return delay
}

// resolveRecoveryProxy 解析恢复查询出口代理：原任务要求代理或账号现绑定代理时严禁降级直连。
// 显式区分租约取消/暂停（canceled=true，绝不落入永久代理错误分支误禁外查）、临时繁忙（tempBusy=true）与永久代理不可用（permErr!=nil）。
func (w *ImageRecoveryWorker) resolveRecoveryProxy(
	ctx context.Context,
	rec ExecutionRecord,
	accSnap accounts.AccountSnapshot,
	originalRequireProxy bool,
) (proxyURL string, requireProxy bool, skipSSLVerify bool, release func(), tempBusy bool, canceled bool, permErr error) {
	noop := func() {}
	if ctx != nil && ctx.Err() != nil {
		return "", originalRequireProxy, false, noop, false, true, nil
	}
	explicitAccRequire := false
	rawAccProxy := ""
	accGroupID := ""
	if accSnap.Fields != nil {
		explicitAccRequire = asBool(accSnap.Fields["require_proxy"]) || asBool(accSnap.Fields["requireProxy"])
		rawAccProxy = strings.TrimSpace(asString(accSnap.Fields["proxy"]))
		accGroupID = firstNonEmpty(
			strings.TrimSpace(asString(accSnap.Fields["group_id"])),
			strings.TrimSpace(asString(accSnap.Fields["account_group_id"])),
			strings.TrimSpace(asString(accSnap.Fields["group"])),
		)
	}
	mustProxy := originalRequireProxy || explicitAccRequire

	if w.proxyResolver == nil {
		if rawAccProxy != "" && !strings.EqualFold(rawAccProxy, "direct") && !strings.EqualFold(rawAccProxy, "global") {
			tmpResolver := proxy.NewResolver(nil, nil)
			profile := tmpResolver.Resolve(proxy.ResolveOptions{
				Account:  proxy.AccountRef{Proxy: rawAccProxy},
				Upstream: true,
			})
			pURL, reqP, err := profile.TransportProxy()
			if err != nil {
				return "", true, false, noop, false, false, err
			}
			if mustProxy && strings.TrimSpace(pURL) == "" {
				return "", true, false, noop, false, false, errors.New("mandatory proxy required but resolved egress is direct")
			}
			return pURL, mustProxy || reqP, profile.SkipSSLVerify, noop, false, false, nil
		}
		if mustProxy {
			return "", true, false, noop, false, false, errors.New("mandatory proxy required but proxy resolver is unavailable")
		}
		return "", false, false, noop, false, false, nil
	}

	resolveOpts := proxy.ResolveOptions{
		Account: proxy.AccountRef{
			Proxy:   rawAccProxy,
			GroupID: accGroupID,
		},
		Upstream: true,
		Isolation: proxy.Isolation{
			Channel:  rec.ChannelID,
			Resource: "image",
		},
	}

	if w.proxyLease != nil {
		acquireCtx, cancelAcquire := context.WithTimeout(ctx, 250*time.Millisecond)
		lease, leaseErr := w.proxyLease.Acquire(acquireCtx, proxy.AcquireOptions{
			Resolve:   resolveOpts,
			Isolation: resolveOpts.Isolation,
		})
		cancelAcquire()
		if leaseErr != nil {
			if (ctx != nil && ctx.Err() != nil) || errors.Is(leaseErr, proxy.ErrAcquireCanceled) || errors.Is(leaseErr, context.Canceled) {
				return "", true, false, noop, false, true, nil
			}
			if errors.Is(leaseErr, proxy.ErrLeaseTimeout) {
				return "", true, false, noop, true, false, nil
			}
			return "", true, false, noop, false, false, leaseErr
		}
		pURL, reqP, err := lease.Profile.TransportProxy()
		if err != nil {
			lease.Release()
			return "", true, false, noop, false, false, err
		}
		if mustProxy && strings.TrimSpace(pURL) == "" {
			lease.Release()
			return "", true, false, noop, false, false, errors.New("mandatory proxy required but resolved egress is direct")
		}
		return pURL, mustProxy || reqP, lease.Profile.SkipSSLVerify, lease.Release, false, false, nil
	}

	profile := w.proxyResolver.Resolve(resolveOpts)
	pURL, reqP, err := profile.TransportProxy()
	if err != nil {
		return "", true, false, noop, false, false, err
	}
	if mustProxy && strings.TrimSpace(pURL) == "" {
		return "", true, false, noop, false, false, errors.New("mandatory proxy required but resolved egress is direct")
	}
	return pURL, mustProxy || reqP, profile.SkipSSLVerify, noop, false, false, nil
}

func deriveCycleBoundContext(parent, cycleCtx context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	derived, cancel := context.WithCancel(parent)
	if cycleCtx == nil {
		return derived, cancel
	}
	stop := context.AfterFunc(cycleCtx, cancel)
	return derived, func() {
		stop()
		cancel()
	}
}

func mergePollContext(parent, cycleCtx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	pollCtx, cancel := context.WithTimeout(parent, timeout)
	if cycleCtx == nil {
		return pollCtx, cancel
	}
	stop := context.AfterFunc(cycleCtx, cancel)
	return pollCtx, func() {
		stop()
		cancel()
	}
}

func outboundOrLen(outboundCount, savedLen int) int {
	if outboundCount > 0 {
		return outboundCount
	}
	return savedLen
}
