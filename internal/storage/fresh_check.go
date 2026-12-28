package storage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"context"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	// InstanceMarkerFile 保存于数据目录内，记录当前实例 ID、数据库类型与安装状态（不含任何密码或 DSN）。
	InstanceMarkerFile        = ".jovemage-instance.json"
	InstanceMarkerFormatVer   = 1
	InstallStateInstalling    = "installing"
	InstallStateInstalled     = "installed"
	DefaultSQLiteFileName     = "jovemage.db"
	instanceMarkerPerm        = 0o600
)

var (
	// ErrCorruptInstanceMarker 表示 .jovemage-instance.json 存在但损坏或字段非法，拒绝重新开放安装。
	ErrCorruptInstanceMarker = errors.New("storage: instance marker is corrupt")
	// ErrUnknownDataDir 表示数据目录非空且无合法实例标识，拒绝自动接管或覆盖未知内容。
	ErrUnknownDataDir = errors.New("storage: data directory contains unknown files without instance marker")
)

// DataDirState 描述数据目录的预检分类。
type DataDirState string

const (
	DataDirFresh      DataDirState = "fresh"
	DataDirInstalling DataDirState = "installing"
	DataDirInstalled  DataDirState = "installed"
)

// InstanceMarker 是落盘在 <data-dir>/.jovemage-instance.json 中的非敏感安装身份记录。
type InstanceMarker struct {
	FormatVersion int    `json:"format_version"`
	InstanceID    string `json:"instance_id"`
	Backend       string `json:"backend"`
	State         string `json:"state"`
	SchemaVersion int    `json:"schema_version"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// DataDirInspection 汇总 SQL 模式下的数据目录检查结果。
type DataDirInspection struct {
	DataDir string
	State   DataDirState
	Marker  *InstanceMarker
}

// legacyBusinessDataFiles 是旧版 Python 与纯 Go JSON 版本的数据文件清单：
// 全新安装门禁（AC6）发现任一文件即无损拒绝，绝不删除、改写或自动导入。
var legacyBusinessDataFiles = map[string]struct{}{
	"go_migrate":             {},
	"register.json":          {},
	"register.json.bak":      {},
	"accounts.json":          {},
	"accounts.json.bak":      {},
	"auth_keys.json":         {},
	"auth_keys.json.bak":     {},
	"channel_usage.json":     {},
	"channel_usage.json.bak": {},
	"image_tasks.json":       {},
	"image_tasks.json.bak":   {},
	"image_index.json":       {},
	"image_index.json.bak":   {},
	"image_tags.json":        {},
	"image_tags.json.bak":    {},
	"logs.jsonl":             {},
	"logs.jsonl.bak":         {},
}

// InspectSQLDataDir 对 SQL 模式数据目录执行无损分类预检（不创建目录、不修改任何既有文件）：
//   - 路径非法/为普通文件 -> ErrInvalidDataDir；
//   - 含旧版 Python/纯 Go JSON 业务文件或旧版快照归档 -> ErrLegacyDataDir；
//   - 含损坏的实例标识 -> ErrCorruptInstanceMarker；
//   - 无实例标识但目录非空（含不明文件或孤立 DB 文件） -> ErrUnknownDataDir；
//   - 含合法实例标识 -> 返回 DataDirInstalling 或 DataDirInstalled；
//   - 目录不存在或为空 -> 返回 DataDirFresh。
func InspectSQLDataDir(dataDir string) (DataDirInspection, error) {
	return InspectSQLDataDirWithConfig(dataDir, "")
}

// InspectSQLDataDirWithConfig 与 InspectSQLDataDir 相同，但当配置文件位于 dataDir 内部时，
// 允许当前实例自身的 configPath 及其 .bak 文件存在而不被误判为未知陌生文件。
func InspectSQLDataDirWithConfig(dataDir, configPath string) (DataDirInspection, error) {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		dir = "data"
	}
	cleaned := filepath.Clean(dir)
	if err := CheckFreshDataDir(cleaned); err != nil {
		return DataDirInspection{}, err
	}

	info, statErr := os.Stat(cleaned)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return DataDirInspection{DataDir: cleaned, State: DataDirFresh}, nil
		}
		return DataDirInspection{}, fmt.Errorf("%w: %v", ErrInvalidDataDir, statErr)
	}
	if !info.IsDir() {
		return DataDirInspection{}, ErrInvalidDataDir
	}

	entries, err := os.ReadDir(cleaned)
	if err != nil {
		return DataDirInspection{}, fmt.Errorf("%w: %v", ErrInvalidDataDir, err)
	}

	allowedConfigNames := map[string]bool{}
	if cfg := strings.TrimSpace(configPath); cfg != "" {
		absDir, dirErr := filepath.Abs(cleaned)
		absCfg, cfgErr := filepath.Abs(cfg)
		if dirErr == nil && cfgErr == nil {
			left := filepath.Clean(filepath.Dir(absCfg))
			right := filepath.Clean(absDir)
			sameDir := left == right
			if !sameDir && filepath.Separator == '\\' {
				sameDir = strings.EqualFold(left, right)
			}
			if sameDir {
				base := filepath.Base(absCfg)
				if filepath.Separator == '\\' {
					base = strings.ToLower(base)
				}
				allowedConfigNames[base] = true
				allowedConfigNames[base+jsonio.BackupSuffix] = true
			}
		}
	}

	var hasMarkerFile bool
	var nonMarkerEntries []string
	for _, entry := range entries {
		name := entry.Name()
		lower := strings.ToLower(name)
		if _, isLegacy := legacyBusinessDataFiles[lower]; isLegacy {
			return DataDirInspection{}, fmt.Errorf("%w: found %s", ErrLegacyDataDir, name)
		}
		if strings.HasPrefix(lower, "jovemage-backup-") && strings.HasSuffix(lower, ".zip") {
			return DataDirInspection{}, fmt.Errorf("%w: found legacy backup archive %s", ErrLegacyDataDir, name)
		}
		if name == InstanceMarkerFile || name == InstanceMarkerFile+jsonio.BackupSuffix {
			hasMarkerFile = true
			continue
		}
		matchName := name
		if filepath.Separator == '\\' {
			matchName = lower
		}
		if allowedConfigNames[matchName] {
			continue
		}
		nonMarkerEntries = append(nonMarkerEntries, name)
	}

	// 检查 backups/ 子目录是否残留旧版 jovemage-backup-*.zip（无实例标识或安装前误选旧备份目录时同样拦截）。
	if !hasMarkerFile {
		if legacyBackup := findLegacyBackupArchive(filepath.Join(cleaned, "backups")); legacyBackup != "" {
			return DataDirInspection{}, fmt.Errorf("%w: found legacy backup archive backups/%s", ErrLegacyDataDir, legacyBackup)
		}
		if len(nonMarkerEntries) > 0 {
			return DataDirInspection{}, fmt.Errorf("%w: found unexpected entry %q", ErrUnknownDataDir, nonMarkerEntries[0])
		}
		return DataDirInspection{DataDir: cleaned, State: DataDirFresh}, nil
	}

	markerPath := filepath.Join(cleaned, InstanceMarkerFile)
	var marker InstanceMarker
	if _, readErr := jsonio.ReadJSON(markerPath, &marker); readErr != nil {
		return DataDirInspection{}, fmt.Errorf("%w: %v", ErrCorruptInstanceMarker, readErr)
	}
	if err := validateInstanceMarker(marker); err != nil {
		return DataDirInspection{}, err
	}

	state := DataDirInstalled
	if marker.State == InstallStateInstalling {
		state = DataDirInstalling
	}
	cp := marker
	return DataDirInspection{
		DataDir: cleaned,
		State:   state,
		Marker:  &cp,
	}, nil
}

func findLegacyBackupArchive(backupDir string) string {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		lower := strings.ToLower(entry.Name())
		if strings.HasPrefix(lower, "jovemage-backup-") && strings.HasSuffix(lower, ".zip") {
			return entry.Name()
		}
	}
	return ""
}

func validateInstanceMarker(m InstanceMarker) error {
	if m.FormatVersion != InstanceMarkerFormatVer {
		return fmt.Errorf("%w: unsupported format_version %d", ErrCorruptInstanceMarker, m.FormatVersion)
	}
	if strings.TrimSpace(m.InstanceID) == "" {
		return fmt.Errorf("%w: missing instance_id", ErrCorruptInstanceMarker)
	}
	if !IsSupportedSQLBackend(m.Backend) {
		return fmt.Errorf("%w: unsupported backend %q", ErrCorruptInstanceMarker, m.Backend)
	}
	if m.State != InstallStateInstalling && m.State != InstallStateInstalled {
		return fmt.Errorf("%w: invalid state %q", ErrCorruptInstanceMarker, m.State)
	}
	if m.SchemaVersion < 1 {
		return fmt.Errorf("%w: invalid schema_version %d", ErrCorruptInstanceMarker, m.SchemaVersion)
	}
	return nil
}

// WriteInstanceMarker 将非敏感实例标识原子写入 <data-dir>/.jovemage-instance.json（含 .bak，0o600）。
func WriteInstanceMarker(ctx context.Context, dataDir string, marker InstanceMarker) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if marker.FormatVersion == 0 {
		marker.FormatVersion = InstanceMarkerFormatVer
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if strings.TrimSpace(marker.CreatedAt) == "" {
		marker.CreatedAt = now
	}
	marker.UpdatedAt = now
	if err := validateInstanceMarker(marker); err != nil {
		return err
	}
	cleaned := filepath.Clean(strings.TrimSpace(dataDir))
	if cleaned == "" || cleaned == "." {
		cleaned = "data"
	}
	if err := os.MkdirAll(cleaned, 0o755); err != nil {
		return err
	}
	return jsonio.WriteJSON(
		ctx,
		filepath.Join(cleaned, InstanceMarkerFile),
		marker,
		jsonio.WithBackup(),
		jsonio.WithPerm(instanceMarkerPerm),
		jsonio.WithSync(),
	)
}

// GenerateInstanceID 生成高熵不透明实例标识（格式 jm_<32位十六进制>），仅用于绑定本地目录、配置与数据库归属，
// 绝不作为任何认证凭据。
func GenerateInstanceID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("storage: generate instance id: %w", err)
	}
	return "jm_" + hex.EncodeToString(buf), nil
}

// DefaultSQLitePath 返回默认 SQLite 数据库文件路径：<data-dir>/jovemage.db。
func DefaultSQLitePath(dataDir string) string {
	cleaned := strings.TrimSpace(dataDir)
	if cleaned == "" {
		cleaned = "data"
	}
	return filepath.Join(filepath.Clean(cleaned), DefaultSQLiteFileName)
}
