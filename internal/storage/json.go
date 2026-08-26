package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// JSONReader 兼容 Python JSONStorageBackend 的只读路径：
// accounts.json 为 list；auth_keys.json 为 list 或 {items:list}；channel_usage.json 为 list。
// 损坏或缺失时安全返回空列表，并尝试 .bak 恢复。本类型没有写入方法。
type JSONReader struct {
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

// resolvedPaths 是 JSONOptions 解析后的三个目标文件路径；Reader 与 Writer 共用，
// 确保读写的文件一致。
type resolvedPaths struct {
	accounts string
	authKeys string
	usage    string
}

func resolveJSONPaths(opts JSONOptions) resolvedPaths {
	dir := strings.TrimSpace(opts.DataDir)
	if dir == "" {
		dir = "data"
	}
	return resolvedPaths{
		accounts: firstPath(opts.AccountsPath, filepath.Join(dir, "accounts.json")),
		authKeys: firstPath(opts.AuthKeysPath, filepath.Join(dir, "auth_keys.json")),
		usage:    firstPath(opts.UsagePath, filepath.Join(dir, "channel_usage.json")),
	}
}

func NewJSONReader(opts JSONOptions) *JSONReader {
	paths := resolveJSONPaths(opts)
	return &JSONReader{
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
	return BackendInfo{
		Type:   "json",
		OK:     true,
		Status: "healthy",
		Details: map[string]any{
			"accounts_path":      r.accountsPath,
			"auth_keys_path":     r.authKeysPath,
			"channel_usage_path": r.usagePath,
		},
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
		var payload any
		if err := jsonio.Unmarshal(raw, &payload); err != nil {
			continue
		}
		switch typed := payload.(type) {
		case []any:
			return typed
		case map[string]any:
			if allowItemsObject {
				if items, ok := typed["items"].([]any); ok {
					return items
				}
			}
			continue
		default:
			continue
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
		"userinfo", "proxy_password", "proxy_userinfo":
		return true
	}
	for _, token := range []string{
		"token", "cookie", "authorization", "password", "secret", "api_key",
		"apikey", "clearance", "bearer", "passphrase", "access_key",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

var _ Reader = (*JSONReader)(nil)
