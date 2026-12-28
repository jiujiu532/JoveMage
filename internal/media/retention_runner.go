package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const (
	defaultRetentionInterval      = 1 * time.Hour
	defaultRetentionRemoteTimeout = 30 * time.Second
	defaultRetentionBatchSize     = 500
)

// RetentionRunnerConfig 配置 Q4/Q5 三通道独立保留期清理引擎。
type RetentionRunnerConfig struct {
	SQLStore       *storage.SQLStore
	Blobs          BlobStore
	Staging        BlobStore
	ThumbnailsRoot string
	Thumbnails     *ThumbnailCache
	Remote         RemoteStorageClient
	StorageConfig  ImageStorageConfigProvider
	Now            func() time.Time
	Interval       time.Duration
	RemoteTimeout  time.Duration
	// ExternalEpoch 可选外部世代栅栏（例如绑定 MediaSyncWorker.Epoch），维护态/恢复后阻断过时写回。
	ExternalEpoch func() uint64
}

// LocalRetentionReport 汇总单次本地正式原图保留期清理统计。
type LocalRetentionReport struct {
	Scanned            int   `json:"scanned"`
	Removed            int   `json:"removed"`
	FreedBytes         int64 `json:"freed_bytes"`
	ProtectedUnsynced  int   `json:"protected_unsynced"`
	SkippedNoTimestamp int   `json:"skipped_no_timestamp"`
	Errors             int   `json:"errors"`
}

// RemoteRetentionReport 汇总单次 WebDAV 远端原图保留期清理统计。
type RemoteRetentionReport struct {
	Enabled             bool  `json:"enabled"`
	Scanned             int   `json:"scanned"`
	Candidates          int   `json:"candidates"`
	Removed             int   `json:"removed"`
	FreedBytes          int64 `json:"freed_bytes"`
	ProtectedUnowned    int   `json:"protected_unowned"`
	ProtectedMismatch   int   `json:"protected_mismatch"`
	ProtectedInFlight   int   `json:"protected_in_flight"`
	SkippedNoVerifiedAt int   `json:"skipped_no_verified_at"`
	SkippedDisabled     int   `json:"skipped_disabled"`
	Errors              int   `json:"errors"`
}

// RetentionRunReport 汇总三条独立保留通道单次执行结果。
type RetentionRunReport struct {
	RunAt      time.Time              `json:"run_at"`
	Local      LocalRetentionReport   `json:"local"`
	Remote     RemoteRetentionReport  `json:"remote"`
	Thumbnails ThumbnailCleanupResult `json:"thumbnails"`
}

// RetentionRunner 独立调度本地正式原图、WebDAV 远端原图与受保护本地缩略图缓存三条保留期清理通道（Q4/Q5）。
type RetentionRunner struct {
	sqlStore       *storage.SQLStore
	blobs          BlobStore
	staging        BlobStore
	thumbnailsRoot string
	remote         RemoteStorageClient
	storageConfig  ImageStorageConfigProvider
	now            func() time.Time
	interval       time.Duration
	remoteTimeout  time.Duration
	externalEpoch  func() uint64

	epoch  atomic.Uint64
	paused atomic.Bool

	runMu    sync.Mutex
	running  bool
	cancelFn context.CancelFunc
	loopWG   sync.WaitGroup

	inFlightMu   sync.Mutex
	inFlightCond *sync.Cond
	activeRuns   int

	pendingDeletesMu    sync.Mutex
	pendingLocalDeletes map[string]struct{}

	// beforeLocalClaimHook 仅供单元测试在读取候选行后、执行 DB 原子 CAS 抢占前注入并发 StartHistorySync 竞态。
	beforeLocalClaimHook func(rel string)
}

// NewRetentionRunner 构造独立三通道保留期清理引擎。
func NewRetentionRunner(cfg RetentionRunnerConfig) (*RetentionRunner, error) {
	thumbRoot := strings.TrimSpace(cfg.ThumbnailsRoot)
	if thumbRoot == "" && cfg.Thumbnails != nil {
		thumbRoot = strings.TrimSpace(cfg.Thumbnails.Root())
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = defaultRetentionInterval
	}
	remoteTimeout := cfg.RemoteTimeout
	if remoteTimeout <= 0 {
		remoteTimeout = defaultRetentionRemoteTimeout
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	storageCfgFn := cfg.StorageConfig
	if storageCfgFn == nil {
		storageCfgFn = func() config.ImageStorageConfig {
			return config.ParseImageStorageConfig(nil)
		}
	}

	r := &RetentionRunner{
		sqlStore:       cfg.SQLStore,
		blobs:          cfg.Blobs,
		staging:        cfg.Staging,
		thumbnailsRoot: thumbRoot,
		remote:         cfg.Remote,
		storageConfig:  storageCfgFn,
		now:            nowFn,
		interval:            interval,
		remoteTimeout:       remoteTimeout,
		externalEpoch:       cfg.ExternalEpoch,
		pendingLocalDeletes: make(map[string]struct{}),
	}
	r.inFlightCond = sync.NewCond(&r.inFlightMu)
	r.epoch.Store(1)
	return r, nil
}

func (r *RetentionRunner) clockNow() time.Time {
	if r == nil || r.now == nil {
		return time.Now().UTC()
	}
	return r.now().UTC()
}

func (r *RetentionRunner) currentEpochs() (uint64, uint64) {
	ext := uint64(0)
	if r.externalEpoch != nil {
		ext = r.externalEpoch()
	}
	return r.epoch.Load(), ext
}

func (r *RetentionRunner) epochUnchanged(localEp, extEp uint64) bool {
	curLocal, curExt := r.currentEpochs()
	return curLocal == localEp && curExt == extEp
}

// Start 启动定时保留期巡检后台协程；重复调用幂等。
func (r *RetentionRunner) Start(ctx context.Context) {
	if r == nil {
		return
	}
	r.runMu.Lock()
	if r.running {
		r.runMu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	r.cancelFn = cancel
	r.running = true
	r.loopWG.Add(1)
	go r.loop(runCtx)
	r.runMu.Unlock()
}

// Stop 停止定时巡检协程并等待在途清理退出。
func (r *RetentionRunner) Stop(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.runMu.Lock()
	if !r.running {
		r.runMu.Unlock()
		return nil
	}
	cancel := r.cancelFn
	r.running = false
	r.cancelFn = nil
	r.runMu.Unlock()

	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		r.loopWG.Wait()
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

// PauseAndDrain 暂停清理任务、推进世代栅栏并等待全部在途清理结束（供维护态与备份恢复调用）。
func (r *RetentionRunner) PauseAndDrain(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.inFlightMu.Lock()
	r.paused.Store(true)
	r.epoch.Add(1)
	r.inFlightMu.Unlock()

	r.pendingDeletesMu.Lock()
	clear(r.pendingLocalDeletes)
	r.pendingDeletesMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	stopCancel := context.AfterFunc(ctx, func() {
		r.inFlightMu.Lock()
		r.inFlightCond.Broadcast()
		r.inFlightMu.Unlock()
	})
	defer stopCancel()

	r.inFlightMu.Lock()
	for r.activeRuns > 0 && ctx.Err() == nil {
		r.inFlightCond.Wait()
	}
	r.inFlightMu.Unlock()
	return ctx.Err()
}

// Resume 推进新世代并恢复保留期清理运行。
func (r *RetentionRunner) Resume() {
	if r == nil {
		return
	}
	r.epoch.Add(1)
	r.paused.Store(false)
}

func (r *RetentionRunner) beginRun() (uint64, uint64, bool) {
	r.inFlightMu.Lock()
	defer r.inFlightMu.Unlock()
	if r.paused.Load() {
		return 0, 0, false
	}
	r.activeRuns++
	ep, ext := r.currentEpochs()
	return ep, ext, true
}

func (r *RetentionRunner) endRun() {
	r.inFlightMu.Lock()
	r.activeRuns--
	if r.activeRuns <= 0 {
		r.activeRuns = 0
		r.inFlightCond.Broadcast()
	}
	r.inFlightMu.Unlock()
}

func (r *RetentionRunner) loop(ctx context.Context) {
	defer r.loopWG.Done()
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !r.paused.Load() {
				_, _ = r.RunOnce(ctx)
			}
		}
	}
}

// RunOnce 依次执行本地正式原图、WebDAV 远端原图与本地缩略图缓存三条独立保留通道。
func (r *RetentionRunner) RunOnce(ctx context.Context) (RetentionRunReport, error) {
	if r == nil {
		return RetentionRunReport{}, errors.New("media: retention runner is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	report := RetentionRunReport{RunAt: r.clockNow()}
	localRep, localErr := r.RunLocalRetention(ctx)
	report.Local = localRep

	remoteRep, remoteErr := r.RunRemoteRetention(ctx)
	report.Remote = remoteRep

	thumbRep, thumbErr := r.RunThumbnailRetention(ctx)
	report.Thumbnails = thumbRep

	if localErr != nil {
		return report, localErr
	}
	if remoteErr != nil {
		return report, remoteErr
	}
	return report, thumbErr
}

func (r *RetentionRunner) addPendingLocalDelete(rel string) {
	norm, err := NormalizeRelativePath(rel)
	if err != nil || norm == "" {
		return
	}
	r.pendingDeletesMu.Lock()
	if r.pendingLocalDeletes == nil {
		r.pendingLocalDeletes = make(map[string]struct{})
	}
	r.pendingLocalDeletes[norm] = struct{}{}
	r.pendingDeletesMu.Unlock()
}

func (r *RetentionRunner) removePendingLocalDelete(rel string) {
	r.pendingDeletesMu.Lock()
	delete(r.pendingLocalDeletes, rel)
	r.pendingDeletesMu.Unlock()
}

func (r *RetentionRunner) snapshotPendingLocalDeletes() []string {
	r.pendingDeletesMu.Lock()
	defer r.pendingDeletesMu.Unlock()
	if len(r.pendingLocalDeletes) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.pendingLocalDeletes))
	for rel := range r.pendingLocalDeletes {
		out = append(out, rel)
	}
	return out
}

func (r *RetentionRunner) retryPendingLocalDeletes(ctx context.Context, localEp, extEp uint64, report *LocalRetentionReport) {
	pending := r.snapshotPendingLocalDeletes()
	if len(pending) == 0 {
		return
	}
	for _, rel := range pending {
		if ctx.Err() != nil || !r.epochUnchanged(localEp, extEp) {
			return
		}
		qCtx, cancelQ := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var checkRow storage.GalleryItemRow
		qErr := r.sqlStore.DB().WithContext(qCtx).
			Select("local_expired", "storage_mode", "webdav_available", "remote_expired", "size_bytes").
			Where("rel_hash = ?", storage.HashKeySHA256(rel)).
			First(&checkRow).Error
		cancelQ()
		if qErr != nil && !errors.Is(qErr, gorm.ErrRecordNotFound) {
			report.Errors++
			continue
		}
		if qErr == nil {
			if !checkRow.LocalExpired || (checkRow.StorageMode == config.ImageStorageModeBoth && !checkRow.WebDAVAvailable && !checkRow.RemoteExpired) {
				r.removePendingLocalDelete(rel)
				continue
			}
		}
		existed := r.blobs.Exists(rel)
		fileSize := checkRow.SizeBytes
		if info, statErr := r.blobs.Stat(rel); statErr == nil && info != nil {
			fileSize = info.Size()
		}
		if delErr := r.blobs.Delete(rel); delErr != nil && !errors.Is(delErr, ErrNotFound) && !os.IsNotExist(delErr) {
			report.Errors++
			continue
		}
		r.removePendingLocalDelete(rel)
		if existed {
			report.Removed++
			if fileSize > 0 {
				report.FreedBytes += fileSize
			}
		}
	}
}

// RunLocalRetention 按图片原始创建时间（created_at_str）清理超期本地正式原图（Q4）：
//   - local_retention_days <= 0 表示永久保留，0 删除；
//   - 每次开头优先重试上次 DB CAS 已提交 local_expired=true 但删盘失败的内存待续删列表；
//   - 保护 both 模式尚未可靠同步的唯一正式本地副本，及存在未完成 local 补传任务的唯一本地副本；
//   - 私有暂存目录（Staging）独立隔离，绝不参与本通道清理；
//   - 清理后若远端已核验可用，保持 replica_status=synced，绝不改写 first_verified_at_s、归属或计量。
func (r *RetentionRunner) RunLocalRetention(ctx context.Context) (LocalRetentionReport, error) {
	var report LocalRetentionReport
	if r == nil || r.sqlStore == nil || r.blobs == nil {
		return report, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	localEp, extEp, ok := r.beginRun()
	if !ok {
		return report, nil
	}
	defer r.endRun()

	r.retryPendingLocalDeletes(ctx, localEp, extEp, &report)

	cfg := r.storageConfig()
	if cfg.LocalRetentionDays <= 0 {
		return report, nil
	}
	now := r.clockNow()
	retentionDur := time.Duration(cfg.LocalRetentionDays) * 24 * time.Hour

	var lastSeq uint64
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if !r.epochUnchanged(localEp, extEp) {
			return report, nil
		}

		rCtx, cancelRead := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var rows []storage.GalleryItemRow
		qErr := r.sqlStore.DB().WithContext(rCtx).
			Omit("extra_json").
			Where("seq_id > ? AND local_available = ? AND local_expired = ?", lastSeq, true, false).
			Order("seq_id ASC").
			Limit(defaultRetentionBatchSize).
			Find(&rows).Error
		cancelRead()
		if qErr != nil {
			return report, fmt.Errorf("media: local retention query failed: %w", qErr)
		}
		if len(rows) == 0 {
			break
		}

		// 批量检查是否存在未完成 local 来源补传任务，保护正在依赖本地原图补传的唯一副本。
		relHashes := make([]string, 0, len(rows))
		for _, row := range rows {
			lastSeq = row.SeqID
			relHashes = append(relHashes, row.RelHash)
		}
		activeLocalSync := make(map[string]bool)
		jCtx, cancelJobs := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var syncRows []storage.MediaSyncJobRow
		jErr := r.sqlStore.DB().WithContext(jCtx).
			Select("rel_hash").
			Where("rel_hash IN ? AND source_kind = ? AND status <> ?", relHashes, storage.MediaSyncSourceLocal, storage.MediaSyncStatusSucceeded).
			Find(&syncRows).Error
		cancelJobs()
		if jErr != nil {
			// fail-closed：活跃补传任务集合未知时绝不删除任何本地正式原图！
			return report, fmt.Errorf("media: local retention active sync jobs query failed: %w", jErr)
		}
		for _, sr := range syncRows {
			activeLocalSync[sr.RelHash] = true
		}

		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			if !r.epochUnchanged(localEp, extEp) {
				return report, nil
			}
			report.Scanned++

			createdAt, hasTime := parseCreatedAt(row.CreatedAtStr)
			if !hasTime {
				report.SkippedNoTimestamp++
				continue
			}
			expiresAt := createdAt.Add(retentionDur)
			if now.Before(expiresAt) {
				continue
			}

			// Q4 唯一正式本地副本保护：both 模式未同步完成或存在活跃 local 补传任务且远端未核验时绝不删除。
			if !row.WebDAVAvailable && !row.RemoteExpired {
				if row.StorageMode == config.ImageStorageModeBoth || activeLocalSync[row.RelHash] {
					report.ProtectedUnsynced++
					continue
				}
			}

			var fileSize int64 = row.SizeBytes
			if info, statErr := r.blobs.Stat(row.Rel); statErr == nil && info != nil {
				fileSize = info.Size()
			}

			if r.beforeLocalClaimHook != nil {
				r.beforeLocalClaimHook(row.Rel)
			}

			if !r.epochUnchanged(localEp, extEp) {
				return report, nil
			}
			nextStatus := ReplicaStatusExpired
			switch {
			case row.WebDAVAvailable && !row.RemoteExpired:
				nextStatus = ReplicaStatusSynced
			case row.StagingAvailable:
				if row.ReplicaStatus == ReplicaStatusSyncFailed {
					nextStatus = ReplicaStatusSyncFailed
				} else {
					nextStatus = ReplicaStatusPendingSync
				}
			}

			// 先在短事务内通过乐观版本 + 活跃 local 补传任务 NOT EXISTS 原子抢占 DB 状态变更，
			// 校验 RowsAffected == 1 后再删磁盘文件，彻底消除与并发 StartHistorySync 的删盘竞态。
			var claimed bool
			wCtx, cancelWrite := context.WithTimeout(ctx, defaultReplicaDBTimeout)
			txErr := r.sqlStore.WithTx(wCtx, func(tx *gorm.DB) error {
				if !r.epochUnchanged(localEp, extEp) {
					return nil
				}
				res := tx.Model(&storage.GalleryItemRow{}).
					Where(
						"rel_hash = ? AND version = ? AND local_available = ? AND local_expired = ? "+
							"AND (storage_mode <> ? OR webdav_available = ? OR remote_expired = ?) "+
							"AND NOT EXISTS (SELECT 1 FROM "+storage.TableMediaSyncJobs+" WHERE rel_hash = ? AND source_kind = ? AND status <> ?)",
						row.RelHash, row.Version, true, false,
						config.ImageStorageModeBoth, true, true,
						row.RelHash, storage.MediaSyncSourceLocal, storage.MediaSyncStatusSucceeded,
					).
					Updates(map[string]any{
						"local_available": false,
						"local_expired":   true,
						"replica_status":  nextStatus,
						"version":         row.Version + 1,
					})
				if res.Error != nil {
					return res.Error
				}
				claimed = res.RowsAffected == 1
				return nil
			})
			cancelWrite()
			if txErr != nil {
				report.Errors++
				continue
			}
			if !claimed {
				// 并发已发生历史同步入队、版本推进或维护态切换：绝不删盘！
				continue
			}

			if delErr := r.blobs.Delete(row.Rel); delErr != nil && !errors.Is(delErr, ErrNotFound) && !os.IsNotExist(delErr) {
				r.addPendingLocalDelete(row.Rel)
				report.Errors++
				continue
			}
			report.Removed++
			if fileSize > 0 {
				report.FreedBytes += fileSize
			}
		}

		if len(rows) < defaultRetentionBatchSize {
			break
		}
	}
	return report, nil
}

// RunRemoteRetention 严格执行 Q4/Q5 WebDAV 远端原图保留清理：
//   - 仅当 webdav_auto_cleanup == true 且 webdav_retention_days > 0 时启用，默认关闭 0 出站 0 删除；
//   - 严格以 first_verified_at_s（UTC 秒）起算，未满 retention_days 绝不清理，无可靠起点/归属/摘要绝不清理；
//   - 删前必复核对象完整性（VerifyIntegrity），内容不符绝不删除陌生文件；
//   - 删除遇网络失败或结果不明先 Head 复核，绝不将故障当成删除成功；
//   - 确认删除后置 webdav_available=false, remote_expired=true（永不再补传），不改写 first_verified_at_s、归属或本地状态。
func (r *RetentionRunner) RunRemoteRetention(ctx context.Context) (RemoteRetentionReport, error) {
	var report RemoteRetentionReport
	if r == nil || r.sqlStore == nil {
		return report, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	localEp, extEp, ok := r.beginRun()
	if !ok {
		return report, nil
	}
	defer r.endRun()

	cfg := r.storageConfig()
	if !cfg.WebDAVAutoCleanup || cfg.WebDAVRetentionDays <= 0 {
		report.Enabled = false
		return report, nil
	}
	report.Enabled = true
	if r.remote == nil {
		return report, ErrRemoteClientUnavailable
	}

	nowUTC := r.clockNow().UTC()
	retentionDur := time.Duration(cfg.WebDAVRetentionDays) * 24 * time.Hour
	cutoffS := nowUTC.Add(-retentionDur).Unix()

	// 轻量计数统计缺少可靠首次核验起点的远端记录（Q5：无可靠起点绝不进入自动清理）。
	cntCtx, cancelCnt := context.WithTimeout(ctx, defaultReplicaDBTimeout)
	var noVerifiedCnt int64
	cntErr := r.sqlStore.DB().WithContext(cntCtx).
		Model(&storage.GalleryItemRow{}).
		Where("webdav_available = ? AND remote_expired = ? AND (first_verified_at_s IS NULL OR first_verified_at_s <= ?)", true, false, int64(0)).
		Count(&noVerifiedCnt).Error
	cancelCnt()
	if cntErr != nil {
		return report, fmt.Errorf("media: remote retention missing-verified-at count failed: %w", cntErr)
	}
	report.SkippedNoVerifiedAt = int(noVerifiedCnt)

	var lastSeq uint64
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if !r.epochUnchanged(localEp, extEp) {
			return report, nil
		}

		// 下推 first_verified_at_s 范围条件，直接命中复合索引 idx_jm_gallery_remote_retention，避免全表拉取未到期记录，并 Omit("extra_json") 瘦身。
		rCtx, cancelRead := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var rows []storage.GalleryItemRow
		qErr := r.sqlStore.DB().WithContext(rCtx).
			Omit("extra_json").
			Where(
				"seq_id > ? AND webdav_available = ? AND remote_expired = ? AND first_verified_at_s IS NOT NULL AND first_verified_at_s > ? AND first_verified_at_s <= ?",
				lastSeq, true, false, int64(0), cutoffS,
			).
			Order("seq_id ASC").
			Limit(defaultRetentionBatchSize).
			Find(&rows).Error
		cancelRead()
		if qErr != nil {
			return report, fmt.Errorf("media: remote retention query failed: %w", qErr)
		}
		if len(rows) == 0 {
			break
		}
		if err := populateMissingExtraJSONForUnowned(ctx, r.sqlStore.DB(), rows); err != nil {
			return report, fmt.Errorf("media: remote retention ownership extra_json query failed: %w", err)
		}

		relHashes := make([]string, 0, len(rows))
		for _, row := range rows {
			lastSeq = row.SeqID
			relHashes = append(relHashes, row.RelHash)
		}
		inFlightSync := make(map[string]bool)
		jCtx, cancelJobs := context.WithTimeout(ctx, defaultReplicaDBTimeout)
		var activeJobs []storage.MediaSyncJobRow
		jErr := r.sqlStore.DB().WithContext(jCtx).
			Select("rel_hash").
			Where("rel_hash IN ? AND status IN ?", relHashes, []string{
				storage.MediaSyncStatusRunning,
				storage.MediaSyncStatusCleanupStaging,
			}).
			Find(&activeJobs).Error
		cancelJobs()
		if jErr != nil {
			// fail-closed：在途同步任务集合未知时绝不删除任何远端对象！
			return report, fmt.Errorf("media: remote retention active sync jobs query failed: %w", jErr)
		}
		for _, aj := range activeJobs {
			inFlightSync[aj.RelHash] = true
		}

		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			if !r.epochUnchanged(localEp, extEp) {
				return report, nil
			}
			report.Scanned++

			// Q5：无首次核验起点绝不进入自动清理。
			if row.FirstVerifiedAtS == nil || *row.FirstVerifiedAtS <= 0 {
				report.SkippedNoVerifiedAt++
				continue
			}
			verifiedAt := time.Unix(*row.FirstVerifiedAtS, 0).UTC()
			expiresAt := verifiedAt.Add(retentionDur)
			if nowUTC.Before(expiresAt) {
				continue
			}
			report.Candidates++

			// Q4：无可靠归属、无节点绑定或无摘要可核验的记录绝不执行自动远端删除。
			nodeID := strings.TrimSpace(row.WebDAVNodeID)
			if !hasReliableGalleryOwnership(row) || nodeID == "" || row.SizeBytes <= 0 || strings.TrimSpace(row.SHA256) == "" {
				report.ProtectedUnowned++
				continue
			}
			if inFlightSync[row.RelHash] {
				report.ProtectedInFlight++
				continue
			}

			// Q3：严格按条目原绑定节点查询；禁用或不存在节点零出站。
			cfgNode, exists := cfg.NodeByID(nodeID)
			if !exists || !cfgNode.Enabled {
				report.SkippedDisabled++
				continue
			}
			node := RemoteNodeFromConfig(cfgNode)
			objPath := firstNonEmpty(strings.TrimSpace(row.RemoteObjectPath), row.Rel)

			// Q4 删前对象完整性核验：先流式校验长度与 SHA-256，绝不删除内容不符的陌生远端文件！
			vCtx, cancelV := context.WithTimeout(ctx, r.remoteTimeout)
			verRes, verErr := r.remote.VerifyIntegrity(vCtx, node, objPath, row.SizeBytes, row.SHA256)
			cancelV()
			if verErr != nil {
				report.Errors++
				continue
			}

			if verRes.Exists {
				if !verRes.Matched {
					report.ProtectedMismatch++
					continue
				}

				// 执行远端删除；网络失败或结果不明时必须 Head 复核，严禁将网络故障当成删除成功。
				dCtx, cancelD := context.WithTimeout(ctx, r.remoteTimeout)
				_, delErr := r.remote.Delete(dCtx, node, objPath)
				cancelD()
				if delErr != nil {
					hCtx, cancelH := context.WithTimeout(ctx, r.remoteTimeout)
					_, stillExists, headErr := r.remote.Head(hCtx, node, objPath)
					cancelH()
					if headErr != nil || stillExists {
						report.Errors++
						continue
					}
					// Head 明确确认远端对象已不存在（404），可安全落库标记过期。
				}
			}

			if !r.epochUnchanged(localEp, extEp) {
				return report, nil
			}

			nextStatus := ReplicaStatusExpired
			switch {
			case row.LocalAvailable && !row.LocalExpired:
				nextStatus = ReplicaStatusAvailable
			case row.StagingAvailable:
				if row.ReplicaStatus == ReplicaStatusSyncFailed {
					nextStatus = ReplicaStatusSyncFailed
				} else {
					nextStatus = ReplicaStatusPendingSync
				}
			}

			var updated bool
			wCtx, cancelW := context.WithTimeout(ctx, defaultReplicaDBTimeout)
			txErr := r.sqlStore.WithTx(wCtx, func(tx *gorm.DB) error {
				if !r.epochUnchanged(localEp, extEp) {
					return nil
				}
				res := tx.Model(&storage.GalleryItemRow{}).
					Where("rel_hash = ? AND version = ?", row.RelHash, row.Version).
					Updates(map[string]any{
						"webdav_available": false,
						"remote_expired":   true,
						"replica_status":   nextStatus,
						"version":          row.Version + 1,
					})
				if res.Error != nil {
					return res.Error
				}
				updated = res.RowsAffected > 0
				return nil
			})
			cancelW()
			if txErr != nil || !updated {
				if txErr != nil {
					report.Errors++
				}
				continue
			}
			report.Removed++
			if row.SizeBytes > 0 {
				report.FreedBytes += row.SizeBytes
			}
		}

		if len(rows) < defaultRetentionBatchSize {
			break
		}
	}
	return report, nil
}

// RunThumbnailRetention 按缓存文件 mtime 独立清理过期缩略图（Q4），绝不影响原图、暂存区、远端与数据库索引。
func (r *RetentionRunner) RunThumbnailRetention(ctx context.Context) (ThumbnailCleanupResult, error) {
	if r == nil || strings.TrimSpace(r.thumbnailsRoot) == "" {
		return ThumbnailCleanupResult{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, _, ok := r.beginRun()
	if !ok {
		return ThumbnailCleanupResult{}, nil
	}
	defer r.endRun()

	cfg := r.storageConfig()
	if cfg.ThumbnailRetentionDays <= 0 {
		return ThumbnailCleanupResult{}, nil
	}
	return CleanupExpiredThumbnails(ctx, r.thumbnailsRoot, cfg.ThumbnailRetentionDays, r.clockNow())
}
