package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/version"
)

const (
	AdminPasswordEnv       = "JOVEMAGE_ADMIN_PASSWORD"
	CompatAdminPasswordEnv = "CHATGPT2API_ADMIN_PASSWORD"
	AuthKeyEnv             = "CHATGPT2API_AUTH_KEY"
	AdminPasswordHashKey   = "admin_password_hash"

	BaseURLEnv    = "CHATGPT2API_BASE_URL"
	ConfigPathEnv = "CHATGPT2API_CONFIG"
	ListenEnv     = "CHATGPT2API_LISTEN"
	HostEnv       = "CHATGPT2API_HOST"
	PortEnv       = "CHATGPT2API_PORT"

	DefaultListen     = "127.0.0.1:8000"
	DefaultConfigFile = "config.json"
)

// HasAdminCredentialInEnv 报告环境变量中是否显式提供了非空管理员密码凭据。
// 按优先级检查 JOVEMAGE_ADMIN_PASSWORD -> CHATGPT2API_ADMIN_PASSWORD -> CHATGPT2API_AUTH_KEY；
// 首个显式存在的环境变量若为空白，不向低优先级变量回退。
func HasAdminCredentialInEnv(env EnvLookup) bool {
	if env == nil {
		return false
	}
	for _, key := range []string{AdminPasswordEnv, CompatAdminPasswordEnv, AuthKeyEnv} {
		if val, ok := env(key); ok {
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return false
			}
			if strings.HasPrefix(trimmed, pbkdf2Prefix) && !IsAdminPasswordHash(trimmed) {
				return false
			}
			return true
		}
	}
	return false
}

// configRestoreTimeout 保证请求取消后仍有一个有界窗口恢复已经被替换的主文件。
// Settings/Proxy 写路径在 read-back/checksum 失败时用它（独立于请求 context）
// 恢复写前快照，避免请求取消中断恢复；恢复失败则 Store 永久 fail-closed。
const configRestoreTimeout = 5 * time.Second

// EnvLookup 与 os.LookupEnv 对齐：ok=true 表示环境变量存在（即使值为空白）。
type EnvLookup func(key string) (value string, ok bool)

// ConfigUnavailableError 表示 config Store 持久化损坏/恢复失败后永久 fail-closed：
// Settings/Proxy 写路径与 Save 一律拒绝，直到进程重启重建 Store。与 Accounts/Gallery/
// Logs 域一致，用 typed error 让 HTTP 层映射 503（而不落入通用 500）。
type ConfigUnavailableError struct {
	Err error
}

func (e *ConfigUnavailableError) Error() string {
	if e == nil || e.Err == nil {
		return "config: store is unavailable"
	}
	return "config: store is unavailable: " + e.Err.Error()
}

func (e *ConfigUnavailableError) Unwrap() error { return e.Err }

// LegacyConfigError 表示磁盘 config.json 含有旧版双后端迁移或注册专用配置块，
// 按 R4 全新安装门禁拒绝自动接管、转换或兼容旧配置。
type LegacyConfigError struct {
	Keys []string
}

func (e *LegacyConfigError) Error() string {
	if e == nil || len(e.Keys) == 0 {
		return "config: legacy configuration is not supported in fresh-install mode"
	}
	return fmt.Sprintf("config: legacy configuration keys are not supported in fresh-install mode: %s", strings.Join(e.Keys, ", "))
}

// forbiddenLegacyTopKeys 是 R4 全新安装禁止从磁盘 config.json 自动接管的旧版顶层配置块。
var forbiddenLegacyTopKeys = []string{
	"domain_ban_rules",
	"go_migrate",
	"turnstile",
}

func detectLegacyConfigKeys(raw map[string]any) []string {
	if len(raw) == 0 {
		return nil
	}
	var found []string
	for _, key := range forbiddenLegacyTopKeys {
		if _, exists := raw[key]; exists {
			found = append(found, key)
		}
	}
	return found
}

// EnsureConfigFile 在全新安装且目标 config.json（及其 .bak 恢复副本）不存在时，
// 若提供了非空初始化默认配置 defaultRaw 或当前进程环境变量 CHATGPT2API_AUTH_KEY 非空，
// 则使用 jsonio.WriteJSON(..., jsonio.WithBackup()) 安全初始化新配置文件。
// 若目标配置文件（或 .bak 恢复副本）已存在，则绝不覆盖，返回 created=false, err=nil。
func EnsureConfigFile(ctx context.Context, path string, defaultRaw map[string]any) (created bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return false, errors.New("config: config file path is required")
	}
	if info, statErr := os.Stat(path); statErr == nil {
		if info.IsDir() {
			return false, fmt.Errorf("config: config path %q is a directory", path)
		}
		return false, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, statErr
	}
	// 主文件缺失但 .bak 恢复副本已存在时属于既有安装故障恢复场景，保留交由 Load 恢复，绝不覆盖。
	if info, bakErr := os.Stat(jsonio.BackupPath(path)); bakErr == nil {
		if info.IsDir() {
			return false, fmt.Errorf("config: config backup path %q is a directory", jsonio.BackupPath(path))
		}
		return false, nil
	} else if !errors.Is(bakErr, os.ErrNotExist) {
		return false, bakErr
	}

	hasAuthEnv := HasAdminCredentialInEnv(os.LookupEnv)
	if len(defaultRaw) == 0 && !hasAuthEnv {
		return false, nil
	}

	initRaw := cloneMap(defaultRaw)
	if initRaw == nil {
		initRaw = map[string]any{}
	}
	if legacyKeys := detectLegacyConfigKeys(initRaw); len(legacyKeys) > 0 {
		return false, &LegacyConfigError{Keys: legacyKeys}
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false, err
		}
	}
	if err := jsonio.WriteJSON(ctx, path, initRaw, jsonio.WithBackup(), jsonio.WithPerm(ConfigFilePerm)); err != nil {
		return false, err
	}
	return true, nil
}

// Store 是纯 Go 单进程的 ConfigStore：支持 config.json 原子持久化、环境变量覆盖、
// 未知字段保留与 secret-safe 投影。写路径由进程内 writeMu 串行化，维护内存单调
// settingsGen / proxyGen、expected_generation、idempotency、原子写 + .bak 与快照恢复。
type Store struct {
	path    string
	raw     map[string]any
	env     EnvLookup
	version string

	// writeMu 串行化 Settings/Proxy/AccountGroups/Save 写路径。
	writeMu sync.Mutex
	// rawMu 保护 s.raw 字段的并发读写。写路径与 Public() 在 writeMu 内通过
	// storeRaw/loadRaw 交换/读取 raw；其余公共 getter 用 loadRaw 捕获不可变快照。
	// s.raw 一旦赋值就不再就地修改（总是整体替换），因此捕获引用后可安全读取。
	rawMu sync.RWMutex
	// settingsGen 是 settings 域的进程内单调 generation；expected_generation 冲突检查与
	// idempotency 记录都依赖它。
	settingsGen uint64
	// idempotency 记录 idempotency_key -> actor + canonical patch fingerprint +
	// 上次结果，保证同 key 同 patch 不重复写；超过上限按 FIFO 淘汰。
	idempotency map[string]settingsIdemRecord
	idemOrder   []string
	// proxyGen 是 proxy 域的进程内单调 generation，与 settingsGen 独立，供 proxy
	// profiles/groups 写路径做 expected_generation 冲突检查与 idempotency。
	proxyGen uint64
	// proxyIdem 记录 proxy 域 idempotency_key 绑定（actor + fingerprint + 结果）。
	proxyIdem      map[string]proxyIdemRecord
	proxyIdemOrder []string
	// loadedMtimeNs 是上次读取/写入 config.json 的 mtime，用于 reload 最新 raw。
	loadedMtimeNs int64
	// unavailableErr 是持久化损坏/恢复失败后的永久 fail-closed 标记：一旦置位，
	// Settings/Proxy 写路径与 Save 一律拒绝，直到进程重启重建 Store。只在 writeMu
	// 内读写。
	unavailableErr error
	// writeFn 是 config.json 原子写的故障注入钩子（仅测试使用）；非 nil 时替代默认
	// jsonio.WriteJSON 的 primary + `.bak` 写路径，用于模拟 read-back/checksum/restore
	// 失败。生产路径保持 nil。
	writeFn func(ctx context.Context, path string, value map[string]any) error
}

// loadRaw 返回当前 raw 快照引用（RLock 捕获后释放；raw 不可变，安全）。
func (s *Store) loadRaw() map[string]any {
	if s == nil {
		return nil
	}
	s.rawMu.RLock()
	defer s.rawMu.RUnlock()
	return s.raw
}

// storeRaw 原子替换 raw 引用（写锁）。
func (s *Store) storeRaw(raw map[string]any) {
	if s == nil {
		return
	}
	s.rawMu.Lock()
	s.raw = raw
	s.rawMu.Unlock()
}

type LoadOptions struct {
	Path        string
	Version     string
	VersionPath string
	Env         EnvLookup
}

func Load(opts LoadOptions) (*Store, error) {
	env := opts.Env
	if env == nil {
		env = os.LookupEnv
	}
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		if value, ok := env(ConfigPathEnv); ok {
			path = strings.TrimSpace(value)
		}
	}
	if path == "" {
		path = DefaultConfigFile
	}

	raw, err := readJSONObject(path)
	if err != nil {
		return nil, err
	}
	if legacyKeys := detectLegacyConfigKeys(raw); len(legacyKeys) > 0 {
		return nil, &LegacyConfigError{Keys: legacyKeys}
	}
	raw = promoteLegacySettings(raw)

	store := &Store{
		path:    path,
		raw:     raw,
		env:     env,
		version: strings.TrimSpace(opts.Version),
	}
	if info, err := os.Stat(path); err == nil {
		store.loadedMtimeNs = info.ModTime().UnixNano()
	}
	if store.version == "" {
		store.version = version.Read(version.Resolve(opts.VersionPath))
	}
	if err := store.validateAdminCredential(); err != nil {
		return nil, err
	}
	return store, nil
}

// LoadFromMap 供测试注入配置，不要求真实 config.json。
func LoadFromMap(raw map[string]any, env EnvLookup) (*Store, error) {
	if env == nil {
		env = func(string) (string, bool) { return "", false }
	}
	cloned := cloneMap(raw)
	if cloned == nil {
		cloned = map[string]any{}
	}
	store := &Store{
		path:    "",
		raw:     promoteLegacySettings(cloned),
		env:     env,
		version: version.Fallback,
	}
	if err := store.validateAdminCredential(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *Store) Path() string { return s.path }

func (s *Store) Version() string {
	if s == nil || strings.TrimSpace(s.version) == "" {
		return version.Fallback
	}
	return s.version
}

func (s *Store) SetVersion(value string) {
	if s == nil {
		return
	}
	s.version = strings.TrimSpace(value)
}

func (s *Store) AuthKey() string {
	if s == nil {
		return ""
	}
	raw := s.loadRaw()
	// 一旦 config.json 中已持久化 admin_password_hash，不再暴露明文 AuthKey 或回退启动环境变量。
	if raw != nil && strings.TrimSpace(asString(raw[AdminPasswordHashKey])) != "" {
		return ""
	}
	// 环境变量存在即参与优先级（含空白）：空白不得回退到文件里的合法 auth-key。
	for _, key := range []string{AdminPasswordEnv, CompatAdminPasswordEnv, AuthKeyEnv} {
		if value, ok := s.lookupEnv(key); ok {
			trimmed := strings.TrimSpace(value)
			if IsAdminPasswordHash(trimmed) {
				return ""
			}
			return trimmed
		}
	}
	return strings.TrimSpace(asString(raw["auth-key"]))
}

// HasAdminCredential 报告当前 Store 是否具备可用的唯一管理员密码凭据。
// 缺少任何管理员凭据（例如空 Store）时返回 false，管理端登录保持关闭。
func (s *Store) HasAdminCredential() bool {
	if s == nil {
		return false
	}
	return s.validateAdminCredential() == nil
}

func (s *Store) validateAdminCredential() error {
	if s == nil {
		return errors.New("管理员密码未配置")
	}
	raw := s.loadRaw()
	// 磁盘/内存中已持久化的合法 admin_password_hash 为最高权威真源，优先于启动引导环境变量。
	if raw != nil {
		if rawHashVal, exists := raw[AdminPasswordHashKey]; exists && rawHashVal != nil {
			hashStr, isStr := rawHashVal.(string)
			if !isStr {
				return fmt.Errorf("%s 必须是字符串", AdminPasswordHashKey)
			}
			if trimmed := strings.TrimSpace(hashStr); trimmed != "" {
				if !IsAdminPasswordHash(trimmed) {
					return fmt.Errorf("%s 格式无效：必须是标准 PBKDF2-HMAC-SHA256 哈希", AdminPasswordHashKey)
				}
				return nil
			}
		}
	}
	for _, envKey := range []string{AdminPasswordEnv, CompatAdminPasswordEnv, AuthKeyEnv} {
		if val, ok := s.lookupEnv(envKey); ok {
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return fmt.Errorf("管理员密码环境变量 %s 不能为空白", envKey)
			}
			if strings.HasPrefix(trimmed, pbkdf2Prefix) && !IsAdminPasswordHash(trimmed) {
				return fmt.Errorf("管理员密码环境变量 %s 中的 PBKDF2 哈希格式无效", envKey)
			}
			return nil
		}
	}
	if raw != nil {
		if legacyKey := strings.TrimSpace(asString(raw["auth-key"])); legacyKey != "" {
			if strings.HasPrefix(legacyKey, pbkdf2Prefix) && !IsAdminPasswordHash(legacyKey) {
				return errors.New("auth-key 中的 PBKDF2 哈希格式无效")
			}
			return nil
		}
	}
	return fmt.Errorf("管理员密码未配置：请设置环境变量 %s（或 %s）或在 config.json 中配置 %s", AdminPasswordEnv, AuthKeyEnv, AdminPasswordHashKey)
}

// VerifyAdminPassword 常量时间校验候选口令是否匹配唯一管理员密码。
// 绝不接受空口令；当 config.json 已持久化 admin_password_hash 时始终以其为唯一权威真源（优先于启动引导环境变量）。
func (s *Store) VerifyAdminPassword(candidate string) bool {
	if s == nil || strings.TrimSpace(candidate) == "" {
		return false
	}
	raw := s.loadRaw()
	if raw != nil {
		if rawHashVal, exists := raw[AdminPasswordHashKey]; exists && rawHashVal != nil {
			hashStr, isStr := rawHashVal.(string)
			if !isStr {
				return false
			}
			if trimmed := strings.TrimSpace(hashStr); trimmed != "" {
				return VerifyAdminPasswordHash(trimmed, candidate)
			}
		}
	}
	for _, envKey := range []string{AdminPasswordEnv, CompatAdminPasswordEnv, AuthKeyEnv} {
		if val, ok := s.lookupEnv(envKey); ok {
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return false
			}
			if IsAdminPasswordHash(trimmed) {
				return VerifyAdminPasswordHash(trimmed, candidate)
			}
			return constantTimeEqualSecret(trimmed, candidate)
		}
	}
	if raw == nil {
		return false
	}
	if legacy := strings.TrimSpace(asString(raw["auth-key"])); legacy != "" {
		if IsAdminPasswordHash(legacy) {
			return VerifyAdminPasswordHash(legacy, candidate)
		}
		return constantTimeEqualSecret(legacy, candidate)
	}
	return false
}

// ResetAdminPassword 校验当前管理员密码并更新为新密码的 PBKDF2-HMAC-SHA256 哈希。
// 当绑定了磁盘 config.json 时，只向磁盘持久化 admin_password_hash 并彻底移除明文 auth-key。
func (s *Store) ResetAdminPassword(ctx context.Context, currentPassword, newPassword string) error {
	if s == nil {
		return errors.New("config: nil store cannot reset admin password")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.unavailableErrorLocked(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.reloadIfChangedLocked()
	if !s.VerifyAdminPassword(currentPassword) {
		return &AdminPasswordAuthError{Message: "当前管理员密码错误"}
	}
	if strings.TrimSpace(newPassword) == "" {
		return &SettingsValidationError{Message: "新管理员密码不能为空"}
	}
	newHash, err := HashAdminPassword(newPassword)
	if err != nil {
		return err
	}
	prevRaw := s.loadRaw()
	nextData := cloneMap(prevRaw)
	if nextData == nil {
		nextData = map[string]any{}
	}
	nextData[AdminPasswordHashKey] = newHash
	delete(nextData, "auth-key")

	path := strings.TrimSpace(s.path)
	if path == "" {
		s.storeRaw(nextData)
		s.settingsGen++
		return nil
	}

	degraded := false
	if writeErr := s.writeConfigFile(ctx, path, nextData); writeErr != nil {
		var backupErr *jsonio.BackupError
		if errors.As(writeErr, &backupErr) {
			degraded = true
		} else {
			restoreErr := s.restoreConfigFileLocked(path, prevRaw)
			return fmt.Errorf("config: admin password write failed: %w (restore: %v)", writeErr, restoreErr)
		}
	}
	failAfterCommit := func(message string, cause error) error {
		if degraded {
			s.unavailableErr = fmt.Errorf("%s: %w", message, cause)
			return &ConfigUnavailableError{Err: s.unavailableErr}
		}
		restoreErr := s.restoreConfigFileLocked(path, prevRaw)
		return fmt.Errorf("%s: %w (restore: %v)", message, cause, restoreErr)
	}
	readback, readErr := readSettingsPrimary(path)
	if readErr != nil {
		return failAfterCommit("config: admin password read-back failed after write", readErr)
	}
	candChecksum, err := jsonio.Checksum(nextData)
	if err != nil {
		return failAfterCommit("config: admin password checksum encode", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return failAfterCommit("config: admin password read-back checksum encode", err)
	}
	if candChecksum != readChecksum {
		return failAfterCommit("config: admin password read-back checksum mismatch", errors.New("checksum mismatch"))
	}
	s.storeRaw(readback)
	s.settingsGen++
	if info, statErr := os.Stat(path); statErr == nil {
		s.loadedMtimeNs = info.ModTime().UnixNano()
	}
	return nil
}

func (s *Store) BaseURL() string {
	if s == nil {
		return ""
	}
	if value := strings.TrimSpace(s.getenv(BaseURLEnv)); value != "" {
		return strings.TrimRight(value, "/")
	}
	return strings.TrimRight(strings.TrimSpace(asString(s.loadRaw()["base_url"])), "/")
}

func (s *Store) ListenAddress() string {
	if s == nil {
		return DefaultListen
	}
	if value := strings.TrimSpace(s.getenv(ListenEnv)); value != "" {
		return value
	}
	host := strings.TrimSpace(s.getenv(HostEnv))
	port := strings.TrimSpace(s.getenv(PortEnv))
	if host == "" && port == "" {
		return DefaultListen
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if port == "" {
		port = "8000"
	}
	return host + ":" + port
}

func (s *Store) LogLevels() []string {
	if s == nil {
		return nil
	}
	raw, ok := s.loadRaw()["log_levels"].([]any)
	if !ok {
		return nil
	}
	allowed := map[string]struct{}{
		"debug":   {},
		"info":    {},
		"warning": {},
		"error":   {},
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		level := strings.ToLower(strings.TrimSpace(asString(item)))
		if _, ok := allowed[level]; ok {
			out = append(out, level)
		}
	}
	return out
}

func (s *Store) ChannelSection(channelID string) map[string]any {
	id := strings.ToLower(strings.TrimSpace(channelID))
	if s == nil || id == "" {
		return map[string]any{}
	}
	channels := mapOf(s.loadRaw()["channels"])
	if channels == nil {
		return map[string]any{}
	}
	section := mapOf(channels[id])
	if section == nil {
		return map[string]any{}
	}
	return cloneMap(section)
}

func (s *Store) ChannelEnabled(channelID string, fallback bool) bool {
	return s.ChannelBool(channelID, "enabled", fallback)
}

// ChannelEnvKey 生成渠道配置项环境变量名 CHATGPT2API_<CHANNEL>_<FIELD>，
// 例如 CHATGPT2API_VIVIFY_ENABLED。
func ChannelEnvKey(channelID, key string) string {
	id := strings.ToUpper(strings.TrimSpace(channelID))
	field := strings.ToUpper(strings.TrimSpace(key))
	if id == "" || field == "" {
		return ""
	}
	return "CHATGPT2API_" + id + "_" + field
}

// ChannelValue 读路径：非空 env > channels.<id>.<key> > 平铺键 <id>_<key>。
// 环境变量存在但空白时回落配置，不覆盖 nested/flat。
func (s *Store) ChannelValue(channelID, key string) (any, bool) {
	id := strings.ToLower(strings.TrimSpace(channelID))
	field := strings.TrimSpace(key)
	if s == nil || id == "" || field == "" {
		return nil, false
	}
	if envKey := ChannelEnvKey(id, field); envKey != "" {
		if value, ok := s.lookupEnv(envKey); ok && strings.TrimSpace(value) != "" {
			return value, true
		}
	}
	section := s.ChannelSection(id)
	if value, ok := section[field]; ok {
		return value, true
	}
	if value, ok := s.loadRaw()[id+"_"+field]; ok {
		return value, true
	}
	return nil, false
}

func (s *Store) ChannelBool(channelID, key string, fallback bool) bool {
	value, ok := s.ChannelValue(channelID, key)
	if !ok {
		return fallback
	}
	return asBool(value, fallback)
}

func (s *Store) Int(key string, fallback int) int {
	if s == nil {
		return fallback
	}
	return asInt(s.loadRaw()[key], fallback)
}

// Bool 读取顶层布尔配置。
func (s *Store) Bool(key string, fallback bool) bool {
	if s == nil {
		return fallback
	}
	return asBool(s.loadRaw()[key], fallback)
}

func (s *Store) ModelCatalog() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	section := mapOf(s.loadRaw()["model_catalog"])
	if section == nil {
		return map[string]any{}
	}
	return cloneMap(section)
}

func (s *Store) ImageGeneration() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	section := mapOf(s.loadRaw()["image_generation"])
	if section == nil {
		return map[string]any{}
	}
	return cloneMap(section)
}

// chatgptConfigValue 读取 ChatGPT 热配置：非空环境变量 > channels.chatgpt.<nsKey> > 顶层 <flatKey>。
func (s *Store) chatgptConfigValue(flatKey, nsKey string) (any, bool) {
	if s == nil {
		return nil, false
	}
	if envKey := ChannelEnvKey("chatgpt", nsKey); envKey != "" {
		if value, ok := s.lookupEnv(envKey); ok && strings.TrimSpace(value) != "" {
			return value, true
		}
	}
	section := s.ChannelSection("chatgpt")
	if value, ok := section[nsKey]; ok && value != nil {
		return value, true
	}
	if raw := s.loadRaw(); raw != nil {
		if value, ok := raw[flatKey]; ok && value != nil {
			return value, true
		}
	}
	return nil, false
}

// ChatGPTImageModelName 返回当前生效的对外 ChatGPT 生图模型名，默认 "gpt-image-2.6"。
func (s *Store) ChatGPTImageModelName() string {
	value, ok := s.chatgptConfigValue("image_model_name", "image_model_name")
	if !ok {
		return DefaultChatGPTImageModelName
	}
	normalized, err := validateChatGPTImageModelName(value)
	if err != nil {
		return DefaultChatGPTImageModelName
	}
	return normalized
}

// ChatGPTWebUpstreamModel 返回 ChatGPT 网页端请求上游模型配置，默认 "auto"。
func (s *Store) ChatGPTWebUpstreamModel() string {
	value, ok := s.chatgptConfigValue("default_upstream_model_name", "default_upstream_model_name")
	if !ok {
		return DefaultChatGPTWebUpstreamModel
	}
	normalized, err := validateModelTokenString("default_upstream_model_name", value, DefaultChatGPTWebUpstreamModel)
	if err != nil {
		return DefaultChatGPTWebUpstreamModel
	}
	return normalized
}

// ChatGPTCodexModel 返回 Codex 编排模型配置，默认 "gpt-6-luna"。
func (s *Store) ChatGPTCodexModel() string {
	value, ok := s.chatgptConfigValue("image_codex_model", "codex_model")
	if !ok {
		return DefaultChatGPTCodexModel
	}
	normalized, err := validateModelTokenString("image_codex_model", value, DefaultChatGPTCodexModel)
	if err != nil {
		return DefaultChatGPTCodexModel
	}
	return normalized
}

// ChatGPTCodexImageModel 返回 Codex 画图工具模型配置，默认 "gpt-image-2.6"。
func (s *Store) ChatGPTCodexImageModel() string {
	value, ok := s.chatgptConfigValue("image_codex_image_model", "codex_image_model")
	if !ok {
		return DefaultChatGPTCodexImageModel
	}
	normalized, err := validateModelTokenString("image_codex_image_model", value, DefaultChatGPTCodexImageModel)
	if err != nil {
		return DefaultChatGPTCodexImageModel
	}
	return normalized
}

// ChatGPTCodexTimeoutSeconds 返回 Codex 生图超时秒数（范围 30..3600），默认 1200。
func (s *Store) ChatGPTCodexTimeoutSeconds() int {
	value, ok := s.chatgptConfigValue("image_codex_timeout_secs", "codex_timeout_secs")
	if !ok {
		return DefaultChatGPTCodexTimeoutSecs
	}
	return normalizeChatGPTCodexTimeout(value)
}

// ChatGPTAccountDailyLimit 返回 ChatGPT 单号每日生图软上限（0 表示不限制，>=0），默认 0。
func (s *Store) ChatGPTAccountDailyLimit() int {
	value, ok := s.chatgptConfigValue("image_account_daily_limit", "account_daily_limit")
	if !ok {
		return DefaultChatGPTAccountDailyLimit
	}
	return normalizeChatGPTDailyLimit(value)
}

// ImagePollSettings 返回生图轮询参数（初始等待秒数、轮询间隔秒数、轮询超时秒数），默认 10, 5, 300。
func (s *Store) ImagePollSettings() (initialWaitSec, intervalSec, timeoutSec int) {
	initialWaitSec = DefaultImagePollInitialWaitSecs
	intervalSec = DefaultImagePollIntervalSecs
	timeoutSec = DefaultImagePollTimeoutSecs
	if s == nil {
		return initialWaitSec, intervalSec, timeoutSec
	}
	raw := s.loadRaw()
	if raw == nil {
		return initialWaitSec, intervalSec, timeoutSec
	}
	if v, ok := raw["image_poll_initial_wait_secs"]; ok && v != nil {
		initialWaitSec = normalizeImagePollInitialWaitSecs(v)
	}
	if v, ok := raw["image_poll_interval_secs"]; ok && v != nil {
		intervalSec = normalizeImagePollIntervalSecs(v)
	}
	if v, ok := raw["image_poll_timeout_secs"]; ok && v != nil {
		timeoutSec = normalizeImagePollTimeoutSecs(v)
	}
	return initialWaitSec, intervalSec, timeoutSec
}

// ImageStorage 返回 image_storage 配置段副本。webdav_password 属于敏感字段，
// 调用方不得写入日志或对外响应；公共投影请用 Public()。
func (s *Store) ImageStorage() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	section := mapOf(s.loadRaw()["image_storage"])
	if section == nil {
		return map[string]any{}
	}
	return cloneMap(section)
}

// ImageStorageMode 返回归一化的 image_storage 模式：local|webdav|both。
// 与 Python `_normalize_image_storage_settings` 一致：未配置或未启用时归为 "local"。
func (s *Store) ImageStorageMode() string {
	settings := s.ImageStorage()
	mode := strings.ToLower(strings.TrimSpace(asString(settings["mode"])))
	if !asBool(settings["enabled"], false) {
		return "local"
	}
	switch mode {
	case "local", "webdav", "both":
		return mode
	default:
		return "local"
	}
}

// Save 把当前 raw 配置原样原子写回 config.json：不投影、不清密，保留 unknown
// 与 legacy 字段，并生成 `.bak` 恢复副本。它只供 writer 切换流程使用，
// 只读 API 不得调用；env 覆盖不会因此被持久化进文件。
//
// 注意：Load 会对 raw 做 promoteLegacySettings 提升（如 basic.proxy → proxy、
// legacy clearance → proxy_runtime），因此 Save 写入的是"提升后的 raw"，并非
// 磁盘文件的逐字节原样副本；所有原始字段都保留，legacy 平铺键不会丢失。
func (s *Store) Save() error {
	return s.SaveContext(context.Background())
}

// SaveContext 与 Save 相同，但允许传入 ctx 以便在写入前/写入中响应取消。
// 与 Settings Update 共用 writeMu，避免磁盘写入互相覆盖。Store 处于 fail-closed
// （unavailable）时拒绝，避免把不可验证/损坏状态当作正常 raw 重写。
func (s *Store) SaveContext(ctx context.Context) error {
	if s == nil {
		return fmt.Errorf("config: nil store cannot Save")
	}
	path := strings.TrimSpace(s.path)
	if path == "" {
		return fmt.Errorf("config: store has no file path; cannot Save")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.unavailableErrorLocked(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.reloadIfChangedLocked()
	if err := s.writeConfigFile(ctx, path, s.loadRaw()); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil {
		s.loadedMtimeNs = info.ModTime().UnixNano()
	}
	return nil
}

// writeConfigFile 是 config.json 的低层原子写边界：writeFn 非 nil 时使用注入的写函数
// （测试故障注入），否则走 jsonio.WriteJSON 的 primary + `.bak` 原子写。恢复路径与
// 普通写路径共用同一低层边界，保证测试注入对两者一致生效。
func (s *Store) writeConfigFile(ctx context.Context, path string, value map[string]any) error {
	if s.writeFn != nil {
		return s.writeFn(ctx, path, value)
	}
	return jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup(), jsonio.WithPerm(ConfigFilePerm))
}

// restoreConfigFileLocked 使用独立的有界 context 恢复写前快照：不透传请求 context，
// 保证请求取消不会打断恢复。恢复失败会把 Store 持久标记为 unavailable，后续
// Settings/Proxy 写全部 fail-closed。调用方必须已持有 writeMu。
func (s *Store) restoreConfigFileLocked(path string, prevRaw map[string]any) error {
	if prevRaw == nil {
		err := errors.New("config: no previous snapshot to restore")
		s.unavailableErr = fmt.Errorf("config snapshot restore failed: %w", err)
		return err
	}
	restoreCtx, cancel := context.WithTimeout(context.Background(), configRestoreTimeout)
	defer cancel()
	err := s.writeConfigFile(restoreCtx, path, prevRaw)
	if err != nil {
		s.unavailableErr = fmt.Errorf("config snapshot restore failed: %w", err)
	}
	return err
}

// unavailableErrorLocked 返回 fail-closed 错误；未置位时返回 nil。调用方必须已持有
// writeMu。
func (s *Store) unavailableErrorLocked() error {
	if s == nil || s.unavailableErr == nil {
		return nil
	}
	return &ConfigUnavailableError{Err: s.unavailableErr}
}

// Raw 返回内部配置副本，保留未知字段；调用方不得假设它已脱敏。
func (s *Store) Raw() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	return cloneMap(s.loadRaw())
}

// Public 是管理端/测试用的 secret-safe projection：去掉 auth-key，敏感字段改 has_*，
// 代理 URL 只保留掩码形式，未知嵌套敏感字段与代理凭据递归脱敏。
// 读取前按 mtime reload 最新 raw（与 Python ConfigStore.get() 的 reload_if_changed 对齐），
// 并与 Settings Update 共享 writeMu 保证一致性。
func (s *Store) Public() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.publicLocked()
}

// PublicWithGeneration 在同一个 writeMu 临界区内返回公开 config 与当前
// settings generation，保证两者来自同一 reload 快照（HTTP GET /api/settings
// 使用，避免 config 与 generation 分属两次锁导致的错位）。
func (s *Store) PublicWithGeneration() (map[string]any, uint64) {
	if s == nil {
		return map[string]any{}, 0
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.publicLocked(), s.settingsGen
}

// publicLocked 是 Public() 的锁内实现；调用方必须已持有 writeMu
// （updateLocked/writeSettings 内部复用，避免重复加锁死锁）。
func (s *Store) publicLocked() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	s.reloadIfChangedLocked()
	public := cloneMap(s.loadRaw())
	delete(public, "auth-key")
	delete(public, AdminPasswordHashKey)
	delete(public, InstanceIDKey)
	delete(public, InstallStateKey)
	delete(public, "turnstile")
	delete(public, "domain_ban_rules")
	delete(public, "go_migrate")
	delete(public, "public_display")
	stripDeletedChannelEntries(public)
	if storageSection := mapOf(public[StorageConfigKey]); storageSection != nil {
		public[StorageConfigKey] = publicStorage(storageSection)
	} else {
		delete(public, StorageConfigKey)
	}
	// 注入计算/默认字段（标量 + 保留渠道 flat + 分节归一化）。
	s.publicSettingsDefaults(public)
	public["backup"] = publicBackup(mapOf(public["backup"]))
	public["image_storage"] = publicImageStorage(mapOf(public["image_storage"]))
	public["ai_review"] = publicAIReview(mapOf(public["ai_review"]))
	if runtime := mapOf(public["proxy_runtime"]); runtime != nil {
		public["proxy_runtime"] = publicProxyRuntime(runtime)
	}
	if basic := mapOf(public["basic"]); basic != nil {
		public["basic"] = publicBasic(basic, public)
	}
	if value, ok := public["proxy"]; ok {
		text := strings.TrimSpace(asString(value))
		public["proxy"] = proxy.MaskProxyCredentials(text)
		public["has_proxy"] = text != ""
	}
	if value, ok := public["fallback_proxy"]; ok {
		text := strings.TrimSpace(asString(value))
		public["fallback_proxy"] = proxy.MaskProxyCredentials(text)
		public["has_fallback_proxy"] = text != ""
	}
	return sanitizePublicMap(public)
}

func (s *Store) getenv(key string) string {
	value, _ := s.lookupEnv(key)
	return value
}

func (s *Store) lookupEnv(key string) (string, bool) {
	if s == nil || s.env == nil {
		return "", false
	}
	return s.env(key)
}

func readJSONObject(path string) (map[string]any, error) {
	candidates := []string{path, path + ".bak"}
	for _, candidate := range candidates {
		raw, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var payload any
		if err := jsonio.Unmarshal(raw, &payload); err != nil {
			continue
		}
		object, ok := payload.(map[string]any)
		if !ok {
			continue
		}
		return cloneMap(object), nil
	}
	if _, err := os.Stat(path); err == nil {
		return map[string]any{}, nil
	}
	return map[string]any{}, nil
}

func promoteLegacySettings(data map[string]any) map[string]any {
	return promoteLegacyProxyRuntime(promoteLegacyBasic(data))
}

func promoteLegacyBasic(data map[string]any) map[string]any {
	next := cloneMap(data)
	if next == nil {
		next = map[string]any{}
	}
	basic := mapOf(next["basic"])
	if basic == nil {
		return next
	}
	if _, exists := next["proxy"]; !exists {
		if _, ok := basic["proxy"]; ok {
			next["proxy"] = strings.TrimSpace(asString(basic["proxy"]))
		}
	}
	if _, exists := next["base_url"]; !exists {
		if _, ok := basic["base_url"]; ok {
			next["base_url"] = strings.TrimRight(strings.TrimSpace(asString(basic["base_url"])), "/")
		}
	}
	if _, exists := next["image_retention_days"]; !exists {
		if _, ok := basic["image_expire_hours"]; ok {
			next["image_retention_days"] = basic["image_expire_hours"]
		}
	}
	return next
}

func promoteLegacyProxyRuntime(data map[string]any) map[string]any {
	next := cloneMap(data)
	if next == nil {
		next = map[string]any{}
	}
	flatMode := strings.ToLower(strings.TrimSpace(asString(next["clearance_mode"])))
	flatURL := strings.TrimSpace(asString(next["flaresolverr_url"]))
	if flatMode != "flaresolverr" && flatMode != "manual" && flatURL == "" {
		return next
	}
	if _, ok := next["proxy_runtime"].(map[string]any); ok {
		return next
	}
	mode := flatMode
	if mode != "flaresolverr" && mode != "manual" {
		if flatURL != "" {
			mode = "flaresolverr"
		} else {
			return next
		}
	}
	clearance := map[string]any{
		"enabled": true,
		"mode":    mode,
	}
	if mode == "flaresolverr" {
		clearance["flaresolverr_url"] = flatURL
	} else {
		clearance["flaresolverr_url"] = ""
	}
	// install.sh 旧版顶层 clearance_refresh_interval 提升进 clearance.refresh_interval。
	if raw, ok := next["clearance_refresh_interval"]; ok {
		if interval := asInt(raw, 0); interval > 0 {
			clearance["refresh_interval"] = maxInt(60, interval)
		}
	}
	next["proxy_runtime"] = map[string]any{
		"enabled":     true,
		"egress_mode": "direct",
		"clearance":   clearance,
	}
	return next
}

func publicBackup(settings map[string]any) map[string]any {
	public := cloneMap(settings)
	if public == nil {
		public = map[string]any{}
	}
	accessKeyID := strings.TrimSpace(asString(public["access_key_id"]))
	secret := strings.TrimSpace(asString(public["secret_access_key"]))
	passphrase := strings.TrimSpace(asString(public["passphrase"]))
	public["access_key_id"] = ""
	public["secret_access_key"] = ""
	public["passphrase"] = ""
	public["has_access_key_id"] = accessKeyID != ""
	public["has_secret_access_key"] = secret != ""
	public["has_passphrase"] = passphrase != ""
	return public
}

func publicImageStorage(settings map[string]any) map[string]any {
	return maskPublicImageStorage(settings)
}

func publicAIReview(settings map[string]any) map[string]any {
	public := cloneMap(settings)
	if public == nil {
		public = map[string]any{}
	}
	apiKey := strings.TrimSpace(asString(public["api_key"]))
	public["api_key"] = ""
	public["has_api_key"] = apiKey != ""
	return public
}

func publicProxyRuntime(runtime map[string]any) map[string]any {
	public := cloneMap(runtime)
	if public == nil {
		public = map[string]any{}
	}
	if value, ok := public["proxy_url"]; ok {
		text := strings.TrimSpace(asString(value))
		public["proxy_url"] = proxy.MaskProxyCredentials(text)
		public["has_proxy"] = text != ""
	}
	if value, ok := public["resource_proxy_url"]; ok {
		text := strings.TrimSpace(asString(value))
		public["resource_proxy_url"] = proxy.MaskProxyCredentials(text)
		public["has_resource_proxy"] = text != ""
	}
	clearance := mapOf(public["clearance"])
	if clearance == nil {
		return public
	}
	cookies := strings.TrimSpace(asString(clearance["cf_cookies"]))
	token := strings.TrimSpace(asString(clearance["cf_clearance"]))
	clearance["cf_cookies"] = ""
	clearance["cf_clearance"] = ""
	clearance["has_cf_cookies"] = cookies != ""
	clearance["has_cf_clearance"] = token != ""
	public["clearance"] = clearance
	return public
}

func publicBasic(basic, settings map[string]any) map[string]any {
	public := cloneMap(basic)
	if public == nil {
		public = map[string]any{}
	}
	proxyText := strings.TrimSpace(asString(settings["proxy"]))
	public["proxy"] = proxy.MaskProxyCredentials(proxyText)
	public["has_proxy"] = proxyText != ""
	public["base_url"] = strings.TrimRight(strings.TrimSpace(asString(settings["base_url"])), "/")
	return public
}

var sensitiveConfigKeyTokens = []string{
	"token", "cookie", "authorization", "password", "secret", "api_key", "apikey",
	"clearance", "bearer", "passphrase", "access_key", "dsn",
}

// sanitizePublicMap 是 Public() 的递归安全兜底：屏蔽未知嵌套敏感字段（子串匹配可覆盖
// 渠道前缀键，如 vivify_cookie / chatgpt_access_token），并把字符串中的代理 URL
// userinfo 掩码。has_* / masked_* 布尔投影键不参与整值脱敏，避免误删已有 has_* 惯例。
func sanitizePublicMap(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = sanitizePublicValue(key, item)
	}
	return out
}

func sanitizePublicValue(key string, value any) any {
	if isKnownSafeSection(key) {
		// 已知安全分节（如 image_error_messages）：内部键名可能命中敏感 token
		// （token_invalid），但值是用户可读文案，不做敏感键红action；仍递归保持结构。
		return sanitizeSafeValue(value)
	}
	if isSensitiveConfigKey(key) && !isPublicFlagKey(key) && !isEmptyPublicValue(value) {
		switch typed := value.(type) {
		case map[string]any:
			// 敏感键的 map 可能是混合 section（如 proxy_runtime.clearance），
			// 递归处理而不是整段删除，保留 has_* 惯例与非敏感设置项。
			return sanitizePublicMap(typed)
		case []any, []string:
			// 敏感键的列表值（如结构化 cookies）整体脱敏。
			return "[REDACTED]"
		default:
			return "[REDACTED]"
		}
	}
	switch typed := value.(type) {
	case map[string]any:
		return sanitizePublicMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizePublicValue("", item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = proxy.MaskProxyCredentials(item)
		}
		return out
	case string:
		return proxy.MaskProxyCredentials(typed)
	default:
		return value
	}
}

// isKnownSafeSection 判定已知安全分节：键名不参与敏感 token 匹配的脱敏，
// 值按普通字符串/结构递归处理。目前只有 image_error_messages（用户可读文案）。
func isKnownSafeSection(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	return lower == "image_error_messages"
}

func sanitizeSafeValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = sanitizeSafeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeSafeValue(item)
		}
		return out
	case string:
		return proxy.MaskProxyCredentials(typed)
	default:
		return value
	}
}

func isSensitiveConfigKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, token := range sensitiveConfigKeyTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func isPublicFlagKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	return strings.HasPrefix(lower, "has_") || strings.HasPrefix(lower, "masked_")
}

func isEmptyPublicValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []any:
		return len(typed) == 0
	case []string:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	default:
		return false
	}
}

func asString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	default:
		return fmt.Sprint(typed)
	}
}

func asInt(value any, fallback int) int {
	switch typed := value.(type) {
	case nil:
		return fallback
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		n, err := typed.Int64()
		if err != nil {
			return fallback
		}
		return int(n)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return fallback
		}
		return n
	default:
		return fallback
	}
}

func asBool(value any, fallback bool) bool {
	switch typed := value.(type) {
	case nil:
		return fallback
	case bool:
		return typed
	case int:
		return boolFromNumber(float64(typed), fallback)
	case int64:
		return boolFromNumber(float64(typed), fallback)
	case float64:
		return boolFromNumber(typed, fallback)
	case json.Number:
		n, err := typed.Float64()
		if err != nil {
			return fallback
		}
		return boolFromNumber(n, fallback)
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return fallback
		}
	default:
		return fallback
	}
}

func boolFromNumber(n float64, fallback bool) bool {
	if n == 1 {
		return true
	}
	if n == 0 {
		return false
	}
	return fallback
}

func mapOf(value any) map[string]any {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	return typed
}

func cloneMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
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
	if err := jsonio.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}
