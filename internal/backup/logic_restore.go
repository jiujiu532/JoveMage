package backup

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const (
	defaultDrainTimeout      = 30 * time.Second
	defaultRestoreSQLTimeout = 5 * time.Minute

	// importedBackupDisabledRecoveryJSON 是所有外部/普通备份导入非空 recovery_json 时的规范化禁用形态，
	// 清除 task_ids、provider_base_url_hash、account_subject_hash、complete 等字段，禁止导入后自动触发上游出站回查。
	importedBackupDisabledRecoveryJSON = `{"v":1,"mode":"local_only","capability":"none","external_disabled":true,"reason_code":"imported_backup_disabled"}`
)

// withRestoreSQLTimeout 派生有界 SQL 恢复事务上下文（默认 5 分钟），
// 尊重调用方已设置的更短 deadline，避免 SQLStore.WithTx 在无 deadline 时回落至 10 秒默认超时截断大库恢复。
func withRestoreSQLTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= defaultRestoreSQLTimeout {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultRestoreSQLTimeout)
}

var restoreInProgress atomic.Bool

// IsRestoreInProgress 报告当前进程是否正有恢复任务处于执行中。
func IsRestoreInProgress() bool {
	return restoreInProgress.Load()
}

// LogicInspectOptions 控制 InspectLogicArchive 的只读预检输入与校验规则。
type LogicInspectOptions struct {
	ArchivePath        string
	ArchiveReader      io.Reader
	Passphrase         string
	Store              *storage.SQLStore
	ExpectedAppVersion string
	Limits             Limits
	StagingBaseDir     string
}

// LogicRestoreHooks 以依赖倒置方式衔接运行时排空、日志与派生统计工作器暂停/恢复、
// 控制台管理作业与请求读模型写入器暂停/恢复、业务配置切换、本地图片对账与内存仓储热重载，避免 internal/backup 与上层业务包循环依赖。
type LogicRestoreHooks struct {
	DrainInFlight            func(ctx context.Context) error
	PauseMediaWorkers        func(ctx context.Context) error
	ResumeMediaWorkers       func(ctx context.Context) error
	PauseAndDrainLogs        func(ctx context.Context) error
	ResumeLogs               func(ctx context.Context) error
	PauseCallStats           func(ctx context.Context) error
	ResumeCallStats          func(ctx context.Context) error
	PauseAndDrainAdminJobs   func(ctx context.Context) error
	ResumeAdminJobs          func(ctx context.Context) error
	PauseAndDrainCallRecords func(ctx context.Context) error
	ResumeCallRecords        func(ctx context.Context) error
	ApplyBusinessSettings    func(ctx context.Context, settings map[string]any) error
	ReconcileLocalBlobs      func(ctx context.Context) (available, missing int, err error)
	ReloadAndVerify          func(ctx context.Context) error
}

// LogicRestoreOptions 控制 RestoreLogicArchive 的全部参数、二次确认绑定及测试故障注入钩子。
type LogicRestoreOptions struct {
	ArchivePath           string
	ArchiveReader         io.Reader
	Passphrase            string
	Store                 *storage.SQLStore
	ConfigStore           *config.Store
	DataDir               string
	BackupDir             string
	ImagesDir             string
	StagingDir            string
	ExpectedAppVersion    string
	ConfirmOverwrite      bool
	ExpectedArchiveSHA256 string
	ExpectedInstanceID    string
	Limits                Limits
	Coordinator           *SnapshotCoordinator
	Hooks                 LogicRestoreHooks
	Now                   time.Time
	DrainTimeout          time.Duration

	// 以下钩子仅供包内/集成故障注入测试确定性触发异常与回滚路径，生产路径恒为 nil。
	TestFailAfterSQLSwitch   func() error
	TestFailAfterFilesSwitch func() error
	TestFailDuringRollback   func() error
}

// LogicRestoreResult 描述一次逻辑恢复完成后的脱敏结果摘要。
type LogicRestoreResult struct {
	BackupID             string           `json:"backup_id"`
	FormatVersion        string           `json:"format_version"`
	CreatedAt            string           `json:"created_at"`
	AppVersion           string           `json:"app_version"`
	Mode                 string           `json:"mode"`
	IncludeImages        bool             `json:"include_images"`
	Encrypted            bool             `json:"encrypted"`
	SourceBackend        string           `json:"source_backend"`
	TargetBackend        string           `json:"target_backend"`
	TargetInstanceID     string           `json:"target_instance_id"`
	WasBlankTarget       bool             `json:"was_blank_target"`
	ArchiveSHA256        string           `json:"archive_sha256"`
	SafetySnapshotID     string           `json:"safety_snapshot_id,omitempty"`
	SafetySnapshotFile   string           `json:"safety_snapshot_file,omitempty"`
	RestoredCounts       map[string]int64 `json:"restored_counts"`
	LocalImagesAvailable int              `json:"local_images_available"`
	LocalImagesMissing   int              `json:"local_images_missing"`
}

type localRestoreStateMarker struct {
	RestoreID          string `json:"restore_id"`
	State              string `json:"state"`
	ArchiveSHA256      string `json:"archive_sha256,omitempty"`
	SafetySnapshotPath string `json:"safety_snapshot_path,omitempty"`
	ErrorMessage       string `json:"error_message,omitempty"`
	StartedAtMs        int64  `json:"started_at_ms"`
	UpdatedAtMs        int64  `json:"updated_at_ms"`
}

type stagedImageEntry struct {
	rel        string
	stagedPath string
	size       int64
	sha256     string
}

type stagedLogicArchive struct {
	stageRoot        string
	preview          LogicRestorePreview
	businessSettings map[string]any
	tableFiles       map[string]string // tableKey -> staged NDJSON path
	imageFiles       []stagedImageEntry
	stagingFiles     []stagedImageEntry
}

// InspectLogicArchive 在隔离的私有暂存区执行完整解密（若加密）、格式/版本校验、
// 逐条目 SHA-256 校验、业务配置白名单与 NDJSON 语法核验，并结合目标实例计算预检摘要与风险提示；
// 全程只读，绝不改写目标数据库、配置文件或图库文件。
func InspectLogicArchive(ctx context.Context, opts LogicInspectOptions) (*LogicRestorePreview, error) {
	staged, err := stageAndValidateLogicArchive(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(staged.stageRoot)
	}()
	preview := staged.preview
	return &preview, nil
}

// RestoreLogicArchive 执行 Q1–Q5 完整的空白导入或原地覆盖恢复流程：
//  1. 进程内全局单飞互斥；
//  2. 隔离暂存区全量预检（失败零变更）；
//  3. 非空目标强制核对二次确认与归档摘要/目标实例绑定；
//  4. 切入维护模式并双侧持久化恢复状态；
//  5. 排空在途生图与异步日志队列（超时安全中止不改写目标）；
//  6. 非空目标创建并预检核验恢复前安全快照（失败安全中止不改写目标）；
//  7. 单事务原子切换业务表并单调合并 Q5 jm_dedup_facts 防重事实与跨快照任务对账；
//  8. 应用白名单业务配置并按需原子写入 full 模式原图（绝不删除备份外原图）；
//  9. 本地图片对账、日志恢复与内存态重载核验；
//  10. 任一提交后环节失败自动回滚；回滚成功解除维护返回原错，回滚失败锁定维护态并双侧落盘 rollback_failed。
func RestoreLogicArchive(ctx context.Context, opts LogicRestoreOptions) (LogicRestoreResult, error) {
	if err := checkCtx(ctx); err != nil {
		return LogicRestoreResult{}, err
	}
	if opts.Store == nil || opts.Store.DB() == nil {
		return LogicRestoreResult{}, errors.New("backup: sql store is required")
	}
	if !restoreInProgress.CompareAndSwap(false, true) {
		return LogicRestoreResult{}, ErrRestoreInProgress
	}
	defer restoreInProgress.Store(false)

	limits := opts.Limits.Normalize()
	expectedAppVer := strings.TrimSpace(opts.ExpectedAppVersion)
	if expectedAppVer == "" && opts.ConfigStore != nil {
		expectedAppVer = strings.TrimSpace(opts.ConfigStore.Version())
	}

	stagingBase := strings.TrimSpace(opts.DataDir)
	if stagingBase == "" {
		stagingBase = strings.TrimSpace(opts.BackupDir)
	}

	// 第 1 步：隔离暂存区完整预检（任何错误在进入维护前直接返回，零目标副作用）。
	staged, err := stageAndValidateLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        opts.ArchivePath,
		ArchiveReader:      opts.ArchiveReader,
		Passphrase:         opts.Passphrase,
		Store:              opts.Store,
		ExpectedAppVersion: expectedAppVer,
		Limits:             limits,
		StagingBaseDir:     stagingBase,
	})
	if err != nil {
		return LogicRestoreResult{}, err
	}
	defer func() {
		_ = os.RemoveAll(staged.stageRoot)
	}()

	preview := staged.preview

	// 第 2 步：二次确认与摘要/目标实例绑定校验。
	if !preview.TargetIsBlank {
		if !opts.ConfirmOverwrite ||
			!strings.EqualFold(strings.TrimSpace(opts.ExpectedArchiveSHA256), preview.ArchiveSHA256) ||
			strings.TrimSpace(opts.ExpectedInstanceID) != preview.TargetInstanceID {
			return LogicRestoreResult{}, ErrConfirmationMismatch
		}
	} else {
		if expSHA := strings.TrimSpace(opts.ExpectedArchiveSHA256); expSHA != "" && !strings.EqualFold(expSHA, preview.ArchiveSHA256) {
			return LogicRestoreResult{}, ErrConfirmationMismatch
		}
		if expInst := strings.TrimSpace(opts.ExpectedInstanceID); expInst != "" && expInst != preview.TargetInstanceID {
			return LogicRestoreResult{}, ErrConfirmationMismatch
		}
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	startedAtMs := now.UnixMilli()
	restoreID := fmt.Sprintf("restore-%d-%d", now.Unix(), backupTmpSeq.Add(1))

	// 在进入维护态或改写恢复标记前，先读取已有恢复状态与维护态：
	// 若目标先前已处于 rollback_failed / 未完成恢复 / 维护锁定态，则在本次恢复彻底通过第 10 步前
	// 严禁清除恢复标记或解除维护锁定，亦不得基于已知半成品状态创建“回滚并解锁”的安全快照。
	prevRow, prevRowErr := opts.Store.ReadRestoreState(ctx)
	prevDBState := ""
	if prevRowErr == nil {
		prevDBState = strings.ToLower(strings.TrimSpace(prevRow.State))
	} else {
		prevDBState = storage.RestoreStateRollbackFailed
	}
	localMarker, markerCorrupt, markerErr := readLocalRestoreMarker(opts.DataDir)
	prevLocalState := ""
	if markerCorrupt || markerErr != nil {
		prevLocalState = storage.RestoreStateRollbackFailed
	} else if localMarker != nil {
		prevLocalState = strings.ToLower(strings.TrimSpace(localMarker.State))
	}
	wasPreviouslyLocked := (prevDBState != "" && prevDBState != storage.RestoreStateIdle) ||
		(prevLocalState != "" && prevLocalState != storage.RestoreStateIdle)
	wasAlreadyInMaintenance := opts.Store.IsMaintenance()
	prevMaintReason := opts.Store.MaintenanceReason()
	preserveLockOnFailure := wasPreviouslyLocked || wasAlreadyInMaintenance

	effectivePrevState := pickMoreSevereRestoreState(prevLocalState, prevDBState)
	prevLockedRow := buildPreservedLockedRow(prevRow, localMarker, effectivePrevState, startedAtMs)
	trackedSafetySnapshotPath := strings.TrimSpace(prevLockedRow.SafetySnapshotPath)

	// 第 3 步：切入维护模式并在 DB + 本地标记文件双侧持久化 maintenance 状态。
	opts.Store.SetMaintenance(true, "restore_in_progress")
	maintRow := storage.RestoreStateRow{
		RestoreID:          restoreID,
		State:              storage.RestoreStateMaintenance,
		ArchiveSHA256:      preview.ArchiveSHA256,
		SafetySnapshotPath: trackedSafetySnapshotPath,
		StartedAtMs:        startedAtMs,
		UpdatedAtMs:        startedAtMs,
	}
	if err := persistRestoreState(ctx, opts.DataDir, opts.Store, maintRow); err != nil {
		if preserveLockOnFailure {
			if wasPreviouslyLocked {
				cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = persistRestoreStateBestEffort(cleanCtx, opts.DataDir, opts.Store, prevLockedRow)
				cancel()
			}
			opts.Store.SetMaintenance(true, restoreLockReason(prevMaintReason, effectivePrevState))
		} else {
			opts.Store.SetMaintenance(false, "")
		}
		return LogicRestoreResult{}, fmt.Errorf("backup: failed to persist maintenance state: %w", err)
	}

	logsPaused := false
	logsResumed := false
	callStatsPaused := false
	callStatsResumed := false
	mediaWorkersPaused := false
	mediaWorkersResumed := false
	adminJobsPaused := false
	adminJobsResumed := false
	callRecordsPaused := false
	callRecordsResumed := false

	abortBeforeSwitch := func(cause error) (LogicRestoreResult, error) {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if preserveLockOnFailure {
			if wasPreviouslyLocked {
				_ = persistRestoreStateBestEffort(cleanCtx, opts.DataDir, opts.Store, prevLockedRow)
			}
			opts.Store.SetMaintenance(true, restoreLockReason(prevMaintReason, effectivePrevState))
			return LogicRestoreResult{}, cause
		}
		if clearErr := clearRestoreState(cleanCtx, opts.DataDir, opts.Store); clearErr != nil {
			failedRow := storage.RestoreStateRow{
				RestoreID:          restoreID,
				State:              storage.RestoreStateRollbackFailed,
				ArchiveSHA256:      preview.ArchiveSHA256,
				SafetySnapshotPath: trackedSafetySnapshotPath,
				ErrorMessage:       storage.JSONText(sanitizeRestoreErrMsg(clearErr)),
				StartedAtMs:        startedAtMs,
				UpdatedAtMs:        time.Now().UTC().UnixMilli(),
			}
			_ = persistRestoreStateBestEffort(cleanCtx, opts.DataDir, opts.Store, failedRow)
			opts.Store.SetMaintenance(true, "restore_rollback_failed")
			return LogicRestoreResult{}, fmt.Errorf("%w: original=%w; clear_restore_state=%w", ErrRollbackFailed, cause, clearErr)
		}
		opts.Store.SetMaintenance(false, "")
		if logsPaused && !logsResumed && opts.Hooks.ResumeLogs != nil {
			_ = opts.Hooks.ResumeLogs(cleanCtx)
			logsResumed = true
		}
		if callStatsPaused && !callStatsResumed && opts.Hooks.ResumeCallStats != nil {
			_ = opts.Hooks.ResumeCallStats(cleanCtx)
			callStatsResumed = true
		}
		if mediaWorkersPaused && !mediaWorkersResumed && opts.Hooks.ResumeMediaWorkers != nil {
			_ = opts.Hooks.ResumeMediaWorkers(cleanCtx)
			mediaWorkersResumed = true
		}
		if callRecordsPaused && !callRecordsResumed && opts.Hooks.ResumeCallRecords != nil {
			_ = opts.Hooks.ResumeCallRecords(cleanCtx)
			callRecordsResumed = true
		}
		if adminJobsPaused && !adminJobsResumed && opts.Hooks.ResumeAdminJobs != nil {
			_ = opts.Hooks.ResumeAdminJobs(cleanCtx)
			adminJobsResumed = true
		}
		return LogicRestoreResult{}, cause
	}

	// 第 4 步：排空在途生图任务与管理作业、暂停派生调用统计与 WebDAV 补传/保留期工作器并排空 Q6 异步日志与控制台请求记录写入队列。
	drainTimeout := opts.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = defaultDrainTimeout
	}
	drainCtx, cancelDrain := context.WithTimeout(ctx, drainTimeout)
	if opts.Hooks.DrainInFlight != nil {
		if drainErr := opts.Hooks.DrainInFlight(drainCtx); drainErr != nil {
			cancelDrain()
			return abortBeforeSwitch(fmt.Errorf("%w: in-flight task drain failed: %v", ErrDrainTimeout, drainErr))
		}
	}
	if opts.Hooks.PauseAndDrainAdminJobs != nil {
		// 先置标记：若 PauseAndDrainAdminJobs 内部排空超时返回错误，abortBeforeSwitch（非锁定态且清锁成功）可可靠恢复管理作业执行器。
		adminJobsPaused = true
		if adminErr := opts.Hooks.PauseAndDrainAdminJobs(drainCtx); adminErr != nil {
			cancelDrain()
			return abortBeforeSwitch(fmt.Errorf("%w: admin jobs drain failed: %v", ErrDrainTimeout, adminErr))
		}
	}
	if opts.Hooks.PauseCallStats != nil {
		// 先置标记：若 PauseCallStats 内部排空超时返回错误，abortBeforeSwitch（非锁定态且清锁成功）可可靠恢复统计工作器。
		callStatsPaused = true
		if statsErr := opts.Hooks.PauseCallStats(drainCtx); statsErr != nil {
			cancelDrain()
			return abortBeforeSwitch(fmt.Errorf("%w: call stats drain failed: %v", ErrDrainTimeout, statsErr))
		}
	}
	if opts.Hooks.PauseMediaWorkers != nil {
		// 先置标记：若 PauseMediaWorkers 内部排空超时返回错误，abortBeforeSwitch（非锁定态）可可靠恢复工作器。
		mediaWorkersPaused = true
		if mediaErr := opts.Hooks.PauseMediaWorkers(drainCtx); mediaErr != nil {
			cancelDrain()
			return abortBeforeSwitch(fmt.Errorf("%w: media sync/retention drain failed: %v", ErrDrainTimeout, mediaErr))
		}
	}
	if opts.Hooks.PauseAndDrainLogs != nil {
		// 先置标记：若 PauseAndDrainLogs 内部排空超时返回错误，abortBeforeSwitch（非锁定态且清锁成功）可可靠恢复日志写入。
		logsPaused = true
		if logErr := opts.Hooks.PauseAndDrainLogs(drainCtx); logErr != nil {
			cancelDrain()
			return abortBeforeSwitch(fmt.Errorf("%w: async log drain failed: %v", ErrDrainTimeout, logErr))
		}
	}
	if opts.Hooks.PauseAndDrainCallRecords != nil {
		// 先置标记：若 PauseAndDrainCallRecords 内部排空超时返回错误，abortBeforeSwitch（非锁定态且清锁成功）可可靠恢复请求记录写入。
		callRecordsPaused = true
		if recErr := opts.Hooks.PauseAndDrainCallRecords(drainCtx); recErr != nil {
			cancelDrain()
			return abortBeforeSwitch(fmt.Errorf("%w: call records drain failed: %v", ErrDrainTimeout, recErr))
		}
	}
	cancelDrain()

	// 第 5 步：非空且未处于先前失败锁定态的目标在执行任何覆盖前自动生成并预检核验安全快照
	// （不含原图，因备份外原图永不删除）；若目标先前已锁定，则跳过快照避免把损坏半成品当作可解锁基线。
	var (
		safetySummary             LogicBackupSummary
		createdSafetySnapshotPath string
		prevBlankSettings         map[string]any
		preSwitchDedupFacts       []storage.DedupFactRow
	)
	if !wasPreviouslyLocked {
		if !preview.TargetIsBlank {
			if strings.TrimSpace(opts.BackupDir) == "" {
				return abortBeforeSwitch(fmt.Errorf("%w: backup_dir is required for overwrite restore", ErrSafetySnapshotFailed))
			}
			snapAppVer := expectedAppVer
			if snapAppVer == "" {
				snapAppVer = preview.Manifest.AppVersion
			}
			snapSum, snapErr := CreateLogicBackup(ctx, LogicCreateOptions{
				Store:            opts.Store,
				ConfigStore:      opts.ConfigStore,
				BackupDir:        opts.BackupDir,
				ImagesDir:        opts.ImagesDir,
				StagingDir:       opts.StagingDir,
				AppVersion:       snapAppVer,
				IncludeImages:    false,
				IsSafetySnapshot: true,
				Now:              now,
				Limits:           limits,
				Coordinator:      opts.Coordinator,
			})
			if snapErr != nil {
				return abortBeforeSwitch(fmt.Errorf("%w: %v", ErrSafetySnapshotFailed, snapErr))
			}
			candPath := filepath.Join(opts.BackupDir, snapSum.FileName)
			if _, verifyErr := InspectLogicArchive(ctx, LogicInspectOptions{
				ArchivePath:        candPath,
				Store:              opts.Store,
				ExpectedAppVersion: snapAppVer,
				Limits:             limits,
				StagingBaseDir:     stagingBase,
			}); verifyErr != nil {
				_ = os.Remove(candPath)
				return abortBeforeSwitch(fmt.Errorf("%w: preflight verification failed: %v", ErrSafetySnapshotFailed, verifyErr))
			}
			safetySummary = snapSum
			createdSafetySnapshotPath = candPath
			trackedSafetySnapshotPath = candPath
		} else {
			if opts.ConfigStore != nil {
				prevBlankSettings = extractBusinessSettings(opts.ConfigStore)
			}
			// 即使目标可见业务表为空，也先快照已有 jm_dedup_facts，确保失败回滚绝不清除 Q5 防重事实。
			var snapErr error
			preSwitchDedupFacts, snapErr = snapshotTargetDedupFacts(ctx, opts.Store)
			if snapErr != nil {
				return abortBeforeSwitch(fmt.Errorf("backup: failed to snapshot existing dedup_facts: %w", snapErr))
			}
		}
	}

	// 第 6 步：持久化 restoring 阶段与安全快照路径。
	restoringRow := storage.RestoreStateRow{
		RestoreID:          restoreID,
		State:              storage.RestoreStateRestoring,
		ArchiveSHA256:      preview.ArchiveSHA256,
		SafetySnapshotPath: trackedSafetySnapshotPath,
		StartedAtMs:        startedAtMs,
		UpdatedAtMs:        time.Now().UTC().UnixMilli(),
	}
	if err := persistRestoreState(ctx, opts.DataDir, opts.Store, restoringRow); err != nil {
		return abortBeforeSwitch(fmt.Errorf("backup: failed to persist restoring state: %w", err))
	}

	// 记录 full 模式下被覆写的同名旧图备份路径与本次新落盘的文件路径，以便失败时精准回滚；
	// 备份范围之外的目标既有原图始终不被触碰。
	overwrittenImages := map[string]string{} // destPath -> savedBackupPath
	createdFiles := make([]string, 0)
	sqlSwitched := false

	resolvedStagingDir := strings.TrimSpace(opts.StagingDir)
	if resolvedStagingDir == "" && strings.TrimSpace(opts.DataDir) != "" {
		resolvedStagingDir = filepath.Join(opts.DataDir, "image_staging")
	}

	applySettingsFn := func(c context.Context, settings map[string]any) error {
		if opts.Hooks.ApplyBusinessSettings != nil {
			return opts.Hooks.ApplyBusinessSettings(c, cloneAnyMap(settings))
		}
		if opts.ConfigStore != nil {
			return ApplyBusinessSettingsToConfigFile(c, opts.ConfigStore, settings)
		}
		return nil
	}

	reconcileBlobsFn := func(c context.Context) (int, int, error) {
		if opts.Hooks.ReconcileLocalBlobs != nil {
			return opts.Hooks.ReconcileLocalBlobs(c)
		}
		if strings.TrimSpace(opts.ImagesDir) != "" || resolvedStagingDir != "" {
			return reconcileLocalBlobsFallback(c, opts.Store, opts.ImagesDir, resolvedStagingDir)
		}
		return 0, 0, nil
	}

	// rollbackAfterSwitch 在第 7/8/9 步任一环节失败时自动回滚并核验，
	// 回滚失败或实例原本已处于未完成锁定态则保持维护锁定并双侧落盘 rollback_failed。
	rollbackAfterSwitch := func(origErr error) (LogicRestoreResult, error) {
		rbBase := context.Background()
		if ctx != nil {
			rbBase = context.WithoutCancel(ctx)
		}
		rbCtx, cancelRB := context.WithTimeout(rbBase, defaultRestoreSQLTimeout)
		defer cancelRB()

		// 若日志、请求记录、派生统计、媒体工作器或管理作业已恢复，回滚写库前再次暂停排空，防旧批次串写。
		if logsResumed && opts.Hooks.PauseAndDrainLogs != nil {
			_ = opts.Hooks.PauseAndDrainLogs(rbCtx)
			logsPaused = true
			logsResumed = false
		}
		if callRecordsResumed && opts.Hooks.PauseAndDrainCallRecords != nil {
			_ = opts.Hooks.PauseAndDrainCallRecords(rbCtx)
			callRecordsPaused = true
			callRecordsResumed = false
		}
		if callStatsResumed && opts.Hooks.PauseCallStats != nil {
			_ = opts.Hooks.PauseCallStats(rbCtx)
			callStatsPaused = true
			callStatsResumed = false
		}
		if mediaWorkersResumed && opts.Hooks.PauseMediaWorkers != nil {
			_ = opts.Hooks.PauseMediaWorkers(rbCtx)
			mediaWorkersPaused = true
			mediaWorkersResumed = false
		}
		if adminJobsResumed && opts.Hooks.PauseAndDrainAdminJobs != nil {
			_ = opts.Hooks.PauseAndDrainAdminJobs(rbCtx)
			adminJobsPaused = true
			adminJobsResumed = false
		}

		// 若目标先前已处于未完成恢复/rollback_failed 锁定态，绝不回滚回已知损坏状态并解锁；
		// 直接落盘 rollback_failed 并保持维护锁定，等待管理员使用完整有效备份彻底恢复。
		if wasPreviouslyLocked {
			failedRow := storage.RestoreStateRow{
				RestoreID:          restoreID,
				State:              storage.RestoreStateRollbackFailed,
				ArchiveSHA256:      preview.ArchiveSHA256,
				SafetySnapshotPath: trackedSafetySnapshotPath,
				ErrorMessage:       storage.JSONText(sanitizeRestoreErrMsg(origErr)),
				StartedAtMs:        startedAtMs,
				UpdatedAtMs:        time.Now().UTC().UnixMilli(),
			}
			_ = persistRestoreStateBestEffort(rbCtx, opts.DataDir, opts.Store, failedRow)
			opts.Store.SetMaintenance(true, "restore_rollback_failed")
			return LogicRestoreResult{}, fmt.Errorf("%w: original=%v; instance remained locked from prior incomplete restore", ErrRollbackFailed, origErr)
		}

		var rbErr error
		// C-4：先彻底移除本次失败恢复新写入的 image_staging/<rel> 与 images/<rel> 文件（及空父子目录，不删根目录），
		// 再还原被覆写的同名旧原图，确保后续 reconcileBlobsFn 绝不会留下孤儿暂存文件或复活原库已过期/缺失记录。
		cleanupCreatedRestoreFiles(createdFiles, opts.ImagesDir, resolvedStagingDir)

		copyBuf := make([]byte, streamCopyBufSize)
		for destPath, prevCopyPath := range overwrittenImages {
			if cpErr := atomicCopyFile(rbCtx, prevCopyPath, destPath, 0o644, copyBuf); cpErr != nil && rbErr == nil {
				rbErr = fmt.Errorf("rollback overwritten image %q: %w", filepath.Base(destPath), cpErr)
			}
		}

		if rbErr == nil && opts.TestFailDuringRollback != nil {
			rbErr = opts.TestFailDuringRollback()
		}

		if rbErr == nil && sqlSwitched {
			if createdSafetySnapshotPath != "" {
				safetyStaged, stageErr := stageAndValidateLogicArchive(rbCtx, LogicInspectOptions{
					ArchivePath:        createdSafetySnapshotPath,
					Store:              opts.Store,
					ExpectedAppVersion: expectedAppVer,
					Limits:             limits,
					StagingBaseDir:     stagingBase,
				})
				if stageErr != nil {
					rbErr = fmt.Errorf("stage safety snapshot: %w", stageErr)
				} else {
					defer func() { _ = os.RemoveAll(safetyStaged.stageRoot) }()
					// 仅此处同实例本次失败回滚内部安全快照的私有路径允许保留原 recovery_json 与 recovery_next_at_s。
					if _, sqlErr := applyStagedSQLSwitchInternal(rbCtx, opts.Store, safetyStaged, limits.MaxEntryBytes, true); sqlErr != nil {
						rbErr = fmt.Errorf("rollback sql switch: %w", sqlErr)
					} else if cfgErr := applySettingsFn(rbCtx, safetyStaged.businessSettings); cfgErr != nil {
						rbErr = fmt.Errorf("rollback business settings: %w", cfgErr)
					}
				}
			} else {
				// 空白目标在 SQL 切换后失败：清空可见业务表、保留切换前既有 jm_dedup_facts，并还原空白配置。
				if clrErr := rollbackBlankTargetTables(rbCtx, opts.Store, preSwitchDedupFacts); clrErr != nil {
					rbErr = fmt.Errorf("rollback blank target db: %w", clrErr)
				} else if prevBlankSettings != nil {
					if cfgErr := applySettingsFn(rbCtx, prevBlankSettings); cfgErr != nil {
						rbErr = fmt.Errorf("rollback blank target settings: %w", cfgErr)
					}
				}
			}
		}

		if rbErr == nil {
			if _, _, recErr := reconcileBlobsFn(rbCtx); recErr != nil {
				rbErr = fmt.Errorf("rollback reconcile blobs: %w", recErr)
			}
		}
		if rbErr == nil && opts.Hooks.ReloadAndVerify != nil {
			if verErr := opts.Hooks.ReloadAndVerify(rbCtx); verErr != nil {
				rbErr = fmt.Errorf("rollback reload verify: %w", verErr)
			}
		}

		if rbErr != nil {
			failedRow := storage.RestoreStateRow{
				RestoreID:          restoreID,
				State:              storage.RestoreStateRollbackFailed,
				ArchiveSHA256:      preview.ArchiveSHA256,
				SafetySnapshotPath: trackedSafetySnapshotPath,
				ErrorMessage:       storage.JSONText(sanitizeRestoreErrMsg(rbErr)),
				StartedAtMs:        startedAtMs,
				UpdatedAtMs:        time.Now().UTC().UnixMilli(),
			}
			// 双侧尽力落盘，即使数据库不可写也保证本地标记文件落盘以便重启阻断。
			_ = persistRestoreStateBestEffort(rbCtx, opts.DataDir, opts.Store, failedRow)
			opts.Store.SetMaintenance(true, "restore_rollback_failed")
			return LogicRestoreResult{}, fmt.Errorf("%w: original=%v; rollback=%v", ErrRollbackFailed, origErr, rbErr)
		}

		// 自动回滚核验通过：若恢复前本就处于维护锁定态则维持锁定且不恢复后台日志与媒体工作器；
		// 否则先清除双侧恢复标记，仅在清除成功后才解除维护态并恢复日志与媒体工作器。
		if preserveLockOnFailure {
			opts.Store.SetMaintenance(true, restoreLockReason(prevMaintReason, effectivePrevState))
			return LogicRestoreResult{}, origErr
		}
		if clearErr := clearRestoreState(rbCtx, opts.DataDir, opts.Store); clearErr != nil {
			failedRow := storage.RestoreStateRow{
				RestoreID:          restoreID,
				State:              storage.RestoreStateRollbackFailed,
				ArchiveSHA256:      preview.ArchiveSHA256,
				SafetySnapshotPath: trackedSafetySnapshotPath,
				ErrorMessage:       storage.JSONText(sanitizeRestoreErrMsg(clearErr)),
				StartedAtMs:        startedAtMs,
				UpdatedAtMs:        time.Now().UTC().UnixMilli(),
			}
			_ = persistRestoreStateBestEffort(rbCtx, opts.DataDir, opts.Store, failedRow)
			opts.Store.SetMaintenance(true, "restore_rollback_failed")
			return LogicRestoreResult{}, fmt.Errorf("%w: original=%w; clear_restore_state=%w", ErrRollbackFailed, origErr, clearErr)
		}
		opts.Store.SetMaintenance(false, "")
		if logsPaused && !logsResumed && opts.Hooks.ResumeLogs != nil {
			_ = opts.Hooks.ResumeLogs(rbCtx)
			logsResumed = true
		}
		if callStatsPaused && !callStatsResumed && opts.Hooks.ResumeCallStats != nil {
			_ = opts.Hooks.ResumeCallStats(rbCtx)
			callStatsResumed = true
		}
		if mediaWorkersPaused && !mediaWorkersResumed && opts.Hooks.ResumeMediaWorkers != nil {
			_ = opts.Hooks.ResumeMediaWorkers(rbCtx)
			mediaWorkersResumed = true
		}
		if callRecordsPaused && !callRecordsResumed && opts.Hooks.ResumeCallRecords != nil {
			_ = opts.Hooks.ResumeCallRecords(rbCtx)
			callRecordsResumed = true
		}
		if adminJobsPaused && !adminJobsResumed && opts.Hooks.ResumeAdminJobs != nil {
			_ = opts.Hooks.ResumeAdminJobs(rbCtx)
			adminJobsResumed = true
		}
		return LogicRestoreResult{}, origErr
	}

	// 第 7 步：单事务原子切换业务表 + Q5 jm_dedup_facts 单调合并与跨快照任务对账。
	// 所有外部/普通备份导入一律传入 isInternalSafetyRollback=false（严禁信任归档内任何标志），强制禁用外部上游回查。
	restoredCounts, err := applyStagedSQLSwitch(ctx, opts.Store, staged, limits.MaxEntryBytes)
	if err != nil {
		return rollbackAfterSwitch(fmt.Errorf("backup: sql switch failed: %w", err))
	}
	sqlSwitched = true

	if opts.TestFailAfterSQLSwitch != nil {
		if injectErr := opts.TestFailAfterSQLSwitch(); injectErr != nil {
			return rollbackAfterSwitch(injectErr)
		}
	}

	// 第 8 步：应用白名单业务配置并按需原子还原 full 模式原图（绝不删除备份外原图）。
	if err := applySettingsFn(ctx, staged.businessSettings); err != nil {
		return rollbackAfterSwitch(fmt.Errorf("backup: apply business settings failed: %w", err))
	}

	if preview.Manifest.IncludeImages && len(staged.imageFiles) > 0 {
		if strings.TrimSpace(opts.ImagesDir) == "" {
			return rollbackAfterSwitch(errors.New("backup: images_dir is required to restore full backup with images"))
		}
		if err := restoreStagedFilesToDir(ctx, staged.imageFiles, staged.stageRoot, "prev_images", opts.ImagesDir, 0o644, overwrittenImages, &createdFiles); err != nil {
			return rollbackAfterSwitch(fmt.Errorf("backup: restore images failed: %w", err))
		}
	}
	if preview.Manifest.IncludeImages && len(staged.stagingFiles) > 0 {
		if resolvedStagingDir == "" {
			return rollbackAfterSwitch(errors.New("backup: staging_dir is required to restore full backup with pending staging originals"))
		}
		if err := restoreStagedFilesToDir(ctx, staged.stagingFiles, staged.stageRoot, "prev_staging", resolvedStagingDir, backupFilePerm, overwrittenImages, &createdFiles); err != nil {
			return rollbackAfterSwitch(fmt.Errorf("backup: restore staging images failed: %w", err))
		}
	}

	if opts.TestFailAfterFilesSwitch != nil {
		if injectErr := opts.TestFailAfterFilesSwitch(); injectErr != nil {
			return rollbackAfterSwitch(injectErr)
		}
	}

	// 第 9 步：持久化 verifying 阶段，执行本地图片对账、日志恢复与运行时全量重载核验。
	verifyingRow := storage.RestoreStateRow{
		RestoreID:          restoreID,
		State:              storage.RestoreStateVerifying,
		ArchiveSHA256:      preview.ArchiveSHA256,
		SafetySnapshotPath: trackedSafetySnapshotPath,
		StartedAtMs:        startedAtMs,
		UpdatedAtMs:        time.Now().UTC().UnixMilli(),
	}
	if err := persistRestoreState(ctx, opts.DataDir, opts.Store, verifyingRow); err != nil {
		return rollbackAfterSwitch(fmt.Errorf("backup: failed to persist verifying state: %w", err))
	}

	availImgs, missingImgs, err := reconcileBlobsFn(ctx)
	if err != nil {
		return rollbackAfterSwitch(fmt.Errorf("backup: reconcile local blobs failed: %w", err))
	}
	if logsPaused && !logsResumed && opts.Hooks.ResumeLogs != nil {
		if err := opts.Hooks.ResumeLogs(ctx); err != nil {
			return rollbackAfterSwitch(fmt.Errorf("backup: resume logs failed: %w", err))
		}
		logsResumed = true
	}
	if opts.Hooks.ReloadAndVerify != nil {
		if err := opts.Hooks.ReloadAndVerify(ctx); err != nil {
			return rollbackAfterSwitch(fmt.Errorf("backup: post-restore reload verification failed: %w", err))
		}
	}

	// 第 10 步：核验全部通过，落盘 idle、移除本地标记并解除维护模式，再依次恢复派生统计、后台媒体工作器、请求记录写入器与管理作业执行器。
	if err := clearRestoreState(ctx, opts.DataDir, opts.Store); err != nil {
		return rollbackAfterSwitch(fmt.Errorf("backup: failed to finalize idle restore state: %w", err))
	}
	opts.Store.SetMaintenance(false, "")
	if callStatsPaused && !callStatsResumed && opts.Hooks.ResumeCallStats != nil {
		_ = opts.Hooks.ResumeCallStats(ctx)
		callStatsResumed = true
	}
	if mediaWorkersPaused && !mediaWorkersResumed && opts.Hooks.ResumeMediaWorkers != nil {
		_ = opts.Hooks.ResumeMediaWorkers(ctx)
		mediaWorkersResumed = true
	}
	if callRecordsPaused && !callRecordsResumed && opts.Hooks.ResumeCallRecords != nil {
		_ = opts.Hooks.ResumeCallRecords(ctx)
		callRecordsResumed = true
	}
	if adminJobsPaused && !adminJobsResumed && opts.Hooks.ResumeAdminJobs != nil {
		_ = opts.Hooks.ResumeAdminJobs(ctx)
		adminJobsResumed = true
	}

	return LogicRestoreResult{
		BackupID:             preview.Manifest.BackupID,
		FormatVersion:        preview.Manifest.FormatVersion,
		CreatedAt:            preview.Manifest.CreatedAt,
		AppVersion:           preview.Manifest.AppVersion,
		Mode:                 preview.Manifest.Mode,
		IncludeImages:        preview.Manifest.IncludeImages,
		Encrypted:            preview.Encrypted,
		SourceBackend:        preview.Manifest.SourceBackend,
		TargetBackend:        opts.Store.BackendName(),
		TargetInstanceID:     preview.TargetInstanceID,
		WasBlankTarget:       preview.TargetIsBlank,
		ArchiveSHA256:        preview.ArchiveSHA256,
		SafetySnapshotID:     safetySummary.ID,
		SafetySnapshotFile:   safetySummary.FileName,
		RestoredCounts:       restoredCounts,
		LocalImagesAvailable: availImgs,
		LocalImagesMissing:   missingImgs,
	}, nil
}

func readLocalRestoreMarker(dataDir string) (marker *localRestoreStateMarker, corrupt bool, err error) {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return nil, false, nil
	}
	markerPath := filepath.Join(dir, RestoreStateFileName)
	raw, readErr := os.ReadFile(markerPath)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, true, readErr
	}
	var parsed localRestoreStateMarker
	if uErr := jsonio.Unmarshal(raw, &parsed); uErr != nil {
		return nil, true, nil
	}
	return &parsed, false, nil
}

func buildPreservedLockedRow(
	prevRow storage.RestoreStateRow,
	localMarker *localRestoreStateMarker,
	effectiveState string,
	nowMs int64,
) storage.RestoreStateRow {
	row := prevRow
	if effectiveState != "" && effectiveState != storage.RestoreStateIdle {
		row.State = effectiveState
	}
	if localMarker != nil {
		if strings.TrimSpace(row.RestoreID) == "" {
			row.RestoreID = localMarker.RestoreID
		}
		if strings.TrimSpace(row.ArchiveSHA256) == "" {
			row.ArchiveSHA256 = localMarker.ArchiveSHA256
		}
		if strings.TrimSpace(row.SafetySnapshotPath) == "" {
			row.SafetySnapshotPath = localMarker.SafetySnapshotPath
		}
		if strings.TrimSpace(string(row.ErrorMessage)) == "" {
			row.ErrorMessage = storage.JSONText(localMarker.ErrorMessage)
		}
		if row.StartedAtMs <= 0 {
			row.StartedAtMs = localMarker.StartedAtMs
		}
		if row.UpdatedAtMs <= 0 {
			row.UpdatedAtMs = localMarker.UpdatedAtMs
		}
	}
	if row.UpdatedAtMs <= 0 {
		row.UpdatedAtMs = nowMs
	}
	return row
}

func restoreLockReason(prevMaintReason, effectiveState string) string {
	if r := strings.TrimSpace(prevMaintReason); r != "" {
		return r
	}
	if effectiveState == storage.RestoreStateRollbackFailed {
		return "restore_rollback_failed"
	}
	if effectiveState != "" && effectiveState != storage.RestoreStateIdle {
		return "pending_restore_" + effectiveState
	}
	return "restore_in_progress"
}

// CheckPendingRestoreOnStartup 在服务启动时核查本地标记文件与数据库 jm_restore_state：
// 若任一侧存在非 idle 恢复状态（maintenance / restoring / verifying / rollback_failed 或损坏标记），
// 立即锁定 SQLStore 维护态，确保绝不向外部开放半成品数据。
func CheckPendingRestoreOnStartup(
	ctx context.Context,
	dataDir string,
	store *storage.SQLStore,
) (blocked bool, state string, reason string, err error) {
	var (
		fileState string
		dbState   string
	)

	if marker, corrupt, readErr := readLocalRestoreMarker(dataDir); readErr != nil {
		return true, storage.RestoreStateRollbackFailed, "restore_state_marker_unreadable", readErr
	} else if corrupt {
		fileState = storage.RestoreStateRollbackFailed
	} else if marker != nil {
		if st := strings.ToLower(strings.TrimSpace(marker.State)); st != "" && st != storage.RestoreStateIdle {
			fileState = st
		}
	}

	if store != nil && store.DB() != nil {
		row, readErr := store.ReadRestoreState(ctx)
		if readErr != nil {
			return true, storage.RestoreStateRollbackFailed, "restore_state_db_unreadable", readErr
		}
		if st := strings.ToLower(strings.TrimSpace(row.State)); st != "" && st != storage.RestoreStateIdle {
			dbState = st
		}
	}

	effective := pickMoreSevereRestoreState(fileState, dbState)
	if effective == "" || effective == storage.RestoreStateIdle {
		return false, storage.RestoreStateIdle, "", nil
	}

	reason = "pending_restore_" + effective
	if store != nil {
		store.SetMaintenance(true, reason)
	}
	return true, effective, reason, nil
}

func pickMoreSevereRestoreState(a, b string) string {
	rank := func(s string) int {
		switch s {
		case storage.RestoreStateRollbackFailed:
			return 4
		case storage.RestoreStateRestoring:
			return 3
		case storage.RestoreStateVerifying:
			return 2
		case storage.RestoreStateMaintenance:
			return 1
		default:
			return 0
		}
	}
	if rank(a) >= rank(b) {
		return a
	}
	return b
}

// ApplyBusinessSettingsToConfigFile 将白名单业务配置原子应用到 config.json 并触发 ConfigStore 重载，
// 严格保留目标实例的 instance_id、install_state、admin_password_hash、auth-key、storage 与监听配置。
func ApplyBusinessSettingsToConfigFile(ctx context.Context, cfgStore *config.Store, settings map[string]any) error {
	if cfgStore == nil {
		return nil
	}
	if err := validateBusinessSettingsMap(settings); err != nil {
		return err
	}
	path := strings.TrimSpace(cfgStore.Path())
	if path == "" {
		// 纯内存 Store 退回走 config.Store.Update 应用白名单设置。
		patch := config.FilterSettingsPatch(settings)
		if len(patch) == 0 {
			return nil
		}
		_, err := cfgStore.Update(ctx, config.SettingsUpdateRequest{Patch: patch}, "backup_restore")
		return err
	}

	var prevMtimeNs int64
	if info, statErr := os.Stat(path); statErr == nil {
		prevMtimeNs = info.ModTime().UnixNano()
	}

	// 读取当前完整配置，仅替换白名单业务键，完整保留实例私有键。
	currentRaw := cfgStore.Raw()
	if diskRaw, err := os.ReadFile(path); err == nil {
		var parsed map[string]any
		if uErr := jsonio.Unmarshal(diskRaw, &parsed); uErr == nil && parsed != nil {
			currentRaw = parsed
		}
	}
	nextRaw := cloneAnyMap(currentRaw)
	if nextRaw == nil {
		nextRaw = map[string]any{}
	}

	allowed := allowedBusinessSettingsKeys()
	for k := range allowed {
		delete(nextRaw, k)
	}
	// 清除旧版 legacy basic 聚合段，防止覆盖回退后 T2 的 basic 字段重新被提升生效。
	delete(nextRaw, "basic")
	delete(nextRaw, "backup_state")

	for k, v := range settings {
		if _, ok := allowed[k]; !ok {
			continue
		}
		if _, forbidden := forbiddenBusinessSettingKeys[k]; forbidden {
			continue
		}
		nextRaw[k] = v
	}

	if err := jsonio.WriteJSON(ctx, path, nextRaw, jsonio.WithBackup(), jsonio.WithPerm(config.ConfigFilePerm)); err != nil {
		return fmt.Errorf("backup: failed to persist restored business settings: %w", err)
	}

	// 确保磁盘 mtime 严格前进，避免低精度文件系统在同一毫秒内写盘导致 ConfigStore reload 跳过。
	if info, statErr := os.Stat(path); statErr == nil && info.ModTime().UnixNano() <= prevMtimeNs {
		bumped := time.Unix(0, prevMtimeNs).Add(2 * time.Millisecond)
		_ = os.Chtimes(path, bumped, bumped)
	}
	// 触发 ConfigStore 刷新内存快照。
	_ = cfgStore.Public()
	return nil
}

// stageAndValidateLogicArchive 在隔离私有暂存目录内完成归档读取、流式解密、
// manifest 校验、全量条目 SHA-256 核验、业务配置白名单与 11 张表 NDJSON 语法核验。
func stageAndValidateLogicArchive(ctx context.Context, opts LogicInspectOptions) (*stagedLogicArchive, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	limits := opts.Limits.Normalize()

	baseDir := strings.TrimSpace(opts.StagingBaseDir)
	if baseDir != "" {
		_ = os.MkdirAll(baseDir, 0o755)
	}
	stageRoot, err := os.MkdirTemp(baseDir, ".jovemage-logic-inspect-*")
	if err != nil {
		return nil, errors.New("backup: failed to create inspect staging directory")
	}
	_ = os.Chmod(stageRoot, privateStageDirPerm)
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(stageRoot)
		}
	}()

	copyBuf := make([]byte, streamCopyBufSize)
	var (
		archivePath   string
		archiveSHA256 string
	)

	if strings.TrimSpace(opts.ArchivePath) != "" {
		archivePath = strings.TrimSpace(opts.ArchivePath)
		info, statErr := os.Stat(archivePath)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return nil, errors.New("backup: archive file not found")
			}
			return nil, errors.New("backup: failed to stat archive file")
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: archive path is not a regular file", ErrArchiveSecurity)
		}
		_, shaHex, hErr := hashFileStream(archivePath, copyBuf)
		if hErr != nil {
			return nil, errors.New("backup: failed to hash archive file")
		}
		archiveSHA256 = shaHex
	} else if opts.ArchiveReader != nil {
		uploadPath := filepath.Join(stageRoot, "uploaded.archive")
		maxArchiveBytes := maxDecryptedArchiveBytes(limits)
		dst, openErr := os.OpenFile(uploadPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, backupFilePerm)
		if openErr != nil {
			return nil, errors.New("backup: failed to stage archive stream")
		}
		h := sha256.New()
		written, cpErr := io.CopyBuffer(io.MultiWriter(dst, h), io.LimitReader(opts.ArchiveReader, maxArchiveBytes+1), copyBuf)
		closeErr := dst.Close()
		if cpErr != nil || closeErr != nil {
			return nil, errors.New("backup: failed to read archive stream")
		}
		if written > maxArchiveBytes {
			return nil, fmt.Errorf("%w: archive stream exceeds maximum allowed size", ErrArchiveSecurity)
		}
		archivePath = uploadPath
		archiveSHA256 = hex.EncodeToString(h.Sum(nil))
	} else {
		return nil, errors.New("backup: archive_path or archive_reader is required")
	}

	encrypted, headErr := isAgeEncryptedFile(archivePath)
	if headErr != nil {
		return nil, errors.New("backup: failed to inspect archive header")
	}

	zipPath := archivePath
	if encrypted {
		decryptedPath := filepath.Join(stageRoot, "decrypted.zip")
		if _, decErr := decryptAgeToTempZip(ctx, archivePath, decryptedPath, opts.Passphrase, maxDecryptedArchiveBytes(limits), copyBuf); decErr != nil {
			return nil, decErr
		}
		zipPath = decryptedPath
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid zip archive", ErrIntegrityCheck)
	}
	defer zr.Close()

	if len(zr.File) > limits.MaxArchiveEntries {
		return nil, fmt.Errorf("%w: too many archive entries", ErrArchiveSecurity)
	}

	zipFiles := make(map[string]*zip.File, len(zr.File))
	for _, zf := range zr.File {
		safeName, pathErr := validateSafeArchiveEntryPath(zf.Name)
		if pathErr != nil {
			return nil, pathErr
		}
		if zf.FileInfo().IsDir() || zf.Mode()&os.ModeSymlink != 0 || !zf.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: non-regular entry in archive", ErrArchiveSecurity)
		}
		if _, dup := zipFiles[safeName]; dup {
			return nil, fmt.Errorf("%w: duplicate entry in archive", ErrArchiveSecurity)
		}
		zipFiles[safeName] = zf
	}

	manifestZF, hasManifest := zipFiles[ManifestFileName]
	if !hasManifest {
		return nil, fmt.Errorf("%w: missing manifest.json", ErrIncompatibleFormat)
	}
	manifestRaw, err := readBoundedZIPEntry(manifestZF, effectiveManifestLimit(limits))
	if err != nil {
		return nil, err
	}
	var manifest LogicManifest
	if err := jsonio.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fmt.Errorf("%w: invalid manifest.json", ErrIncompatibleFormat)
	}

	// 格式版本、应用版本、数据库结构版本与内容模式严格门禁。
	if manifest.FormatVersion != LogicFormatVersion {
		return nil, fmt.Errorf("%w: unsupported format version %q", ErrIncompatibleFormat, manifest.FormatVersion)
	}
	if expApp := strings.TrimSpace(opts.ExpectedAppVersion); expApp != "" && strings.TrimSpace(manifest.AppVersion) != expApp {
		return nil, fmt.Errorf("%w: app version mismatch (archive=%q, target=%q)", ErrIncompatibleFormat, manifest.AppVersion, expApp)
	}
	if manifest.SchemaVersion < storage.P3SchemaVersion || manifest.SchemaVersion > storage.CurrentSchemaVersion {
		return nil, fmt.Errorf("%w: unsupported schema version %d", ErrIncompatibleFormat, manifest.SchemaVersion)
	}
	switch manifest.Mode {
	case LogicModeDataOnly:
		if manifest.IncludeImages {
			return nil, fmt.Errorf("%w: data_only manifest cannot have include_images=true", ErrIntegrityCheck)
		}
	case LogicModeFull:
		if !manifest.IncludeImages {
			return nil, fmt.Errorf("%w: full manifest must have include_images=true", ErrIntegrityCheck)
		}
	default:
		return nil, fmt.Errorf("%w: unknown backup mode %q", ErrIntegrityCheck, manifest.Mode)
	}

	// 核对 manifest.Files 条目安全性与归档双向一致。
	expectedEntries := make(map[string]ManifestEntry, len(manifest.Files))
	for _, item := range manifest.Files {
		safeName, pathErr := validateSafeArchiveEntryPath(item.Name)
		if pathErr != nil {
			return nil, pathErr
		}
		if !isAllowedLogicArchivePath(safeName, manifest.IncludeImages) {
			return nil, fmt.Errorf("%w: disallowed archive entry path %q", ErrIntegrityCheck, safeName)
		}
		if _, dup := expectedEntries[safeName]; dup {
			return nil, fmt.Errorf("%w: duplicate entry in manifest", ErrIntegrityCheck)
		}
		if item.Size < 0 || item.Size > limits.MaxEntryBytes {
			return nil, fmt.Errorf("%w: entry size out of bounds", ErrArchiveSecurity)
		}
		if !isLowerOrUpperHex64(item.SHA256) {
			return nil, fmt.Errorf("%w: invalid sha256 in manifest", ErrIntegrityCheck)
		}
		expectedEntries[safeName] = item
	}

	// 必需条目检查：业务设置 + 全部业务表 NDJSON 必须完整登记（仅 schema < 3 的 v2 归档豁免 media_sync_jobs，v3/v4 缺失一律拒绝）。
	if _, ok := expectedEntries[logicBusinessSettingsEntry]; !ok {
		return nil, fmt.Errorf("%w: missing %s in manifest", ErrIntegrityCheck, logicBusinessSettingsEntry)
	}
	for _, tableKey := range logicTableOrder {
		if tableKey == "media_sync_jobs" && manifest.SchemaVersion < storage.P4SchemaVersion {
			continue
		}
		entryName := "tables/" + tableKey + ".ndjson"
		if _, ok := expectedEntries[entryName]; !ok {
			return nil, fmt.Errorf("%w: missing %s in manifest", ErrIntegrityCheck, entryName)
		}
	}

	for name := range zipFiles {
		if name == ManifestFileName {
			continue
		}
		if _, ok := expectedEntries[name]; !ok {
			return nil, fmt.Errorf("%w: unregistered extra entry %q in archive", ErrIntegrityCheck, name)
		}
	}
	for name := range expectedEntries {
		if _, ok := zipFiles[name]; !ok {
			return nil, fmt.Errorf("%w: manifest entry %q missing from archive", ErrIntegrityCheck, name)
		}
	}

	// 逐条目流式解压至私有暂存区，严格校验长度、SHA-256、白名单配置与 NDJSON 语法/行数。
	extractRoot := filepath.Join(stageRoot, "extracted")
	sortedNames := make([]string, 0, len(expectedEntries))
	for name := range expectedEntries {
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	var (
		totalExtracted   int64
		extractedImgCnt  int64
		extractedImgByte int64
		businessSettings map[string]any
		tableFiles       = make(map[string]string, len(logicTableOrder))
		imageFiles       []stagedImageEntry
		stagingFiles     []stagedImageEntry
	)

	for _, name := range sortedNames {
		if err := checkCtx(ctx); err != nil {
			return nil, err
		}
		expected := expectedEntries[name]
		zf := zipFiles[name]
		dstPath := filepath.Join(extractRoot, filepath.FromSlash(name))

		entrySize, actualSHA, exErr := extractZIPEntryPrivate(zf, dstPath, limits.MaxEntryBytes, copyBuf)
		if exErr != nil {
			return nil, exErr
		}
		totalExtracted += entrySize
		if totalExtracted > limits.MaxTotalBytes {
			return nil, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		if entrySize != expected.Size {
			return nil, fmt.Errorf("%w: size mismatch for %q", ErrIntegrityCheck, name)
		}
		if !strings.EqualFold(actualSHA, expected.SHA256) {
			return nil, fmt.Errorf("%w: sha256 mismatch for %q", ErrIntegrityCheck, name)
		}

		switch {
		case name == logicBusinessSettingsEntry:
			raw, rErr := os.ReadFile(dstPath)
			if rErr != nil {
				return nil, fmt.Errorf("%w: failed to read staged business_settings", ErrIntegrityCheck)
			}
			var parsed any
			if uErr := jsonio.Unmarshal(raw, &parsed); uErr != nil {
				return nil, fmt.Errorf("%w: invalid business_settings json syntax", ErrIntegrityCheck)
			}
			m, ok := parsed.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%w: business_settings must be a json object", ErrIntegrityCheck)
			}
			if vErr := validateBusinessSettingsMap(m); vErr != nil {
				return nil, vErr
			}
			businessSettings = m

		case strings.HasPrefix(name, "tables/") && strings.HasSuffix(name, ".ndjson"):
			tableKey := strings.TrimSuffix(strings.TrimPrefix(name, "tables/"), ".ndjson")
			rowCount, vErr := validateStagedTableNDJSON(ctx, tableKey, dstPath, limits.MaxEntryBytes)
			if vErr != nil {
				return nil, vErr
			}
			if declared, ok := manifest.DomainCounts[tableKey]; ok && declared != rowCount {
				return nil, fmt.Errorf("%w: row count mismatch for table %q (manifest=%d, actual=%d)", ErrIntegrityCheck, tableKey, declared, rowCount)
			}
			tableFiles[tableKey] = dstPath

		case strings.HasPrefix(name, "images/"):
			// 读回校验原图文件落盘完整性。
			rbSize, rbSHA, rbErr := hashFileStream(dstPath, copyBuf)
			if rbErr != nil || rbSize != expected.Size || !strings.EqualFold(rbSHA, expected.SHA256) {
				return nil, fmt.Errorf("%w: staged image read-back check failed for %q", ErrIntegrityCheck, name)
			}
			rel := strings.TrimPrefix(name, "images/")
			imageFiles = append(imageFiles, stagedImageEntry{
				rel:        rel,
				stagedPath: dstPath,
				size:       entrySize,
				sha256:     actualSHA,
			})
			extractedImgCnt++
			extractedImgByte += entrySize

		case strings.HasPrefix(name, "staging/"):
			// 读回校验唯一待补传暂存原图落盘完整性。
			rbSize, rbSHA, rbErr := hashFileStream(dstPath, copyBuf)
			if rbErr != nil || rbSize != expected.Size || !strings.EqualFold(rbSHA, expected.SHA256) {
				return nil, fmt.Errorf("%w: staged pending image read-back check failed for %q", ErrIntegrityCheck, name)
			}
			rel := strings.TrimPrefix(name, "staging/")
			stagingFiles = append(stagingFiles, stagedImageEntry{
				rel:        rel,
				stagedPath: dstPath,
				size:       entrySize,
				sha256:     actualSHA,
			})
			extractedImgCnt++
			extractedImgByte += entrySize
		}
	}

	if manifest.IncludeImages {
		if manifest.ImageCount != extractedImgCnt || manifest.ImageBytes != extractedImgByte {
			return nil, fmt.Errorf("%w: manifest image summary mismatch", ErrIntegrityCheck)
		}
	}

	// 显式立即关闭 zip reader，避免 Windows 下后续操作锁住解密后的临时 ZIP。
	_ = zr.Close()

	// 查询目标实例状态，生成完整的恢复预检摘要与风险提示。
	var (
		targetInstanceID string
		targetIsBlank    = true
		targetCounts     = map[string]int64{}
		targetBackend    string
	)
	if opts.Store != nil && opts.Store.DB() != nil {
		targetInstanceID = opts.Store.InstanceID()
		targetBackend = opts.Store.BackendName()
		counts, blank, qErr := queryTargetBlankAndCounts(ctx, opts.Store)
		if qErr != nil {
			return nil, fmt.Errorf("backup: failed to inspect target database state: %w", qErr)
		}
		targetCounts = counts
		targetIsBlank = blank
	}

	warnings := buildRestoreWarnings(manifest, encrypted, targetIsBlank)
	impactSummary := map[string]any{
		"target_is_blank": targetIsBlank,
		"target_backend":  targetBackend,
		"source_backend":  manifest.SourceBackend,
		"mode":            manifest.Mode,
		"include_images":  manifest.IncludeImages,
		"image_count":     manifest.ImageCount,
		"image_bytes":     manifest.ImageBytes,
		"archive_counts":  cloneInt64Map(manifest.DomainCounts),
		"target_counts":   targetCounts,
	}

	preview := LogicRestorePreview{
		ArchiveSHA256:    archiveSHA256,
		TargetInstanceID: targetInstanceID,
		TargetIsBlank:    targetIsBlank,
		Encrypted:        encrypted,
		Manifest:         manifest,
		Warnings:         warnings,
		ImpactSummary:    impactSummary,
	}

	cleanupOnErr = false
	return &stagedLogicArchive{
		stageRoot:        stageRoot,
		preview:          preview,
		businessSettings: businessSettings,
		tableFiles:       tableFiles,
		imageFiles:       imageFiles,
		stagingFiles:     stagingFiles,
	}, nil
}

func buildRestoreWarnings(manifest LogicManifest, encrypted, targetIsBlank bool) []string {
	warnings := make([]string, 0, 4)
	if !targetIsBlank {
		warnings = append(warnings,
			"目标实例包含已有业务数据：覆盖恢复会将账号、密钥、代理设置、任务历史、图库索引、日志与可见用量统计完整回退至备份时间点，备份时的旧应用密钥与渠道配置将重新生效。",
			"系统将在覆盖前自动创建并核验恢复前安全快照；备份之后已发生的上游提交、结算与待核验事实将独立保留于防重账本，不会并入可见统计，也不会删除备份范围之外的本地原图。",
		)
	}
	if manifest.Mode == LogicModeDataOnly && manifest.DomainCounts["gallery_items"] > 0 {
		warnings = append(warnings,
			"当前归档为仅业务数据模式（不含本地原图）：若目标实例缺少对应原图文件，图库索引与归属会保留并标记为不可用，补齐原图或同步副本核验后即可恢复读取。",
		)
	}
	if !encrypted {
		warnings = append(warnings,
			"当前归档未启用密码加密，包含上游账号凭据与业务配置，请注意妥善保管并避免暴露在公共目录。",
		)
	}
	return warnings
}

func queryTargetBlankAndCounts(ctx context.Context, store *storage.SQLStore) (map[string]int64, bool, error) {
	tables := []struct {
		key   string
		model any
	}{
		{"accounts", &storage.AccountRow{}},
		{"account_groups", &storage.AccountGroupRow{}},
		{"auth_keys", &storage.AuthKeyRow{}},
		{"system_policies", &storage.SystemPolicyRow{}},
		{"image_tasks", &storage.ImageTaskRow{}},
		{"channel_usage", &storage.ChannelUsageRow{}},
		{"gallery_items", &storage.GalleryItemRow{}},
		{"gallery_tags", &storage.GalleryTagRow{}},
		{"media_sync_jobs", &storage.MediaSyncJobRow{}},
		{"call_logs", &storage.CallLogRow{}},
	}
	counts := make(map[string]int64, len(tables))
	var total int64
	db := store.DB().WithContext(ctx)
	for _, t := range tables {
		var c int64
		if err := db.Model(t.model).Count(&c).Error; err != nil {
			return nil, false, err
		}
		counts[t.key] = c
		total += c
	}
	return counts, total == 0, nil
}

func extractZIPEntryPrivate(zf *zip.File, stagePath string, maxBytes int64, copyBuf []byte) (int64, string, error) {
	if maxBytes >= 0 && zf.UncompressedSize64 > uint64(maxBytes) {
		return 0, "", fmt.Errorf("%w: archive entry exceeds maximum allowed size", ErrArchiveSecurity)
	}
	rc, err := zf.Open()
	if err != nil {
		return 0, "", fmt.Errorf("%w: cannot open archive entry", ErrIntegrityCheck)
	}
	defer rc.Close()

	if err := os.MkdirAll(filepath.Dir(stagePath), privateStageDirPerm); err != nil {
		return 0, "", errors.New("backup: failed to create staged parent directory")
	}
	dst, err := os.OpenFile(stagePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, backupFilePerm)
	if err != nil {
		return 0, "", errors.New("backup: failed to create staged file")
	}

	h := sha256.New()
	written, copyErr := io.CopyBuffer(io.MultiWriter(dst, h), io.LimitReader(rc, maxBytes+1), copyBuf)
	syncErr := error(nil)
	if copyErr == nil {
		syncErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(stagePath)
		return 0, "", fmt.Errorf("%w: failed to decompress archive entry", ErrIntegrityCheck)
	}
	if syncErr != nil || closeErr != nil {
		_ = os.Remove(stagePath)
		return 0, "", errors.New("backup: failed to write staged file")
	}
	if written > maxBytes {
		_ = os.Remove(stagePath)
		return 0, "", fmt.Errorf("%w: archive entry uncompressed size exceeds limit", ErrArchiveSecurity)
	}
	return written, hex.EncodeToString(h.Sum(nil)), nil
}

// validateStagedTableNDJSON 逐行流式验证 NDJSON 语法与结构合法性，并返回精确行数。
func validateStagedTableNDJSON(ctx context.Context, tableKey, path string, maxLineBytes int64) (int64, error) {
	var count int64
	err := streamNDJSONLines(ctx, path, maxLineBytes, func(line []byte) error {
		var uErr error
		switch tableKey {
		case "domain_meta":
			var r storage.DomainMetaRow
			uErr = json.Unmarshal(line, &r)
		case "system_policies":
			var r storage.SystemPolicyRow
			uErr = json.Unmarshal(line, &r)
		case "account_groups":
			var r storage.AccountGroupRow
			uErr = json.Unmarshal(line, &r)
		case "accounts":
			var r storage.AccountRow
			uErr = json.Unmarshal(line, &r)
		case "auth_keys":
			var r storage.AuthKeyRow
			uErr = json.Unmarshal(line, &r)
		case "image_tasks":
			var r storage.ImageTaskRow
			uErr = json.Unmarshal(line, &r)
		case "dedup_facts":
			var r storage.DedupFactRow
			uErr = json.Unmarshal(line, &r)
		case "channel_usage":
			var r storage.ChannelUsageRow
			uErr = json.Unmarshal(line, &r)
		case "gallery_items":
			var r storage.GalleryItemRow
			uErr = json.Unmarshal(line, &r)
		case "gallery_tags":
			var r storage.GalleryTagRow
			uErr = json.Unmarshal(line, &r)
		case "media_sync_jobs":
			var r storage.MediaSyncJobRow
			uErr = json.Unmarshal(line, &r)
		case "call_logs":
			var r storage.CallLogRow
			uErr = json.Unmarshal(line, &r)
		default:
			return fmt.Errorf("%w: unknown table %q", ErrIntegrityCheck, tableKey)
		}
		if uErr != nil {
			return fmt.Errorf("%w: invalid ndjson row in table %q", ErrIntegrityCheck, tableKey)
		}
		count++
		return nil
	})
	return count, err
}

// streamNDJSONLines 使用 bufio.Reader 无固定 64KiB 行长限制地流式读取 NDJSON 行（受 maxLineBytes 约束）。
func streamNDJSONLines(ctx context.Context, path string, maxLineBytes int64, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: cannot open staged table file", ErrIntegrityCheck)
	}
	defer f.Close()

	if maxLineBytes <= 0 {
		maxLineBytes = DefaultMaxEntryBytes
	}
	br := bufio.NewReaderSize(f, streamCopyBufSize)
	for {
		if err := checkCtx(ctx); err != nil {
			return err
		}
		line, readErr := readBoundedLine(br, maxLineBytes)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			if err := fn([]byte(trimmed)); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

func readBoundedLine(br *bufio.Reader, maxBytes int64) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		if int64(len(out))+int64(len(frag)) > maxBytes+1 {
			return nil, fmt.Errorf("%w: ndjson line exceeds maximum allowed size", ErrArchiveSecurity)
		}
		out = append(out, frag...)
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return out, io.EOF
		}
		return nil, fmt.Errorf("%w: failed reading ndjson line", ErrIntegrityCheck)
	}
}

// applyStagedSQLSwitch 在单个有界原子事务内执行 Q4 可见表覆盖与 Q5 jm_dedup_facts 单调合并及任务对账：
//   - 永不触碰 jovemage_install_meta 与 jm_restore_state；
//   - 所有带 SeqID 的表强制清零 SeqID，由目标库重新分配自增序列；
//   - 对包含布尔零值敏感字段的表使用显式列 map 批量插入，免疫 GORM default:true 零值覆盖；
//   - 目标实例备份后发生的真实提交、结算与待核验事实单调保留，不被较旧备份降级；
//   - 若还原的 submitting/result_saved 任务在权威防重账本中已标记 settled/succeeded 或 pending_verification，
//     立即在写库前推进其可见任务状态，避免恢复后重复出站或重复计费；
//   - 非内部安全快照回滚（isInternalSafetyRollback=false）时，强制清零 jm_image_tasks.recovery_next_at_s
//     并将非空 recovery_json 规范化为禁用外部回查的最小结构，防止导入备份激活上游出站查询。
// applyStagedSQLSwitch 是普通/外部备份导入的默认 SQL 切换入口（固定 isInternalSafetyRollback=false，禁用外部上游回查）。
func applyStagedSQLSwitch(ctx context.Context, store *storage.SQLStore, staged *stagedLogicArchive, maxLineBytes int64) (map[string]int64, error) {
	return applyStagedSQLSwitchInternal(ctx, store, staged, maxLineBytes, false)
}

func applyStagedSQLSwitchInternal(ctx context.Context, store *storage.SQLStore, staged *stagedLogicArchive, maxLineBytes int64, isInternalSafetyRollback bool) (map[string]int64, error) {
	if maxLineBytes <= 0 {
		maxLineBytes = DefaultMaxEntryBytes
	}
	sqlCtx, cancelSQL := withRestoreSQLTimeout(ctx)
	defer cancelSQL()

	restoredCounts := make(map[string]int64, len(logicTableOrder))

	err := store.WithTx(sqlCtx, func(tx *gorm.DB) error {
		// 1. 构建单调防重合并器：先载入目标现有 jm_dedup_facts，再收割目标 jm_image_tasks 中的有效事实。
		merger := newDedupFactMerger()
		if err := loadTargetDedupFactsTx(sqlCtx, tx, merger); err != nil {
			return err
		}
		if err := harvestTargetImageTasksToMergerTx(sqlCtx, tx, merger); err != nil {
			return err
		}

		// 2. 将备份中的 dedup_facts.ndjson 单调并入 merger（目标备份后事实优先级始终高于较旧备份）。
		var backupDedupCount int64
		if err := streamNDJSONLines(sqlCtx, staged.tableFiles["dedup_facts"], maxLineBytes, func(line []byte) error {
			var row storage.DedupFactRow
			if err := json.Unmarshal(line, &row); err != nil {
				return fmt.Errorf("%w: invalid dedup_facts row", ErrIntegrityCheck)
			}
			row.SeqID = 0
			row.ScopeHash = normalizeOptionalScopeHash(row.ScopeHash)
			merger.merge(row, false)
			backupDedupCount++
			return nil
		}); err != nil {
			return err
		}
		restoredCounts["dedup_facts"] = backupDedupCount

		// 3. 在替换源日志前于同一事务内使派生调用统计失效（清空 jm_call_stats 并原子推进 generation/revision），
		// 同时推进 jm_restore_state.console_generation 隔离恢复前的控制台旁表历史（不触碰 12 张备份业务表），
		// 彻底阻断恢复或回滚后旧代统计与旧控制台记录混入新实例状态。
		nowMs := time.Now().UTC().UnixMilli()
		if _, err := store.InvalidateCallStatsTx(tx, nowMs); err != nil {
			return fmt.Errorf("invalidate call stats: %w", err)
		}
		if _, err := store.BumpConsoleGenerationTx(tx, nowMs); err != nil {
			return fmt.Errorf("bump console generation: %w", err)
		}

		// 4. 清空全部 12 张业务表（严禁触碰 jovemage_install_meta 与 jm_restore_state）。
		clearTables := []string{
			storage.TableMediaSyncJobs,
			storage.TableGalleryTags,
			storage.TableGalleryItems,
			storage.TableCallLogs,
			storage.TableChannelUsage,
			storage.TableImageTasks,
			storage.TableAuthKeys,
			storage.TableAccounts,
			storage.TableAccountGroups,
			storage.TableSystemPolicies,
			storage.TableDomainMeta,
			storage.TableDedupFacts,
		}
		for _, tbl := range clearTables {
			if err := tx.Exec("DELETE FROM " + tbl).Error; err != nil {
				return fmt.Errorf("clear table %s: %w", tbl, err)
			}
		}

		// 4. 分批流式写入 10 张可见业务表（每批 200 行，清零 SeqID；含布尔字段的关键表使用显式列 map 批量插入）。
		var n int64
		var err error

		if n, err = insertNDJSONBatch(sqlCtx, tx, staged.tableFiles["domain_meta"], maxLineBytes, func(r *storage.DomainMetaRow) {}); err != nil {
			return err
		}
		restoredCounts["domain_meta"] = n

		if n, err = insertNDJSONBatch(sqlCtx, tx, staged.tableFiles["system_policies"], maxLineBytes, func(r *storage.SystemPolicyRow) {}); err != nil {
			return err
		}
		restoredCounts["system_policies"] = n

		if n, err = insertNDJSONMapBatch(sqlCtx, tx, storage.TableAccountGroups, staged.tableFiles["account_groups"], maxLineBytes, accountGroupRowToInsertMap); err != nil {
			return err
		}
		restoredCounts["account_groups"] = n

		if n, err = insertNDJSONMapBatch(sqlCtx, tx, storage.TableAccounts, staged.tableFiles["accounts"], maxLineBytes, accountRowToInsertMap); err != nil {
			return err
		}
		restoredCounts["accounts"] = n

		if n, err = insertNDJSONMapBatch(sqlCtx, tx, storage.TableAuthKeys, staged.tableFiles["auth_keys"], maxLineBytes, authKeyRowToInsertMap); err != nil {
			return err
		}
		restoredCounts["auth_keys"] = n

		if n, err = insertNDJSONBatch(sqlCtx, tx, staged.tableFiles["channel_usage"], maxLineBytes, func(r *storage.ChannelUsageRow) { r.SeqID = 0 }); err != nil {
			return err
		}
		restoredCounts["channel_usage"] = n

		if n, err = insertNDJSONMapBatch(sqlCtx, tx, storage.TableGalleryItems, staged.tableFiles["gallery_items"], maxLineBytes, galleryItemRowToInsertMap); err != nil {
			return err
		}
		restoredCounts["gallery_items"] = n

		if n, err = insertNDJSONBatch(sqlCtx, tx, staged.tableFiles["gallery_tags"], maxLineBytes, func(r *storage.GalleryTagRow) { r.SeqID = 0 }); err != nil {
			return err
		}
		restoredCounts["gallery_tags"] = n

		if syncPath := staged.tableFiles["media_sync_jobs"]; syncPath != "" {
			if n, err = insertNDJSONBatch(sqlCtx, tx, syncPath, maxLineBytes, func(r *storage.MediaSyncJobRow) {
				r.SeqID = 0
				// 恢复时将中断中的 running 任务重置为 pending 并清零旧租约，
				// 同时清零 cleanup_staging 的旧租约，避免恢复后等待已失效工作器租约过期。
				switch r.Status {
				case storage.MediaSyncStatusRunning:
					r.Status = storage.MediaSyncStatusPending
					r.LeaseUntilS = 0
				case storage.MediaSyncStatusCleanupStaging:
					r.LeaseUntilS = 0
				}
			}); err != nil {
				return err
			}
			restoredCounts["media_sync_jobs"] = n
		}

		if n, err = insertNDJSONBatch(sqlCtx, tx, staged.tableFiles["call_logs"], maxLineBytes, func(r *storage.CallLogRow) { r.SeqID = 0 }); err != nil {
			return err
		}
		restoredCounts["call_logs"] = n

		// image_tasks 写入前根据权威防重账本对账 submitting / result_saved 跨快照任务；
		// 非内部安全快照回滚时强制清零 recovery_next_at_s 并禁用外部上游回查。
		if n, err = insertNDJSONBatch(sqlCtx, tx, staged.tableFiles["image_tasks"], maxLineBytes, func(r *storage.ImageTaskRow) {
			r.SeqID = 0
			r.ScopeHash = normalizeOptionalScopeHash(r.ScopeHash)
			reconcileImageTaskAgainstDedup(r, merger)
			if !isInternalSafetyRollback {
				sanitizeImportedImageTaskRecovery(r)
			}
		}); err != nil {
			return err
		}
		restoredCounts["image_tasks"] = n

		// 5. 分批写入单调合并后的 jm_dedup_facts 权威账本。
		mergedFacts := merger.sortedRows()
		for start := 0; start < len(mergedFacts); start += logicInsertBatchSize {
			end := start + logicInsertBatchSize
			if end > len(mergedFacts) {
				end = len(mergedFacts)
			}
			batch := mergedFacts[start:end]
			if err := tx.Create(&batch).Error; err != nil {
				return fmt.Errorf("insert merged dedup_facts: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	store.BumpMaintenanceEpoch()
	return restoredCounts, nil
}

// sanitizeImportedImageTaskRecovery 对所有外部/普通备份导入的 jm_image_tasks 行执行安全净化：
//   - v2/v3 旧归档缺列或 v4 归档带调度时间均强制置 recovery_next_at_s = 0；
//   - 已终态行（succeeded / failed）与空 recovery_json 直接置空串 ""，不写入无意义的禁用外查结构；
//   - 非终态行的非空 recovery_json（含损坏 JSON）一律替换为最小禁用外查结构，清除 task_ids、
//     provider_base_url_hash、account_subject_hash、complete 等字段，确保导入不激活上游出站查询。
func sanitizeImportedImageTaskRecovery(r *storage.ImageTaskRow) {
	if r == nil {
		return
	}
	r.RecoveryNextAtS = 0
	status := strings.ToLower(strings.TrimSpace(r.Status))
	if status == "succeeded" || status == "failed" {
		r.RecoveryJSON = ""
		return
	}
	if strings.TrimSpace(string(r.RecoveryJSON)) == "" {
		r.RecoveryJSON = ""
		return
	}
	r.RecoveryJSON = storage.JSONText(importedBackupDisabledRecoveryJSON)
}

// snapshotTargetDedupFacts 在切换前只读快照目标库既有 jm_dedup_facts 行（清零 SeqID），
// 供空白目标切换后失败回滚时精准恢复，保证 Q5 防重事实永不被清空销毁。
func snapshotTargetDedupFacts(ctx context.Context, store *storage.SQLStore) ([]storage.DedupFactRow, error) {
	if store == nil || store.DB() == nil {
		return nil, nil
	}
	sqlCtx, cancelSQL := withRestoreSQLTimeout(ctx)
	defer cancelSQL()

	var (
		out     []storage.DedupFactRow
		lastSeq uint64
	)
	db := store.DB().WithContext(sqlCtx)
	for {
		if err := checkCtx(sqlCtx); err != nil {
			return nil, err
		}
		var batch []storage.DedupFactRow
		if err := db.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error; err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			return out, nil
		}
		for i := range batch {
			lastSeq = batch[i].SeqID
			r := batch[i]
			r.SeqID = 0
			r.ScopeHash = normalizeOptionalScopeHash(r.ScopeHash)
			if strings.TrimSpace(string(r.SavedImagesJSON)) == "" {
				r.SavedImagesJSON = "[]"
			}
			out = append(out, r)
		}
		if len(batch) < logicExportChunkSize {
			return out, nil
		}
	}
}

var visibleBusinessTablesClearOrder = []string{
	storage.TableMediaSyncJobs,
	storage.TableGalleryTags,
	storage.TableGalleryItems,
	storage.TableCallLogs,
	storage.TableChannelUsage,
	storage.TableImageTasks,
	storage.TableAuthKeys,
	storage.TableAccounts,
	storage.TableAccountGroups,
	storage.TableSystemPolicies,
	storage.TableDomainMeta,
}

// rollbackBlankTargetTables 在空白目标 SQL 切换后失败回滚时，于同一原子事务内：
//  1. 先使派生调用统计失效并推进 jm_restore_state.console_generation（阻断回滚后旧代统计与旧控制台记录暴露）；
//  2. 清空全部 11 张可见业务表；
//  3. 将 jm_dedup_facts 精确还原为切换前的 preSwitchDedupFacts 快照（清除失败归档新带入行，绝不丢失目标原有 Q5 防重事实）。
func rollbackBlankTargetTables(ctx context.Context, store *storage.SQLStore, preSwitchDedupFacts []storage.DedupFactRow) error {
	sqlCtx, cancelSQL := withRestoreSQLTimeout(ctx)
	defer cancelSQL()
	return store.WithTx(sqlCtx, func(tx *gorm.DB) error {
		nowMs := time.Now().UTC().UnixMilli()
		if _, err := store.InvalidateCallStatsTx(tx, nowMs); err != nil {
			return fmt.Errorf("invalidate call stats on blank rollback: %w", err)
		}
		if _, err := store.BumpConsoleGenerationTx(tx, nowMs); err != nil {
			return fmt.Errorf("bump console generation on blank rollback: %w", err)
		}
		for _, tbl := range visibleBusinessTablesClearOrder {
			if err := tx.Exec("DELETE FROM " + tbl).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec("DELETE FROM " + storage.TableDedupFacts).Error; err != nil {
			return err
		}
		for start := 0; start < len(preSwitchDedupFacts); start += logicInsertBatchSize {
			end := start + logicInsertBatchSize
			if end > len(preSwitchDedupFacts) {
				end = len(preSwitchDedupFacts)
			}
			batch := make([]storage.DedupFactRow, end-start)
			for i := start; i < end; i++ {
				r := preSwitchDedupFacts[i]
				r.SeqID = 0
				batch[i-start] = r
			}
			if err := tx.Create(&batch).Error; err != nil {
				return fmt.Errorf("restore pre-switch dedup_facts: %w", err)
			}
		}
		return nil
	})
}

func insertNDJSONBatch[T any](
	ctx context.Context,
	tx *gorm.DB,
	path string,
	maxLineBytes int64,
	prepare func(*T),
) (int64, error) {
	batch := make([]T, 0, logicInsertBatchSize)
	var total int64

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := tx.Create(&batch).Error; err != nil {
			return err
		}
		total += int64(len(batch))
		batch = batch[:0]
		return nil
	}

	if err := streamNDJSONLines(ctx, path, maxLineBytes, func(line []byte) error {
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("%w: invalid ndjson line during insert", ErrIntegrityCheck)
		}
		if prepare != nil {
			prepare(&row)
		}
		batch = append(batch, row)
		if len(batch) >= logicInsertBatchSize {
			return flush()
		}
		return nil
	}); err != nil {
		return total, err
	}
	if err := flush(); err != nil {
		return total, err
	}
	return total, nil
}

// insertNDJSONMapBatch 以显式表名与列 map 批量插入 NDJSON 记录，彻底规避 GORM 结构体 default 标签
// 覆盖 false 布尔零值的问题，同时避免 SQLite/PostgreSQL RETURNING 扫描 map 失败。
func insertNDJSONMapBatch[T any](
	ctx context.Context,
	tx *gorm.DB,
	tableName string,
	path string,
	maxLineBytes int64,
	toMap func(T) map[string]any,
) (int64, error) {
	batch := make([]map[string]any, 0, logicInsertBatchSize)
	var total int64

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := tx.Table(tableName).Create(batch).Error; err != nil {
			return err
		}
		total += int64(len(batch))
		batch = batch[:0]
		return nil
	}

	if err := streamNDJSONLines(ctx, path, maxLineBytes, func(line []byte) error {
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("%w: invalid ndjson line during insert", ErrIntegrityCheck)
		}
		batch = append(batch, toMap(row))
		if len(batch) >= logicInsertBatchSize {
			return flush()
		}
		return nil
	}); err != nil {
		return total, err
	}
	if err := flush(); err != nil {
		return total, err
	}
	return total, nil
}

func nullableFloat64(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func accountGroupRowToInsertMap(r storage.AccountGroupRow) map[string]any {
	return map[string]any{
		"group_id":       r.GroupID,
		"group_id_hash":  r.GroupIDHash,
		"name":           r.Name,
		"proxy":          r.Proxy,
		"proxy_group_id": r.ProxyGroupID,
		"enabled":        r.Enabled,
		"notes":          string(r.Notes),
		"extra_json":     string(r.ExtraJSON),
		"version":        r.Version,
		"created_at_ms":  r.CreatedAtMs,
		"updated_at_ms":  r.UpdatedAtMs,
	}
}

func accountRowToInsertMap(r storage.AccountRow) map[string]any {
	return map[string]any{
		"account_id":               r.AccountID,
		"account_id_hash":          r.AccountIDHash,
		"token_hash":               r.TokenHash,
		"channel_id":               r.ChannelID,
		"source_type":              r.SourceType,
		"is_codex":                 r.IsCodex,
		"status":                   r.Status,
		"group_id":                 r.GroupID,
		"quota":                    r.Quota,
		"image_quota_unknown":      r.ImageQuotaUnknown,
		"remaining_credits":        nullableFloat64(r.RemainingCredits),
		"cooldown_until_ms":        r.CooldownUntilMs,
		"upload_cooldown_until_ms": r.UploadCooldownUntil,
		"last_remote_checked_ms":   r.LastRemoteCheckedMs,
		"payload_json":             string(r.PayloadJSON),
		"version":                  r.Version,
		"created_at_ms":            r.CreatedAtMs,
		"updated_at_ms":            r.UpdatedAtMs,
	}
}

func authKeyRowToInsertMap(r storage.AuthKeyRow) map[string]any {
	return map[string]any{
		"key_id":                r.KeyID,
		"key_hash":              r.KeyHash,
		"key_prefix":            r.KeyPrefix,
		"name":                  r.Name,
		"enabled":               r.Enabled,
		"allowed_channels_json": string(r.AllowedChannelsJSON),
		"allowed_routes_json":   string(r.AllowedRoutesJSON),
		"ip_allow_json":         string(r.IPAllowJSON),
		"ip_deny_json":          string(r.IPDenyJSON),
		"extra_json":            string(r.ExtraJSON),
		"version":               r.Version,
		"created_at_ms":         r.CreatedAtMs,
		"updated_at_ms":         r.UpdatedAtMs,
	}
}

func galleryItemRowToInsertMap(r storage.GalleryItemRow) map[string]any {
	return map[string]any{
		"rel_hash":         r.RelHash,
		"rel":              r.Rel,
		"filename":         r.Filename,
		"media_type":       r.MediaType,
		"date_str":         r.DateStr,
		"size_bytes":       r.SizeBytes,
		"width":            nullableInt(r.Width),
		"height":           nullableInt(r.Height),
		"sha256":           r.SHA256,
		"owner_key_id":     r.OwnerKeyID,
		"task_id":          r.TaskID,
		"image_index":      r.ImageIndex,
		"channel_id":       r.ChannelID,
		"model":            r.Model,
		"operation":        r.Operation,
		"call_id":          r.CallID,
		"trace_id":         r.TraceID,
		"storage_mode":        r.StorageMode,
		"local_available":     r.LocalAvailable,
		"webdav_available":    r.WebDAVAvailable,
		"webdav_node_id":      r.WebDAVNodeID,
		"remote_object_path":  r.RemoteObjectPath,
		"remote_url":          r.RemoteURL,
		"staging_path":        r.StagingPath,
		"staging_available":   r.StagingAvailable,
		"first_verified_at_s": nullableInt64(r.FirstVerifiedAtS),
		"local_expired":       r.LocalExpired,
		"remote_expired":      r.RemoteExpired,
		"last_sync_error":     r.LastSyncError,
		"version":             maxUint64One(r.Version),
		"replica_status":      r.ReplicaStatus,
		"created_at_str":      r.CreatedAtStr,
		"mtime_s":             r.MTimeS,
		"extra_json":          string(r.ExtraJSON),
	}
}

func maxUint64One(v uint64) uint64 {
	if v == 0 {
		return 1
	}
	return v
}

// dedupFactMerger 在覆盖恢复期间单调合并目标事实与备份事实，确保：
//  1. usage_settled=true 或更高状态等级（succeeded > result_saved > pending_verification > submitting > failed）永不降级；
//  2. 同等级时目标实例已发生事实优先于较旧备份；
//  3. 严格维护 uk_jm_dedup_facts_scope_hash 唯一性，避免不同 task_id 共享相同非空 scope_hash 导致写库冲突。
type dedupFactMerger struct {
	byTaskID    map[string]*storage.DedupFactRow
	byScopeHash map[string]string // scopeHash -> owner task_id
}

func newDedupFactMerger() *dedupFactMerger {
	return &dedupFactMerger{
		byTaskID:    make(map[string]*storage.DedupFactRow),
		byScopeHash: make(map[string]string),
	}
}

func dedupStatusRank(status string, usageSettled bool) int {
	if usageSettled {
		return 5
	}
	switch strings.TrimSpace(status) {
	case "succeeded":
		return 5
	case "result_saved":
		return 4
	case "pending_verification":
		return 3
	case "submitting":
		return 2
	case "failed":
		return 1
	default:
		return 0
	}
}

func (m *dedupFactMerger) merge(incoming storage.DedupFactRow, preferIncomingOnTie bool) {
	tid := strings.TrimSpace(incoming.TaskID)
	if tid == "" {
		return
	}
	incoming.TaskID = tid
	incoming.SeqID = 0
	incoming.ScopeHash = normalizeOptionalScopeHash(incoming.ScopeHash)
	if strings.TrimSpace(incoming.SettleKey) == "" {
		incoming.SettleKey = "img-" + tid
	}
	if incoming.UsageSettled {
		incoming.Status = "succeeded"
	}

	if existing, ok := m.byTaskID[tid]; ok {
		exRank := dedupStatusRank(existing.Status, existing.UsageSettled)
		inRank := dedupStatusRank(incoming.Status, incoming.UsageSettled)

		if incoming.UsageSettled {
			existing.UsageSettled = true
			existing.Status = "succeeded"
			existing.ErrorCode = ""
			existing.ErrorMessage = ""
		} else if inRank > exRank || (inRank == exRank && preferIncomingOnTie) {
			existing.Status = incoming.Status
			existing.ErrorCode = incoming.ErrorCode
			existing.ErrorMessage = incoming.ErrorMessage
		}

		if existing.ScopeHash == nil && incoming.ScopeHash != nil {
			m.assignScopeHash(existing, *incoming.ScopeHash, preferIncomingOnTie)
		}
		if strings.TrimSpace(existing.SettleKey) == "" && strings.TrimSpace(incoming.SettleKey) != "" {
			existing.SettleKey = incoming.SettleKey
		}
		if strings.TrimSpace(existing.CallerKind) == "" {
			existing.CallerKind = incoming.CallerKind
		}
		if strings.TrimSpace(existing.CallerID) == "" {
			existing.CallerID = incoming.CallerID
		}
		if strings.TrimSpace(existing.IdempotencyKey) == "" {
			existing.IdempotencyKey = incoming.IdempotencyKey
		}
		if strings.TrimSpace(existing.Fingerprint) == "" {
			existing.Fingerprint = incoming.Fingerprint
		}
		if strings.TrimSpace(existing.ChannelID) == "" {
			existing.ChannelID = incoming.ChannelID
		}
		if strings.TrimSpace(existing.Model) == "" {
			existing.Model = incoming.Model
		}
		if strings.TrimSpace(existing.Operation) == "" {
			existing.Operation = incoming.Operation
		}
		if strings.TrimSpace(existing.UpstreamID) == "" || (inRank > exRank && strings.TrimSpace(incoming.UpstreamID) != "") {
			existing.UpstreamID = incoming.UpstreamID
		}
		if incoming.OutboundCount > existing.OutboundCount {
			existing.OutboundCount = incoming.OutboundCount
		}
		if isEmptyJSONArrayText(existing.SavedImagesJSON) && !isEmptyJSONArrayText(incoming.SavedImagesJSON) {
			existing.SavedImagesJSON = incoming.SavedImagesJSON
		} else if (inRank > exRank || (inRank == exRank && preferIncomingOnTie)) && !isEmptyJSONArrayText(incoming.SavedImagesJSON) {
			existing.SavedImagesJSON = incoming.SavedImagesJSON
		}
		if incoming.CreatedAtS > 0 && (existing.CreatedAtS <= 0 || incoming.CreatedAtS < existing.CreatedAtS) {
			existing.CreatedAtS = incoming.CreatedAtS
		}
		if incoming.UpdatedAtS > existing.UpdatedAtS {
			existing.UpdatedAtS = incoming.UpdatedAtS
		}
		return
	}

	copied := incoming
	var wantScope string
	if copied.ScopeHash != nil {
		wantScope = *copied.ScopeHash
		copied.ScopeHash = nil
	}
	m.byTaskID[tid] = &copied
	if wantScope != "" {
		m.assignScopeHash(&copied, wantScope, preferIncomingOnTie)
	}
}

func (m *dedupFactMerger) assignScopeHash(row *storage.DedupFactRow, scopeHash string, preferNewOnTie bool) {
	if scopeHash == "" {
		return
	}
	ownerID, taken := m.byScopeHash[scopeHash]
	if !taken || ownerID == row.TaskID {
		h := scopeHash
		row.ScopeHash = &h
		m.byScopeHash[scopeHash] = row.TaskID
		return
	}
	owner := m.byTaskID[ownerID]
	if owner == nil {
		h := scopeHash
		row.ScopeHash = &h
		m.byScopeHash[scopeHash] = row.TaskID
		return
	}
	newRank := dedupStatusRank(row.Status, row.UsageSettled)
	oldRank := dedupStatusRank(owner.Status, owner.UsageSettled)
	if newRank > oldRank || (newRank == oldRank && preferNewOnTie) {
		owner.ScopeHash = nil
		h := scopeHash
		row.ScopeHash = &h
		m.byScopeHash[scopeHash] = row.TaskID
	}
}

func (m *dedupFactMerger) lookup(taskID string, scopeHash *string) *storage.DedupFactRow {
	if tid := strings.TrimSpace(taskID); tid != "" {
		if row, ok := m.byTaskID[tid]; ok {
			return row
		}
	}
	if scopeHash != nil && strings.TrimSpace(*scopeHash) != "" {
		if ownerID, ok := m.byScopeHash[strings.TrimSpace(*scopeHash)]; ok {
			return m.byTaskID[ownerID]
		}
	}
	return nil
}

func (m *dedupFactMerger) sortedRows() []storage.DedupFactRow {
	keys := make([]string, 0, len(m.byTaskID))
	for k := range m.byTaskID {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]storage.DedupFactRow, 0, len(keys))
	for _, k := range keys {
		r := *m.byTaskID[k]
		r.SeqID = 0
		if strings.TrimSpace(string(r.SavedImagesJSON)) == "" {
			r.SavedImagesJSON = "[]"
		}
		out = append(out, r)
	}
	return out
}

func loadTargetDedupFactsTx(ctx context.Context, tx *gorm.DB, merger *dedupFactMerger) error {
	var lastSeq uint64
	for {
		if err := checkCtx(ctx); err != nil {
			return err
		}
		var batch []storage.DedupFactRow
		if err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error; err != nil {
			return fmt.Errorf("load target dedup_facts: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}
		for i := range batch {
			lastSeq = batch[i].SeqID
			merger.merge(batch[i], true)
		}
		if len(batch) < logicExportChunkSize {
			return nil
		}
	}
}

func harvestTargetImageTasksToMergerTx(ctx context.Context, tx *gorm.DB, merger *dedupFactMerger) error {
	var lastSeq uint64
	for {
		if err := checkCtx(ctx); err != nil {
			return err
		}
		var batch []storage.ImageTaskRow
		err := tx.Where(
			"seq_id > ? AND (status IN (?, ?, ?, ?) OR usage_recorded = ?)",
			lastSeq, "submitting", "pending_verification", "result_saved", "succeeded", true,
		).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
		if err != nil {
			return fmt.Errorf("harvest target image_tasks: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}
		for i := range batch {
			row := batch[i]
			lastSeq = row.SeqID
			settled := row.UsageRecorded || row.Status == "succeeded"
			status := row.Status
			if settled {
				status = "succeeded"
			}
			merger.merge(storage.DedupFactRow{
				TaskID:          row.TaskID,
				ScopeHash:       normalizeOptionalScopeHash(row.ScopeHash),
				SettleKey:       "img-" + strings.TrimSpace(row.TaskID),
				CallerKind:      row.CallerKind,
				CallerID:        row.CallerID,
				IdempotencyKey:  row.IdempotencyKey,
				Fingerprint:     row.Fingerprint,
				ChannelID:       row.ChannelID,
				Model:           row.Model,
				Operation:       row.Operation,
				Status:          status,
				UpstreamID:      row.UpstreamID,
				OutboundCount:   row.OutboundCount,
				UsageSettled:    settled,
				SavedImagesJSON: row.SavedImagesJSON,
				ErrorCode:       row.ErrorCode,
				ErrorMessage:    row.ErrorMessage,
				CreatedAtS:      row.CreatedAtS,
				UpdatedAtS:      row.UpdatedAtS,
			}, true)
		}
		if len(batch) < logicExportChunkSize {
			return nil
		}
	}
}

func reconcileImageTaskAgainstDedup(row *storage.ImageTaskRow, merger *dedupFactMerger) {
	if row == nil || merger == nil {
		return
	}
	if row.Status != "submitting" && row.Status != "result_saved" {
		return
	}
	fact := merger.lookup(row.TaskID, row.ScopeHash)
	if fact == nil {
		return
	}
	if fact.UsageSettled || fact.Status == "succeeded" {
		row.Status = "succeeded"
		row.UsageRecorded = true
		row.ErrorHTTPStatus = 0
		row.ErrorCode = ""
		row.ErrorType = ""
		row.ErrorMessage = ""
		row.RetryAfterSecs = 0
		if strings.TrimSpace(row.UpstreamID) == "" && strings.TrimSpace(fact.UpstreamID) != "" {
			row.UpstreamID = strings.TrimSpace(fact.UpstreamID)
		}
		if row.OutboundCount <= 0 && fact.OutboundCount > 0 {
			row.OutboundCount = fact.OutboundCount
		}
		if isEmptyJSONArrayText(row.SavedImagesJSON) && !isEmptyJSONArrayText(fact.SavedImagesJSON) {
			row.SavedImagesJSON = fact.SavedImagesJSON
			if cnt := countJSONArrayItems(fact.SavedImagesJSON); cnt > 0 {
				row.SucceededCount = cnt
			}
		}
		if fact.UpdatedAtS > row.UpdatedAtS {
			row.UpdatedAtS = fact.UpdatedAtS
		}
		return
	}
	if row.Status == "submitting" && (fact.Status == "pending_verification" || fact.Status == "result_saved") {
		row.Status = "pending_verification"
		row.ErrorHTTPStatus = 502
		if strings.TrimSpace(fact.ErrorCode) != "" {
			row.ErrorCode = strings.TrimSpace(fact.ErrorCode)
		} else {
			row.ErrorCode = "verification_pending"
		}
		if strings.TrimSpace(row.ErrorType) == "" {
			row.ErrorType = "server_error"
		}
		if strings.TrimSpace(string(fact.ErrorMessage)) != "" {
			row.ErrorMessage = fact.ErrorMessage
		} else {
			row.ErrorMessage = "previous submission exists in dedup ledger; manual verification required"
		}
		if strings.TrimSpace(row.UpstreamID) == "" && strings.TrimSpace(fact.UpstreamID) != "" {
			row.UpstreamID = strings.TrimSpace(fact.UpstreamID)
		}
		if row.OutboundCount <= 0 && fact.OutboundCount > 0 {
			row.OutboundCount = fact.OutboundCount
		}
		if fact.UpdatedAtS > row.UpdatedAtS {
			row.UpdatedAtS = fact.UpdatedAtS
		}
	}
}

// restoreStagedFilesToDir 在 full 模式下原子写入归档中的本地正式原图或待补传暂存原图到目标目录：
// 绝不删除目标目录中备份外的既有文件；若覆写已存在同名文件，则先在暂存区备份旧副本以便失败回滚；
// 若目标原本不存在该文件，则在写入前记录至 createdFiles，以便恢复失败回滚时彻底移除新建文件。
func restoreStagedFilesToDir(
	ctx context.Context,
	entries []stagedImageEntry,
	stageRoot string,
	prevSubDir string,
	destDir string,
	filePerm os.FileMode,
	overwrittenImages map[string]string,
	createdFiles *[]string,
) error {
	dirPerm := os.FileMode(0o755)
	if filePerm == backupFilePerm {
		dirPerm = privateStageDirPerm
	}
	if err := os.MkdirAll(destDir, dirPerm); err != nil {
		return errors.New("backup: failed to prepare target media directory")
	}
	info, err := os.Lstat(destDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: target media directory must be a regular directory", ErrArchiveSecurity)
	}

	prevDir := filepath.Join(stageRoot, prevSubDir)
	copyBuf := make([]byte, streamCopyBufSize)

	for _, img := range entries {
		if err := checkCtx(ctx); err != nil {
			return err
		}
		exists, _, symErr := inspectRegularNonSymlinkPath(destDir, img.rel)
		if symErr != nil {
			return symErr
		}
		destPath := filepath.Join(destDir, filepath.FromSlash(img.rel))
		if exists {
			prevCopy := filepath.Join(prevDir, filepath.FromSlash(img.rel))
			if err := os.MkdirAll(filepath.Dir(prevCopy), privateStageDirPerm); err != nil {
				return errors.New("backup: failed to prepare rollback image backup")
			}
			if err := atomicCopyFile(ctx, destPath, prevCopy, backupFilePerm, copyBuf); err != nil {
				return errors.New("backup: failed to backup existing image before overwrite")
			}
			overwrittenImages[destPath] = prevCopy
		} else if createdFiles != nil {
			*createdFiles = append(*createdFiles, destPath)
		}
		if err := atomicCopyFile(ctx, img.stagedPath, destPath, filePerm, copyBuf); err != nil {
			return err
		}
	}
	return nil
}

func cleanupCreatedRestoreFiles(createdFiles []string, roots ...string) {
	if len(createdFiles) == 0 {
		return
	}
	cleanRoots := make([]string, 0, len(roots))
	for _, r := range roots {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		if abs, err := filepath.Abs(trimmed); err == nil {
			cleanRoots = append(cleanRoots, filepath.Clean(abs))
		}
	}
	for i := len(createdFiles) - 1; i >= 0; i-- {
		p := createdFiles[i]
		_ = os.Remove(p)
		absP, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		dir := filepath.Dir(filepath.Clean(absP))
		for dir != "" && isStrictSubdirOfAnyRestoreRoot(dir, cleanRoots) {
			if rmErr := os.Remove(dir); rmErr != nil {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
}

func isStrictSubdirOfAnyRestoreRoot(dir string, cleanRoots []string) bool {
	cleanDir := filepath.Clean(dir)
	for _, root := range cleanRoots {
		if cleanDir == root || strings.EqualFold(cleanDir, root) {
			return false
		}
		rel, err := filepath.Rel(root, cleanDir)
		if err != nil {
			rel, err = filepath.Rel(strings.ToLower(root), strings.ToLower(cleanDir))
		}
		if err != nil || rel == "." || rel == ".." {
			continue
		}
		if !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func atomicCopyFile(ctx context.Context, srcPath, destPath string, perm os.FileMode, copyBuf []byte) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmpDest := filepath.Join(destDir, fmt.Sprintf(".%s.%d.%d.tmp", filepath.Base(destPath), os.Getpid(), backupTmpSeq.Add(1)))
	dst, err := os.OpenFile(tmpDest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, copyErr := io.CopyBuffer(dst, src, copyBuf)
	syncErr := error(nil)
	if copyErr == nil {
		syncErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(tmpDest)
		if copyErr != nil {
			return copyErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	if err := os.Rename(tmpDest, destPath); err != nil {
		_ = os.Remove(tmpDest)
		return err
	}
	return nil
}

// reconcileLocalBlobsFallback 在调用方未提供自定义 ReconcileLocalBlobs 钩子时，
// 按批次核对图库记录与本地 ImagesDir 原图及可选 StagingDir 暂存原图的存在性与 SHA-256（闭环 N-4），
// 严格执行 version 乐观 CAS、禁止复活 local_expired=true 的已过期本地图并续删残留过期文件（闭环 C-3）。
func reconcileLocalBlobsFallback(ctx context.Context, store *storage.SQLStore, imagesDir string, stagingDirs ...string) (available, missing int, err error) {
	cleanImagesDir := strings.TrimSpace(imagesDir)
	hasStagingArg := len(stagingDirs) > 0
	cleanStagingDir := ""
	if hasStagingArg {
		cleanStagingDir = strings.TrimSpace(stagingDirs[0])
	}
	if store == nil || store.DB() == nil || (cleanImagesDir == "" && cleanStagingDir == "") {
		return 0, 0, nil
	}
	copyBuf := make([]byte, streamCopyBufSize)
	var lastSeq uint64

	type patch struct {
		relHash      string
		version      uint64
		local        bool
		staging      bool
		localExpired bool
		repStatus    string
	}

	for {
		if err := checkCtx(ctx); err != nil {
			return available, missing, err
		}
		var rows []storage.GalleryItemRow
		if qErr := store.DB().WithContext(ctx).
			Select("seq_id", "rel_hash", "rel", "sha256", "storage_mode", "staging_path", "local_available", "staging_available", "webdav_available", "local_expired", "remote_expired", "replica_status", "version").
			Where("seq_id > ?", lastSeq).
			Order("seq_id ASC").
			Limit(logicExportChunkSize).
			Find(&rows).Error; qErr != nil {
			return available, missing, qErr
		}
		if len(rows) == 0 {
			break
		}
		patches := make([]patch, 0)
		for _, row := range rows {
			lastSeq = row.SeqID

			nextStaging := row.StagingAvailable
			if hasStagingArg && (row.StagingAvailable || strings.TrimSpace(row.StagingPath) != "") {
				stagingOK := false
				if cleanStagingDir != "" {
					stageRelRaw := strings.TrimSpace(row.StagingPath)
					if stageRelRaw == "" {
						stageRelRaw = row.Rel
					}
					if normStageRel, normErr := normalizeArchiveRelativePath(stageRelRaw); normErr == nil {
						if exists, _, symErr := inspectRegularNonSymlinkPath(cleanStagingDir, normStageRel); symErr == nil && exists {
							if strings.TrimSpace(row.SHA256) == "" {
								stagingOK = true
							} else if _, actualSHA, hErr := hashFileStream(filepath.Join(cleanStagingDir, filepath.FromSlash(normStageRel)), copyBuf); hErr == nil && strings.EqualFold(actualSHA, row.SHA256) {
								stagingOK = true
							}
						}
					}
				}
				nextStaging = stagingOK
			}

			var (
				nextLocal        bool
				nextLocalExpired bool
				nextStatus       string
			)

			if row.LocalExpired {
				// C-3：严禁复活已过期本地图；若磁盘残留未删文件且非受保护未同步 both 唯一副本，在事务外幂等续删。
				if cleanImagesDir != "" && (row.StorageMode != "both" || row.WebDAVAvailable || row.RemoteExpired) {
					if normRel, normErr := normalizeArchiveRelativePath(row.Rel); normErr == nil {
						if exists, _, symErr := inspectRegularNonSymlinkPath(cleanImagesDir, normRel); symErr == nil && exists {
							_ = os.Remove(filepath.Join(cleanImagesDir, filepath.FromSlash(normRel)))
						}
					}
				}
				missing++
				nextLocal = false
				nextLocalExpired = true
				switch {
				case row.WebDAVAvailable && !row.RemoteExpired:
					nextStatus = "synced"
				case nextStaging:
					if row.ReplicaStatus == "sync_failed" {
						nextStatus = "sync_failed"
					} else {
						nextStatus = "pending_sync"
					}
				default:
					nextStatus = "expired"
				}
			} else {
				localOK := false
				if cleanImagesDir != "" {
					if normRel, normErr := normalizeArchiveRelativePath(row.Rel); normErr == nil {
						if exists, _, symErr := inspectRegularNonSymlinkPath(cleanImagesDir, normRel); symErr == nil && exists {
							if strings.TrimSpace(row.SHA256) == "" {
								localOK = true
							} else if _, actualSHA, hErr := hashFileStream(filepath.Join(cleanImagesDir, filepath.FromSlash(normRel)), copyBuf); hErr == nil && strings.EqualFold(actualSHA, row.SHA256) {
								localOK = true
							}
						}
					}
				}

				if localOK {
					available++
					nextLocal = true
					nextLocalExpired = false
					switch {
					case row.WebDAVAvailable && !row.RemoteExpired:
						nextStatus = "synced"
					case row.ReplicaStatus == "pending_sync" || row.ReplicaStatus == "sync_failed":
						nextStatus = row.ReplicaStatus
					default:
						nextStatus = "available"
					}
				} else {
					missing++
					nextLocal = false
					nextLocalExpired = row.LocalExpired
					switch {
					case row.WebDAVAvailable && !row.RemoteExpired:
						nextStatus = "synced"
					case nextStaging:
						if row.ReplicaStatus == "sync_failed" {
							nextStatus = "sync_failed"
						} else {
							nextStatus = "pending_sync"
						}
					case row.LocalExpired || row.RemoteExpired:
						nextStatus = "expired"
					default:
						nextStatus = "missing_local"
					}
				}
			}

			if row.LocalAvailable != nextLocal || row.StagingAvailable != nextStaging || row.LocalExpired != nextLocalExpired || row.ReplicaStatus != nextStatus {
				patches = append(patches, patch{
					relHash:      row.RelHash,
					version:      row.Version,
					local:        nextLocal,
					staging:      nextStaging,
					localExpired: nextLocalExpired,
					repStatus:    nextStatus,
				})
			}
		}

		if len(patches) > 0 {
			if txErr := store.WithTx(ctx, func(tx *gorm.DB) error {
				for _, p := range patches {
					if uErr := tx.Model(&storage.GalleryItemRow{}).
						Where("rel_hash = ? AND version = ?", p.relHash, p.version).
						Updates(map[string]any{
							"local_available":   p.local,
							"staging_available": p.staging,
							"local_expired":     p.localExpired,
							"replica_status":    p.repStatus,
							"version":           p.version + 1,
						}).Error; uErr != nil {
						return uErr
					}
				}
				return nil
			}); txErr != nil {
				return available, missing, txErr
			}
		}
		if len(rows) < logicExportChunkSize {
			break
		}
	}
	return available, missing, nil
}

func persistRestoreState(ctx context.Context, dataDir string, store *storage.SQLStore, row storage.RestoreStateRow) error {
	if store != nil {
		if err := store.SaveRestoreState(ctx, row); err != nil {
			return err
		}
	}
	if dir := strings.TrimSpace(dataDir); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		marker := localRestoreStateMarker{
			RestoreID:          row.RestoreID,
			State:              row.State,
			ArchiveSHA256:      row.ArchiveSHA256,
			SafetySnapshotPath: row.SafetySnapshotPath,
			ErrorMessage:       string(row.ErrorMessage),
			StartedAtMs:        row.StartedAtMs,
			UpdatedAtMs:        row.UpdatedAtMs,
		}
		if err := jsonio.WriteJSON(ctx, filepath.Join(dir, RestoreStateFileName), marker, jsonio.WithPerm(backupFilePerm)); err != nil {
			return err
		}
	}
	return nil
}

func persistRestoreStateBestEffort(ctx context.Context, dataDir string, store *storage.SQLStore, row storage.RestoreStateRow) error {
	var firstErr error
	if store != nil {
		if err := store.SaveRestoreState(ctx, row); err != nil {
			firstErr = err
		}
	}
	if dir := strings.TrimSpace(dataDir); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		marker := localRestoreStateMarker{
			RestoreID:          row.RestoreID,
			State:              row.State,
			ArchiveSHA256:      row.ArchiveSHA256,
			SafetySnapshotPath: row.SafetySnapshotPath,
			ErrorMessage:       string(row.ErrorMessage),
			StartedAtMs:        row.StartedAtMs,
			UpdatedAtMs:        row.UpdatedAtMs,
		}
		if err := jsonio.WriteJSON(ctx, filepath.Join(dir, RestoreStateFileName), marker, jsonio.WithPerm(backupFilePerm)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func clearRestoreState(ctx context.Context, dataDir string, store *storage.SQLStore) error {
	idleRow := storage.RestoreStateRow{
		RestoreID:          "",
		State:              storage.RestoreStateIdle,
		ArchiveSHA256:      "",
		SafetySnapshotPath: "",
		ErrorMessage:       "",
		StartedAtMs:        0,
		UpdatedAtMs:        time.Now().UTC().UnixMilli(),
	}
	if store != nil {
		if err := store.SaveRestoreState(ctx, idleRow); err != nil {
			return err
		}
	}
	if dir := strings.TrimSpace(dataDir); dir != "" {
		markerPath := filepath.Join(dir, RestoreStateFileName)
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func normalizeOptionalScopeHash(ptr *string) *string {
	if ptr == nil {
		return nil
	}
	v := strings.TrimSpace(*ptr)
	if v == "" {
		return nil
	}
	return &v
}

func isEmptyJSONArrayText(raw storage.JSONText) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "[]" || s == "null"
}

func countJSONArrayItems(raw storage.JSONText) int {
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &items); err != nil {
		return 0
	}
	return len(items)
}

func cloneAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func sanitizeRestoreErrMsg(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return msg
}
