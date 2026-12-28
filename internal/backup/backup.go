// Package backup 实现 JoveMage 纯 Go 同版本备份导出、脱敏列表查询与隔离演练恢复。
//
// 设计契约（对应 PRD R1, R4, AC4 与 design.md「持久化、重启与回退」）：
//   - 备份归档固定使用 FormatVersion = "jovemage-v2"，根目录必须包含 manifest.json。
//   - 仅收集本版本允许的业务文件（config.json、data 下 7 类业务数据文件与 data/images/** 原图），
//     严禁打包 register.json、*.bak、*.tmp、*.txn、*.generation*、会话数据或 go_migrate/**；
//     若源 DataDir 检测到 register.json 或 go_migrate，直接拒绝导出。
//   - Create 与 Restore 严格共用同一套 Limits（单文件上限、总未压缩上限、总条目数上限、
//     manifest 上限），杜绝生成系统自身无法恢复的归档；Create 采用「短时独占快照锁冻结 staging
//     + 锁外单遍流式写临时 ZIP + fsync + 原子 rename」路径，消除双倍内存峰值与跨文件撕裂快照。
//   - List 与 Create/Restore 返回值及错误信息严格脱敏，绝不返回配置明文、管理员口令哈希、
//     API Key、上游账号 Token 或代理凭据。
//   - Restore 强制保护在用目录（目标非空或目标配置文件已存在时返回 ErrTargetNotEmpty），
//     先在独立临时演练目录（staging dir）完成全部路径防穿越、大小上限、manifest 版本、
//     逐条目字节长度与 SHA-256、JSON 语法及顶层结构校验，全部通过后再原子落盘到目标路径。
package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// FormatVersion 是当前纯 Go 备份归档的唯一受支持格式版本标识。
	FormatVersion = "jovemage-v2"
	// ManifestFileName 是备份 ZIP 根目录下的清单文件名。
	ManifestFileName = "manifest.json"

	// DefaultMaxEntryBytes 是单个归档条目的默认最大未压缩字节数（128 MiB）。
	DefaultMaxEntryBytes int64 = 128 << 20
	// DefaultMaxTotalBytes 是整包归档的默认最大总未压缩字节数（4 GiB）。
	DefaultMaxTotalBytes int64 = 4 << 30
	// DefaultMaxArchiveEntries 是单包最大条目数上限（含 manifest.json），防止异常多文件耗尽资源。
	DefaultMaxArchiveEntries = 50000
	// DefaultMaxManifestBytes 是 manifest.json 的最大字节数上限（4 MiB）。
	DefaultMaxManifestBytes int64 = 4 << 20

	// streamCopyBufSize 是流式复制与摘要计算复用的固定缓冲区大小（32 KiB）。
	streamCopyBufSize = 32 << 10
)

var (
	// ErrIncompatibleFormat 表示归档缺少 manifest.json 或 FormatVersion 不匹配本版本。
	ErrIncompatibleFormat = errors.New("backup: incompatible backup format")
	// ErrTargetNotEmpty 表示恢复目标数据目录非空或目标配置文件已存在，拒绝覆盖在用目录。
	ErrTargetNotEmpty = errors.New("backup: target data directory or config path is not empty")
	// ErrLegacySource 表示源数据目录含旧版 register.json 或 go_migrate，拒绝打包为 v2 备份。
	ErrLegacySource = errors.New("backup: legacy data directory cannot be exported")
	// ErrIntegrityCheck 表示归档条目缺失、多余、长度/SHA-256 校验失败或 JSON 语法/结构非法。
	ErrIntegrityCheck = errors.New("backup: archive integrity verification failed")
	// ErrArchiveSecurity 表示归档存在路径穿越、重复条目、非法符号链接或超出资源限制。
	ErrArchiveSecurity = errors.New("backup: archive security constraint violated")

	backupTmpSeq atomic.Uint64

	// onFileStagedHook 仅供包内并发一致性测试在快照阶段每个文件冻结后注入同步点，生产恒为 nil。
	onFileStagedHook func(archiveName string)
)

// Limits 定义 Create 与 Restore 严格共用的资源与安全上限。
// 任意非正字段在 Normalize() 时自动回退到对应的默认常量。
type Limits struct {
	MaxEntryBytes     int64
	MaxTotalBytes     int64
	MaxArchiveEntries int
	MaxManifestBytes  int64
}

// DefaultLimits 返回备份创建与恢复共用的默认上限配置。
func DefaultLimits() Limits {
	return Limits{
		MaxEntryBytes:     DefaultMaxEntryBytes,
		MaxTotalBytes:     DefaultMaxTotalBytes,
		MaxArchiveEntries: DefaultMaxArchiveEntries,
		MaxManifestBytes:  DefaultMaxManifestBytes,
	}
}

// Normalize 将 Limits 中的零值或负值字段填充为默认值。
func (l Limits) Normalize() Limits {
	if l.MaxEntryBytes <= 0 {
		l.MaxEntryBytes = DefaultMaxEntryBytes
	}
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = DefaultMaxTotalBytes
	}
	if l.MaxArchiveEntries <= 0 {
		l.MaxArchiveEntries = DefaultMaxArchiveEntries
	}
	if l.MaxManifestBytes <= 0 {
		l.MaxManifestBytes = DefaultMaxManifestBytes
	}
	return l
}

func resolveLimits(explicit Limits, legacyMaxEntry, legacyMaxTotal int64) Limits {
	if explicit.MaxEntryBytes <= 0 && legacyMaxEntry > 0 {
		explicit.MaxEntryBytes = legacyMaxEntry
	}
	if explicit.MaxTotalBytes <= 0 && legacyMaxTotal > 0 {
		explicit.MaxTotalBytes = legacyMaxTotal
	}
	return explicit.Normalize()
}

// allowedDataTopFiles 是 DataDir 顶层允许纳入 v2 备份的本版业务数据文件白名单。
var allowedDataTopFiles = []string{
	"accounts.json",
	"auth_keys.json",
	"channel_usage.json",
	"image_index.json",
	"image_tags.json",
	"image_tasks.json",
	"logs.jsonl",
}

// ManifestEntry 记录备份包内单个业务文件的相对归档路径、字节大小与 SHA-256 摘要。
type ManifestEntry struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest 是写入备份包根目录 manifest.json 的版本与完整性清单。
type Manifest struct {
	FormatVersion string          `json:"format_version"`
	BackupID      string          `json:"backup_id"`
	CreatedAt     string          `json:"created_at"`
	AppVersion    string          `json:"app_version,omitempty"`
	Files         []ManifestEntry `json:"files"`
}

// BackupSummary 是对外返回的单条备份脱敏摘要（不含任何配置原文或凭据）。
type BackupSummary struct {
	ID            string   `json:"id"`
	FileName      string   `json:"file_name"`
	FormatVersion string   `json:"format_version"`
	CreatedAt     string   `json:"created_at"`
	AppVersion    string   `json:"app_version,omitempty"`
	SizeBytes     int64    `json:"size_bytes"`
	FileCount     int      `json:"file_count"`
	Domains       []string `json:"domains"`
}

// CreateOptions 控制 Create 的导出源、一致性快照锁、安全限制与落盘目录。
type CreateOptions struct {
	BackupDir     string
	DataDir       string
	ConfigPath    string
	AppVersion    string
	Now           time.Time
	Coordinator   *SnapshotCoordinator
	SnapshotLock  sync.Locker
	Limits        Limits
	MaxEntryBytes int64
	MaxTotalBytes int64
}

// RestoreOptions 控制 Restore 的归档输入、恢复目标与安全阈值。
type RestoreOptions struct {
	ArchivePath      string
	ArchiveBytes     []byte
	TargetDataDir    string
	TargetConfigPath string
	Limits           Limits
	MaxEntryBytes    int64
	MaxTotalBytes    int64
}

// RestoreResult 描述一次隔离演练校验并恢复成功后的脱敏结果。
type RestoreResult struct {
	BackupID      string   `json:"backup_id"`
	FormatVersion string   `json:"format_version"`
	CreatedAt     string   `json:"created_at"`
	AppVersion    string   `json:"app_version,omitempty"`
	RestoredFiles int      `json:"restored_files"`
	Domains       []string `json:"domains"`
}

type stagedSourceFile struct {
	archiveName string
	stagedPath  string
}

// Create 校验源目录合法性，在独占快照锁保护下冻结一致性业务文件与图片清单，
// 随后立即释放锁并将冻结后的文件流式压缩写入临时 ZIP、fsync 后原子重命名落盘到
// <BackupDir>/jovemage-backup-<timestamp>-<shortsha>.zip。
func Create(ctx context.Context, opts CreateOptions) (BackupSummary, error) {
	if err := checkCtx(ctx); err != nil {
		return BackupSummary{}, err
	}
	backupDir := strings.TrimSpace(opts.BackupDir)
	if backupDir == "" {
		return BackupSummary{}, errors.New("backup: backup_dir is required")
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	configPath := strings.TrimSpace(opts.ConfigPath)
	if dataDir == "" && configPath == "" {
		return BackupSummary{}, errors.New("backup: data_dir or config_path is required")
	}

	limits := resolveLimits(opts.Limits, opts.MaxEntryBytes, opts.MaxTotalBytes)

	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return BackupSummary{}, errors.New("backup: failed to prepare backup directory")
	}

	stageRoot, err := os.MkdirTemp(backupDir, ".jovemage-backup-stage-*")
	if err != nil {
		return BackupSummary{}, errors.New("backup: failed to initialize backup staging directory")
	}
	defer func() {
		_ = os.RemoveAll(stageRoot)
	}()

	// 第一阶段：在独占快照锁内完成源目录门禁校验与业务状态/图片冻结，确保所有跨文件状态
	// （config.json / accounts.json / auth_keys.json / channel_usage.json / image_index.json /
	// image_tags.json / image_tasks.json / logs.jsonl / data/images/**）来自同一一致性时间点，
	// 随后立即释放快照锁，把耗时的流式压缩与磁盘同步移至锁外执行。
	stagedFiles, err := freezeConsistentSnapshot(ctx, opts, stageRoot, dataDir, configPath, limits)
	if err != nil {
		return BackupSummary{}, err
	}

	sort.Slice(stagedFiles, func(i, j int) bool {
		return stagedFiles[i].archiveName < stagedFiles[j].archiveName
	})

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	createdAt := now.Format(time.RFC3339)
	tsLabel := now.Format("20060102T150405Z")
	appVersion := strings.TrimSpace(opts.AppVersion)

	// 第二阶段：锁外单遍流式写入 backupDir 内同目录临时 ZIP 文件，逐文件边压缩边算 SHA-256，
	// 严格复核单文件、总字节与 manifest 上限，fsync 关闭后原子 rename 到最终归档路径。
	tmpZipPath := filepath.Join(backupDir, fmt.Sprintf(".jovemage-backup-%d-%d.zip.tmp", os.Getpid(), backupTmpSeq.Add(1)))
	tmpFile, err := os.OpenFile(tmpZipPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return BackupSummary{}, errors.New("backup: failed to create temporary backup archive")
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpZipPath)
		}
	}()

	zw := zip.NewWriter(tmpFile)
	copyBuf := make([]byte, streamCopyBufSize)
	manifestEntries := make([]ManifestEntry, 0, len(stagedFiles))
	var totalBytes int64

	for _, sf := range stagedFiles {
		if err := checkCtx(ctx); err != nil {
			_ = zw.Close()
			_ = tmpFile.Close()
			return BackupSummary{}, err
		}
		entrySize, shaHex, streamErr := streamFileIntoZIP(zw, sf.archiveName, sf.stagedPath, now, limits.MaxEntryBytes, copyBuf)
		if streamErr != nil {
			_ = zw.Close()
			_ = tmpFile.Close()
			return BackupSummary{}, streamErr
		}
		totalBytes += entrySize
		if totalBytes > limits.MaxTotalBytes {
			_ = zw.Close()
			_ = tmpFile.Close()
			return BackupSummary{}, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		manifestEntries = append(manifestEntries, ManifestEntry{
			Name:   sf.archiveName,
			Size:   entrySize,
			SHA256: shaHex,
		})
	}

	backupID, fileName := allocateBackupIdentity(backupDir, tsLabel, createdAt, appVersion, manifestEntries)
	manifest := Manifest{
		FormatVersion: FormatVersion,
		BackupID:      backupID,
		CreatedAt:     createdAt,
		AppVersion:    appVersion,
		Files:         manifestEntries,
	}
	manifestBytes, err := marshalManifest(manifest)
	if err != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		return BackupSummary{}, errors.New("backup: failed to encode manifest")
	}
	manifestLimit := effectiveManifestLimit(limits)
	if int64(len(manifestBytes)) > manifestLimit {
		_ = zw.Close()
		_ = tmpFile.Close()
		return BackupSummary{}, fmt.Errorf("%w: manifest exceeds maximum allowed size", ErrArchiveSecurity)
	}
	if err := writeZIPFile(zw, ManifestFileName, manifestBytes, now); err != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		return BackupSummary{}, err
	}
	if err := zw.Close(); err != nil {
		_ = tmpFile.Close()
		return BackupSummary{}, errors.New("backup: failed to finalize zip archive")
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return BackupSummary{}, errors.New("backup: failed to sync backup archive")
	}
	info, err := tmpFile.Stat()
	if err != nil {
		_ = tmpFile.Close()
		return BackupSummary{}, errors.New("backup: failed to stat backup archive")
	}
	if err := tmpFile.Close(); err != nil {
		return BackupSummary{}, errors.New("backup: failed to close backup archive")
	}
	if err := checkCtx(ctx); err != nil {
		return BackupSummary{}, err
	}

	targetPath := filepath.Join(backupDir, fileName)
	if err := os.Rename(tmpZipPath, targetPath); err != nil {
		return BackupSummary{}, errors.New("backup: failed to commit backup archive")
	}
	cleanupTmp = false

	return BackupSummary{
		ID:            manifest.BackupID,
		FileName:      fileName,
		FormatVersion: FormatVersion,
		CreatedAt:     manifest.CreatedAt,
		AppVersion:    manifest.AppVersion,
		SizeBytes:     info.Size(),
		FileCount:     len(manifest.Files),
		Domains:       deriveDomains(manifest.Files),
	}, nil
}

func acquireSnapshotLock(opts CreateOptions) func() {
	if opts.Coordinator != nil {
		return opts.Coordinator.LockSnapshot()
	}
	if opts.SnapshotLock != nil {
		opts.SnapshotLock.Lock()
		var once sync.Once
		return func() {
			once.Do(opts.SnapshotLock.Unlock)
		}
	}
	return func() {}
}

// freezeConsistentSnapshot 在独占快照锁保护下冻结全部允许导出的业务状态文件与图片文件到
// stageRoot，同时实施与 Restore 严格一致的数量与字节大小上限校验。
func freezeConsistentSnapshot(
	ctx context.Context,
	opts CreateOptions,
	stageRoot, dataDir, configPath string,
	limits Limits,
) ([]stagedSourceFile, error) {
	unlock := acquireSnapshotLock(opts)
	defer unlock()

	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if dataDir != "" {
		if err := storage.CheckFreshDataDir(dataDir); err != nil {
			if errors.Is(err, storage.ErrLegacyDataDir) {
				return nil, fmt.Errorf("%w: legacy files detected in data_dir", ErrLegacySource)
			}
			return nil, fmt.Errorf("backup: invalid data_dir")
		}
	}

	copyBuf := make([]byte, streamCopyBufSize)
	staged := make([]stagedSourceFile, 0, 16)
	var totalBytes int64
	checkEntryCount := func(nextCount int) error {
		// 计入最终写入的 manifest.json 条目，确保与 Restore 的 len(zr.File) <= MaxArchiveEntries 完全对称。
		if nextCount+1 > limits.MaxArchiveEntries {
			return fmt.Errorf("%w: too many archive entries", ErrArchiveSecurity)
		}
		return nil
	}

	if configPath != "" {
		item, size, ok, err := stageSourceBusinessFile(configPath, "config.json", stageRoot, true, limits.MaxEntryBytes, copyBuf)
		if err != nil {
			return nil, err
		}
		if ok {
			if err := checkEntryCount(len(staged) + 1); err != nil {
				return nil, err
			}
			totalBytes += size
			if totalBytes > limits.MaxTotalBytes {
				return nil, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
			}
			staged = append(staged, item)
			notifyFileStaged(item.archiveName)
		}
	}

	if dataDir != "" {
		for _, topName := range allowedDataTopFiles {
			if err := checkCtx(ctx); err != nil {
				return nil, err
			}
			srcPath := filepath.Join(dataDir, topName)
			archiveName := "data/" + topName
			isJSON := strings.HasSuffix(topName, ".json")
			item, size, ok, err := stageSourceBusinessFile(srcPath, archiveName, stageRoot, isJSON, limits.MaxEntryBytes, copyBuf)
			if err != nil {
				return nil, err
			}
			if ok {
				if err := checkEntryCount(len(staged) + 1); err != nil {
					return nil, err
				}
				totalBytes += size
				if totalBytes > limits.MaxTotalBytes {
					return nil, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
				}
				staged = append(staged, item)
				notifyFileStaged(item.archiveName)
			}
		}

		imageFiles, err := stageDataImages(ctx, dataDir, stageRoot, limits, len(staged), totalBytes, copyBuf)
		if err != nil {
			return nil, err
		}
		staged = append(staged, imageFiles...)
	}

	return staged, nil
}

func notifyFileStaged(archiveName string) {
	if hook := onFileStagedHook; hook != nil {
		hook(archiveName)
	}
}

func effectiveManifestLimit(limits Limits) int64 {
	manifestLimit := limits.MaxManifestBytes
	if limits.MaxEntryBytes < manifestLimit {
		manifestLimit = limits.MaxEntryBytes
	}
	return manifestLimit
}

// List 扫描 backupDir 下的 .zip 归档，读取其 manifest.json 返回按创建时间倒序的脱敏摘要列表。
// 备份目录尚不存在时返回空切片与 nil error；非本版或损坏的 zip 自动跳过，绝不泄露文件内容。
func List(backupDir string) ([]BackupSummary, error) {
	dir := strings.TrimSpace(backupDir)
	if dir == "" {
		return []BackupSummary{}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []BackupSummary{}, nil
		}
		return nil, errors.New("backup: failed to read backup directory")
	}

	summaries := make([]BackupSummary, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".zip") {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		summary, ok := inspectBackupFile(filepath.Join(dir, name), name, info.Size())
		if !ok {
			continue
		}
		summaries = append(summaries, summary)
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

// Restore 在独立临时演练目录中完成备份归档的全部安全、版本、SHA-256 与 JSON 语法/结构校验，
// 确认无误且目标目录为空、目标配置文件不存在后，原子写入/移动到 TargetDataDir 与 TargetConfigPath。
func Restore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	if err := checkCtx(ctx); err != nil {
		return RestoreResult{}, err
	}
	targetDataDir := strings.TrimSpace(opts.TargetDataDir)
	if targetDataDir == "" {
		return RestoreResult{}, errors.New("backup: target_data_dir is required")
	}
	targetConfigPath := strings.TrimSpace(opts.TargetConfigPath)

	if err := ensureTargetsEmpty(targetDataDir, targetConfigPath); err != nil {
		return RestoreResult{}, err
	}

	limits := resolveLimits(opts.Limits, opts.MaxEntryBytes, opts.MaxTotalBytes)

	zr, closeFn, err := openRestoreArchive(opts)
	if err != nil {
		return RestoreResult{}, err
	}
	defer closeFn()

	if len(zr.File) > limits.MaxArchiveEntries {
		return RestoreResult{}, fmt.Errorf("%w: too many archive entries", ErrArchiveSecurity)
	}

	// 第一阶段：遍历所有 ZIP 条目，做防 zip-slip 路径安全、符号链接与重复条目检查。
	zipFiles := make(map[string]*zip.File, len(zr.File))
	for _, zf := range zr.File {
		safeName, pathErr := validateSafeArchiveEntryPath(zf.Name)
		if pathErr != nil {
			return RestoreResult{}, pathErr
		}
		if zf.FileInfo().IsDir() || zf.Mode()&os.ModeSymlink != 0 || !zf.Mode().IsRegular() {
			return RestoreResult{}, fmt.Errorf("%w: non-regular entry in archive", ErrArchiveSecurity)
		}
		if _, dup := zipFiles[safeName]; dup {
			return RestoreResult{}, fmt.Errorf("%w: duplicate entry in archive", ErrArchiveSecurity)
		}
		zipFiles[safeName] = zf
	}

	// 第二阶段：版本门禁（必须包含 manifest.json 且 FormatVersion == "jovemage-v2"）。
	manifestZF, hasManifest := zipFiles[ManifestFileName]
	if !hasManifest {
		return RestoreResult{}, fmt.Errorf("%w: missing manifest.json", ErrIncompatibleFormat)
	}
	manifestLimit := effectiveManifestLimit(limits)
	manifestRaw, err := readBoundedZIPEntry(manifestZF, manifestLimit)
	if err != nil {
		return RestoreResult{}, err
	}
	var manifest Manifest
	if err := jsonio.Unmarshal(manifestRaw, &manifest); err != nil {
		return RestoreResult{}, fmt.Errorf("%w: invalid manifest.json", ErrIncompatibleFormat)
	}
	if manifest.FormatVersion != FormatVersion {
		return RestoreResult{}, fmt.Errorf("%w: unsupported format version", ErrIncompatibleFormat)
	}

	// 第三阶段：校验 manifest 清单合法性，并核对归档内无多余未登记文件或 register.json。
	expectedEntries := make(map[string]ManifestEntry, len(manifest.Files))
	hasConfigEntry := false
	for _, item := range manifest.Files {
		safeName, pathErr := validateSafeArchiveEntryPath(item.Name)
		if pathErr != nil {
			return RestoreResult{}, pathErr
		}
		if !isAllowedArchiveBusinessPath(safeName) {
			return RestoreResult{}, fmt.Errorf("%w: disallowed archive entry path", ErrIntegrityCheck)
		}
		if _, dup := expectedEntries[safeName]; dup {
			return RestoreResult{}, fmt.Errorf("%w: duplicate entry in manifest", ErrIntegrityCheck)
		}
		if item.Size < 0 || item.Size > limits.MaxEntryBytes {
			return RestoreResult{}, fmt.Errorf("%w: entry size out of bounds", ErrArchiveSecurity)
		}
		if !isLowerOrUpperHex64(item.SHA256) {
			return RestoreResult{}, fmt.Errorf("%w: invalid entry sha256 in manifest", ErrIntegrityCheck)
		}
		if safeName == "config.json" {
			hasConfigEntry = true
		}
		expectedEntries[safeName] = item
	}
	if hasConfigEntry && targetConfigPath == "" {
		return RestoreResult{}, errors.New("backup: target_config_path is required when archive contains config.json")
	}

	for name := range zipFiles {
		if name == ManifestFileName {
			continue
		}
		if _, ok := expectedEntries[name]; !ok {
			return RestoreResult{}, fmt.Errorf("%w: unregistered extra file in archive", ErrIntegrityCheck)
		}
	}
	for name := range expectedEntries {
		if _, ok := zipFiles[name]; !ok {
			return RestoreResult{}, fmt.Errorf("%w: manifest file missing from archive", ErrIntegrityCheck)
		}
	}

	// 第四阶段：流式解压到独立临时演练目录（staging dir），完成长度、SHA-256 与 JSON 语法/结构全量校验。
	stageRoot, err := createStagingDir(targetDataDir)
	if err != nil {
		return RestoreResult{}, errors.New("backup: failed to initialize staging directory")
	}
	defer func() {
		_ = os.RemoveAll(stageRoot)
	}()

	var totalExtracted int64
	sortedNames := make([]string, 0, len(expectedEntries))
	for name := range expectedEntries {
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	copyBuf := make([]byte, streamCopyBufSize)
	for _, name := range sortedNames {
		if err := checkCtx(ctx); err != nil {
			return RestoreResult{}, err
		}
		expected := expectedEntries[name]
		zf := zipFiles[name]
		stagePath := filepath.Join(stageRoot, filepath.FromSlash(name))

		entrySize, actualSHA, extractErr := extractZIPEntryToStage(zf, stagePath, limits.MaxEntryBytes, copyBuf)
		if extractErr != nil {
			return RestoreResult{}, extractErr
		}
		totalExtracted += entrySize
		if totalExtracted > limits.MaxTotalBytes {
			return RestoreResult{}, fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		if entrySize != expected.Size {
			return RestoreResult{}, fmt.Errorf("%w: file size mismatch", ErrIntegrityCheck)
		}
		if !strings.EqualFold(actualSHA, expected.SHA256) {
			return RestoreResult{}, fmt.Errorf("%w: sha256 checksum mismatch", ErrIntegrityCheck)
		}
		if strings.HasSuffix(name, ".json") {
			payload, readErr := os.ReadFile(stagePath)
			if readErr != nil {
				return RestoreResult{}, fmt.Errorf("%w: staged file read-back verification failed", ErrIntegrityCheck)
			}
			if !strings.EqualFold(sha256HexBytes(payload), expected.SHA256) {
				return RestoreResult{}, fmt.Errorf("%w: staged file read-back verification failed", ErrIntegrityCheck)
			}
			if err := validateRestoredJSONPayload(name, payload); err != nil {
				return RestoreResult{}, err
			}
		} else {
			rbSize, rbSHA, rbErr := hashFileStream(stagePath, copyBuf)
			if rbErr != nil || rbSize != expected.Size || !strings.EqualFold(rbSHA, expected.SHA256) {
				return RestoreResult{}, fmt.Errorf("%w: staged file read-back verification failed", ErrIntegrityCheck)
			}
		}
	}

	// 第五阶段：演练校验全部通过，复核目标仍为空后原子落盘/移动到 TargetDataDir 与 TargetConfigPath。
	if err := checkCtx(ctx); err != nil {
		return RestoreResult{}, err
	}
	if err := ensureTargetsEmpty(targetDataDir, targetConfigPath); err != nil {
		return RestoreResult{}, err
	}
	if err := commitStagedRestore(ctx, stageRoot, sortedNames, targetDataDir, targetConfigPath, copyBuf); err != nil {
		return RestoreResult{}, err
	}

	return RestoreResult{
		BackupID:      manifest.BackupID,
		FormatVersion: manifest.FormatVersion,
		CreatedAt:     manifest.CreatedAt,
		AppVersion:    manifest.AppVersion,
		RestoredFiles: len(manifest.Files),
		Domains:       deriveDomains(manifest.Files),
	}, nil
}

func stageSourceBusinessFile(
	srcPath, archiveName, stageRoot string,
	requireValidJSON bool,
	maxEntryBytes int64,
	copyBuf []byte,
) (stagedSourceFile, int64, bool, error) {
	info, err := os.Lstat(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stagedSourceFile{}, 0, false, nil
		}
		return stagedSourceFile{}, 0, false, errors.New("backup: failed to stat source file")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return stagedSourceFile{}, 0, false, errors.New("backup: source business file is not a regular file")
	}
	if info.Size() > maxEntryBytes {
		return stagedSourceFile{}, 0, false, fmt.Errorf("%w: source file exceeds maximum allowed size", ErrArchiveSecurity)
	}

	stagePath := filepath.Join(stageRoot, filepath.FromSlash(archiveName))
	if err := os.MkdirAll(filepath.Dir(stagePath), 0o755); err != nil {
		return stagedSourceFile{}, 0, false, errors.New("backup: failed to create staging parent directory")
	}

	written, copyErr := copyFileBounded(srcPath, stagePath, maxEntryBytes, copyBuf)
	if copyErr != nil {
		return stagedSourceFile{}, 0, false, copyErr
	}
	if requireValidJSON {
		payload, readErr := os.ReadFile(stagePath)
		if readErr != nil {
			return stagedSourceFile{}, 0, false, errors.New("backup: failed to validate staged json file")
		}
		if err := validateRestoredJSONPayload(archiveName, payload); err != nil {
			return stagedSourceFile{}, 0, false, err
		}
	}
	return stagedSourceFile{
		archiveName: archiveName,
		stagedPath:  stagePath,
	}, written, true, nil
}

func stageDataImages(
	ctx context.Context,
	dataDir, stageRoot string,
	limits Limits,
	existingCount int,
	existingTotalBytes int64,
	copyBuf []byte,
) ([]stagedSourceFile, error) {
	imagesRoot := filepath.Join(dataDir, "images")
	info, err := os.Lstat(imagesRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errors.New("backup: failed to inspect images directory")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("backup: images path must be a regular directory")
	}

	var out []stagedSourceFile
	totalBytes := existingTotalBytes
	walkErr := filepath.WalkDir(imagesRoot, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return errors.New("backup: failed to walk images directory")
		}
		if err := checkCtx(ctx); err != nil {
			return err
		}
		if curr == imagesRoot {
			return nil
		}
		base := d.Name()
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("backup: symlink inside images directory is not allowed")
		}
		if d.IsDir() {
			if isExcludedDirName(base) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || isExcludedBackupFileName(base) {
			return nil
		}
		rel, relErr := filepath.Rel(imagesRoot, curr)
		if relErr != nil {
			return errors.New("backup: invalid image relative path")
		}
		normRel, normErr := normalizeArchiveRelativePath(filepath.ToSlash(rel))
		if normErr != nil {
			return errors.New("backup: unsafe image relative path")
		}
		// 校验条目数上限（包含 manifest.json）。
		if existingCount+len(out)+1+1 > limits.MaxArchiveEntries {
			return fmt.Errorf("%w: too many archive entries", ErrArchiveSecurity)
		}
		finfo, infoErr := d.Info()
		if infoErr != nil {
			return errors.New("backup: failed to inspect image file")
		}
		if finfo.Size() > limits.MaxEntryBytes {
			return fmt.Errorf("%w: image file exceeds maximum allowed size", ErrArchiveSecurity)
		}

		archiveName := "data/images/" + normRel
		stagePath := filepath.Join(stageRoot, filepath.FromSlash(archiveName))
		if err := os.MkdirAll(filepath.Dir(stagePath), 0o755); err != nil {
			return errors.New("backup: failed to prepare image staging directory")
		}

		// 优先同文件系统硬链接冻结图片 inode（零拷贝、毫秒级释放快照锁）；
		// 跨设备或不支持硬链接时自动回退为受限流式拷贝，保证锁释放后文件不被并发删改影响。
		var stagedSize int64
		if linkErr := os.Link(curr, stagePath); linkErr == nil {
			stagedSize = finfo.Size()
		} else {
			written, copyErr := copyFileBounded(curr, stagePath, limits.MaxEntryBytes, copyBuf)
			if copyErr != nil {
				return copyErr
			}
			stagedSize = written
		}
		totalBytes += stagedSize
		if totalBytes > limits.MaxTotalBytes {
			return fmt.Errorf("%w: total uncompressed bytes exceed limit", ErrArchiveSecurity)
		}
		out = append(out, stagedSourceFile{
			archiveName: archiveName,
			stagedPath:  stagePath,
		})
		notifyFileStaged(archiveName)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return out, nil
}

func copyFileBounded(srcPath, dstPath string, maxBytes int64, copyBuf []byte) (int64, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, errors.New("backup: failed to open source file")
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, errors.New("backup: failed to create staged file")
	}
	written, copyErr := io.CopyBuffer(dst, io.LimitReader(src, maxBytes+1), copyBuf)
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return 0, errors.New("backup: failed to copy source file to staging")
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return 0, errors.New("backup: failed to finalize staged file")
	}
	if written > maxBytes {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("%w: source file exceeds maximum allowed size", ErrArchiveSecurity)
	}
	return written, nil
}

func streamFileIntoZIP(
	zw *zip.Writer,
	archiveName, srcPath string,
	modTime time.Time,
	maxEntryBytes int64,
	copyBuf []byte,
) (int64, string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return 0, "", errors.New("backup: failed to open staged file")
	}
	defer src.Close()

	hdr := &zip.FileHeader{
		Name:     archiveName,
		Method:   zip.Deflate,
		Modified: modTime,
	}
	hdr.SetMode(0o644)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return 0, "", errors.New("backup: failed to create zip entry")
	}

	h := sha256.New()
	written, copyErr := io.CopyBuffer(io.MultiWriter(w, h), io.LimitReader(src, maxEntryBytes+1), copyBuf)
	if copyErr != nil {
		return 0, "", errors.New("backup: failed to stream zip entry")
	}
	if written > maxEntryBytes {
		return 0, "", fmt.Errorf("%w: archive entry exceeds maximum allowed size", ErrArchiveSecurity)
	}
	return written, hex.EncodeToString(h.Sum(nil)), nil
}

func extractZIPEntryToStage(zf *zip.File, stagePath string, maxBytes int64, copyBuf []byte) (int64, string, error) {
	if maxBytes >= 0 && zf.UncompressedSize64 > uint64(maxBytes) {
		return 0, "", fmt.Errorf("%w: archive entry exceeds maximum allowed size", ErrArchiveSecurity)
	}
	rc, err := zf.Open()
	if err != nil {
		return 0, "", fmt.Errorf("%w: cannot open archive entry", ErrIntegrityCheck)
	}
	defer rc.Close()

	if err := os.MkdirAll(filepath.Dir(stagePath), 0o755); err != nil {
		return 0, "", errors.New("backup: failed to create staged parent directory")
	}
	dst, err := os.OpenFile(stagePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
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

func hashFileStream(path string, copyBuf []byte) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.CopyBuffer(h, f, copyBuf)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func isExcludedDirName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(lower, ".") ||
		lower == "go_migrate" ||
		lower == "sessions" ||
		lower == "session" ||
		lower == "thumbnails" ||
		lower == ".thumbs"
}

func isExcludedBackupFileName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.HasPrefix(trimmed, ".") {
		return true
	}
	lower := strings.ToLower(trimmed)
	if lower == "register.json" ||
		strings.HasPrefix(lower, "register.") ||
		strings.HasSuffix(lower, ".bak") ||
		strings.HasSuffix(lower, ".tmp") ||
		strings.HasSuffix(lower, ".txn") ||
		strings.HasSuffix(lower, ".old") ||
		strings.Contains(lower, ".generation") ||
		strings.Contains(lower, "session") {
		return true
	}
	return false
}

func allocateBackupIdentity(backupDir, tsLabel, createdAt, appVersion string, entries []ManifestEntry) (backupID, fileName string) {
	for nonce := 0; ; nonce++ {
		h := sha256.New()
		_, _ = io.WriteString(h, FormatVersion+"\n"+createdAt+"\n"+appVersion+"\n")
		if nonce > 0 {
			_, _ = io.WriteString(h, strconv.Itoa(nonce)+"\n")
		}
		for _, e := range entries {
			_, _ = io.WriteString(h, fmt.Sprintf("%s:%d:%s\n", e.Name, e.Size, e.SHA256))
		}
		shortSHA := hex.EncodeToString(h.Sum(nil))[:8]
		backupID = fmt.Sprintf("jovemage-backup-%s-%s", tsLabel, shortSHA)
		fileName = backupID + ".zip"
		if _, err := os.Lstat(filepath.Join(backupDir, fileName)); errors.Is(err, os.ErrNotExist) || nonce >= 64 {
			return backupID, fileName
		}
	}
}

func writeZIPFile(zw *zip.Writer, name string, payload []byte, modTime time.Time) error {
	hdr := &zip.FileHeader{
		Name:     name,
		Method:   zip.Deflate,
		Modified: modTime,
	}
	hdr.SetMode(0o644)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return errors.New("backup: failed to create zip entry")
	}
	if _, err := w.Write(payload); err != nil {
		return errors.New("backup: failed to write zip entry")
	}
	return nil
}

func marshalManifest(m Manifest) ([]byte, error) {
	if m.Files == nil {
		m.Files = []ManifestEntry{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func inspectBackupFile(fullPath, fileName string, sizeBytes int64) (BackupSummary, bool) {
	zr, err := zip.OpenReader(fullPath)
	if err != nil {
		return BackupSummary{}, false
	}
	defer zr.Close()

	var manifestZF *zip.File
	for _, zf := range zr.File {
		if zf.Name == ManifestFileName {
			if manifestZF != nil {
				return BackupSummary{}, false
			}
			manifestZF = zf
		}
	}
	if manifestZF == nil || !manifestZF.Mode().IsRegular() {
		return BackupSummary{}, false
	}
	raw, err := readBoundedZIPEntry(manifestZF, DefaultMaxManifestBytes)
	if err != nil {
		return BackupSummary{}, false
	}
	var manifest Manifest
	if err := jsonio.Unmarshal(raw, &manifest); err != nil {
		return BackupSummary{}, false
	}
	if manifest.FormatVersion != FormatVersion {
		return BackupSummary{}, false
	}
	for _, item := range manifest.Files {
		safeName, pathErr := validateSafeArchiveEntryPath(item.Name)
		if pathErr != nil || !isAllowedArchiveBusinessPath(safeName) {
			return BackupSummary{}, false
		}
	}

	id := strings.TrimSpace(manifest.BackupID)
	if id == "" {
		id = strings.TrimSuffix(fileName, filepath.Ext(fileName))
	}
	return BackupSummary{
		ID:            id,
		FileName:      fileName,
		FormatVersion: manifest.FormatVersion,
		CreatedAt:     strings.TrimSpace(manifest.CreatedAt),
		AppVersion:    strings.TrimSpace(manifest.AppVersion),
		SizeBytes:     sizeBytes,
		FileCount:     len(manifest.Files),
		Domains:       deriveDomains(manifest.Files),
	}, true
}

func openRestoreArchive(opts RestoreOptions) (*zip.Reader, func(), error) {
	if len(opts.ArchiveBytes) > 0 {
		zr, err := zip.NewReader(bytes.NewReader(opts.ArchiveBytes), int64(len(opts.ArchiveBytes)))
		if err != nil {
			return nil, nil, fmt.Errorf("%w: invalid zip byte stream", ErrIntegrityCheck)
		}
		return zr, func() {}, nil
	}
	archivePath := strings.TrimSpace(opts.ArchivePath)
	if archivePath == "" {
		return nil, nil, errors.New("backup: archive_path or archive_bytes is required")
	}
	f, err := os.Open(archivePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("backup: archive file not found")
		}
		return nil, nil, errors.New("backup: failed to open archive file")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("backup: archive path is not a regular file")
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%w: invalid zip archive", ErrIntegrityCheck)
	}
	return zr, func() { _ = f.Close() }, nil
}

func ensureTargetsEmpty(targetDataDir, targetConfigPath string) error {
	info, err := os.Lstat(targetDataDir)
	if err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: target_data_dir exists and is not an empty directory", ErrTargetNotEmpty)
		}
		entries, readErr := os.ReadDir(targetDataDir)
		if readErr != nil {
			return errors.New("backup: failed to inspect target_data_dir")
		}
		if len(entries) > 0 {
			return fmt.Errorf("%w: target_data_dir is not empty", ErrTargetNotEmpty)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("backup: failed to inspect target_data_dir")
	}

	if targetConfigPath != "" {
		if _, cfgErr := os.Lstat(targetConfigPath); cfgErr == nil {
			return fmt.Errorf("%w: target_config_path already exists", ErrTargetNotEmpty)
		} else if !errors.Is(cfgErr, os.ErrNotExist) {
			return errors.New("backup: failed to inspect target_config_path")
		}
	}
	return nil
}

func validateSafeArchiveEntryPath(raw string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", fmt.Errorf("%w: malformed archive entry path", ErrArchiveSecurity)
	}
	if strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: path traversal or absolute path in archive", ErrArchiveSecurity)
	}
	normalized, err := normalizeArchiveRelativePath(raw)
	if err != nil || normalized != raw {
		return "", fmt.Errorf("%w: unsafe archive entry path", ErrArchiveSecurity)
	}
	return normalized, nil
}

// normalizeArchiveRelativePath 规范化并校验归档内 POSIX 相对路径（拒绝绝对路径、盘符、
// 空段、`.`/`..`、NUL 字节与 Windows 保留设备名）。独立内置于 backup 包，避免 backup 反向依赖
// internal/media 导致 media 接入 SnapshotCoordinator 时出现循环导入。
func normalizeArchiveRelativePath(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", ErrArchiveSecurity
	}
	value = strings.ReplaceAll(value, "\\", "/")
	if filepath.IsAbs(value) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") ||
		(len(value) >= 2 && unicode.IsLetter(rune(value[0])) && value[1] == ':') {
		return "", ErrArchiveSecurity
	}
	parts := strings.Split(value, "/")
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0) {
			return "", ErrArchiveSecurity
		}
		if isWindowsReservedName(part) {
			return "", ErrArchiveSecurity
		}
		clean = append(clean, part)
	}
	if len(clean) == 0 {
		return "", ErrArchiveSecurity
	}
	return strings.Join(clean, "/"), nil
}

func isWindowsReservedName(part string) bool {
	name := part
	if i := strings.LastIndex(part, "."); i > 0 {
		name = part[:i]
	}
	switch strings.ToUpper(name) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func isAllowedArchiveBusinessPath(name string) bool {
	if name == "config.json" {
		return true
	}
	for _, allowed := range allowedDataTopFiles {
		if name == "data/"+allowed {
			return true
		}
	}
	if strings.HasPrefix(name, "data/images/") {
		rel := strings.TrimPrefix(name, "data/images/")
		if rel == "" {
			return false
		}
		if _, err := normalizeArchiveRelativePath(rel); err != nil {
			return false
		}
		parts := strings.Split(rel, "/")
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
	return false
}

func readBoundedZIPEntry(zf *zip.File, maxBytes int64) ([]byte, error) {
	if maxBytes >= 0 && zf.UncompressedSize64 > uint64(maxBytes) {
		return nil, fmt.Errorf("%w: archive entry exceeds maximum allowed size", ErrArchiveSecurity)
	}
	rc, err := zf.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: cannot open archive entry", ErrIntegrityCheck)
	}
	defer rc.Close()

	limited := io.LimitReader(rc, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decompress archive entry", ErrIntegrityCheck)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: archive entry uncompressed size exceeds limit", ErrArchiveSecurity)
	}
	return data, nil
}

func validateRestoredJSONPayload(archiveName string, raw []byte) error {
	var parsed any
	if err := jsonio.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("%w: invalid json syntax", ErrIntegrityCheck)
	}
	switch archiveName {
	case "config.json", "data/image_index.json", "data/image_tags.json":
		if _, ok := parsed.(map[string]any); !ok {
			return fmt.Errorf("%w: expected json object shape", ErrIntegrityCheck)
		}
	case "data/accounts.json", "data/channel_usage.json":
		if _, ok := parsed.([]any); !ok {
			return fmt.Errorf("%w: expected json array shape", ErrIntegrityCheck)
		}
	case "data/auth_keys.json":
		switch typed := parsed.(type) {
		case []any:
		case map[string]any:
			if _, ok := typed["items"].([]any); !ok {
				return fmt.Errorf("%w: auth_keys object must contain items array", ErrIntegrityCheck)
			}
		default:
			return fmt.Errorf("%w: invalid auth_keys json shape", ErrIntegrityCheck)
		}
	case "data/image_tasks.json":
		switch typed := parsed.(type) {
		case []any:
		case map[string]any:
			if _, ok := typed["tasks"].([]any); !ok {
				return fmt.Errorf("%w: image_tasks object must contain tasks array", ErrIntegrityCheck)
			}
		default:
			return fmt.Errorf("%w: invalid image_tasks json shape", ErrIntegrityCheck)
		}
	}
	return nil
}

func createStagingDir(targetDataDir string) (string, error) {
	absTarget, err := filepath.Abs(targetDataDir)
	if err == nil {
		parent := filepath.Dir(absTarget)
		if info, statErr := os.Stat(parent); statErr == nil && info.IsDir() {
			return os.MkdirTemp(parent, ".jovemage-restore-stage-*")
		}
	}
	return os.MkdirTemp("", "jovemage-restore-stage-*")
}

func commitStagedRestore(
	ctx context.Context,
	stageRoot string,
	sortedNames []string,
	targetDataDir, targetConfigPath string,
	copyBuf []byte,
) error {
	targetExisted := false
	if info, err := os.Stat(targetDataDir); err == nil && info.IsDir() {
		targetExisted = true
	}
	if err := os.MkdirAll(targetDataDir, 0o755); err != nil {
		return errors.New("backup: failed to create target_data_dir")
	}

	writtenPaths := make([]string, 0, len(sortedNames))
	rollback := func() {
		for i := len(writtenPaths) - 1; i >= 0; i-- {
			_ = os.Remove(writtenPaths[i])
		}
		if !targetExisted {
			_ = os.RemoveAll(targetDataDir)
		}
	}

	for _, name := range sortedNames {
		if err := checkCtx(ctx); err != nil {
			rollback()
			return err
		}
		stagedFile := filepath.Join(stageRoot, filepath.FromSlash(name))
		var destPath string
		if name == "config.json" {
			destPath = targetConfigPath
		} else if strings.HasPrefix(name, "data/") {
			relData := strings.TrimPrefix(name, "data/")
			destPath = filepath.Join(targetDataDir, filepath.FromSlash(relData))
		} else {
			rollback()
			return fmt.Errorf("%w: unexpected staged entry", ErrIntegrityCheck)
		}
		if err := commitSingleStagedFile(ctx, stagedFile, destPath, copyBuf); err != nil {
			rollback()
			return errors.New("backup: failed to commit restored file")
		}
		writtenPaths = append(writtenPaths, destPath)
	}
	return nil
}

func commitSingleStagedFile(ctx context.Context, stagedPath, destPath string, copyBuf []byte) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	// 优先同文件系统直接原子移动（零拷贝，适用于大容量图库恢复）；
	// 跨文件系统时回退为同目录临时文件流式复制 + fsync + 原子 rename。
	if err := os.Rename(stagedPath, destPath); err == nil {
		return nil
	}
	src, err := os.Open(stagedPath)
	if err != nil {
		return err
	}
	defer src.Close()

	tmpDest := filepath.Join(destDir, fmt.Sprintf(".%s.%d.%d.tmp", filepath.Base(destPath), os.Getpid(), backupTmpSeq.Add(1)))
	dst, err := os.OpenFile(tmpDest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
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
	if err := checkCtx(ctx); err != nil {
		_ = os.Remove(tmpDest)
		return err
	}
	if err := os.Rename(tmpDest, destPath); err != nil {
		_ = os.Remove(tmpDest)
		return err
	}
	return nil
}

func deriveDomains(entries []ManifestEntry) []string {
	seen := map[string]struct{}{}
	for _, entry := range entries {
		switch {
		case entry.Name == "config.json":
			seen["config"] = struct{}{}
		case entry.Name == "data/accounts.json":
			seen["accounts"] = struct{}{}
		case entry.Name == "data/auth_keys.json":
			seen["auth_keys"] = struct{}{}
		case entry.Name == "data/channel_usage.json":
			seen["channel_usage"] = struct{}{}
		case entry.Name == "data/image_tasks.json":
			seen["image_tasks"] = struct{}{}
		case entry.Name == "data/logs.jsonl":
			seen["logs"] = struct{}{}
		case entry.Name == "data/image_index.json" ||
			entry.Name == "data/image_tags.json" ||
			strings.HasPrefix(entry.Name, "data/images/"):
			seen["images"] = struct{}{}
		}
	}
	domains := make([]string, 0, len(seen))
	for d := range seen {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	return domains
}

func sha256HexBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func isLowerOrUpperHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func parseRFC3339(raw string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func checkCtx(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
