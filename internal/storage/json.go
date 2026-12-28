package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

var (
	// ErrInvalidDataDir 表示 DataDir 路径已存在但不是目录（如普通文件）。
	ErrInvalidDataDir = errors.New("storage: data directory path is not a directory")
	// ErrLegacyDataDir 表示 DataDir 检测到旧版迁移目录或旧版注册文件，禁止自动接管。
	ErrLegacyDataDir = errors.New("storage: legacy data directory detected")
)

// CheckFreshDataDir 校验数据目录是否满足全新安装契约：
//   - 目录尚不存在或为空目录：返回 nil；
//   - 路径（或其已存在父级）不是目录：返回包装 ErrInvalidDataDir 的错误；
//   - 目录下存在旧版迁移目录 go_migrate 或旧版注册文件 register.json（含 .bak）：
//     返回包装 ErrLegacyDataDir 的错误，拒绝自动接管、清空或转换旧目录。
func CheckFreshDataDir(dataDir string) error {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		dir = "data"
	}
	cleaned := filepath.Clean(dir)
	info, err := os.Stat(cleaned)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			for parent := filepath.Dir(cleaned); parent != "" && parent != "." && parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
				pInfo, pErr := os.Stat(parent)
				if pErr != nil {
					if errors.Is(pErr, os.ErrNotExist) {
						continue
					}
					return fmt.Errorf("%w: %v", ErrInvalidDataDir, pErr)
				}
				if !pInfo.IsDir() {
					return ErrInvalidDataDir
				}
				break
			}
			return nil
		}
		return fmt.Errorf("%w: %v", ErrInvalidDataDir, err)
	}
	if !info.IsDir() {
		return ErrInvalidDataDir
	}
	for _, legacyName := range []string{"go_migrate", "register.json", "register.json.bak"} {
		if _, statErr := os.Lstat(filepath.Join(cleaned, legacyName)); statErr == nil {
			return fmt.Errorf("%w: found %s", ErrLegacyDataDir, legacyName)
		}
	}
	return nil
}

// JSONReader 提供本地 JSON 存储只读路径：
// accounts.json 为 list；auth_keys.json 为 list 或 {items:list}；channel_usage.json 为 list。
// 损坏或缺失时安全返回空列表，并尝试 .bak 恢复；Backend() 报告目录与主备文件真实健康度。
type JSONReader struct {
	dataDir      string
	accountsPath string
	authKeysPath string
	usagePath    string
}

type JSONOptions struct {
	DataDir      string
	AccountsPath string
	AuthKeysPath string
	UsagePath    string
}

// resolvedPaths 是 JSONOptions 解析后的目录与三个目标文件路径；Reader 与 Writer 共用，
// 确保读写的文件一致。
type resolvedPaths struct {
	dataDir  string
	accounts string
	authKeys string
	usage    string
}

func resolveJSONPaths(opts JSONOptions) resolvedPaths {
	rawDir := strings.TrimSpace(opts.DataDir)
	baseDir := rawDir
	if baseDir == "" {
		baseDir = "data"
	}
	checkDir := baseDir
	if rawDir == "" {
		if explicit := firstNonEmpty(strings.TrimSpace(opts.AccountsPath), strings.TrimSpace(opts.AuthKeysPath), strings.TrimSpace(opts.UsagePath)); explicit != "" {
			checkDir = filepath.Dir(explicit)
		}
	}
	return resolvedPaths{
		dataDir:  checkDir,
		accounts: firstPath(opts.AccountsPath, filepath.Join(baseDir, "accounts.json")),
		authKeys: firstPath(opts.AuthKeysPath, filepath.Join(baseDir, "auth_keys.json")),
		usage:    firstPath(opts.UsagePath, filepath.Join(baseDir, "channel_usage.json")),
	}
}

func NewJSONReader(opts JSONOptions) *JSONReader {
	paths := resolveJSONPaths(opts)
	return &JSONReader{
		dataDir:      paths.dataDir,
		accountsPath: paths.accounts,
		authKeysPath: paths.authKeys,
		usagePath:    paths.usage,
	}
}

func (r *JSONReader) LoadAccounts() []map[string]any {
	if r == nil {
		return []map[string]any{}
	}
	return readObjectList(r.accountsPath, false)
}

func (r *JSONReader) LoadAuthKeys() []map[string]any {
	if r == nil {
		return []map[string]any{}
	}
	return readObjectList(r.authKeysPath, true)
}

func (r *JSONReader) LoadChannelUsage() []map[string]any {
	if r == nil {
		return []map[string]any{}
	}
	return readObjectList(r.usagePath, false)
}

func (r *JSONReader) QueryChannelUsage(query UsageQuery) []map[string]any {
	if r == nil {
		return []map[string]any{}
	}
	return FilterUsage(r.LoadChannelUsage(), query)
}

func (r *JSONReader) Backend() BackendInfo {
	if r == nil {
		return BackendInfo{Type: "json", OK: true, Status: "healthy"}
	}
	details := map[string]any{
		"accounts_path":      r.accountsPath,
		"auth_keys_path":     r.authKeysPath,
		"channel_usage_path": r.usagePath,
	}
	if r.dataDir != "" {
		if err := CheckFreshDataDir(r.dataDir); err != nil {
			if errors.Is(err, ErrLegacyDataDir) {
				return BackendInfo{
					Type:    "json",
					OK:      false,
					Status:  "legacy_incompatible",
					Reason:  "legacy_data_dir_detected",
					Details: details,
				}
			}
			return BackendInfo{
				Type:    "json",
				OK:      false,
				Status:  "unhealthy",
				Reason:  "invalid_data_dir",
				Details: details,
			}
		}
	}
	if !isHealthyStorageFile(r.accountsPath, false) ||
		!isHealthyStorageFile(r.authKeysPath, true) ||
		!isHealthyStorageFile(r.usagePath, false) {
		return BackendInfo{
			Type:    "json",
			OK:      false,
			Status:  "corrupt",
			Reason:  "corrupt_storage_file",
			Details: details,
		}
	}
	return BackendInfo{
		Type:    "json",
		OK:      true,
		Status:  "healthy",
		Details: details,
	}
}

// isHealthyStorageFile 校验单个存储主文件及其 .bak 备份的本地可读性：
//   - 主文件与 .bak 均不存在：正常首次空池，返回 true；
//   - 主文件有效，或主文件损坏但 .bak 可按预期 JSON 结构解码：可恢复，返回 true；
//   - 主文件已存在（或仅有损坏 .bak），且主文件与 .bak 均无法解码为预期结构：返回 false。
func isHealthyStorageFile(path string, allowItemsObject bool) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	bakPath := path + ".bak"
	primaryInfo, primaryErr := os.Stat(path)
	if primaryErr != nil {
		if errors.Is(primaryErr, os.ErrNotExist) {
			bakInfo, bakErr := os.Stat(bakPath)
			if bakErr != nil {
				return errors.Is(bakErr, os.ErrNotExist)
			}
			return canDecodeStorageJSON(bakPath, bakInfo, allowItemsObject)
		}
		bakInfo, bakErr := os.Stat(bakPath)
		return bakErr == nil && canDecodeStorageJSON(bakPath, bakInfo, allowItemsObject)
	}
	if canDecodeStorageJSON(path, primaryInfo, allowItemsObject) {
		return true
	}
	bakInfo, bakErr := os.Stat(bakPath)
	return bakErr == nil && canDecodeStorageJSON(bakPath, bakInfo, allowItemsObject)
}

func canDecodeStorageJSON(candidate string, info os.FileInfo, allowItemsObject bool) bool {
	if info == nil || info.IsDir() {
		return false
	}
	raw, err := os.ReadFile(candidate)
	if err != nil {
		return false
	}
	_, ok := parseStoragePayload(raw, allowItemsObject)
	return ok
}

func parseStoragePayload(raw []byte, allowItemsObject bool) ([]any, bool) {
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	switch typed := payload.(type) {
	case []any:
		return typed, true
	case map[string]any:
		if allowItemsObject {
			if items, ok := typed["items"].([]any); ok {
				return items, true
			}
		}
		return nil, false
	default:
		return nil, false
	}
}

func readObjectList(path string, allowItemsObject bool) []map[string]any {
	payload := readJSON(path, allowItemsObject)
	raw, ok := payload.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		object, ok := item.(map[string]any)
		if !ok || object == nil {
			continue
		}
		out = append(out, cloneMap(object))
	}
	return out
}

func readJSON(path string, allowItemsObject bool) any {
	candidates := []string{path, path + ".bak"}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		raw, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		if items, ok := parseStoragePayload(raw, allowItemsObject); ok {
			return items
		}
	}
	return []any{}
}

func cloneMap(value map[string]any) map[string]any {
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

func sortUsageNewestFirst(items []map[string]any) {
	sort.SliceStable(items, func(i, j int) bool {
		return asFloat(items[i]["ts"]) > asFloat(items[j]["ts"])
	})
}

func firstPath(value, fallback string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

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

func asFloat(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		n, _ := typed.Float64()
		return n
	case string:
		n := json.Number(strings.TrimSpace(typed))
		out, _ := n.Float64()
		return out
	default:
		return 0
	}
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func isSecretKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	switch lower {
	case "access_token", "refresh_token", "id_token", "password", "passwd",
		"cookie", "cookies", "session_token", "api_key", "apikey", "client_secret",
		"client_secret_key", "secret", "secret_key", "secret_access_key", "access_key",
		"key", "token", "bearer", "bearer_token", "authorization", "authorization_header",
		"auth_header", "cf_clearance", "cf_cookies", "clearance", "passphrase",
		"userinfo", "proxy_password", "proxy_userinfo", "dsn":
		return true
	}
	for _, token := range []string{
		"token", "cookie", "authorization", "password", "secret", "api_key",
		"apikey", "clearance", "bearer", "passphrase", "access_key", "dsn",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

var _ Reader = (*JSONReader)(nil)
