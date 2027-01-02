package backup

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const (
	// LogicFormatVersion 是 P3 跨数据库应用层逻辑备份归档的唯一格式版本标识。
	LogicFormatVersion = "jovemage-v3"
	// LogicModeDataOnly 表示仅导出业务数据与配置（不含本地原图文件）。
	LogicModeDataOnly = "data_only"
	// LogicModeFull 表示完整备份（业务数据、配置以及图库引用的本地原图文件）。
	LogicModeFull = "full"
	// RestoreStateFileName 是位于数据目录下的本地恢复状态标记文件，与数据库 jm_restore_state 双侧互证。
	RestoreStateFileName = ".jovemage-restore-state.json"

	logicBusinessSettingsEntry = "settings/business_settings.json"
	logicExportChunkSize       = 500
	logicInsertBatchSize       = 200
	ageMagicHeader             = "age-encryption.org/v1\n"
	backupFilePerm             = 0o600
	privateStageDirPerm        = 0o700
)

var (
	// ErrPasswordRequired 表示尝试打开或恢复加密备份包时未提供解密密码。
	ErrPasswordRequired = errors.New("backup: passphrase required for encrypted archive")
	// ErrInvalidPassword 表示提供的备份解密密码错误。
	ErrInvalidPassword = errors.New("backup: invalid passphrase for encrypted archive")
	// ErrRestoreInProgress 表示当前进程已有另一项恢复任务正在执行。
	ErrRestoreInProgress = errors.New("backup: another restore operation is already in progress")
	// ErrConfirmationMismatch 表示覆盖恢复确认信息与归档摘要或目标实例标识不匹配。
	ErrConfirmationMismatch = errors.New("backup: restore confirmation does not match archive or target instance")
	// ErrDrainTimeout 表示等待在途业务任务或异步日志队列排空超时。
	ErrDrainTimeout = errors.New("backup: timed out waiting for in-flight writers to drain")
	// ErrSafetySnapshotFailed 表示原地覆盖前自动创建或预检核验安全快照失败。
	ErrSafetySnapshotFailed = errors.New("backup: failed to create or verify pre-restore safety snapshot")
	// ErrRollbackFailed 表示恢复失败后自动回滚亦未确认成功，实例必须保持维护锁定状态。
	ErrRollbackFailed = errors.New("backup: restore failed and automatic rollback could not be verified")

	// ageScryptWorkFactor 仅用于包内单测调低 scrypt 工作因子以加速测试；
	// 生产路径恒为 0（采用 filippo.io/age 默认强工作因子 18）。
	ageScryptWorkFactor int
)

// logicTableOrder 定义逻辑备份导出的全部 12 张业务表规范顺序（不含 jovemage_install_meta 与 jm_restore_state）。
var logicTableOrder = []string{
	"domain_meta",
	"system_policies",
	"account_groups",
	"accounts",
	"auth_keys",
	"image_tasks",
	"dedup_facts",
	"channel_usage",
	"gallery_items",
	"gallery_tags",
	"media_sync_jobs",
	"call_logs",
}

// forbiddenBusinessSettingKeys 是严禁进入 settings/business_settings.json 的实例私有/敏感启动键黑名单（与白名单双重防护）。
var forbiddenBusinessSettingKeys = map[string]struct{}{
	"storage":             {},
	"dsn":                 {},
	"sqlite_path":         {},
	"instance_id":         {},
	"install_state":       {},
	"admin_password_hash": {},
	"auth-key":            {},
	"listen":              {},
	"host":                {},
	"port":                {},
	"account_groups":      {},
	"basic":               {},
	"turnstile":           {},
	"domain_ban_rules":    {},
	"go_migrate":          {},
	"backup_state":        {},
}

var deletedLogicChannelIDs = map[string]struct{}{
	"firefly":   {},
	"gptimage2": {},
	"elss":      {},
	"tokshub":   {},
}

// LogicManifest 是写入 jovemage-v3 归档根目录 manifest.json 的逻辑备份元数据与完整性清单。
type LogicManifest struct {
	FormatVersion    string           `json:"format_version"`
	BackupID         string           `json:"backup_id"`
	CreatedAt        string           `json:"created_at"`
	AppVersion       string           `json:"app_version"`
	SchemaVersion    int              `json:"schema_version"`
	SourceBackend    string           `json:"source_backend"`
	Mode             string           `json:"mode"`
	IncludeImages    bool             `json:"include_images"`
	IsSafetySnapshot bool             `json:"is_safety_snapshot,omitempty"`
	DomainCounts     map[string]int64 `json:"domain_counts"`
	ImageCount       int64            `json:"image_count"`
	ImageBytes       int64            `json:"image_bytes"`
	Files            []ManifestEntry  `json:"files"`
}

// LogicBackupSummary 是对外返回的脱敏逻辑备份摘要（绝不含密码、上游凭据或配置明文）。
type LogicBackupSummary struct {
	ID               string           `json:"id"`
	FileName         string           `json:"file_name"`
	FormatVersion    string           `json:"format_version"`
	CreatedAt        string           `json:"created_at"`
	AppVersion       string           `json:"app_version,omitempty"`
	SchemaVersion    int              `json:"schema_version,omitempty"`
	SourceBackend    string           `json:"source_backend,omitempty"`
	Mode             string           `json:"mode,omitempty"`
	IncludeImages    bool             `json:"include_images"`
	Encrypted        bool             `json:"encrypted"`
	SizeBytes        int64            `json:"size_bytes"`
	FileCount        int              `json:"file_count"`
	DomainCounts     map[string]int64 `json:"domain_counts,omitempty"`
	Domains          []string         `json:"domains"`
	SHA256           string           `json:"sha256"`
	IsSafetySnapshot bool             `json:"is_safety_snapshot,omitempty"`
}

// LogicCreateHooks 以依赖倒置方式在完整逻辑备份（IncludeImages=true）导出期间暂停与恢复后台媒体补传/保留期工作器，
// 防止一致只读 DB 快照导出与硬链接/拷贝 StagingDir+ImagesDir 之间后台清理唯一暂存件产生撕裂归档。
type LogicCreateHooks struct {
	PauseMediaWorkers  func(ctx context.Context) error
	ResumeMediaWorkers func(ctx context.Context) error
}

// LogicCreateOptions 控制 CreateLogicBackup 的数据源、原图开关、可选 age 密码加密与输出目录。
type LogicCreateOptions struct {
	Store            *storage.SQLStore
	ConfigStore      *config.Store
	BackupDir        string
	ImagesDir        string
	StagingDir       string
	AppVersion       string
	IncludeImages    bool
	Passphrase       string
	IsSafetySnapshot bool
	Now              time.Time
	Limits           Limits
	Coordinator      *SnapshotCoordinator
	Hooks            LogicCreateHooks
}

// LogicRestorePreview 是恢复预检向管理员展示的完整摘要、目标状态与风险提示。
type LogicRestorePreview struct {
	ArchiveSHA256    string         `json:"archive_sha256"`
	TargetInstanceID string         `json:"target_instance_id"`
	TargetIsBlank    bool           `json:"target_is_blank"`
	Encrypted        bool           `json:"encrypted"`
	Manifest         LogicManifest  `json:"manifest"`
	Warnings         []string       `json:"warnings"`
	ImpactSummary    map[string]any `json:"impact_summary"`
}

type referencedGalleryImage struct {
	rel     string
	staging bool // true 表示仅存在于私有暂存区的唯一待补传原图（打包至 staging/<rel>）
}

// allowedBusinessSettingsKeys 返回允许导出与恢复的顶层业务配置键白名单：
// config.SettingsUpdateKeys() 加上 proxy_profiles 与 proxy_groups。
func allowedBusinessSettingsKeys() map[string]struct{} {
	keys := config.SettingsUpdateKeys()
	keys["proxy_profiles"] = struct{}{}
	keys["proxy_groups"] = struct{}{}
	return keys
}

// extractBusinessSettings 从 ConfigStore 提取严格白名单业务设置，彻底剔除实例身份、管理员密码哈希、
// 数据库连接配置、监听地址及旧版已删渠道键。
func extractBusinessSettings(cfgStore *config.Store) map[string]any {
	out := map[string]any{}
	if cfgStore == nil {
		return out
	}
	raw := cfgStore.Raw()
	if len(raw) == 0 {
		return out
	}
	allowed := allowedBusinessSettingsKeys()
	for k, v := range raw {
		if _, forbidden := forbiddenBusinessSettingKeys[k]; forbidden {
			continue
		}
		if _, ok := allowed[k]; !ok {
			continue
		}
		if k == "channels" {
			cleanedChannels := sanitizeRetainedChannels(v)
			if len(cleanedChannels) > 0 {
				out[k] = cleanedChannels
			}
			continue
		}
		out[k] = v
	}
	return out
}

func sanitizeRetainedChannels(v any) map[string]any {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for cid, sec := range m {
		lower := strings.ToLower(strings.TrimSpace(cid))
		if _, deleted := deletedLogicChannelIDs[lower]; deleted {
			continue
		}
		if lower != "chatgpt" && lower != "vivify" && lower != "igly" {
			continue
		}
		out[lower] = sec
	}
	return out
}

// validateBusinessSettingsMap 校验导入的 settings/business_settings.json 仅包含白名单键，
// 严禁夹带 storage/dsn/admin_password_hash/instance_id/install_state/listen 或已删渠道。
func validateBusinessSettingsMap(settings map[string]any) error {
	if settings == nil {
		return fmt.Errorf("%w: business_settings must be a json object", ErrIntegrityCheck)
	}
	allowed := allowedBusinessSettingsKeys()
	for k, v := range settings {
		if _, forbidden := forbiddenBusinessSettingKeys[k]; forbidden {
			return fmt.Errorf("%w: forbidden setting key %q in business_settings", ErrIntegrityCheck, k)
		}
		if _, ok := allowed[k]; !ok {
			return fmt.Errorf("%w: non-whitelisted setting key %q in business_settings", ErrIntegrityCheck, k)
		}
		lowerKey := strings.ToLower(strings.TrimSpace(k))
		for del := range deletedLogicChannelIDs {
			if lowerKey == del || strings.HasPrefix(lowerKey, del+"_") {
				return fmt.Errorf("%w: deleted channel key %q in business_settings", ErrIntegrityCheck, k)
			}
		}
		if k == "channels" && v != nil {
			chMap, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("%w: channels setting must be an object", ErrIntegrityCheck)
			}
			for cid := range chMap {
				lower := strings.ToLower(strings.TrimSpace(cid))
				if lower != "chatgpt" && lower != "vivify" && lower != "igly" {
					return fmt.Errorf("%w: unsupported channel %q in business_settings", ErrIntegrityCheck, cid)
				}
			}
		}
	}
	return nil
}

// CreateLogicBackup 在单个一致只读数据库事务内按 500 行分块流式导出 11 张业务表为 NDJSON，
// 立即关闭只读事务释放数据库连接后，按需打包图库引用的本地原图文件，最终流式压缩为 .zip
// 或直通 filippo.io/age 流式认证加密为 .zip.age，fsync 并以 0600 权限原子提交到 BackupDir。
func CreateLogicBackup(ctx context.Context, opts LogicCreateOptions) (LogicBackupSummary, error) {
	if err := checkCtx(ctx); err != nil {
		return LogicBackupSummary{}, err
	}
	if !opts.IsSafetySnapshot && (IsRestoreInProgress() || (opts.Store != nil && opts.Store.IsMaintenance())) {
		return LogicBackupSummary{}, ErrRestoreInProgress
	}
	if opts.Store == nil || opts.Store.DB() == nil {
		return LogicBackupSummary{}, errors.New("backup: sql store is required")
	}
	backupDir := strings.TrimSpace(opts.BackupDir)
	if backupDir == "" {
		return LogicBackupSummary{}, errors.New("backup: backup_dir is required")
	}

	limits := opts.Limits.Normalize()
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return LogicBackupSummary{}, errors.New("backup: failed to prepare backup directory")
	}

	stageRoot, err := os.MkdirTemp(backupDir, ".jovemage-logic-stage-*")
	if err != nil {
		return LogicBackupSummary{}, errors.New("backup: failed to initialize backup staging directory")
	}
	_ = os.Chmod(stageRoot, privateStageDirPerm)
	defer func() {
		_ = os.RemoveAll(stageRoot)
	}()

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	createdAt := now.Format(time.RFC3339)
	tsLabel := now.Format("20060102T150405Z")

	appVersion := strings.TrimSpace(opts.AppVersion)
	if appVersion == "" && opts.ConfigStore != nil {
		appVersion = strings.TrimSpace(opts.ConfigStore.Version())
	}
	mode := LogicModeDataOnly
	if opts.IncludeImages {
		mode = LogicModeFull
	}

	// W-6：当 IncludeImages=true 且配置了媒体工作器暂停钩子时，在导出一致 DB 快照前先暂停并排空媒体补传/清理工作器，
	// 直至本地原图与唯一暂存文件全部硬链接/拷贝至 stageRoot 后立即恢复，彻底消除并发暂存清理撕裂 full 备份的竞态窗口。
	mediaWorkersPaused := false
	resumeMediaWorkers := func() {
		if mediaWorkersPaused {
			mediaWorkersPaused = false
			if opts.Hooks.ResumeMediaWorkers != nil {
				resumeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = opts.Hooks.ResumeMediaWorkers(resumeCtx)
				cancel()
			}
		}
	}
	defer resumeMediaWorkers()
	if opts.IncludeImages && opts.Hooks.PauseMediaWorkers != nil {
		// 先置标记以便 PauseMediaWorkers 在排空超时/请求取消中途报错时，defer 仍能可靠唤醒已置为 paused 的工作器。
		mediaWorkersPaused = true
		if err := opts.Hooks.PauseMediaWorkers(ctx); err != nil {
			return LogicBackupSummary{}, err
		}
	}

	// 第一阶段：短时一致快照导出（业务设置 + 单个只读事务流式导出 12 张业务表），
	// 在读取任何磁盘原图文件前先彻底关闭只读数据库事务，避免原图 I/O 占用数据库连接。
	stagedFiles, domainCounts, referencedImages, totalBytes, err := exportConsistentLogicDatabase(
		ctx, opts, stageRoot, limits,
	)
	if err != nil {
		return LogicBackupSummary{}, err
	}

	// 第二阶段（事务已关闭）：当 IncludeImages=true 时，打包导出图库引用的本地正式原图，
	// 以及仍是唯一原图的待补传私有暂存原图（绝不自动下载远端 WebDAV 独有原图）。
	var imageCount, imageBytes int64
	if opts.IncludeImages && len(referencedImages) > 0 {
		copyBuf := make([]byte, streamCopyBufSize)
		var localRefs, stagingRefs []referencedGalleryImage
		for _, ref := range referencedImages {
			if ref.staging {
				stagingRefs = append(stagingRefs, ref)
			} else {
				localRefs = append(localRefs, ref)
			}
		}
		if len(localRefs) > 0 && strings.TrimSpace(opts.ImagesDir) != "" {
			imgStaged, imgCount, imgBytes, imgErr := stageReferencedGalleryImages(
				ctx, opts.ImagesDir, "images/", stageRoot, localRefs, limits, len(stagedFiles), totalBytes, copyBuf,
			)
			if imgErr != nil {
				return LogicBackupSummary{}, imgErr
			}
			stagedFiles = append(stagedFiles, imgStaged...)
			imageCount += imgCount
			imageBytes += imgBytes
			totalBytes += imgBytes
		}
		if len(stagingRefs) > 0 && strings.TrimSpace(opts.StagingDir) != "" {
			stgStaged, stgCount, stgBytes, stgErr := stageReferencedGalleryImages(
				ctx, opts.StagingDir, "staging/", stageRoot, stagingRefs, limits, len(stagedFiles), totalBytes, copyBuf,
			)
			if stgErr != nil {
				return LogicBackupSummary{}, stgErr
			}
			stagedFiles = append(stagedFiles, stgStaged...)
			imageCount += stgCount
			imageBytes += stgBytes
			totalBytes += stgBytes
		}
	}
	// 原图与暂存文件均已冻结至私有暂存区，提前恢复后台媒体工作器，无需等待后续 ZIP/age 压缩落盘。
	resumeMediaWorkers()

	sort.Slice(stagedFiles, func(i, j int) bool {
		return stagedFiles[i].archiveName < stagedFiles[j].archiveName
	})

	// 预先计算所有待写入条目的大小与 SHA-256 以便确定稳定 BackupID/文件名，随后流式写入归档。
	// 为避免两次读盘，在流式写 ZIP 时实时计算 SHA-256，最后再确定 BackupID 并写入 manifest.json。
	encrypted := opts.Passphrase != ""
	var recipient *age.ScryptRecipient
	if encrypted {
		recipient, err = newAgeScryptRecipient(opts.Passphrase)
		if err != nil {
			return LogicBackupSummary{}, err
		}
	}

	tmpSuffix := ".zip.tmp"
	if encrypted {
		tmpSuffix = ".zip.age.tmp"
	}
	tmpPath := filepath.Join(backupDir, fmt.Sprintf(".jovemage-logic-%d-%d%s", os.Getpid(), backupTmpSeq.Add(1), tmpSuffix))
	tmpFile, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, backupFilePerm)
	if err != nil {
		return LogicBackupSummary{}, errors.New("backup: failed to create temporary backup archive")
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	archiveHash := sha256.New()
	hashedFile := io.MultiWriter(tmpFile, archiveHash)

	var (
		ageWriter io.WriteCloser
		zw        *zip.Writer
	)
	if encrypted {
		ageWriter, err = age.Encrypt(hashedFile, recipient)
		if err != nil {
			_ = tmpFile.Close()
			return LogicBackupSummary{}, errors.New("backup: failed to initialize age encryption stream")
		}
		zw = zip.NewWriter(ageWriter)
	} else {
		zw = zip.NewWriter(hashedFile)
	}

	closeWriters := func() {
		if zw != nil {
			_ = zw.Close()
		}
		if ageWriter != nil {
			_ = ageWriter.Close()
		}
		_ = tmpFile.Close()
	}

	copyBuf := make([]byte, streamCopyBufSize)
	manifestEntries := make([]ManifestEntry, 0, len(stagedFiles))
	var writtenTotal int64

	for _, sf := range stagedFiles {
		if err := checkCtx(ctx); err != nil {
			closeWriters()
			return LogicBackupSummary{}, err
		}
		entrySize, shaHex, streamErr := streamFileIntoZIP(zw, sf.archiveName, sf.stagedPath, now, limits.MaxEntryBytes, copyBuf)
		if streamErr != nil {
			closeWriters()
			return LogicBackupSummary{}, streamErr
		}
		writtenTotal += entrySize
		if writtenTotal > limits.MaxTotalBytes {
			closeWriters()
			return LogicBackupSummary{}, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		manifestEntries = append(manifestEntries, ManifestEntry{
			Name:   sf.archiveName,
			Size:   entrySize,
			SHA256: shaHex,
		})
	}

	backupID, fileName := allocateLogicBackupIdentity(
		backupDir, tsLabel, createdAt, appVersion, mode, opts.IsSafetySnapshot, encrypted, manifestEntries,
	)
	manifest := LogicManifest{
		FormatVersion:    LogicFormatVersion,
		BackupID:         backupID,
		CreatedAt:        createdAt,
		AppVersion:       appVersion,
		SchemaVersion:    opts.Store.SchemaVersion(),
		SourceBackend:    opts.Store.BackendName(),
		Mode:             mode,
		IncludeImages:    opts.IncludeImages,
		IsSafetySnapshot: opts.IsSafetySnapshot,
		DomainCounts:     domainCounts,
		ImageCount:       imageCount,
		ImageBytes:       imageBytes,
		Files:            manifestEntries,
	}
	manifestBytes, err := marshalLogicManifest(manifest)
	if err != nil {
		closeWriters()
		return LogicBackupSummary{}, errors.New("backup: failed to encode logic manifest")
	}
	if int64(len(manifestBytes)) > effectiveManifestLimit(limits) {
		closeWriters()
		return LogicBackupSummary{}, fmt.Errorf("%w: manifest exceeds maximum allowed size", ErrArchiveSecurity)
	}
	if err := writeZIPFile(zw, ManifestFileName, manifestBytes, now); err != nil {
		closeWriters()
		return LogicBackupSummary{}, err
	}

	if err := zw.Close(); err != nil {
		if ageWriter != nil {
			_ = ageWriter.Close()
		}
		_ = tmpFile.Close()
		return LogicBackupSummary{}, errors.New("backup: failed to finalize zip stream")
	}
	if ageWriter != nil {
		if err := ageWriter.Close(); err != nil {
			_ = tmpFile.Close()
			return LogicBackupSummary{}, errors.New("backup: failed to finalize age encryption stream")
		}
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return LogicBackupSummary{}, errors.New("backup: failed to sync backup archive")
	}
	info, err := tmpFile.Stat()
	if err != nil {
		_ = tmpFile.Close()
		return LogicBackupSummary{}, errors.New("backup: failed to stat backup archive")
	}
	if err := tmpFile.Close(); err != nil {
		return LogicBackupSummary{}, errors.New("backup: failed to close backup archive")
	}
	if err := checkCtx(ctx); err != nil {
		return LogicBackupSummary{}, err
	}
	if !opts.IsSafetySnapshot && (IsRestoreInProgress() || opts.Store.IsMaintenance()) {
		return LogicBackupSummary{}, ErrRestoreInProgress
	}

	_ = os.Chmod(tmpPath, backupFilePerm)
	targetPath := filepath.Join(backupDir, fileName)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return LogicBackupSummary{}, errors.New("backup: failed to commit backup archive")
	}
	cleanupTmp = false

	return LogicBackupSummary{
		ID:               manifest.BackupID,
		FileName:         fileName,
		FormatVersion:    LogicFormatVersion,
		CreatedAt:        manifest.CreatedAt,
		AppVersion:       manifest.AppVersion,
		SchemaVersion:    manifest.SchemaVersion,
		SourceBackend:    manifest.SourceBackend,
		Mode:             manifest.Mode,
		IncludeImages:    manifest.IncludeImages,
		Encrypted:        encrypted,
		SizeBytes:        info.Size(),
		FileCount:        len(manifest.Files),
		DomainCounts:     cloneInt64Map(domainCounts),
		Domains:          deriveLogicDomains(domainCounts, imageCount),
		SHA256:           hex.EncodeToString(archiveHash.Sum(nil)),
		IsSafetySnapshot: opts.IsSafetySnapshot,
	}, nil
}

// exportConsistentLogicDatabase 在单个只读事务内完成设置白名单与 11 张业务表的分块流式导出，
// 返回前保证只读事务已完全提交/关闭并归还数据库连接。
func exportConsistentLogicDatabase(
	ctx context.Context,
	opts LogicCreateOptions,
	stageRoot string,
	limits Limits,
) ([]stagedSourceFile, map[string]int64, []referencedGalleryImage, int64, error) {
	unlock := func() {}
	if opts.Coordinator != nil {
		unlock = opts.Coordinator.LockSnapshot()
	}
	defer unlock()

	if err := checkCtx(ctx); err != nil {
		return nil, nil, nil, 0, err
	}

	staged := make([]stagedSourceFile, 0, len(logicTableOrder)+1)
	var totalBytes int64

	// 1. 导出严格白名单业务设置 settings/business_settings.json。
	bizSettings := extractBusinessSettings(opts.ConfigStore)
	settingsBytes, err := marshalPrettyJSON(bizSettings)
	if err != nil {
		return nil, nil, nil, 0, errors.New("backup: failed to encode business settings")
	}
	if int64(len(settingsBytes)) > limits.MaxEntryBytes {
		return nil, nil, nil, 0, fmt.Errorf("%w: business settings exceed maximum entry size", ErrArchiveSecurity)
	}
	settingsStagePath := filepath.Join(stageRoot, filepath.FromSlash(logicBusinessSettingsEntry))
	if err := writePrivateFile(settingsStagePath, settingsBytes); err != nil {
		return nil, nil, nil, 0, errors.New("backup: failed to stage business settings")
	}
	staged = append(staged, stagedSourceFile{
		archiveName: logicBusinessSettingsEntry,
		stagedPath:  settingsStagePath,
	})
	totalBytes += int64(len(settingsBytes))
	if totalBytes > limits.MaxTotalBytes {
		return nil, nil, nil, 0, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
	}

	// 2. 开启单个一致只读数据库事务（SQLite 使用只读事务快照；MySQL/PostgreSQL 使用 REPEATABLE READ + READ ONLY）。
	txOpts := &sql.TxOptions{ReadOnly: true}
	backend := strings.ToLower(strings.TrimSpace(opts.Store.BackendName()))
	if backend == storage.BackendMySQL || backend == storage.BackendPostgres {
		txOpts.Isolation = sql.LevelRepeatableRead
	}
	tx := opts.Store.DB().WithContext(ctx).Begin(txOpts)
	if tx.Error != nil {
		return nil, nil, nil, 0, fmt.Errorf("backup: failed to start consistent read transaction: %w", tx.Error)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	domainCounts := make(map[string]int64, len(logicTableOrder))
	var referencedImages []referencedGalleryImage

	for _, tableKey := range logicTableOrder {
		if err := checkCtx(ctx); err != nil {
			return nil, nil, nil, 0, err
		}
		if len(staged)+1+1 > limits.MaxArchiveEntries {
			return nil, nil, nil, 0, fmt.Errorf("%w: too many archive entries", ErrArchiveSecurity)
		}
		archiveName := "tables/" + tableKey + ".ndjson"
		stagePath := filepath.Join(stageRoot, filepath.FromSlash(archiveName))
		rowCount, fileBytes, extraImgs, expErr := exportTableNDJSON(ctx, tx, tableKey, stagePath, limits.MaxEntryBytes, opts.IncludeImages)
		if expErr != nil {
			return nil, nil, nil, 0, expErr
		}
		totalBytes += fileBytes
		if totalBytes > limits.MaxTotalBytes {
			return nil, nil, nil, 0, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		domainCounts[tableKey] = rowCount
		staged = append(staged, stagedSourceFile{
			archiveName: archiveName,
			stagedPath:  stagePath,
		})
		if len(extraImgs) > 0 {
			referencedImages = append(referencedImages, extraImgs...)
		}
	}

	// 显式立即关闭只读事务，确保后续磁盘图片读取不持有任何数据库连接。
	_ = tx.Rollback()
	return staged, domainCounts, referencedImages, totalBytes, nil
}

// exportTableNDJSON 使用 keyset 分页（每批 500 行）将指定业务表流式写入 NDJSON 暂存文件，
// 同时剥离数据库内部自增 SeqID（置 0），确保跨库恢复时由目标引擎重新分配序列号。
func exportTableNDJSON(
	ctx context.Context,
	tx *gorm.DB,
	tableKey string,
	stagePath string,
	maxEntryBytes int64,
	collectGalleryImages bool,
) (int64, int64, []referencedGalleryImage, error) {
	if err := os.MkdirAll(filepath.Dir(stagePath), privateStageDirPerm); err != nil {
		return 0, 0, nil, errors.New("backup: failed to create table staging directory")
	}
	f, err := os.OpenFile(stagePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, backupFilePerm)
	if err != nil {
		return 0, 0, nil, errors.New("backup: failed to create table staging file")
	}
	bw := bufio.NewWriterSize(f, streamCopyBufSize)
	var (
		rowCount   int64
		totalBytes int64
		imgs       []referencedGalleryImage
	)

	writeLine := func(v any) error {
		line, mErr := json.Marshal(v)
		if mErr != nil {
			return fmt.Errorf("backup: failed to marshal %s row", tableKey)
		}
		lineLen := int64(len(line)) + 1
		if totalBytes+lineLen > maxEntryBytes {
			return fmt.Errorf("%w: table %s exceeds maximum entry size", ErrArchiveSecurity, tableKey)
		}
		if _, wErr := bw.Write(line); wErr != nil {
			return errors.New("backup: failed to write staged ndjson row")
		}
		if wErr := bw.WriteByte('\n'); wErr != nil {
			return errors.New("backup: failed to write staged ndjson newline")
		}
		totalBytes += lineLen
		rowCount++
		return nil
	}

	var exportErr error
	switch tableKey {
	case "domain_meta":
		var lastKey string
		first := true
		for {
			if exportErr = checkCtx(ctx); exportErr != nil {
				break
			}
			var batch []storage.DomainMetaRow
			q := tx.Order("domain ASC").Limit(logicExportChunkSize)
			if !first {
				q = q.Where("domain > ?", lastKey)
			}
			if exportErr = q.Find(&batch).Error; exportErr != nil {
				exportErr = fmt.Errorf("backup: failed to query domain_meta: %w", exportErr)
				break
			}
			if len(batch) == 0 {
				break
			}
			first = false
			for i := range batch {
				lastKey = batch[i].Domain
				if exportErr = writeLine(batch[i]); exportErr != nil {
					break
				}
			}
			if exportErr != nil || len(batch) < logicExportChunkSize {
				break
			}
		}

	case "system_policies":
		var lastKey string
		first := true
		for {
			if exportErr = checkCtx(ctx); exportErr != nil {
				break
			}
			var batch []storage.SystemPolicyRow
			q := tx.Order("policy_key ASC").Limit(logicExportChunkSize)
			if !first {
				q = q.Where("policy_key > ?", lastKey)
			}
			if exportErr = q.Find(&batch).Error; exportErr != nil {
				exportErr = fmt.Errorf("backup: failed to query system_policies: %w", exportErr)
				break
			}
			if len(batch) == 0 {
				break
			}
			first = false
			for i := range batch {
				lastKey = batch[i].PolicyKey
				if exportErr = writeLine(batch[i]); exportErr != nil {
					break
				}
			}
			if exportErr != nil || len(batch) < logicExportChunkSize {
				break
			}
		}

	case "account_groups":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.AccountGroupRow, error) {
			var batch []storage.AccountGroupRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.AccountGroupRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "accounts":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.AccountRow, error) {
			var batch []storage.AccountRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.AccountRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "auth_keys":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.AuthKeyRow, error) {
			var batch []storage.AuthKeyRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.AuthKeyRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "image_tasks":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.ImageTaskRow, error) {
			var batch []storage.ImageTaskRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.ImageTaskRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "dedup_facts":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.DedupFactRow, error) {
			var batch []storage.DedupFactRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.DedupFactRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "channel_usage":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.ChannelUsageRow, error) {
			var batch []storage.ChannelUsageRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.ChannelUsageRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "gallery_items":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.GalleryItemRow, error) {
			var batch []storage.GalleryItemRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.GalleryItemRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			if collectGalleryImages {
				if r.LocalAvailable && strings.TrimSpace(r.Rel) != "" {
					imgs = append(imgs, referencedGalleryImage{rel: strings.TrimSpace(r.Rel), staging: false})
				} else if !r.LocalAvailable && r.StagingAvailable && !r.WebDAVAvailable {
					// P4：完整备份不遗漏仍是唯一原图的待补传私有暂存件（StagingPath 为空时回退 Rel），远端独有原图不自动下载。
					stagingRel := strings.TrimSpace(r.StagingPath)
					if stagingRel == "" {
						stagingRel = strings.TrimSpace(r.Rel)
					}
					if stagingRel != "" {
						imgs = append(imgs, referencedGalleryImage{rel: stagingRel, staging: true})
					}
				}
			}
			return seq
		}, writeLine)

	case "gallery_tags":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.GalleryTagRow, error) {
			var batch []storage.GalleryTagRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.GalleryTagRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "media_sync_jobs":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.MediaSyncJobRow, error) {
			var batch []storage.MediaSyncJobRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.MediaSyncJobRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	case "call_logs":
		exportErr = streamSeqTable(ctx, tx, func(lastSeq uint64) ([]storage.CallLogRow, error) {
			var batch []storage.CallLogRow
			err := tx.Where("seq_id > ?", lastSeq).Order("seq_id ASC").Limit(logicExportChunkSize).Find(&batch).Error
			return batch, err
		}, func(r *storage.CallLogRow) uint64 {
			seq := r.SeqID
			r.SeqID = 0
			return seq
		}, writeLine)

	default:
		exportErr = fmt.Errorf("backup: unknown table key %q", tableKey)
	}

	flushErr := bw.Flush()
	closeErr := f.Close()
	if exportErr != nil {
		_ = os.Remove(stagePath)
		return 0, 0, nil, exportErr
	}
	if flushErr != nil || closeErr != nil {
		_ = os.Remove(stagePath)
		return 0, 0, nil, errors.New("backup: failed to finalize staged table file")
	}
	return rowCount, totalBytes, imgs, nil
}

func streamSeqTable[T any](
	ctx context.Context,
	tx *gorm.DB,
	fetch func(lastSeq uint64) ([]T, error),
	stripSeq func(*T) uint64,
	writeLine func(any) error,
) error {
	_ = tx
	var lastSeq uint64
	for {
		if err := checkCtx(ctx); err != nil {
			return err
		}
		batch, err := fetch(lastSeq)
		if err != nil {
			return fmt.Errorf("backup: failed to stream table rows: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}
		for i := range batch {
			lastSeq = stripSeq(&batch[i])
			if err := writeLine(batch[i]); err != nil {
				return err
			}
		}
		if len(batch) < logicExportChunkSize {
			return nil
		}
	}
}

// stageReferencedGalleryImages 仅将导出 gallery_items 引用且本地存在、非符号链接、非缩略图的原图冻结到 staging 目录。
func stageReferencedGalleryImages(
	ctx context.Context,
	sourceDir string,
	archivePrefix string,
	stageRoot string,
	refs []referencedGalleryImage,
	limits Limits,
	existingEntries int,
	existingTotalBytes int64,
	copyBuf []byte,
) ([]stagedSourceFile, int64, int64, error) {
	info, err := os.Lstat(sourceDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, 0, nil
		}
		return nil, 0, 0, errors.New("backup: failed to inspect images directory")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, 0, 0, fmt.Errorf("%w: images_dir must be a regular directory", ErrArchiveSecurity)
	}

	seen := make(map[string]struct{}, len(refs))
	uniqueRels := make([]string, 0, len(refs))
	for _, ref := range refs {
		normRel, normErr := normalizeArchiveRelativePath(ref.rel)
		if normErr != nil || !isAllowedLogicImageRel(normRel) {
			return nil, 0, 0, fmt.Errorf("%w: unsafe gallery image path", ErrArchiveSecurity)
		}
		if _, dup := seen[normRel]; dup {
			continue
		}
		seen[normRel] = struct{}{}
		uniqueRels = append(uniqueRels, normRel)
	}
	sort.Strings(uniqueRels)

	staged := make([]stagedSourceFile, 0, len(uniqueRels))
	var (
		imageCount int64
		imageBytes int64
		totalBytes = existingTotalBytes
	)

	for _, normRel := range uniqueRels {
		if err := checkCtx(ctx); err != nil {
			return nil, 0, 0, err
		}
		srcPath := filepath.Join(sourceDir, filepath.FromSlash(normRel))
		exists, fSize, symErr := inspectRegularNonSymlinkPath(sourceDir, normRel)
		if symErr != nil {
			return nil, 0, 0, symErr
		}
		if !exists {
			continue
		}
		if existingEntries+len(staged)+1+1 > limits.MaxArchiveEntries {
			return nil, 0, 0, fmt.Errorf("%w: too many archive entries", ErrArchiveSecurity)
		}
		if fSize > limits.MaxEntryBytes {
			return nil, 0, 0, fmt.Errorf("%w: image file exceeds maximum allowed size", ErrArchiveSecurity)
		}

		archiveName := archivePrefix + normRel
		stagePath := filepath.Join(stageRoot, filepath.FromSlash(archiveName))
		if err := os.MkdirAll(filepath.Dir(stagePath), privateStageDirPerm); err != nil {
			return nil, 0, 0, errors.New("backup: failed to prepare image staging directory")
		}
		var stagedSize int64
		if linkErr := os.Link(srcPath, stagePath); linkErr == nil {
			stagedSize = fSize
		} else {
			written, copyErr := copyFileBoundedPrivate(srcPath, stagePath, limits.MaxEntryBytes, copyBuf)
			if copyErr != nil {
				return nil, 0, 0, copyErr
			}
			stagedSize = written
		}
		totalBytes += stagedSize
		if totalBytes > limits.MaxTotalBytes {
			return nil, 0, 0, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		staged = append(staged, stagedSourceFile{
			archiveName: archiveName,
			stagedPath:  stagePath,
		})
		imageCount++
		imageBytes += stagedSize
	}

	return staged, imageCount, imageBytes, nil
}

// inspectRegularNonSymlinkPath 逐段核查 rootDir 下 normRel 路径不包含任何符号链接，
// 若目标文件不存在返回 (false, 0, nil)，若为符号链接或非常规文件则返回 ErrArchiveSecurity。
func inspectRegularNonSymlinkPath(rootDir, normRel string) (bool, int64, error) {
	parts := strings.Split(normRel, "/")
	curr := rootDir
	for i, part := range parts {
		curr = filepath.Join(curr, part)
		info, err := os.Lstat(curr)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, 0, nil
			}
			return false, 0, errors.New("backup: failed to inspect image path")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, 0, fmt.Errorf("%w: symlink inside images directory is forbidden", ErrArchiveSecurity)
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return false, 0, fmt.Errorf("%w: non-directory parent in image path", ErrArchiveSecurity)
			}
		} else {
			if !info.Mode().IsRegular() {
				return false, 0, fmt.Errorf("%w: image path is not a regular file", ErrArchiveSecurity)
			}
			return true, info.Size(), nil
		}
	}
	return false, 0, nil
}

func copyFileBoundedPrivate(srcPath, dstPath string, maxBytes int64, copyBuf []byte) (int64, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, errors.New("backup: failed to open source file")
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, backupFilePerm)
	if err != nil {
		return 0, errors.New("backup: failed to create staged file")
	}
	written, copyErr := io.CopyBuffer(dst, io.LimitReader(src, maxBytes+1), copyBuf)
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dstPath)
		return 0, errors.New("backup: failed to copy source file to staging")
	}
	if written > maxBytes {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("%w: source file exceeds maximum allowed size", ErrArchiveSecurity)
	}
	return written, nil
}

// ListLogicBackups 扫描 backupDir 下的 jovemage-v3 逻辑备份（含明文 .zip 与加密 .zip.age），
// 按创建时间倒序返回脱敏摘要列表；自动跳过旧版 jovemage-v2 与非归档文件，绝不泄露敏感内容。
func ListLogicBackups(backupDir string) ([]LogicBackupSummary, error) {
	dir := strings.TrimSpace(backupDir)
	if dir == "" {
		return []LogicBackupSummary{}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []LogicBackupSummary{}, nil
		}
		return nil, errors.New("backup: failed to read backup directory")
	}

	copyBuf := make([]byte, streamCopyBufSize)
	summaries := make([]LogicBackupSummary, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		lower := strings.ToLower(name)
		fullPath := filepath.Join(dir, name)
		switch {
		case strings.HasSuffix(lower, ".zip.age"):
			enc, headErr := isAgeEncryptedFile(fullPath)
			if headErr != nil || !enc {
				continue
			}
			_, shaHex, hErr := hashFileStream(fullPath, copyBuf)
			if hErr != nil {
				continue
			}
			id := name[:len(name)-len(".zip.age")]
			createdAt := inferCreatedAtFromFileName(id, info.ModTime())
			summaries = append(summaries, LogicBackupSummary{
				ID:               id,
				FileName:         name,
				FormatVersion:    LogicFormatVersion,
				CreatedAt:        createdAt,
				Encrypted:        true,
				SizeBytes:        info.Size(),
				Domains:          []string{},
				SHA256:           shaHex,
				IsSafetySnapshot: strings.HasPrefix(lower, "jovemage-safety-"),
			})

		case strings.HasSuffix(lower, ".zip"):
			summary, ok := inspectPlainLogicZipSummary(fullPath, name, info.Size(), copyBuf)
			if !ok {
				continue
			}
			summaries = append(summaries, summary)
		}
	}

	sort.SliceStable(summaries, func(i, j int) bool {
		ti, okI := parseRFC3339(summaries[i].CreatedAt)
		tj, okJ := parseRFC3339(summaries[j].CreatedAt)
		if okI && okJ && !ti.Equal(tj) {
			return ti.After(tj)
		}
		if summaries[i].CreatedAt != summaries[j].CreatedAt {
			return summaries[i].CreatedAt > summaries[j].CreatedAt
		}
		return summaries[i].FileName > summaries[j].FileName
	})
	return summaries, nil
}

func inspectPlainLogicZipSummary(fullPath, fileName string, sizeBytes int64, copyBuf []byte) (LogicBackupSummary, bool) {
	zr, err := zip.OpenReader(fullPath)
	if err != nil {
		return LogicBackupSummary{}, false
	}
	defer zr.Close()

	var manifestZF *zip.File
	for _, zf := range zr.File {
		if zf.Name == ManifestFileName {
			if manifestZF != nil {
				return LogicBackupSummary{}, false
			}
			manifestZF = zf
		}
	}
	if manifestZF == nil || !manifestZF.Mode().IsRegular() {
		return LogicBackupSummary{}, false
	}
	raw, err := readBoundedZIPEntry(manifestZF, DefaultMaxManifestBytes)
	if err != nil {
		return LogicBackupSummary{}, false
	}
	var manifest LogicManifest
	if err := jsonio.Unmarshal(raw, &manifest); err != nil {
		return LogicBackupSummary{}, false
	}
	if manifest.FormatVersion != LogicFormatVersion {
		return LogicBackupSummary{}, false
	}
	for _, item := range manifest.Files {
		safeName, pathErr := validateSafeArchiveEntryPath(item.Name)
		if pathErr != nil || !isAllowedLogicArchivePath(safeName, manifest.IncludeImages) {
			return LogicBackupSummary{}, false
		}
	}
	_, shaHex, hErr := hashFileStream(fullPath, copyBuf)
	if hErr != nil {
		return LogicBackupSummary{}, false
	}

	id := strings.TrimSpace(manifest.BackupID)
	if id == "" {
		id = strings.TrimSuffix(fileName, filepath.Ext(fileName))
	}
	return LogicBackupSummary{
		ID:               id,
		FileName:         fileName,
		FormatVersion:    manifest.FormatVersion,
		CreatedAt:        strings.TrimSpace(manifest.CreatedAt),
		AppVersion:       strings.TrimSpace(manifest.AppVersion),
		SchemaVersion:    manifest.SchemaVersion,
		SourceBackend:    strings.TrimSpace(manifest.SourceBackend),
		Mode:             strings.TrimSpace(manifest.Mode),
		IncludeImages:    manifest.IncludeImages,
		Encrypted:        false,
		SizeBytes:        sizeBytes,
		FileCount:        len(manifest.Files),
		DomainCounts:     cloneInt64Map(manifest.DomainCounts),
		Domains:          deriveLogicDomains(manifest.DomainCounts, manifest.ImageCount),
		SHA256:           shaHex,
		IsSafetySnapshot: manifest.IsSafetySnapshot || strings.HasPrefix(strings.ToLower(fileName), "jovemage-safety-"),
	}, true
}

// ResolveLogicArchivePath 根据备份 ID 或文件名安全定位 backupDir 内的逻辑归档文件路径，
// 严防路径穿越、绝对路径、隐藏文件、Windows 盘符/ADS 冒号与符号链接。
func ResolveLogicArchivePath(backupDir, idOrFileName string) (fullPath string, fileName string, err error) {
	dir := strings.TrimSpace(backupDir)
	token := strings.TrimSpace(idOrFileName)
	if dir == "" || token == "" {
		return "", "", fmt.Errorf("%w: invalid archive identifier", ErrArchiveSecurity)
	}
	if strings.ContainsAny(token, "/\\:\x00") || strings.HasPrefix(token, ".") || token == ".." || isWindowsReservedName(token) {
		return "", "", fmt.Errorf("%w: unsafe archive identifier", ErrArchiveSecurity)
	}

	absDir, absErr := filepath.Abs(dir)
	if absErr != nil {
		return "", "", fmt.Errorf("%w: invalid backup directory", ErrArchiveSecurity)
	}
	cleanAbsDir := filepath.Clean(absDir)

	var candidates []string
	lower := strings.ToLower(token)
	if strings.HasSuffix(lower, ".zip") || strings.HasSuffix(lower, ".zip.age") {
		candidates = []string{token}
	} else {
		candidates = []string{token + ".zip", token + ".zip.age"}
	}

	for _, cand := range candidates {
		if filepath.Base(cand) != cand || strings.ContainsAny(cand, "/\\:\x00") {
			return "", "", fmt.Errorf("%w: unsafe archive filename", ErrArchiveSecurity)
		}
		p := filepath.Join(dir, cand)
		absP, pErr := filepath.Abs(p)
		if pErr != nil {
			return "", "", fmt.Errorf("%w: invalid archive path", ErrArchiveSecurity)
		}
		cleanAbsP := filepath.Clean(absP)
		if filepath.Dir(cleanAbsP) != cleanAbsDir || filepath.Base(cleanAbsP) != cand {
			return "", "", fmt.Errorf("%w: archive path escapes backup directory", ErrArchiveSecurity)
		}
		info, statErr := os.Lstat(p)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return "", "", errors.New("backup: failed to inspect archive file")
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", "", fmt.Errorf("%w: archive path is not a regular file", ErrArchiveSecurity)
		}
		return p, cand, nil
	}

	// 若调用方传入上传归档内部的 manifest.backup_id（与落盘文件名不同），
	// 仅轻量扫描 backupDir 直接子级常规 .zip 的 manifest.json（不做整包 SHA-256 读盘）；
	// 仅在唯一命中时返回，多文件共享同一 backup_id 时显式拒绝静默消歧。
	if !strings.HasSuffix(lower, ".zip") && !strings.HasSuffix(lower, ".zip.age") {
		entries, readErr := os.ReadDir(dir)
		if readErr == nil {
			type matchedArchive struct {
				fullPath string
				fileName string
			}
			var matches []matchedArchive
			for _, entry := range entries {
				cand := entry.Name()
				if entry.IsDir() || strings.HasPrefix(cand, ".") {
					continue
				}
				lowerCand := strings.ToLower(cand)
				if !strings.HasSuffix(lowerCand, ".zip") || strings.HasSuffix(lowerCand, ".zip.age") {
					continue
				}
				if filepath.Base(cand) != cand || strings.ContainsAny(cand, "/\\:\x00") {
					continue
				}
				p := filepath.Join(dir, cand)
				absP, pErr := filepath.Abs(p)
				if pErr != nil {
					continue
				}
				cleanAbsP := filepath.Clean(absP)
				if filepath.Dir(cleanAbsP) != cleanAbsDir || filepath.Base(cleanAbsP) != cand {
					continue
				}
				info, statErr := os.Lstat(p)
				if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
					continue
				}
				manifestID, ok := readPlainLogicZipBackupID(p)
				if ok && manifestID == token {
					matches = append(matches, matchedArchive{fullPath: p, fileName: cand})
					if len(matches) > 1 {
						return "", "", fmt.Errorf("%w: ambiguous backup_id, specify file_name", ErrArchiveSecurity)
					}
				}
			}
			if len(matches) == 1 {
				return matches[0].fullPath, matches[0].fileName, nil
			}
		}
	}
	return "", "", os.ErrNotExist
}

// readPlainLogicZipBackupID 轻量读取明文 jovemage-v3 ZIP 根目录 manifest.json 中的 backup_id，
// 绝不扫描整个归档或计算整包 SHA-256。
func readPlainLogicZipBackupID(fullPath string) (string, bool) {
	zr, err := zip.OpenReader(fullPath)
	if err != nil {
		return "", false
	}
	defer zr.Close()
	manifestLimit := effectiveManifestLimit((Limits{}).Normalize())
	for _, f := range zr.File {
		if f.Name != "manifest.json" {
			continue
		}
		if f.UncompressedSize64 > uint64(manifestLimit) {
			return "", false
		}
		rc, openErr := f.Open()
		if openErr != nil {
			return "", false
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, manifestLimit+1))
		_ = rc.Close()
		if readErr != nil || int64(len(data)) > manifestLimit {
			return "", false
		}
		var manifest LogicManifest
		if unmarshalErr := json.Unmarshal(data, &manifest); unmarshalErr != nil {
			return "", false
		}
		if strings.TrimSpace(manifest.FormatVersion) != LogicFormatVersion {
			return "", false
		}
		id := strings.TrimSpace(manifest.BackupID)
		if id == "" {
			return "", false
		}
		return id, true
	}
	return "", false
}

// SaveUploadedLogicArchive 将上传流按上限单遍写入私有 0700 暂存目录的 0600 临时文件，
// 同时计算精确 SHA-256 摘要，避免整包读入内存。调用方负责调用返回的 cleanup 函数。
func SaveUploadedLogicArchive(
	ctx context.Context,
	stagingBaseDir string,
	r io.Reader,
	maxBytes int64,
) (stagedPath string, archiveSHA256 string, sizeBytes int64, cleanup func(), err error) {
	noop := func() {}
	if err := checkCtx(ctx); err != nil {
		return "", "", 0, noop, err
	}
	if r == nil {
		return "", "", 0, noop, errors.New("backup: upload reader is required")
	}
	if maxBytes <= 0 {
		maxBytes = maxDecryptedArchiveBytes(DefaultLimits())
	}

	base := strings.TrimSpace(stagingBaseDir)
	if base != "" {
		if mkErr := os.MkdirAll(base, 0o755); mkErr != nil {
			return "", "", 0, noop, errors.New("backup: failed to prepare upload staging directory")
		}
	}
	stageDir, err := os.MkdirTemp(base, ".jovemage-upload-*")
	if err != nil {
		return "", "", 0, noop, errors.New("backup: failed to create upload staging directory")
	}
	_ = os.Chmod(stageDir, privateStageDirPerm)
	clean := func() {
		_ = os.RemoveAll(stageDir)
	}

	dstPath := filepath.Join(stageDir, "uploaded.archive")
	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, backupFilePerm)
	if err != nil {
		clean()
		return "", "", 0, noop, errors.New("backup: failed to create uploaded archive file")
	}

	h := sha256.New()
	copyBuf := make([]byte, streamCopyBufSize)
	written, copyErr := io.CopyBuffer(io.MultiWriter(dst, h), io.LimitReader(r, maxBytes+1), copyBuf)
	syncErr := error(nil)
	if copyErr == nil {
		syncErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		clean()
		return "", "", 0, noop, errors.New("backup: failed to persist uploaded archive")
	}
	if written > maxBytes {
		clean()
		return "", "", 0, noop, fmt.Errorf("%w: uploaded archive exceeds maximum allowed size", ErrArchiveSecurity)
	}
	return dstPath, hex.EncodeToString(h.Sum(nil)), written, clean, nil
}

// newAgeScryptRecipient 创建基于密码的 filippo.io/age scrypt 加密接收方（严禁在错误中回显密码）。
func newAgeScryptRecipient(passphrase string) (*age.ScryptRecipient, error) {
	if passphrase == "" {
		return nil, ErrPasswordRequired
	}
	r, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, errors.New("backup: failed to initialize age passphrase recipient")
	}
	if ageScryptWorkFactor > 0 {
		r.SetWorkFactor(ageScryptWorkFactor)
	}
	return r, nil
}

// isAgeEncryptedFile 通过文件魔数头 "age-encryption.org/v1\n" 可靠识别加密归档。
func isAgeEncryptedFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	head := make([]byte, len(ageMagicHeader))
	n, readErr := io.ReadFull(f, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return false, readErr
	}
	return n == len(ageMagicHeader) && bytes.Equal(head, []byte(ageMagicHeader)), nil
}

// decryptAgeToTempZip 将 age 密文流式解密并完整认证至 EOF 写入 0600 临时 ZIP 文件；
// 严禁在任何错误消息中输出密码原文。
func decryptAgeToTempZip(
	ctx context.Context,
	srcPath string,
	dstZipPath string,
	passphrase string,
	maxPlainBytes int64,
	copyBuf []byte,
) (int64, error) {
	if err := checkCtx(ctx); err != nil {
		return 0, err
	}
	if passphrase == "" {
		return 0, ErrPasswordRequired
	}
	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return 0, ErrInvalidPassword
	}
	// 限制 scrypt 最大工作因子为 20，防止不可信 .age 文件通过超大工作因子诱发内存耗尽 DoS。
	identity.SetMaxWorkFactor(20)

	src, err := os.Open(srcPath)
	if err != nil {
		return 0, errors.New("backup: failed to open encrypted archive")
	}
	defer src.Close()

	plainReader, err := age.Decrypt(src, identity)
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if errors.As(err, &noMatch) || errors.Is(err, age.ErrIncorrectIdentity) {
			return 0, ErrInvalidPassword
		}
		return 0, fmt.Errorf("%w: encrypted archive header authentication failed", ErrIntegrityCheck)
	}

	dst, err := os.OpenFile(dstZipPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, backupFilePerm)
	if err != nil {
		return 0, errors.New("backup: failed to create decrypted staging archive")
	}

	// 必须完整读至 EOF，确保 age STREAM 末块认证标签通过后再开放 ZIP 解析。
	written, copyErr := io.CopyBuffer(dst, io.LimitReader(plainReader, maxPlainBytes+1), copyBuf)
	syncErr := error(nil)
	if copyErr == nil {
		syncErr = dst.Sync()
	}
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(dstZipPath)
		return 0, fmt.Errorf("%w: encrypted archive stream authentication failed", ErrIntegrityCheck)
	}
	if syncErr != nil || closeErr != nil {
		_ = os.Remove(dstZipPath)
		return 0, errors.New("backup: failed to finalize decrypted staging archive")
	}
	if written > maxPlainBytes {
		_ = os.Remove(dstZipPath)
		return 0, fmt.Errorf("%w: decrypted archive exceeds maximum allowed size", ErrArchiveSecurity)
	}
	return written, nil
}

func maxDecryptedArchiveBytes(limits Limits) int64 {
	const extraOverhead int64 = 32 << 20
	extra := limits.MaxManifestBytes + int64(limits.MaxArchiveEntries)*512 + extraOverhead
	if limits.MaxTotalBytes > (1<<62)-extra {
		return 1 << 62
	}
	return limits.MaxTotalBytes + extra
}

func isAllowedLogicArchivePath(name string, includeImages bool) bool {
	if name == logicBusinessSettingsEntry {
		return true
	}
	if strings.HasPrefix(name, "tables/") && strings.HasSuffix(name, ".ndjson") {
		key := strings.TrimSuffix(strings.TrimPrefix(name, "tables/"), ".ndjson")
		for _, allowed := range logicTableOrder {
			if key == allowed {
				return true
			}
		}
		return false
	}
	if includeImages && strings.HasPrefix(name, "images/") {
		rel := strings.TrimPrefix(name, "images/")
		return isAllowedLogicImageRel(rel)
	}
	if includeImages && strings.HasPrefix(name, "staging/") {
		rel := strings.TrimPrefix(name, "staging/")
		return isAllowedLogicImageRel(rel)
	}
	return false
}

func isAllowedLogicImageRel(rel string) bool {
	if rel == "" {
		return false
	}
	norm, err := normalizeArchiveRelativePath(rel)
	if err != nil || norm != rel {
		return false
	}
	parts := strings.Split(norm, "/")
	for i, part := range parts {
		if i < len(parts)-1 {
			if isExcludedDirName(part) {
				return false
			}
		} else if isExcludedBackupFileName(part) {
			return false
		}
	}
	return true
}

func allocateLogicBackupIdentity(
	backupDir, tsLabel, createdAt, appVersion, mode string,
	isSafetySnapshot, encrypted bool,
	entries []ManifestEntry,
) (backupID, fileName string) {
	prefix := "jovemage-backup"
	if isSafetySnapshot {
		prefix = "jovemage-safety"
	}
	suffix := ".zip"
	if encrypted {
		suffix = ".zip.age"
	}
	for nonce := 0; ; nonce++ {
		h := sha256.New()
		_, _ = io.WriteString(h, LogicFormatVersion+"\n"+createdAt+"\n"+appVersion+"\n"+mode+"\n")
		if encrypted {
			_, _ = io.WriteString(h, "encrypted\n")
		}
		if isSafetySnapshot {
			_, _ = io.WriteString(h, "safety\n")
		}
		if nonce > 0 {
			_, _ = io.WriteString(h, strconv.Itoa(nonce)+"\n")
		}
		for _, e := range entries {
			_, _ = io.WriteString(h, fmt.Sprintf("%s:%d:%s\n", e.Name, e.Size, e.SHA256))
		}
		shortSHA := hex.EncodeToString(h.Sum(nil))[:8]
		backupID = fmt.Sprintf("%s-%s-%s", prefix, tsLabel, shortSHA)
		fileName = backupID + suffix
		// 同时校验 .zip 与 .zip.age 均不存在，杜绝同秒创建明文/密文归档产生相同 backupID 导致解析歧义。
		_, zipErr := os.Lstat(filepath.Join(backupDir, backupID+".zip"))
		_, ageErr := os.Lstat(filepath.Join(backupDir, backupID+".zip.age"))
		if errors.Is(zipErr, os.ErrNotExist) && errors.Is(ageErr, os.ErrNotExist) {
			return backupID, fileName
		}
		if nonce >= 64 {
			var rnd [8]byte
			_, _ = rand.Read(rnd[:])
			backupID = fmt.Sprintf("%s-%s-%s", prefix, tsLabel, hex.EncodeToString(rnd[:])[:8])
			return backupID, backupID + suffix
		}
	}
}

func inferCreatedAtFromFileName(id string, fallbackModTime time.Time) string {
	parts := strings.Split(id, "-")
	for _, p := range parts {
		if len(p) == len("20060102T150405Z") && strings.HasSuffix(p, "Z") {
			if t, err := time.Parse("20060102T150405Z", p); err == nil {
				return t.UTC().Format(time.RFC3339)
			}
		}
	}
	return fallbackModTime.UTC().Format(time.RFC3339)
}

func deriveLogicDomains(domainCounts map[string]int64, imageCount int64) []string {
	seen := map[string]struct{}{"settings": {}}
	for k, c := range domainCounts {
		if c > 0 {
			seen[k] = struct{}{}
		}
	}
	if imageCount > 0 {
		seen["images"] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func marshalLogicManifest(m LogicManifest) ([]byte, error) {
	if m.Files == nil {
		m.Files = []ManifestEntry{}
	}
	if m.DomainCounts == nil {
		m.DomainCounts = map[string]int64{}
	}
	return marshalPrettyJSON(m)
}

func marshalPrettyJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writePrivateFile(path string, payload []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), privateStageDirPerm); err != nil {
		return err
	}
	return os.WriteFile(path, payload, backupFilePerm)
}

func cloneInt64Map(src map[string]int64) map[string]int64 {
	if src == nil {
		return map[string]int64{}
	}
	out := make(map[string]int64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
