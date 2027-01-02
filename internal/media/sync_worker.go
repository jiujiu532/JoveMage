package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	defaultWorkerConcurrency      = 4
	defaultWorkerPollInterval     = 2 * time.Second
	defaultWorkerLeaseDuration    = 180 * time.Second
	defaultWorkerBaseBackoff      = 5 * time.Second
	defaultWorkerMaxBackoff       = 30 * time.Minute
	defaultWorkerVerifyTimeout    = 30 * time.Second
	defaultWorkerUploadTimeout    = 60 * time.Second
	defaultPausedRecheckInterval  = 30 * time.Second
	defaultHistorySyncBatchLimit  = 500
	defaultRetryBatchSize         = 200
	defaultDisabledDeferBatchSize = 200
	defaultFailedJobsSummaryLimit = 50

	// DefaultSyncJobsPageSize / MaxSyncJobsPageSize / DefaultSyncBatchesLimit 定义只读分页队列查询边界。
	DefaultSyncJobsPageSize = 50
	MaxSyncJobsPageSize     = 200
	DefaultSyncBatchesLimit = 20
)

var errSyncWorkerEpochChanged = errors.New("media: sync worker epoch changed")

// MediaSyncWorkerConfig 配置基于 jm_media_sync_jobs 的持久化后台补传、历史同步与远端复核引擎。
type MediaSyncWorkerConfig struct {
	SQLStore              *storage.SQLStore
	Catalog               *SQLCatalog
	Blobs                 BlobStore
	Staging               BlobStore
	Remote                RemoteStorageClient
	StorageConfig         ImageStorageConfigProvider
	Concurrency           int
	PollInterval          time.Duration
	LeaseDuration         time.Duration
	BaseBackoff           time.Duration
	MaxBackoff            time.Duration
	MaxAttempts           int
	VerifyTimeout         time.Duration
	UploadTimeout         time.Duration
	PausedRecheckInterval time.Duration
	NodeBindMu            *sync.RWMutex
	Now                   func() time.Time
	NewID                 func() string
}

// MediaSyncWorker 是有界并发、支持崩溃续办、租约回收与世代栅栏（generation fencing）的持久化补传引擎。
type MediaSyncWorker struct {
	sqlStore              *storage.SQLStore
	catalog               *SQLCatalog
	blobs                 BlobStore
	staging               BlobStore
	remote                RemoteStorageClient
	storageConfigFn       ImageStorageConfigProvider
	nodeBindMu            *sync.RWMutex
	concurrency           int
	pollInterval          time.Duration
	leaseDuration         time.Duration
	baseBackoff           time.Duration
	maxBackoff            time.Duration
	maxAttempts           int
	verifyTimeout         time.Duration
	uploadTimeout         time.Duration
	pausedRecheckInterval time.Duration
	now                   func() time.Time
	newID                 func() string

	epoch  atomic.Uint64
	paused atomic.Bool

	wakeCh chan struct{}

	runMu    sync.Mutex
	running  bool
	cancelFn context.CancelFunc
	loopWG   sync.WaitGroup

	inFlightMu   sync.Mutex
	inFlightCond *sync.Cond
	activeJobs   int

	// beforeStagingCleanupHook 仅供单元测试模拟“DB 已提交 webdav_available=true + cleanup_staging，
	// 尚未删除暂存文件前进程崩溃”的故障窗口。
	beforeStagingCleanupHook func(jobID, rel string) error
	// beforeCommitVerifyHook 仅供单元测试在远程核验通过后、DB 回写前触发 PauseAndDrain 检验世代栅栏。
	beforeCommitVerifyHook func(jobID, rel string)
}

// HistorySyncResult 汇总一次 Q1 手动历史图片同步扫描与入队结果。
type HistorySyncResult struct {
	BatchID          string `json:"batch_id"`
	NodeID           string `json:"node_id"`
	Scanned          int    `json:"scanned"`
	Enqueued         int    `json:"enqueued"`
	SkippedSynced    int    `json:"skipped_synced"`
	SkippedQueued    int    `json:"skipped_queued"`
	SkippedNoLocal   int    `json:"skipped_no_local"`
	SkippedUnowned   int    `json:"skipped_unowned"`
	SkippedExpired   int    `json:"skipped_expired"`
	SkippedOtherNode int    `json:"skipped_other_node"`
}

// SyncFailedJobInfo 表示管理端可安全展示的单条失败补传任务脱敏摘要（严禁含 URL/密码）。
type SyncFailedJobInfo struct {
	JobID       string `json:"job_id"`
	Rel         string `json:"rel"`
	NodeID      string `json:"node_id"`
	SourceKind  string `json:"source_kind"`
	BatchID     string `json:"batch_id,omitempty"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	MaxAttempts int    `json:"max_attempts"`
	LastError   string `json:"last_error,omitempty"`
	UpdatedAtS  int64  `json:"updated_at_s"`
}

// MediaSyncBatchSummary 描述单个手动历史同步批次的进度计数。
type MediaSyncBatchSummary struct {
	BatchID            string `json:"batch_id"`
	Total              int64  `json:"total"`
	Pending            int64  `json:"pending"`
	Running            int64  `json:"running"`
	CleanupStaging     int64  `json:"cleanup_staging"`
	Succeeded          int64  `json:"succeeded"`
	Failed             int64  `json:"failed"`
	PausedNodeDisabled int64  `json:"paused_node_disabled"`
}

// MediaSyncStatusSummary 汇总后台补传队列整体与可选批次进度及脱敏失败明细。
type MediaSyncStatusSummary struct {
	Paused             bool                   `json:"paused"`
	Total              int64                  `json:"total"`
	Pending            int64                  `json:"pending"`
	Running            int64                  `json:"running"`
	CleanupStaging     int64                  `json:"cleanup_staging"`
	Succeeded          int64                  `json:"succeeded"`
	Failed             int64                  `json:"failed"`
	PausedNodeDisabled int64                  `json:"paused_node_disabled"`
	Batch              *MediaSyncBatchSummary `json:"batch,omitempty"`
	FailedJobs         []SyncFailedJobInfo    `json:"failed_jobs"`
}

// SyncJobsFilter 描述只读分页查询 jm_media_sync_jobs 的筛选与分页条件。
type SyncJobsFilter struct {
	Statuses   []string
	NodeID     string
	BatchID    string
	Rel        string
	SourceKind string
	Query      string
	Page       int
	PageSize   int
}

// SyncJobItem 是管理端分页同步队列中单条作业的严格脱敏视图（绝不含 URL 或凭据）。
type SyncJobItem struct {
	JobID       string `json:"job_id"`
	Rel         string `json:"rel"`
	NodeID      string `json:"node_id"`
	SourceKind  string `json:"source_kind"`
	BatchID     string `json:"batch_id"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	MaxAttempts int    `json:"max_attempts"`
	LastError   string `json:"last_error"`
	UpdatedAt   int64  `json:"updated_at"`
	CreatedAt   int64  `json:"created_at"`
}

// SyncJobsSummary 汇总非 status 过滤条件下的全部七项状态分布计数。
type SyncJobsSummary struct {
	Total              int64 `json:"total"`
	Pending            int64 `json:"pending"`
	Running            int64 `json:"running"`
	CleanupStaging     int64 `json:"cleanup_staging"`
	Succeeded          int64 `json:"succeeded"`
	Failed             int64 `json:"failed"`
	PausedNodeDisabled int64 `json:"paused_node_disabled"`
}

// SyncJobBatchSummary 描述最近非空批次的跨批真实汇总（paused_node_disabled 独立计数，绝不算成功）。
type SyncJobBatchSummary struct {
	BatchID            string `json:"batch_id"`
	NodeID             string `json:"node_id"`
	Total              int64  `json:"total"`
	Succeeded          int64  `json:"succeeded"`
	Failed             int64  `json:"failed"`
	Pending            int64  `json:"pending"`
	PausedNodeDisabled int64  `json:"paused_node_disabled"`
	LatestUpdatedAt    int64  `json:"latest_updated_at"`
}

// SyncJobsPage 是 ListSyncJobs 返回的有界分页结果、同条件状态分布与最近批次汇总。
type SyncJobsPage struct {
	Items    []SyncJobItem         `json:"items"`
	Total    int64                 `json:"total"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"page_size"`
	HasMore  bool                  `json:"has_more"`
	Summary  SyncJobsSummary       `json:"summary"`
	Batches  []SyncJobBatchSummary `json:"batches"`
}

// RemoteReconcileResult 汇总一次远端副本重新核验结果（适用于 Q2 恢复与 data_only 恢复后核验）。
type RemoteReconcileResult struct {
	Scanned         int `json:"scanned"`
	Verified        int `json:"verified"`
	Missing         int `json:"missing"`
	Mismatch        int `json:"mismatch"`
	SkippedDisabled int `json:"skipped_disabled"`
	Errors          int `json:"errors"`
}

// NewMediaSyncWorker 构造基于关系数据库的 P4 后台补传引擎。
func NewMediaSyncWorker(cfg MediaSyncWorkerConfig) (*MediaSyncWorker, error) {
	if cfg.SQLStore == nil || cfg.SQLStore.DB() == nil {
		return nil, errors.New("media: sync worker requires non-nil SQLStore")
	}
	cat := cfg.Catalog
	if cat == nil {
		var err error
		cat, err = NewSQLCatalog(cfg.SQLStore)
		if err != nil {
			return nil, err
		}
	}
	conc := cfg.Concurrency
	if conc <= 0 {
		conc = defaultWorkerConcurrency
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = defaultWorkerPollInterval
	}
	verifyTimeout := cfg.VerifyTimeout
	if verifyTimeout <= 0 {
		verifyTimeout = defaultWorkerVerifyTimeout
	}
	uploadTimeout := cfg.UploadTimeout
	if uploadTimeout <= 0 {
		uploadTimeout = defaultWorkerUploadTimeout
	}
	minLease := uploadTimeout + 2*verifyTimeout + 30*time.Second
	lease := cfg.LeaseDuration
	if lease <= 0 {
		lease = defaultWorkerLeaseDuration
		if lease < minLease {
			lease = minLease
		}
	} else {
		// 显式短租约也必须大于单次 preVerify + Put + postVerify 的时间窗口，避免正常在途上传被误判租约过期。
		minExplicitLease := uploadTimeout + 2*verifyTimeout + 5*time.Second
		if lease < minExplicitLease {
			lease = minExplicitLease
		}
	}
	baseBackoff := cfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultWorkerBaseBackoff
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultWorkerMaxBackoff
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultSyncMaxAttempts
	}
	pausedRecheck := cfg.PausedRecheckInterval
	if pausedRecheck <= 0 {
		pausedRecheck = defaultPausedRecheckInterval
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	idFn := cfg.NewID
	if idFn == nil {
		idFn = defaultSyncJobID
	}

	w := &MediaSyncWorker{
		sqlStore:              cfg.SQLStore,
		catalog:               cat,
		blobs:                 cfg.Blobs,
		staging:               cfg.Staging,
		remote:                cfg.Remote,
		storageConfigFn:       cfg.StorageConfig,
		nodeBindMu:            cfg.NodeBindMu,
		concurrency:           conc,
		pollInterval:          poll,
		leaseDuration:         lease,
		baseBackoff:           baseBackoff,
		maxBackoff:            maxBackoff,
		maxAttempts:           maxAttempts,
		verifyTimeout:         verifyTimeout,
		uploadTimeout:         uploadTimeout,
		pausedRecheckInterval: pausedRecheck,
		now:                   nowFn,
		newID:                 idFn,
		wakeCh:                make(chan struct{}, 1),
	}
	w.inFlightCond = sync.NewCond(&w.inFlightMu)
	w.epoch.Store(1)
	return w, nil
}

func (w *MediaSyncWorker) clockNow() time.Time {
	if w == nil || w.now == nil {
		return time.Now().UTC()
	}
	return w.now().UTC()
}

// Epoch 返回当前世代栅栏编号（用于防止维护态/备份恢复后过时异步任务结果回写）。
func (w *MediaSyncWorker) Epoch() uint64 {
	if w == nil {
		return 0
	}
	return w.epoch.Load()
}

// Notify 非阻塞唤醒后台补传协程立即检查新任务。
func (w *MediaSyncWorker) Notify() {
	if w == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

// Start 启动有界并发后台补传协程池；重复调用幂等。
func (w *MediaSyncWorker) Start(ctx context.Context) {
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
	w.cancelFn = cancel
	w.running = true
	for i := 0; i < w.concurrency; i++ {
		w.loopWG.Add(1)
		go w.workerLoop(runCtx)
	}
	w.runMu.Unlock()
	w.Notify()
}

// Stop 优雅停止后台补传协程池并等待在途工作退出（受 ctx 限时控制）。
func (w *MediaSyncWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.runMu.Lock()
	if !w.running {
		w.runMu.Unlock()
		return nil
	}
	cancel := w.cancelFn
	w.running = false
	w.cancelFn = nil
	w.runMu.Unlock()

	if cancel != nil {
		cancel()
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

// PauseAndDrain 暂停领取新任务、推进世代栅栏阻断旧异步结果回写，并等待全部在途同步任务退出。
// 供维护模式、备份导出/覆盖恢复与优雅停机前置收敛使用。
func (w *MediaSyncWorker) PauseAndDrain(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.inFlightMu.Lock()
	w.paused.Store(true)
	w.epoch.Add(1)
	w.inFlightMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	stopCancel := context.AfterFunc(ctx, func() {
		w.inFlightMu.Lock()
		w.inFlightCond.Broadcast()
		w.inFlightMu.Unlock()
	})
	defer stopCancel()

	w.inFlightMu.Lock()
	for w.activeJobs > 0 && ctx.Err() == nil {
		w.inFlightCond.Wait()
	}
	w.inFlightMu.Unlock()
	return ctx.Err()
}

// Resume 推进新世代并恢复后台补传领取。
func (w *MediaSyncWorker) Resume() {
	if w == nil {
		return
	}
	w.epoch.Add(1)
	w.paused.Store(false)
	w.Notify()
}

func (w *MediaSyncWorker) workerLoop(ctx context.Context) {
	defer w.loopWG.Done()
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		if !w.paused.Load() {
			processed, err := w.ProcessOnce(ctx)
			if err == nil && processed {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wakeCh:
		case <-ticker.C:
		}
	}
}

func (w *MediaSyncWorker) beginInFlight() (uint64, bool) {
	w.inFlightMu.Lock()
	defer w.inFlightMu.Unlock()
	if w.paused.Load() {
		return 0, false
	}
	w.activeJobs++
	return w.epoch.Load(), true
}

func (w *MediaSyncWorker) endInFlight() {
	w.inFlightMu.Lock()
	w.activeJobs--
	if w.activeJobs <= 0 {
		w.activeJobs = 0
		w.inFlightCond.Broadcast()
	}
	w.inFlightMu.Unlock()
}

func (w *MediaSyncWorker) waitInFlightIdle(ctx context.Context) (bool, error) {
	if w == nil {
		return false, nil
	}
	w.inFlightMu.Lock()
	if w.activeJobs <= 0 {
		w.inFlightMu.Unlock()
		return false, nil
	}
	w.inFlightMu.Unlock()

	stopCancel := context.AfterFunc(ctx, func() {
		w.inFlightMu.Lock()
		w.inFlightCond.Broadcast()
		w.inFlightMu.Unlock()
	})
	defer stopCancel()

	w.inFlightMu.Lock()
	for w.activeJobs > 0 && ctx.Err() == nil {
		w.inFlightCond.Wait()
	}
	w.inFlightMu.Unlock()
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	return true, nil
}

// DrainAllDue 持续同步执行当前已到期的全部可领取任务直至队列与在途后台协程均空闲（便于测试与受控批处理）。
func (w *MediaSyncWorker) DrainAllDue(ctx context.Context) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	count := 0
	for {
		if ctx.Err() != nil {
			return count, ctx.Err()
		}
		processed, err := w.ProcessOnce(ctx)
		if err != nil {
			return count, err
		}
		if processed {
			count++
			continue
		}
		// 若有后台 worker 抢先领取了到期任务并仍在执行，等待在途任务完成后再复查，
		// 防止 DrainAllDue 在后台任务提交落盘前提前返回。
		waited, waitErr := w.waitInFlightIdle(ctx)
		if waitErr != nil {
			return count, waitErr
		}
		if !waited {
			return count, nil
		}
	}
}

// ProcessOnce 尝试通过乐观 CAS 领取并执行 1 条到期补传/清理任务；返回 true 表示处理了 1 条任务。
func (w *MediaSyncWorker) ProcessOnce(ctx context.Context) (bool, error) {
	if w == nil || w.sqlStore == nil {
		return false, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	claimEpoch, ok := w.beginInFlight()
	if !ok {
		return false, nil
	}
	defer w.endInFlight()

	job, item, claimed, err := w.claimNextJob(ctx)
	if err != nil || !claimed {
		return false, err
	}

	w.executeClaimedJob(ctx, claimEpoch, job, item)
	return true, nil
}

func (w *MediaSyncWorker) claimNextJob(ctx context.Context) (storage.MediaSyncJobRow, *storage.GalleryItemRow, bool, error) {
	nowS := w.clockNow().Unix()
	leaseUntil := nowS + int64(w.leaseDuration.Seconds())
	if leaseUntil <= nowS {
		leaseUntil = nowS + 60
	}

	dbCtx, cancel := context.WithTimeout(ctx, defaultReplicaDBTimeout)
	defer cancel()

	var (
		claimedJob  storage.MediaSyncJobRow
		claimedItem *storage.GalleryItemRow
		claimed     bool
	)

	cfg := w.storageConfig()
	disabledNodeIDs := make([]string, 0)
	for _, n := range cfg.Nodes {
		if !n.Enabled && strings.TrimSpace(n.ID) != "" {
			disabledNodeIDs = append(disabledNodeIDs, strings.TrimSpace(n.ID))
		}
	}

	txErr := w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.paused.Load() {
			return nil
		}

		// 1. 优先查询可执行任务：cleanup_staging 仅清理本地暂存无需访问远端；
		// 其余状态排除当前已禁用节点（node_id NOT IN disabledNodeIDs），彻底消除禁用节点导致的队头阻塞。
		var candidates []storage.MediaSyncJobRow
		candQ := tx.Model(&storage.MediaSyncJobRow{})
		if len(disabledNodeIDs) > 0 {
			candQ = candQ.Where(
				"(status = ? AND lease_until_s <= ?) OR (node_id NOT IN ? AND ((status = ? AND next_attempt_at_s <= ?) OR (status = ? AND lease_until_s <= ?) OR (status = ? AND next_attempt_at_s <= ?)))",
				storage.MediaSyncStatusCleanupStaging, nowS,
				disabledNodeIDs,
				storage.MediaSyncStatusPending, nowS,
				storage.MediaSyncStatusRunning, nowS,
				storage.MediaSyncStatusPausedNodeDisabled, nowS,
			)
		} else {
			candQ = candQ.Where(
				"(status = ? AND lease_until_s <= ?) OR (status = ? AND next_attempt_at_s <= ?) OR (status = ? AND lease_until_s <= ?) OR (status = ? AND next_attempt_at_s <= ?)",
				storage.MediaSyncStatusCleanupStaging, nowS,
				storage.MediaSyncStatusPending, nowS,
				storage.MediaSyncStatusRunning, nowS,
				storage.MediaSyncStatusPausedNodeDisabled, nowS,
			)
		}
		if err := candQ.Order("next_attempt_at_s ASC, seq_id ASC").Limit(8).Find(&candidates).Error; err != nil {
			return err
		}

		for _, cand := range candidates {
			nextStatus := storage.MediaSyncStatusRunning
			if cand.Status == storage.MediaSyncStatusCleanupStaging {
				nextStatus = storage.MediaSyncStatusCleanupStaging
			}
			res := tx.Model(&storage.MediaSyncJobRow{}).
				Where("seq_id = ? AND version = ?", cand.SeqID, cand.Version).
				Updates(map[string]any{
					"status":        nextStatus,
					"lease_until_s": leaseUntil,
					"version":       cand.Version + 1,
					"updated_at_s":  nowS,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				continue
			}

			cand.Status = nextStatus
			cand.LeaseUntilS = leaseUntil
			cand.Version++
			cand.UpdatedAtS = nowS
			claimedJob = cand
			claimed = true

			var row storage.GalleryItemRow
			if err := tx.Omit("extra_json").Where("rel_hash = ?", cand.RelHash).First(&row).Error; err == nil {
				copied := row
				claimedItem = &copied
			}
			break
		}

		// 2. 单独做轻量有界批处理推迟禁用节点的到期 pending/paused_node_disabled/租约过期 running 任务，
		// 保持暂停状态可观测，且完全不影响 claimed 判定与其他启用节点任务的连续排空。
		if len(disabledNodeIDs) > 0 {
			recheck := nowS + int64(w.pausedRecheckInterval.Seconds())
			if recheck <= nowS {
				recheck = nowS + 30
			}
			var disabledSeqIDs []uint64
			if err := tx.Model(&storage.MediaSyncJobRow{}).
				Select("seq_id").
				Where(
					"node_id IN ? AND ((status IN ? AND next_attempt_at_s <= ?) OR (status = ? AND lease_until_s <= ?))",
					disabledNodeIDs,
					[]string{storage.MediaSyncStatusPending, storage.MediaSyncStatusPausedNodeDisabled},
					nowS,
					storage.MediaSyncStatusRunning,
					nowS,
				).
				Order("next_attempt_at_s ASC, seq_id ASC").
				Limit(defaultDisabledDeferBatchSize).
				Pluck("seq_id", &disabledSeqIDs).Error; err == nil && len(disabledSeqIDs) > 0 {
				_ = tx.Model(&storage.MediaSyncJobRow{}).
					Where("seq_id IN ?", disabledSeqIDs).
					Updates(map[string]any{
						"status":            storage.MediaSyncStatusPausedNodeDisabled,
						"lease_until_s":     0,
						"next_attempt_at_s": recheck,
						"last_sync_error":   "webdav node is disabled",
						"version":           gorm.Expr("version + 1"),
						"updated_at_s":      nowS,
					}).Error
			}
		}
		return nil
	})
	return claimedJob, claimedItem, claimed, txErr
}

func (w *MediaSyncWorker) storageConfig() config.ImageStorageConfig {
	if w == nil || w.storageConfigFn == nil {
		return config.ParseImageStorageConfig(nil)
	}
	return w.storageConfigFn()
}

func (w *MediaSyncWorker) executeClaimedJob(
	ctx context.Context,
	claimEpoch uint64,
	job storage.MediaSyncJobRow,
	item *storage.GalleryItemRow,
) {
	// 阶段 A：崩溃续办暂存清理（严禁重复上传，严禁触碰正式本地目录 Blobs）。
	if job.Status == storage.MediaSyncStatusCleanupStaging {
		w.finishStagingCleanup(ctx, claimEpoch, job, item)
		return
	}

	// 图库索引已被删除：直接结束任务，不发出站请求。
	if item == nil {
		w.markJobSucceeded(ctx, claimEpoch, job)
		return
	}

	// Q4：已主动过期删除的远端副本绝不再补传！
	if item.RemoteExpired {
		w.markJobSucceeded(ctx, claimEpoch, job)
		return
	}

	// 已核验且同目标节点：若为暂存来源且暂存仍存在则转入清理，否则直接成功（0 次重复 PUT）。
	if item.WebDAVAvailable && strings.TrimSpace(item.WebDAVNodeID) == strings.TrimSpace(job.NodeID) {
		if job.SourceKind == storage.MediaSyncSourceStaging && item.StagingAvailable {
			w.finishStagingCleanup(ctx, claimEpoch, job, item)
			return
		}
		w.markJobSucceeded(ctx, claimEpoch, job)
		return
	}

	// Q3：严格按任务原绑定 NodeID 定位节点，绝不改绑到默认节点或其他节点，禁用节点零出站。
	cfgNode, exists := w.storageConfig().NodeByID(job.NodeID)
	if !exists {
		w.failJobPermanent(ctx, claimEpoch, job, item, "bound webdav node not found")
		return
	}
	if !cfgNode.Enabled {
		w.pauseJobNodeDisabled(ctx, claimEpoch, job)
		return
	}
	if w.remote == nil {
		w.retryOrFailJob(ctx, claimEpoch, job, item, RemoteNodeFromConfig(cfgNode), ErrRemoteClientUnavailable)
		return
	}

	node := RemoteNodeFromConfig(cfgNode)
	objPath := firstNonEmpty(strings.TrimSpace(job.RemoteObjectPath), strings.TrimSpace(item.RemoteObjectPath), job.Rel)

	// 读取待上传源字节（仅从 job.SourceKind 指定来源读取，严禁混读，错误信息严禁泄露本地绝对路径）。
	payload, payloadSHA, sourceMissing, loadErr := w.loadSourceBytes(job, item)
	if loadErr != nil && !sourceMissing {
		msg := "source image blob read failed"
		if strings.Contains(loadErr.Error(), "sha256 mismatch") {
			msg = "source blob sha256 mismatch"
		}
		w.failJobPermanent(ctx, claimEpoch, job, item, msg)
		return
	}

	expectedSize := int64(len(payload))
	expectedSHA := payloadSHA
	if sourceMissing {
		// 源文件已缺失时，若元数据保留有效大小与摘要，先查远端是否其实已完整存在。
		if item.SizeBytes > 0 && strings.TrimSpace(item.SHA256) != "" {
			expectedSize = item.SizeBytes
			expectedSHA = strings.ToLower(strings.TrimSpace(item.SHA256))
		} else {
			w.failJobPermanent(ctx, claimEpoch, job, item, "source image blob is missing")
			return
		}
	}

	// 步骤 1：上传前先做 VerifyIntegrity 核验。
	//   - 若远端已存在同长度+同 SHA-256 对象（响应丢失场景）-> 直接复用，零重复 PUT！
	//   - 若远端已存在不同内容对象 -> 显式冲突失败，绝不覆盖陌生文件！
	verifyCtx, cancelVerify := context.WithTimeout(ctx, w.verifyTimeout)
	preVer, preErr := w.remote.VerifyIntegrity(verifyCtx, node, objPath, expectedSize, expectedSHA)
	cancelVerify()
	if preErr != nil {
		w.retryOrFailJob(ctx, claimEpoch, job, item, node, preErr)
		return
	}
	if preVer.Exists {
		if preVer.Matched {
			w.commitVerifiedAndCleanup(ctx, claimEpoch, job, item, node, objPath)
			return
		}
		reason := firstNonEmpty(strings.TrimSpace(preVer.MismatchReason), "existing remote object digest or size mismatch")
		w.failJobPermanent(ctx, claimEpoch, job, item, SanitizeRemoteError(fmt.Errorf("%w: %s", ErrRemoteObjectConflict, reason), node))
		return
	}

	if sourceMissing {
		w.failJobPermanent(ctx, claimEpoch, job, item, "source image blob is missing and remote object not found")
		return
	}

	// 步骤 2：执行远端上传（事务外）。
	uploadCtx, cancelUpload := context.WithTimeout(ctx, w.uploadTimeout)
	putErr := w.remote.Put(uploadCtx, node, objPath, payload, detectImageContentType(job.Rel, payload))
	cancelUpload()
	if putErr != nil {
		w.retryOrFailJob(ctx, claimEpoch, job, item, node, putErr)
		return
	}

	// 步骤 3：上传后强制流式 VerifyIntegrity 核验，绝不信任 PUT 200 单独作为完整性证据。
	postCtx, cancelPost := context.WithTimeout(ctx, w.verifyTimeout)
	postVer, postErr := w.remote.VerifyIntegrity(postCtx, node, objPath, expectedSize, expectedSHA)
	cancelPost()
	if postErr != nil {
		w.retryOrFailJob(ctx, claimEpoch, job, item, node, postErr)
		return
	}
	if !postVer.Exists || !postVer.Matched {
		reason := firstNonEmpty(strings.TrimSpace(postVer.MismatchReason), "post-upload integrity check failed")
		w.retryOrFailJob(ctx, claimEpoch, job, item, node, fmt.Errorf("%w: %s", ErrRemoteIntegrityMismatch, reason))
		return
	}

	// 步骤 4：单短事务原子提交远端可读 + write-once first_verified_at_s，并视来源决定是否清理暂存。
	w.commitVerifiedAndCleanup(ctx, claimEpoch, job, item, node, objPath)
}

func (w *MediaSyncWorker) loadSourceBytes(job storage.MediaSyncJobRow, item *storage.GalleryItemRow) ([]byte, string, bool, error) {
	var (
		store BlobStore
		rel   string
	)
	if job.SourceKind == storage.MediaSyncSourceStaging {
		store = w.staging
		rel = firstNonEmpty(strings.TrimSpace(item.StagingPath), job.Rel)
	} else {
		store = w.blobs
		rel = job.Rel
	}
	if store == nil {
		return nil, "", true, ErrNotFound
	}
	payload, err := store.Get(rel)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, "", true, ErrNotFound
		}
		return nil, "", false, err
	}
	sum := sha256.Sum256(payload)
	actualSHA := hex.EncodeToString(sum[:])
	if expected := strings.ToLower(strings.TrimSpace(item.SHA256)); expected != "" && actualSHA != expected {
		return nil, "", false, fmt.Errorf("source blob sha256 mismatch")
	}
	return payload, actualSHA, false, nil
}

func (w *MediaSyncWorker) commitVerifiedAndCleanup(
	ctx context.Context,
	claimEpoch uint64,
	job storage.MediaSyncJobRow,
	item *storage.GalleryItemRow,
	node RemoteNode,
	objPath string,
) {
	if w.beforeCommitVerifyHook != nil {
		w.beforeCommitVerifyHook(job.JobID, job.Rel)
	}
	// 世代栅栏检查：维护态或备份恢复已推进 epoch，禁止过时结果写回新状态！
	if w.epoch.Load() != claimEpoch {
		return
	}

	nowS := w.clockNow().Unix()
	needStagingCleanup := job.SourceKind == storage.MediaSyncSourceStaging
	nextJobStatus := storage.MediaSyncStatusSucceeded
	nextLease := int64(0)
	if needStagingCleanup {
		nextJobStatus = storage.MediaSyncStatusCleanupStaging
		nextLease = nowS + int64(w.leaseDuration.Seconds())
	}

	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
	defer cancel()

	var updatedOK bool
	var shouldCleanupStaging bool
	txErr := w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return nil
		}
		// 1. 先按乐观版本 CAS 更新 jm_media_sync_jobs；若 RowsAffected == 0（租约已过期被其他协程接管）
		// 立即返回且绝不触碰 jm_gallery_items！
		res := tx.Model(&storage.MediaSyncJobRow{}).
			Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
			Updates(map[string]any{
				"status":          nextJobStatus,
				"lease_until_s":   nextLease,
				"last_sync_error": "",
				"version":         job.Version + 1,
				"updated_at_s":    nowS,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}

		// 2. 仅当任务行 CAS 命中后更新 jm_gallery_items；附加 remote_expired = false 守卫绝不复活已远端过期条目，
		// 并通过 COALESCE(NULLIF(..., 0), ?) 保证 Q5 first_verified_at_s write-once。
		gRes := tx.Model(&storage.GalleryItemRow{}).
			Where("rel_hash = ? AND remote_expired = ?", job.RelHash, false).
			Updates(map[string]any{
				"webdav_available":    true,
				"webdav_node_id":      node.ID,
				"remote_object_path":  objPath,
				"first_verified_at_s": gorm.Expr("COALESCE(NULLIF(first_verified_at_s, 0), ?)", nowS),
				"last_sync_error":     "",
				"replica_status":      ReplicaStatusSynced,
				"version":             gorm.Expr("version + 1"),
			})
		if gRes.Error != nil {
			return gRes.Error
		}
		if gRes.RowsAffected == 0 && needStagingCleanup {
			// 图库条目已删除或已远端过期，未切换 webdav_available=true，绝不盲删暂存并直接结束任务。
			if err := tx.Model(&storage.MediaSyncJobRow{}).
				Where("seq_id = ? AND version = ?", job.SeqID, job.Version+1).
				Updates(map[string]any{
					"status":        storage.MediaSyncStatusSucceeded,
					"lease_until_s": 0,
					"version":       job.Version + 2,
					"updated_at_s":  nowS,
				}).Error; err != nil {
				return err
			}
			updatedOK = true
			shouldCleanupStaging = false
			return nil
		}
		updatedOK = true
		shouldCleanupStaging = needStagingCleanup
		return nil
	})
	if txErr != nil || !updatedOK {
		return
	}

	if !shouldCleanupStaging {
		return
	}

	job.Status = storage.MediaSyncStatusCleanupStaging
	job.LeaseUntilS = nextLease
	job.Version++
	job.UpdatedAtS = nowS
	if item != nil {
		item.WebDAVAvailable = true
	}

	if w.beforeStagingCleanupHook != nil {
		if err := w.beforeStagingCleanupHook(job.JobID, job.Rel); err != nil {
			// 模拟清理前崩溃中断：保持 status=cleanup_staging 与暂存文件待重启续办。
			return
		}
	}

	w.finishStagingCleanup(ctx, claimEpoch, job, item)
}

// finishStagingCleanup 仅在 source_kind=="staging" 且远端副本已确认可用时删除对应隔离暂存件，
// 绝不触碰 both / 历史正式本地目录 Blobs。
func (w *MediaSyncWorker) finishStagingCleanup(
	ctx context.Context,
	claimEpoch uint64,
	job storage.MediaSyncJobRow,
	item *storage.GalleryItemRow,
) {
	if w.epoch.Load() != claimEpoch {
		return
	}
	// 严格安全守卫：仅允许清理 staging 来源，绝不删除正式本地原图。
	if job.SourceKind != storage.MediaSyncSourceStaging {
		w.markJobSucceeded(ctx, claimEpoch, job)
		return
	}
	if item != nil && !item.WebDAVAvailable {
		// 远端尚未切换可读，严禁删除唯一暂存件！退回 pending 重新核验。
		nowS := w.clockNow().Unix()
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
		_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
			if w.epoch.Load() != claimEpoch {
				return nil
			}
			return tx.Model(&storage.MediaSyncJobRow{}).
				Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
				Updates(map[string]any{
					"status":            storage.MediaSyncStatusPending,
					"next_attempt_at_s": nowS,
					"lease_until_s":     0,
					"version":           job.Version + 1,
					"updated_at_s":      nowS,
				}).Error
		})
		cancel()
		return
	}

	stageRel := job.Rel
	if item != nil && strings.TrimSpace(item.StagingPath) != "" {
		stageRel = strings.TrimSpace(item.StagingPath)
	}
	if w.staging != nil {
		if delErr := w.staging.Delete(stageRel); delErr != nil && !errors.Is(delErr, ErrNotFound) {
			// 暂存删除失败：保持 cleanup_staging 状态稍后仅重试删除，不重新上传。
			nowS := w.clockNow().Unix()
			recheck := nowS + int64(w.baseBackoff.Seconds())
			dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
			_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
				if w.epoch.Load() != claimEpoch {
					return nil
				}
				return tx.Model(&storage.MediaSyncJobRow{}).
					Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
					Updates(map[string]any{
						"status":            storage.MediaSyncStatusCleanupStaging,
						"lease_until_s":     recheck,
						"next_attempt_at_s": recheck,
						"last_sync_error":   "staging file cleanup failed",
						"version":           job.Version + 1,
						"updated_at_s":      nowS,
					}).Error
			})
			cancel()
			return
		}
	}

	if w.epoch.Load() != claimEpoch {
		return
	}
	nowS := w.clockNow().Unix()
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
	defer cancel()
	_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return nil
		}
		// 先 CAS 更新任务行；若 RowsAffected == 0 立即返回且绝不触碰 jm_gallery_items。
		res := tx.Model(&storage.MediaSyncJobRow{}).
			Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
			Updates(map[string]any{
				"status":          storage.MediaSyncStatusSucceeded,
				"lease_until_s":   0,
				"last_sync_error": "",
				"version":         job.Version + 1,
				"updated_at_s":    nowS,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		return tx.Model(&storage.GalleryItemRow{}).
			Where("rel_hash = ?", job.RelHash).
			Updates(map[string]any{
				"staging_available": false,
				"staging_path":      "",
				"version":           gorm.Expr("version + 1"),
			}).Error
	})
}

func (w *MediaSyncWorker) markJobSucceeded(ctx context.Context, claimEpoch uint64, job storage.MediaSyncJobRow) {
	if w.epoch.Load() != claimEpoch {
		return
	}
	nowS := w.clockNow().Unix()
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
	defer cancel()
	_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return nil
		}
		return tx.Model(&storage.MediaSyncJobRow{}).
			Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
			Updates(map[string]any{
				"status":          storage.MediaSyncStatusSucceeded,
				"lease_until_s":   0,
				"last_sync_error": "",
				"version":         job.Version + 1,
				"updated_at_s":    nowS,
			}).Error
	})
}

func (w *MediaSyncWorker) pauseJobNodeDisabled(ctx context.Context, claimEpoch uint64, job storage.MediaSyncJobRow) {
	if w.epoch.Load() != claimEpoch {
		return
	}
	nowS := w.clockNow().Unix()
	recheck := nowS + int64(w.pausedRecheckInterval.Seconds())
	if recheck <= nowS {
		recheck = nowS + 30
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
	defer cancel()
	_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return nil
		}
		return tx.Model(&storage.MediaSyncJobRow{}).
			Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
			Updates(map[string]any{
				"status":            storage.MediaSyncStatusPausedNodeDisabled,
				"lease_until_s":     0,
				"next_attempt_at_s": recheck,
				"last_sync_error":   "webdav node is disabled",
				"version":           job.Version + 1,
				"updated_at_s":      nowS,
			}).Error
	})
}

func (w *MediaSyncWorker) failJobPermanent(
	ctx context.Context,
	claimEpoch uint64,
	job storage.MediaSyncJobRow,
	item *storage.GalleryItemRow,
	sanitizedErr string,
) {
	if w.epoch.Load() != claimEpoch {
		return
	}
	nowS := w.clockNow().Unix()
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
	defer cancel()
	_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return nil
		}
		res := tx.Model(&storage.MediaSyncJobRow{}).
			Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
			Updates(map[string]any{
				"status":          storage.MediaSyncStatusFailed,
				"attempts":        job.Attempts + 1,
				"lease_until_s":   0,
				"last_sync_error": sanitizedErr,
				"version":         job.Version + 1,
				"updated_at_s":    nowS,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		if item != nil && !item.WebDAVAvailable {
			return tx.Model(&storage.GalleryItemRow{}).
				Where("rel_hash = ? AND webdav_available = ? AND remote_expired = ?", job.RelHash, false, false).
				Updates(map[string]any{
					"last_sync_error": sanitizedErr,
					"replica_status":  ReplicaStatusSyncFailed,
					"version":         gorm.Expr("version + 1"),
				}).Error
		}
		return nil
	})
}

func (w *MediaSyncWorker) retryOrFailJob(
	ctx context.Context,
	claimEpoch uint64,
	job storage.MediaSyncJobRow,
	item *storage.GalleryItemRow,
	node RemoteNode,
	cause error,
) {
	if w.epoch.Load() != claimEpoch {
		return
	}
	sanitizedErr := SanitizeRemoteError(cause, node)
	nextAttempts := job.Attempts + 1
	maxAtt := job.MaxAttempts
	if maxAtt <= 0 {
		maxAtt = w.maxAttempts
	}
	nowS := w.clockNow().Unix()

	var (
		nextStatus  string
		nextAttempt int64
	)
	if nextAttempts >= maxAtt {
		nextStatus = storage.MediaSyncStatusFailed
		nextAttempt = nowS
	} else {
		nextStatus = storage.MediaSyncStatusPending
		delay := w.computeBackoff(nextAttempts)
		nextAttempt = nowS + int64(delay.Seconds())
	}

	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
	defer cancel()
	_ = w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return nil
		}
		res := tx.Model(&storage.MediaSyncJobRow{}).
			Where("seq_id = ? AND version = ?", job.SeqID, job.Version).
			Updates(map[string]any{
				"status":            nextStatus,
				"attempts":          nextAttempts,
				"next_attempt_at_s": nextAttempt,
				"lease_until_s":     0,
				"last_sync_error":   sanitizedErr,
				"version":           job.Version + 1,
				"updated_at_s":      nowS,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		if item != nil && !item.WebDAVAvailable {
			galleryUpdates := map[string]any{
				"last_sync_error": sanitizedErr,
				"version":         gorm.Expr("version + 1"),
			}
			if nextStatus == storage.MediaSyncStatusFailed {
				galleryUpdates["replica_status"] = ReplicaStatusSyncFailed
			}
			return tx.Model(&storage.GalleryItemRow{}).
				Where("rel_hash = ? AND webdav_available = ? AND remote_expired = ?", job.RelHash, false, false).
				Updates(galleryUpdates).Error
		}
		return nil
	})
}

func (w *MediaSyncWorker) computeBackoff(attempt int) time.Duration {
	if attempt <= 1 {
		return w.baseBackoff
	}
	delay := w.baseBackoff
	for i := 1; i < attempt; i++ {
		if delay >= w.maxBackoff/2 {
			return w.maxBackoff
		}
		delay *= 2
	}
	if delay > w.maxBackoff {
		return w.maxBackoff
	}
	return delay
}

// StartHistorySync 实现 Q1 手动历史图片同步：
//   - 仅分页扫描本版本 jm_gallery_items 中有归属且本地可用的历史正式原图，绝不遍历磁盘目录；
//   - 按图（rel_hash）去重，已核验远端副本与已在队列中/失败待独立重试的任务绝不重复入队或覆写；
//   - 已绑定其他节点的旧图绝不改绑（Q3）；已主动过期的远端副本绝不重新入队（Q4）；
//   - 同步任务 source_kind="local"，补传完成后绝不删除历史正式本地原图；
//   - 接入 inFlight 排空计数、epoch 世代栅栏、nodeBindMu.RLock 节点复核与并发幂等/乐观锁。
func (w *MediaSyncWorker) StartHistorySync(ctx context.Context, nodeID string) (HistorySyncResult, error) {
	if w == nil || w.sqlStore == nil {
		return HistorySyncResult{}, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	claimEpoch, ok := w.beginInFlight()
	if !ok {
		return HistorySyncResult{}, errors.New("media sync worker is paused")
	}
	defer w.endInFlight()

	cfg := w.storageConfig()
	targetNodeID := strings.TrimSpace(nodeID)
	if targetNodeID == "" {
		targetNodeID = strings.TrimSpace(cfg.DefaultNodeID)
	}
	if targetNodeID == "" {
		return HistorySyncResult{}, ErrRemoteNodeNotConfigured
	}
	cfgNode, exists := cfg.NodeByID(targetNodeID)
	if !exists {
		return HistorySyncResult{}, ErrRemoteNodeNotFound
	}
	if !cfgNode.Enabled {
		return HistorySyncResult{}, ErrRemoteNodeDisabled
	}
	expectedNode := RemoteNodeFromConfig(cfgNode)

	batchID := defaultSyncBatchID()
	res := HistorySyncResult{
		BatchID: batchID,
		NodeID:  targetNodeID,
	}

	var lastSeq uint64
	nowS := w.clockNow().Unix()

	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if w.epoch.Load() != claimEpoch {
			return res, errSyncWorkerEpochChanged
		}

		rCtx, cancelRead := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var rows []storage.GalleryItemRow
		qErr := w.sqlStore.DB().WithContext(rCtx).
			Omit("extra_json").
			Where("seq_id > ?", lastSeq).
			Order("seq_id ASC").
			Limit(defaultHistorySyncBatchLimit).
			Find(&rows).Error
		cancelRead()
		if qErr != nil {
			return res, fmt.Errorf("media: history sync scan failed: %w", qErr)
		}
		if len(rows) == 0 {
			break
		}
		if err := populateMissingExtraJSONForUnowned(ctx, w.sqlStore.DB(), rows); err != nil {
			return res, fmt.Errorf("media: history sync ownership extra_json scan failed: %w", err)
		}

		type candidateRow struct {
			row           storage.GalleryItemRow
			boundNodeID   string
			remoteObjPath string
		}
		candidates := make([]candidateRow, 0, len(rows))
		relHashes := make([]string, 0, len(rows))

		for _, row := range rows {
			lastSeq = row.SeqID
			res.Scanned++
			if !hasReliableGalleryOwnership(row) {
				res.SkippedUnowned++
				continue
			}
			if row.WebDAVAvailable {
				res.SkippedSynced++
				continue
			}
			if row.RemoteExpired {
				res.SkippedExpired++
				continue
			}
			if !row.LocalAvailable || row.LocalExpired {
				res.SkippedNoLocal++
				continue
			}
			// Q3：已绑定其他节点的图片绝不改绑到新节点。
			boundNode := strings.TrimSpace(row.WebDAVNodeID)
			if boundNode != "" && boundNode != targetNodeID {
				res.SkippedOtherNode++
				continue
			}
			if boundNode == "" {
				boundNode = targetNodeID
			}

			candidates = append(candidates, candidateRow{
				row:           row,
				boundNodeID:   boundNode,
				remoteObjPath: firstNonEmpty(strings.TrimSpace(row.RemoteObjectPath), row.Rel),
			})
			relHashes = append(relHashes, row.RelHash)
		}

		// 仅当本批存在符合条件的候选 relHashes 时才批量查询 jm_media_sync_jobs（消除空候选无效 SQL 与 N+1）。
		existingJobs := make(map[string]storage.MediaSyncJobRow, len(relHashes))
		if len(relHashes) > 0 {
			jCtx, cancelJobs := context.WithTimeout(ctx, defaultReplicaDBTimeout)
			var jobRows []storage.MediaSyncJobRow
			jErr := w.sqlStore.DB().WithContext(jCtx).
				Where("rel_hash IN ?", relHashes).
				Find(&jobRows).Error
			cancelJobs()
			if jErr != nil {
				return res, fmt.Errorf("media: history sync job lookup failed: %w", jErr)
			}
			for _, jr := range jobRows {
				existingJobs[jr.RelHash] = jr
			}
		}

		type enqueueItem struct {
			row           storage.GalleryItemRow
			existingJob   *storage.MediaSyncJobRow
			boundNodeID   string
			remoteObjPath string
		}
		var batchEnqueue []enqueueItem

		for _, cand := range candidates {
			var exPtr *storage.MediaSyncJobRow
			if ex, hasJob := existingJobs[cand.row.RelHash]; hasJob {
				// 已在排队/运行/暂存清理/暂停或失败（Q1：已有失败任务继续独立重试）均不重复入队。
				if ex.Status != storage.MediaSyncStatusSucceeded {
					res.SkippedQueued++
					continue
				}
				copied := ex
				exPtr = &copied
			}

			batchEnqueue = append(batchEnqueue, enqueueItem{
				row:           cand.row,
				existingJob:   exPtr,
				boundNodeID:   cand.boundNodeID,
				remoteObjPath: cand.remoteObjPath,
			})
		}

		if len(batchEnqueue) > 0 {
			var batchEnqueued, batchSkippedQueued int
			txErr := func() error {
				if w.nodeBindMu != nil {
					w.nodeBindMu.RLock()
					defer w.nodeBindMu.RUnlock()
				}
				// 在写事务外层持 nodeBindMu.RLock 复核目标节点仍存在、已启用且 URL/RootPath 未变，防 TOCTOU。
				curCfg := w.storageConfig()
				curNode, curExists := curCfg.NodeByID(targetNodeID)
				if !curExists {
					return ErrRemoteNodeNotFound
				}
				if !curNode.Enabled {
					return ErrRemoteNodeDisabled
				}
				if !remoteNodeMatchesConfigLocation(expectedNode, curNode) {
					return fmt.Errorf("%w: target webdav node location changed during history sync", ErrRemoteNodeNotFound)
				}

				wCtx, cancelWrite := context.WithTimeout(ctx, defaultReplicaDBTimeout)
				defer cancelWrite()
				return w.sqlStore.WithTx(wCtx, func(tx *gorm.DB) error {
					if w.epoch.Load() != claimEpoch {
						return errSyncWorkerEpochChanged
					}
					localEnqueued := 0
					localSkippedQueued := 0

					for _, item := range batchEnqueue {
						if item.existingJob == nil {
							newJob := storage.MediaSyncJobRow{
								JobID:            w.newID(),
								RelHash:          item.row.RelHash,
								Rel:              item.row.Rel,
								NodeID:           item.boundNodeID,
								RemoteObjectPath: item.remoteObjPath,
								SourceKind:       storage.MediaSyncSourceLocal,
								BatchID:          batchID,
								Status:           storage.MediaSyncStatusPending,
								Attempts:         0,
								MaxAttempts:      w.maxAttempts,
								NextAttemptAtS:   nowS,
								LeaseUntilS:      0,
								LastError:        "",
								Version:          1,
								CreatedAtS:       nowS,
								UpdatedAtS:       nowS,
							}
							// 并发触发 StartHistorySync 时使用 ON CONFLICT DO NOTHING 幂等去重，绝不因唯一键报错回滚整批。
							insRes := tx.Clauses(clause.OnConflict{
								Columns:   []clause.Column{{Name: "rel_hash"}},
								DoNothing: true,
							}).Create(&newJob)
							if insRes.Error != nil {
								return insRes.Error
							}
							if insRes.RowsAffected != 1 {
								localSkippedQueued++
								continue
							}
						} else {
							updJobRes := tx.Model(&storage.MediaSyncJobRow{}).
								Where("seq_id = ? AND version = ? AND status = ?",
									item.existingJob.SeqID, item.existingJob.Version, storage.MediaSyncStatusSucceeded).
								Updates(map[string]any{
									"node_id":            item.boundNodeID,
									"remote_object_path": item.remoteObjPath,
									"source_kind":        storage.MediaSyncSourceLocal,
									"batch_id":           batchID,
									"status":             storage.MediaSyncStatusPending,
									"attempts":           0,
									"max_attempts":       w.maxAttempts,
									"next_attempt_at_s":  nowS,
									"lease_until_s":      0,
									"last_sync_error":    "",
									"version":            item.existingJob.Version + 1,
									"updated_at_s":       nowS,
								})
							if updJobRes.Error != nil {
								return updJobRes.Error
							}
							if updJobRes.RowsAffected != 1 {
								localSkippedQueued++
								continue
							}
						}

						gRes := tx.Model(&storage.GalleryItemRow{}).
							Where(
								"rel_hash = ? AND version = ? AND webdav_available = ? AND remote_expired = ? AND local_available = ? AND local_expired = ?",
								item.row.RelHash, item.row.Version, false, false, true, false,
							).
							Updates(map[string]any{
								"webdav_node_id":     item.boundNodeID,
								"remote_object_path": item.remoteObjPath,
								"replica_status":     ReplicaStatusPendingSync,
								"last_sync_error":    "",
								"version":            item.row.Version + 1,
							})
						if gRes.Error != nil {
							return gRes.Error
						}
						if gRes.RowsAffected != 1 {
							// 图库行在扫描后已并发变更（例如本地清理/已同步/已过期），撤回刚写入的同步任务避免孤儿任务。
							if item.existingJob == nil {
								if delErr := tx.Where("rel_hash = ? AND batch_id = ?", item.row.RelHash, batchID).
									Delete(&storage.MediaSyncJobRow{}).Error; delErr != nil {
									return delErr
								}
							} else {
								if revErr := tx.Model(&storage.MediaSyncJobRow{}).
									Where("seq_id = ? AND version = ?", item.existingJob.SeqID, item.existingJob.Version+1).
									Updates(map[string]any{
										"node_id":            item.existingJob.NodeID,
										"remote_object_path": item.existingJob.RemoteObjectPath,
										"source_kind":        item.existingJob.SourceKind,
										"batch_id":           item.existingJob.BatchID,
										"status":             item.existingJob.Status,
										"attempts":           item.existingJob.Attempts,
										"max_attempts":       item.existingJob.MaxAttempts,
										"next_attempt_at_s":  item.existingJob.NextAttemptAtS,
										"lease_until_s":      item.existingJob.LeaseUntilS,
										"last_sync_error":    item.existingJob.LastError,
										"updated_at_s":       item.existingJob.UpdatedAtS,
										"version":            item.existingJob.Version + 2,
									}).Error; revErr != nil {
									return revErr
								}
							}
							localSkippedQueued++
							continue
						}
						localEnqueued++
					}
					batchEnqueued = localEnqueued
					batchSkippedQueued = localSkippedQueued
					return nil
				})
			}()
			if txErr != nil {
				if errors.Is(txErr, errSyncWorkerEpochChanged) || errors.Is(txErr, ErrRemoteNodeNotFound) || errors.Is(txErr, ErrRemoteNodeDisabled) {
					return res, txErr
				}
				return res, fmt.Errorf("media: history sync enqueue failed: %w", txErr)
			}
			// 仅在写事务成功提交后累加统计计数。
			res.Enqueued += batchEnqueued
			res.SkippedQueued += batchSkippedQueued
		}

		if len(rows) < defaultHistorySyncBatchLimit {
			break
		}
	}

	if res.Enqueued > 0 {
		w.Notify()
	}
	return res, nil
}

// GetSyncStatus 返回持久化补传队列整体统计、可选批次进度及脱敏失败任务摘要。
// 当 batchID 为空时自动查找最新存在未终态任务的批次（若无则回退至最近更新过的非空批次），供前端刷新恢复进度。
func (w *MediaSyncWorker) GetSyncStatus(ctx context.Context, batchID string) (MediaSyncStatusSummary, error) {
	if w == nil || w.sqlStore == nil {
		return MediaSyncStatusSummary{}, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dbCtx, cancel := context.WithTimeout(ctx, defaultReplicaDBTimeout)
	defer cancel()
	db := w.sqlStore.DB().WithContext(dbCtx)

	summary := MediaSyncStatusSummary{
		Paused:     w.paused.Load(),
		FailedJobs: []SyncFailedJobInfo{},
	}

	type statusCount struct {
		Status string `gorm:"column:status"`
		Cnt    int64  `gorm:"column:cnt"`
	}
	var overall []statusCount
	if err := db.Model(&storage.MediaSyncJobRow{}).
		Select("status, COUNT(*) AS cnt").
		Group("status").
		Scan(&overall).Error; err != nil {
		return summary, fmt.Errorf("media: query sync status counts failed: %w", err)
	}
	for _, sc := range overall {
		summary.Total += sc.Cnt
		switch sc.Status {
		case storage.MediaSyncStatusPending:
			summary.Pending += sc.Cnt
		case storage.MediaSyncStatusRunning:
			summary.Running += sc.Cnt
		case storage.MediaSyncStatusCleanupStaging:
			summary.CleanupStaging += sc.Cnt
		case storage.MediaSyncStatusSucceeded:
			summary.Succeeded += sc.Cnt
		case storage.MediaSyncStatusFailed:
			summary.Failed += sc.Cnt
		case storage.MediaSyncStatusPausedNodeDisabled:
			summary.PausedNodeDisabled += sc.Cnt
		}
	}

	explicitBatch := strings.TrimSpace(batchID)
	resolvedBatch := explicitBatch
	if resolvedBatch == "" {
		// 优先查找存在未终态任务的最新历史同步批次。
		var activeRow storage.MediaSyncJobRow
		activeErr := db.Model(&storage.MediaSyncJobRow{}).
			Select("batch_id").
			Where("batch_id <> ? AND status IN ?", "", []string{
				storage.MediaSyncStatusPending,
				storage.MediaSyncStatusRunning,
				storage.MediaSyncStatusCleanupStaging,
				storage.MediaSyncStatusPausedNodeDisabled,
			}).
			Order("updated_at_s DESC, seq_id DESC").
			Limit(1).
			Take(&activeRow).Error
		if activeErr == nil && strings.TrimSpace(activeRow.BatchID) != "" {
			resolvedBatch = strings.TrimSpace(activeRow.BatchID)
		} else if activeErr != nil && !errors.Is(activeErr, gorm.ErrRecordNotFound) {
			return summary, fmt.Errorf("media: query active sync batch failed: %w", activeErr)
		}

		// 若无未终态批次，回退查询最近更新过的非空批次。
		if resolvedBatch == "" {
			var latestRow storage.MediaSyncJobRow
			latestErr := db.Model(&storage.MediaSyncJobRow{}).
				Select("batch_id").
				Where("batch_id <> ?", "").
				Order("updated_at_s DESC, seq_id DESC").
				Limit(1).
				Take(&latestRow).Error
			if latestErr == nil && strings.TrimSpace(latestRow.BatchID) != "" {
				resolvedBatch = strings.TrimSpace(latestRow.BatchID)
			} else if latestErr != nil && !errors.Is(latestErr, gorm.ErrRecordNotFound) {
				return summary, fmt.Errorf("media: query latest sync batch failed: %w", latestErr)
			}
		}
	}

	if resolvedBatch != "" {
		var batchRows []statusCount
		if err := db.Model(&storage.MediaSyncJobRow{}).
			Select("status, COUNT(*) AS cnt").
			Where("batch_id = ?", resolvedBatch).
			Group("status").
			Scan(&batchRows).Error; err != nil {
			return summary, fmt.Errorf("media: query sync batch counts failed: %w", err)
		}
		bs := &MediaSyncBatchSummary{BatchID: resolvedBatch}
		for _, sc := range batchRows {
			bs.Total += sc.Cnt
			switch sc.Status {
			case storage.MediaSyncStatusPending:
				bs.Pending += sc.Cnt
			case storage.MediaSyncStatusRunning:
				bs.Running += sc.Cnt
			case storage.MediaSyncStatusCleanupStaging:
				bs.CleanupStaging += sc.Cnt
			case storage.MediaSyncStatusSucceeded:
				bs.Succeeded += sc.Cnt
			case storage.MediaSyncStatusFailed:
				bs.Failed += sc.Cnt
			case storage.MediaSyncStatusPausedNodeDisabled:
				bs.PausedNodeDisabled += sc.Cnt
			}
		}
		summary.Batch = bs
	}

	var failedRows []storage.MediaSyncJobRow
	failQ := db.Model(&storage.MediaSyncJobRow{}).
		Where("status IN ?", []string{storage.MediaSyncStatusFailed, storage.MediaSyncStatusPausedNodeDisabled}).
		Order("updated_at_s DESC, seq_id DESC").
		Limit(defaultFailedJobsSummaryLimit)
	if explicitBatch != "" {
		failQ = failQ.Where("batch_id = ?", explicitBatch)
	}
	if err := failQ.Find(&failedRows).Error; err != nil {
		return summary, fmt.Errorf("media: query failed sync jobs failed: %w", err)
	}
	cfg := w.storageConfig()
	for _, fr := range failedRows {
		summary.FailedJobs = append(summary.FailedJobs, SyncFailedJobInfo{
			JobID:       fr.JobID,
			Rel:         fr.Rel,
			NodeID:      fr.NodeID,
			SourceKind:  fr.SourceKind,
			BatchID:     fr.BatchID,
			Status:      fr.Status,
			Attempts:    fr.Attempts,
			MaxAttempts: fr.MaxAttempts,
			LastError:   sanitizeSyncJobLastError(fr.LastError, fr.NodeID, cfg),
			UpdatedAtS:  fr.UpdatedAtS,
		})
	}
	return summary, nil
}

// ListSyncJobs 基于 jm_media_sync_jobs 既有索引只读分页查询同步作业，同时返回非 status 条件下的
// 全量状态分布汇总与最近 20 个非空批次的跨批汇总，支持 SQLite / MySQL / PostgreSQL 三库兼容。
func (w *MediaSyncWorker) ListSyncJobs(ctx context.Context, filter SyncJobsFilter) (SyncJobsPage, error) {
	if w == nil || w.sqlStore == nil {
		return SyncJobsPage{}, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = DefaultSyncJobsPageSize
	}
	if pageSize > MaxSyncJobsPageSize {
		pageSize = MaxSyncJobsPageSize
	}

	statuses := normalizeSyncStatuses(filter.Statuses)
	nodeID := strings.TrimSpace(filter.NodeID)
	batchID := strings.TrimSpace(filter.BatchID)
	rel := strings.TrimSpace(filter.Rel)
	if rel != "" {
		// 先归一化相对路径；非法路径短路返回空页，合法路径按规范化 rel 精确命中 uk_jm_media_sync_rel_hash。
		normRel, err := NormalizeRelativePath(rel)
		if err != nil {
			return SyncJobsPage{
				Items:    []SyncJobItem{},
				Total:    0,
				Page:     page,
				PageSize: pageSize,
				HasMore:  false,
				Summary:  SyncJobsSummary{},
				Batches:  []SyncJobBatchSummary{},
			}, nil
		}
		rel = normRel
	}
	sourceKind := strings.ToLower(strings.TrimSpace(filter.SourceKind))
	queryText := strings.TrimSpace(filter.Query)

	dbCtx, cancel := context.WithTimeout(ctx, defaultReplicaDBTimeout)
	defer cancel()
	db := w.sqlStore.DB().WithContext(dbCtx)

	applyNonStatusFilters := func(tx *gorm.DB) *gorm.DB {
		if nodeID != "" {
			tx = tx.Where("node_id = ?", nodeID)
		}
		if batchID != "" {
			tx = tx.Where("batch_id = ?", batchID)
		}
		if rel != "" {
			// 利用 uk_jm_media_sync_rel_hash 唯一索引精确命中，并二次比对 rel 防止哈希碰撞。
			tx = tx.Where("rel_hash = ? AND rel = ?", storage.HashKeySHA256(rel), rel)
		}
		if sourceKind != "" {
			tx = tx.Where("source_kind = ?", sourceKind)
		}
		if queryText != "" {
			pattern := "%" + escapeSQLLike(strings.ToLower(queryText)) + "%"
			tx = tx.Where(
				"(LOWER(rel) LIKE ? ESCAPE '!' OR LOWER(job_id) LIKE ? ESCAPE '!' OR LOWER(last_sync_error) LIKE ? ESCAPE '!')",
				pattern, pattern, pattern,
			)
		}
		return tx
	}

	applyAllFilters := func(tx *gorm.DB) *gorm.DB {
		tx = applyNonStatusFilters(tx)
		switch len(statuses) {
		case 1:
			tx = tx.Where("status = ?", statuses[0])
		default:
			if len(statuses) > 1 {
				tx = tx.Where("status IN ?", statuses)
			}
		}
		return tx
	}

	// 1. 一次 GROUP BY 计算非 status 过滤条件下的全部七项状态分布，并直接推导出含 status 筛选的总数。
	type statusCount struct {
		Status string `gorm:"column:status"`
		Cnt    int64  `gorm:"column:cnt"`
	}
	var summaryRows []statusCount
	if err := applyNonStatusFilters(db.Model(&storage.MediaSyncJobRow{})).
		Select("status, COUNT(*) AS cnt").
		Group("status").
		Scan(&summaryRows).Error; err != nil {
		return SyncJobsPage{}, fmt.Errorf("media: query sync jobs summary failed: %w", err)
	}

	var summary SyncJobsSummary
	statusCounts := make(map[string]int64, len(summaryRows))
	for _, sc := range summaryRows {
		summary.Total += sc.Cnt
		statusCounts[sc.Status] += sc.Cnt
		switch normalizeSyncJobStatusForDisplay(sc.Status) {
		case storage.MediaSyncStatusPending:
			summary.Pending += sc.Cnt
		case storage.MediaSyncStatusRunning:
			summary.Running += sc.Cnt
		case storage.MediaSyncStatusCleanupStaging:
			summary.CleanupStaging += sc.Cnt
		case storage.MediaSyncStatusSucceeded:
			summary.Succeeded += sc.Cnt
		case storage.MediaSyncStatusFailed:
			summary.Failed += sc.Cnt
		case storage.MediaSyncStatusPausedNodeDisabled:
			summary.PausedNodeDisabled += sc.Cnt
		}
	}

	var total int64
	if len(statuses) == 0 {
		total = summary.Total
	} else {
		for _, st := range statuses {
			total += statusCounts[st]
		}
	}

	// 2. 采用无溢出除法边界判断分页范围，防止超大 page 造成 (page-1)*pageSize 负溢出。
	items := make([]SyncJobItem, 0)
	if total > 0 && int64(page-1) <= (total-1)/int64(pageSize) {
		offset := int(int64(page-1) * int64(pageSize))
		var rows []storage.MediaSyncJobRow
		if err := applyAllFilters(db.Model(&storage.MediaSyncJobRow{})).
			Order("updated_at_s DESC, seq_id DESC").
			Limit(pageSize).
			Offset(offset).
			Find(&rows).Error; err != nil {
			return SyncJobsPage{}, fmt.Errorf("media: query sync jobs page failed: %w", err)
		}
		cfg := w.storageConfig()
		items = make([]SyncJobItem, 0, len(rows))
		for _, row := range rows {
			items = append(items, toSyncJobItem(row, cfg))
		}
	}
	hasMore := total > 0 && int64(page) <= (total-1)/int64(pageSize)

	// 3. 汇总最近 20 个非空批次（满足 MySQL ONLY_FULL_GROUP_BY / PostgreSQL / SQLite 三库严格标准），
	//    且尊重 node_id / batch_id 筛选：当筛选了 node_id 时仅统计该节点批次，当筛选了未落入 Top 20 的 batch_id 时补查该批次。
	type batchHeaderRow struct {
		BatchID         string `gorm:"column:batch_id"`
		NodeID          string `gorm:"column:node_id"`
		LatestUpdatedAt int64  `gorm:"column:latest_updated_at"`
	}
	batchHeaderQ := db.Model(&storage.MediaSyncJobRow{}).
		Select("batch_id, MAX(node_id) AS node_id, MAX(updated_at_s) AS latest_updated_at").
		Where("batch_id <> ?", "")
	if nodeID != "" {
		batchHeaderQ = batchHeaderQ.Where("node_id = ?", nodeID)
	}
	var batchHeaders []batchHeaderRow
	if err := batchHeaderQ.
		Group("batch_id").
		Order("MAX(updated_at_s) DESC, MAX(seq_id) DESC").
		Limit(DefaultSyncBatchesLimit).
		Scan(&batchHeaders).Error; err != nil {
		return SyncJobsPage{}, fmt.Errorf("media: query recent sync batches failed: %w", err)
	}
	if batchID != "" {
		foundBatch := false
		for _, bh := range batchHeaders {
			if bh.BatchID == batchID {
				foundBatch = true
				break
			}
		}
		if !foundBatch {
			extraHeaderQ := db.Model(&storage.MediaSyncJobRow{}).
				Select("batch_id, MAX(node_id) AS node_id, MAX(updated_at_s) AS latest_updated_at").
				Where("batch_id = ?", batchID)
			if nodeID != "" {
				extraHeaderQ = extraHeaderQ.Where("node_id = ?", nodeID)
			}
			var extraHeaders []batchHeaderRow
			if err := extraHeaderQ.
				Group("batch_id").
				Scan(&extraHeaders).Error; err != nil {
				return SyncJobsPage{}, fmt.Errorf("media: query filtered sync batch header failed: %w", err)
			}
			batchHeaders = append(batchHeaders, extraHeaders...)
		}
	}

	batches := make([]SyncJobBatchSummary, 0, len(batchHeaders))
	if len(batchHeaders) > 0 {
		batchIDs := make([]string, 0, len(batchHeaders))
		batchIndex := make(map[string]int, len(batchHeaders))
		for _, bh := range batchHeaders {
			latestAt := bh.LatestUpdatedAt
			if latestAt < 0 {
				latestAt = 0
			}
			batchIndex[bh.BatchID] = len(batches)
			batchIDs = append(batchIDs, bh.BatchID)
			batches = append(batches, SyncJobBatchSummary{
				BatchID:         bh.BatchID,
				NodeID:          bh.NodeID,
				LatestUpdatedAt: latestAt,
			})
		}

		type batchStatusCount struct {
			BatchID string `gorm:"column:batch_id"`
			Status  string `gorm:"column:status"`
			Cnt     int64  `gorm:"column:cnt"`
		}
		batchCountQ := db.Model(&storage.MediaSyncJobRow{}).
			Select("batch_id, status, COUNT(*) AS cnt").
			Where("batch_id IN ?", batchIDs)
		if nodeID != "" {
			batchCountQ = batchCountQ.Where("node_id = ?", nodeID)
		}
		var batchCounts []batchStatusCount
		if err := batchCountQ.
			Group("batch_id, status").
			Scan(&batchCounts).Error; err != nil {
			return SyncJobsPage{}, fmt.Errorf("media: query sync batch status counts failed: %w", err)
		}
		for _, bc := range batchCounts {
			idx, ok := batchIndex[bc.BatchID]
			if !ok {
				continue
			}
			entry := &batches[idx]
			entry.Total += bc.Cnt
			switch normalizeSyncJobStatusForDisplay(bc.Status) {
			case storage.MediaSyncStatusSucceeded:
				entry.Succeeded += bc.Cnt
			case storage.MediaSyncStatusFailed:
				entry.Failed += bc.Cnt
			case storage.MediaSyncStatusPausedNodeDisabled:
				entry.PausedNodeDisabled += bc.Cnt
			case storage.MediaSyncStatusPending,
				storage.MediaSyncStatusRunning,
				storage.MediaSyncStatusCleanupStaging:
				entry.Pending += bc.Cnt
			}
		}
	}

	return SyncJobsPage{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
		HasMore:  hasMore,
		Summary:  summary,
		Batches:  batches,
	}, nil
}

func normalizeSyncStatuses(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		norm := strings.ToLower(strings.TrimSpace(s))
		switch norm {
		case storage.MediaSyncStatusPending,
			storage.MediaSyncStatusRunning,
			storage.MediaSyncStatusCleanupStaging,
			storage.MediaSyncStatusSucceeded,
			storage.MediaSyncStatusFailed,
			storage.MediaSyncStatusPausedNodeDisabled:
			if _, dup := seen[norm]; !dup {
				seen[norm] = struct{}{}
				out = append(out, norm)
			}
		}
	}
	return out
}

func normalizeSyncJobStatusForDisplay(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case storage.MediaSyncStatusPending:
		return storage.MediaSyncStatusPending
	case storage.MediaSyncStatusRunning:
		return storage.MediaSyncStatusRunning
	case storage.MediaSyncStatusCleanupStaging:
		return storage.MediaSyncStatusCleanupStaging
	case storage.MediaSyncStatusSucceeded:
		return storage.MediaSyncStatusSucceeded
	case storage.MediaSyncStatusFailed:
		return storage.MediaSyncStatusFailed
	case storage.MediaSyncStatusPausedNodeDisabled:
		return storage.MediaSyncStatusPausedNodeDisabled
	default:
		return storage.MediaSyncStatusFailed
	}
}

func sanitizeSyncJobLastError(rawLastError, rowNodeID string, cfg config.ImageStorageConfig) string {
	if strings.TrimSpace(rawLastError) == "" {
		return ""
	}
	var primaryNode RemoteNode
	if cfgNode, ok := cfg.NodeByID(rowNodeID); ok {
		primaryNode = RemoteNodeFromConfig(cfgNode)
	}
	lastErr := sanitizeRemoteErrorString(rawLastError, primaryNode)
	// 纵深防御：防止异常日志跨节点引用其他 WebDAV 节点的 URL 或凭据，对全部已配置节点二次脱敏。
	for _, cfgNode := range cfg.Nodes {
		if cfgNode.ID == rowNodeID {
			continue
		}
		lastErr = sanitizeRemoteErrorString(lastErr, RemoteNodeFromConfig(cfgNode))
	}
	return lastErr
}

func toSyncJobItem(row storage.MediaSyncJobRow, cfg config.ImageStorageConfig) SyncJobItem {
	sourceKind := strings.ToLower(strings.TrimSpace(row.SourceKind))
	if sourceKind != storage.MediaSyncSourceStaging {
		sourceKind = storage.MediaSyncSourceLocal
	}
	status := normalizeSyncJobStatusForDisplay(row.Status)
	attempts := row.Attempts
	if attempts < 0 {
		attempts = 0
	}
	maxAttempts := row.MaxAttempts
	if maxAttempts < 0 {
		maxAttempts = 0
	}
	updatedAt := row.UpdatedAtS
	if updatedAt < 0 {
		updatedAt = 0
	}
	createdAt := row.CreatedAtS
	if createdAt < 0 {
		createdAt = 0
	}
	lastErr := sanitizeSyncJobLastError(row.LastError, row.NodeID, cfg)
	return SyncJobItem{
		JobID:       row.JobID,
		Rel:         row.Rel,
		NodeID:      row.NodeID,
		SourceKind:  sourceKind,
		BatchID:     row.BatchID,
		Status:      status,
		Attempts:    attempts,
		MaxAttempts: maxAttempts,
		LastError:   lastErr,
		UpdatedAt:   updatedAt,
		CreatedAt:   createdAt,
	}
}

// RetryFailedJobs 手动重新排队失败（或已重新启用节点的暂停）补传任务，按 seq_id 分批短事务更新，
// 绝不改绑节点、禁用节点零出站、绝不覆盖已远端过期条目，且受 PauseAndDrain 与 epoch 栅栏保护。
// 仅当 jobIDs == nil 时执行显式全量重试；传入显式非空 nil 外的空切片 []string{} 时拒绝，防止空选静默扩大为全量。
func (w *MediaSyncWorker) RetryFailedJobs(ctx context.Context, jobIDs []string) (int64, error) {
	if w == nil || w.sqlStore == nil {
		return 0, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if jobIDs != nil && len(jobIDs) == 0 {
		return 0, errors.New("media: job_ids must not be empty when explicitly specified")
	}
	claimEpoch, ok := w.beginInFlight()
	if !ok {
		return 0, errors.New("media sync worker is paused")
	}
	defer w.endInFlight()

	return w.retryFailedJobsWithEpoch(ctx, claimEpoch, jobIDs)
}

func (w *MediaSyncWorker) retryFailedJobsWithEpoch(ctx context.Context, claimEpoch uint64, jobIDs []string) (int64, error) {
	nowS := w.clockNow().Unix()
	cfg := w.storageConfig()

	var cleanedJobIDs []string
	if len(jobIDs) > 0 {
		seen := make(map[string]struct{}, len(jobIDs))
		cleanedJobIDs = make([]string, 0, len(jobIDs))
		for _, id := range jobIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				continue
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			cleanedJobIDs = append(cleanedJobIDs, trimmed)
		}
		if len(cleanedJobIDs) == 0 {
			return 0, nil
		}
	}

	var totalRetried int64
	runChunk := func(idChunk []string) error {
		var lastSeq uint64
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if w.epoch.Load() != claimEpoch {
				return errSyncWorkerEpochChanged
			}

			rCtx, cancelRead := context.WithTimeout(ctx, defaultReplicaDBTimeout)
			q := w.sqlStore.DB().WithContext(rCtx).
				Where("seq_id > ? AND status IN ?", lastSeq, []string{
					storage.MediaSyncStatusFailed,
					storage.MediaSyncStatusPausedNodeDisabled,
				})
			if len(idChunk) > 0 {
				q = q.Where("job_id IN ?", idChunk)
			}
			var rows []storage.MediaSyncJobRow
			qErr := q.Order("seq_id ASC").Limit(defaultRetryBatchSize).Find(&rows).Error
			cancelRead()
			if qErr != nil {
				return qErr
			}
			if len(rows) == 0 {
				break
			}

			eligible := make([]storage.MediaSyncJobRow, 0, len(rows))
			for _, row := range rows {
				lastSeq = row.SeqID
				cfgNode, ok := cfg.NodeByID(row.NodeID)
				if !ok || !cfgNode.Enabled {
					continue
				}
				eligible = append(eligible, row)
			}

			if len(eligible) > 0 {
				var batchRetried int64
				wCtx, cancelWrite := context.WithTimeout(ctx, defaultReplicaDBTimeout)
				txErr := w.sqlStore.WithTx(wCtx, func(tx *gorm.DB) error {
					if w.epoch.Load() != claimEpoch {
						return errSyncWorkerEpochChanged
					}
					localRetried := int64(0)
					for _, row := range eligible {
						res := tx.Model(&storage.MediaSyncJobRow{}).
							Where("seq_id = ? AND version = ?", row.SeqID, row.Version).
							Updates(map[string]any{
								"status":            storage.MediaSyncStatusPending,
								"attempts":          0,
								"next_attempt_at_s": nowS,
								"lease_until_s":     0,
								"last_sync_error":   "",
								"version":           row.Version + 1,
								"updated_at_s":      nowS,
							})
						if res.Error != nil {
							return res.Error
						}
						if res.RowsAffected > 0 {
							localRetried++
							if err := tx.Model(&storage.GalleryItemRow{}).
								Where("rel_hash = ? AND webdav_available = ? AND remote_expired = ?", row.RelHash, false, false).
								Updates(map[string]any{
									"replica_status":  ReplicaStatusPendingSync,
									"last_sync_error": "",
									"version":         gorm.Expr("version + 1"),
								}).Error; err != nil {
								return err
							}
						}
					}
					batchRetried = localRetried
					return nil
				})
				cancelWrite()
				if txErr != nil {
					return txErr
				}
				totalRetried += batchRetried
			}

			if len(rows) < defaultRetryBatchSize {
				break
			}
		}
		return nil
	}

	if len(cleanedJobIDs) == 0 {
		if err := runChunk(nil); err != nil {
			return totalRetried, err
		}
	} else {
		for start := 0; start < len(cleanedJobIDs); start += defaultRetryBatchSize {
			end := start + defaultRetryBatchSize
			if end > len(cleanedJobIDs) {
				end = len(cleanedJobIDs)
			}
			if err := runChunk(cleanedJobIDs[start:end]); err != nil {
				return totalRetried, err
			}
		}
	}

	if totalRetried > 0 {
		w.Notify()
	}
	return totalRetried, nil
}

// RetryFailedByRels 按图库相对路径列表分批重试对应失败（或节点已重新启用的暂停）补传任务。
// 严禁把空集合静默扩大为全量重试（显式全量重试请直接调用 RetryFailedJobs(ctx, nil)）。
func (w *MediaSyncWorker) RetryFailedByRels(ctx context.Context, rels []string) (int64, error) {
	if w == nil || w.sqlStore == nil {
		return 0, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if len(rels) == 0 {
		return 0, errors.New("media: rels must not be empty")
	}
	claimEpoch, ok := w.beginInFlight()
	if !ok {
		return 0, errors.New("media sync worker is paused")
	}
	defer w.endInFlight()

	seenHash := make(map[string]struct{}, len(rels))
	hashes := make([]string, 0, len(rels))
	for _, rawRel := range rels {
		norm, err := NormalizeRelativePath(rawRel)
		if err != nil {
			continue
		}
		h := storage.HashKeySHA256(norm)
		if _, dup := seenHash[h]; dup {
			continue
		}
		seenHash[h] = struct{}{}
		hashes = append(hashes, h)
	}
	if len(hashes) == 0 {
		return 0, nil
	}

	jobIDs := make([]string, 0, len(hashes))
	for start := 0; start < len(hashes); start += defaultRetryBatchSize {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if w.epoch.Load() != claimEpoch {
			return 0, errSyncWorkerEpochChanged
		}
		end := start + defaultRetryBatchSize
		if end > len(hashes) {
			end = len(hashes)
		}
		dbCtx, cancel := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var rows []storage.MediaSyncJobRow
		qErr := w.sqlStore.DB().WithContext(dbCtx).
			Select("job_id").
			Where("rel_hash IN ?", hashes[start:end]).
			Find(&rows).Error
		cancel()
		if qErr != nil {
			return 0, qErr
		}
		for _, r := range rows {
			if trimmed := strings.TrimSpace(r.JobID); trimmed != "" {
				jobIDs = append(jobIDs, trimmed)
			}
		}
	}
	if len(jobIDs) == 0 {
		return 0, nil
	}
	return w.retryFailedJobsWithEpoch(ctx, claimEpoch, jobIDs)
}

// ResumePausedJobsForNode 在管理员重新启用指定 WebDAV 节点后，立即将该节点下暂停的任务恢复为待调度。
func (w *MediaSyncWorker) ResumePausedJobsForNode(ctx context.Context, nodeID string) (int64, error) {
	if w == nil || w.sqlStore == nil {
		return 0, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	claimEpoch, ok := w.beginInFlight()
	if !ok {
		return 0, errors.New("media sync worker is paused")
	}
	defer w.endInFlight()

	id := strings.TrimSpace(nodeID)
	if id == "" {
		return 0, nil
	}
	cfgNode, ok := w.storageConfig().NodeByID(id)
	if !ok || !cfgNode.Enabled {
		return 0, nil
	}
	nowS := w.clockNow().Unix()
	dbCtx, cancel := context.WithTimeout(ctx, defaultReplicaDBTimeout)
	defer cancel()

	var resumed int64
	err := w.sqlStore.WithTx(dbCtx, func(tx *gorm.DB) error {
		if w.epoch.Load() != claimEpoch {
			return errSyncWorkerEpochChanged
		}
		res := tx.Model(&storage.MediaSyncJobRow{}).
			Where("node_id = ? AND status = ?", id, storage.MediaSyncStatusPausedNodeDisabled).
			Updates(map[string]any{
				"status":            storage.MediaSyncStatusPending,
				"next_attempt_at_s": nowS,
				"lease_until_s":     0,
				"last_sync_error":   "",
				"version":           gorm.Expr("version + 1"),
				"updated_at_s":      nowS,
			})
		if res.Error != nil {
			return res.Error
		}
		resumed = res.RowsAffected
		return nil
	})
	if err != nil {
		return resumed, err
	}
	if resumed > 0 {
		w.Notify()
	}
	return resumed, nil
}

// ReconcileRemoteReplicas 重新核验已绑定远端节点的图库副本完整性（适用于远端故障恢复或 data_only 恢复后）：
//   - 严禁在网络 I/O 期间持有数据库事务；
//   - 禁用或缺失节点零出站；
//   - 核验通过仅在 first_verified_at_s 为空时通过 COALESCE 写入，绝不改写已有首次核验时间（Q5）；
//   - 未上传的 both/暂存条目（webdav_available=false）遇远端 404 不计为 Missing、绝不抹掉 pending_sync/sync_failed；
//   - 全部写回附带 version 乐观 CAS 守卫与 epoch 世代栅栏。
func (w *MediaSyncWorker) ReconcileRemoteReplicas(ctx context.Context, nodeID string) (RemoteReconcileResult, error) {
	if w == nil || w.sqlStore == nil {
		return RemoteReconcileResult{}, errors.New("media: sync worker is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	claimEpoch, ok := w.beginInFlight()
	if !ok {
		return RemoteReconcileResult{}, errors.New("media sync worker is paused")
	}
	defer w.endInFlight()

	var out RemoteReconcileResult
	if w.remote == nil {
		return out, ErrRemoteClientUnavailable
	}

	filterNode := strings.TrimSpace(nodeID)
	cfg := w.storageConfig()
	var lastSeq uint64

	for {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if w.epoch.Load() != claimEpoch {
			return out, errSyncWorkerEpochChanged
		}
		rCtx, cancelRead := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		q := w.sqlStore.DB().WithContext(rCtx).
			Omit("extra_json").
			Where("seq_id > ? AND webdav_node_id <> ? AND remote_expired = ?", lastSeq, "", false)
		if filterNode != "" {
			q = q.Where("webdav_node_id = ?", filterNode)
		}
		var rows []storage.GalleryItemRow
		qErr := q.Order("seq_id ASC").Limit(defaultHistorySyncBatchLimit).Find(&rows).Error
		cancelRead()
		if qErr != nil {
			return out, fmt.Errorf("media: reconcile remote replicas scan failed: %w", qErr)
		}
		if len(rows) == 0 {
			break
		}

		for _, row := range rows {
			lastSeq = row.SeqID
			out.Scanned++
			cfgNode, exists := cfg.NodeByID(row.WebDAVNodeID)
			if !exists || !cfgNode.Enabled {
				out.SkippedDisabled++
				continue
			}
			if row.SizeBytes <= 0 || strings.TrimSpace(row.SHA256) == "" {
				out.Errors++
				continue
			}

			node := RemoteNodeFromConfig(cfgNode)
			objPath := firstNonEmpty(strings.TrimSpace(row.RemoteObjectPath), row.Rel)
			vCtx, cancelV := context.WithTimeout(ctx, w.verifyTimeout)
			verRes, verErr := w.remote.VerifyIntegrity(vCtx, node, objPath, row.SizeBytes, row.SHA256)
			cancelV()
			if verErr != nil {
				out.Errors++
				continue
			}
			if w.epoch.Load() != claimEpoch {
				return out, errSyncWorkerEpochChanged
			}

			nowUTC := w.clockNow().UTC()
			nowS := nowUTC.Unix()
			if verRes.Exists && verRes.Matched {
				var updated bool
				wCtx, cancelW := context.WithTimeout(ctx, defaultReplicaDBTimeout)
				txErr := w.sqlStore.WithTx(wCtx, func(tx *gorm.DB) error {
					if w.epoch.Load() != claimEpoch {
						return errSyncWorkerEpochChanged
					}
					res := tx.Model(&storage.GalleryItemRow{}).
						Where("rel_hash = ? AND version = ? AND remote_expired = ?", row.RelHash, row.Version, false).
						Updates(map[string]any{
							"webdav_available":    true,
							"first_verified_at_s": gorm.Expr("COALESCE(NULLIF(first_verified_at_s, 0), ?)", nowS),
							"last_sync_error":     "",
							"replica_status":      ReplicaStatusSynced,
							"version":             row.Version + 1,
						})
					if res.Error != nil {
						return res.Error
					}
					updated = res.RowsAffected == 1
					return nil
				})
				cancelW()
				if errors.Is(txErr, errSyncWorkerEpochChanged) {
					return out, errSyncWorkerEpochChanged
				}
				if txErr != nil {
					out.Errors++
					continue
				}
				if updated {
					out.Verified++
				}
				continue
			}

			markRemoteExpired := false
			if !verRes.Exists {
				// 尚未上传至远端的条目（例如 both 模式待补传或同步失败条目）遇远端 404 属正常态，
				// 绝不计为 Missing，也绝不抹掉既有的 pending_sync / sync_failed 状态。
				if !row.WebDAVAvailable {
					continue
				}
				out.Missing++
				// W-7：若已开启远端自动清理且该行已达远端保留期（处于 RunRemoteRetention 删远端后写库前的崩溃窗口），
				// 补标 remote_expired=true，防止后续 StartHistorySync 重新排队上传已过期远端图。
				if cfg.WebDAVAutoCleanup &&
					cfg.WebDAVRetentionDays > 0 &&
					row.FirstVerifiedAtS != nil &&
					*row.FirstVerifiedAtS > 0 &&
					nowS-*row.FirstVerifiedAtS >= int64(cfg.WebDAVRetentionDays)*86400 {
					markRemoteExpired = true
				}
			} else {
				out.Mismatch++
				if !row.WebDAVAvailable {
					continue
				}
			}

			nextStatus := ReplicaStatusMissingLocal
			switch {
			case row.LocalAvailable && !row.LocalExpired:
				nextStatus = ReplicaStatusAvailable
			case row.StagingAvailable:
				if row.ReplicaStatus == ReplicaStatusSyncFailed {
					nextStatus = ReplicaStatusSyncFailed
				} else {
					nextStatus = ReplicaStatusPendingSync
				}
			case row.LocalExpired || markRemoteExpired:
				nextStatus = ReplicaStatusExpired
			}
			updates := map[string]any{
				"webdav_available": false,
				"replica_status":   nextStatus,
				"version":          row.Version + 1,
			}
			if markRemoteExpired {
				updates["remote_expired"] = true
			}
			wCtx, cancelW := context.WithTimeout(ctx, defaultReplicaDBTimeout)
			txErr := w.sqlStore.WithTx(wCtx, func(tx *gorm.DB) error {
				if w.epoch.Load() != claimEpoch {
					return errSyncWorkerEpochChanged
				}
				res := tx.Model(&storage.GalleryItemRow{}).
					Where("rel_hash = ? AND version = ?", row.RelHash, row.Version).
					Updates(updates)
				return res.Error
			})
			cancelW()
			if errors.Is(txErr, errSyncWorkerEpochChanged) {
				return out, errSyncWorkerEpochChanged
			}
			if txErr != nil {
				out.Errors++
			}
		}

		if len(rows) < defaultHistorySyncBatchLimit {
			break
		}
	}
	return out, nil
}

// populateMissingExtraJSONForUnowned 仅在分批 Omit("extra_json") 扫描遇到 owner_key_id 与 task_id 均为空的罕见行时，
// 按需回填其 extra_json，使常规十万级图库扫描零拉取 LONGTEXT 的同时保持管理员无任务诊断归属兼容。
func populateMissingExtraJSONForUnowned(ctx context.Context, db *gorm.DB, rows []storage.GalleryItemRow) error {
	if db == nil || len(rows) == 0 {
		return nil
	}
	var ambiguousHashes []string
	idxByHash := make(map[string][]int)
	for i := range rows {
		if strings.TrimSpace(rows[i].OwnerKeyID) == "" && strings.TrimSpace(rows[i].TaskID) == "" {
			h := rows[i].RelHash
			if _, exists := idxByHash[h]; !exists {
				ambiguousHashes = append(ambiguousHashes, h)
			}
			idxByHash[h] = append(idxByHash[h], i)
		}
	}
	if len(ambiguousHashes) == 0 {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, defaultReplicaDBTimeout)
	defer cancel()
	var extras []storage.GalleryItemRow
	if err := db.WithContext(qCtx).
		Select("rel_hash", "extra_json").
		Where("rel_hash IN ?", ambiguousHashes).
		Find(&extras).Error; err != nil {
		return err
	}
	for _, er := range extras {
		for _, idx := range idxByHash[er.RelHash] {
			rows[idx].ExtraJSON = er.ExtraJSON
		}
	}
	return nil
}

// hasReliableGalleryOwnership 判断图库条目是否具备本版本可信归属信息（API Key 归属、任务溯源或管理员诊断归属），
// 避免对来源不明或孤立记录执行批量同步或自动远端删除。
func hasReliableGalleryOwnership(row storage.GalleryItemRow) bool {
	if strings.TrimSpace(row.OwnerKeyID) != "" {
		return true
	}
	if strings.TrimSpace(row.TaskID) != "" {
		return true
	}
	raw := strings.TrimSpace(string(row.ExtraJSON))
	if raw == "" || raw == "{}" || raw == "null" {
		return false
	}
	var extra map[string]any
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		return false
	}
	if asString(extra["api_key_id"]) != "" || asString(extra["owner_id"]) != "" {
		return true
	}
	ck := strings.TrimSpace(asString(extra["caller_kind"]))
	return ck == string(CallerAPIKey) || ck == string(CallerAdminDiagnostic)
}

func defaultSyncBatchID() string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("hsync_%d_%s", time.Now().UTC().UnixMilli(), hex.EncodeToString(raw[:]))
}
