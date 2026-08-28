package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/version"
)

const (
	AuthKeyEnv    = "CHATGPT2API_AUTH_KEY"
	BaseURLEnv    = "CHATGPT2API_BASE_URL"
	ConfigPathEnv = "CHATGPT2API_CONFIG"
	ListenEnv     = "CHATGPT2API_LISTEN"
	HostEnv       = "CHATGPT2API_HOST"
	PortEnv       = "CHATGPT2API_PORT"

	FireflyEnabledEnv      = "CHATGPT2API_FIREFLY_ENABLED"
	FireflyVideoEnabledEnv = "CHATGPT2API_FIREFLY_VIDEO_ENABLED"
	GoChatCompletionsEnv   = "CHATGPT2API_GO_CHATGPT_CHAT_COMPLETIONS"
	GoMessagesEnv          = "CHATGPT2API_GO_CHATGPT_MESSAGES"
	GoSearchEnv            = "CHATGPT2API_GO_SEARCH"
	CurlBridgeEndpointEnv  = "CHATGPT2API_CURL_BRIDGE_ENDPOINT"
	CurlBridgeTokenEnv     = "CHATGPT2API_CURL_BRIDGE_TOKEN"

	// GoWriteEnvPrefix 是 Phase C 控制面域 Go 写入 feature flag 的环境变量前缀。
	// 完整变量形如 CHATGPT2API_GO_WRITE_SETTINGS / CHATGPT2API_GO_WRITE_AUTH_USERS。
	GoWriteEnvPrefix = "CHATGPT2API_GO_WRITE_"

	// GoLeaseEnvKey 是 Phase C owner 写权租约有效时长（秒）的环境变量。
	// 覆盖 config.json 的 go_migrate.lease_ttl_seconds；未配置时由
	// control.DefaultLeaseTTL 提供默认值。
	GoLeaseEnvKey = "CHATGPT2API_GO_LEASE_TTL_SECONDS"

	DefaultListen     = "127.0.0.1:8000"
	DefaultSolverURL  = "http://127.0.0.1:5072"
	DefaultConfigFile = "config.json"
)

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

// Store 是 ConfigStore：兼容 config.json、环境变量覆盖、未知字段保留和
// secret-safe projection。默认保持只读；C1 提供受 owner gate 保护的 Settings
// Update 写路径（internal/httpapi 负责 owner gate，本包负责 raw-safe merge/
// normalize/generation/idempotency/原子写与 read-back）。
type Store struct {
	path    string
	raw     map[string]any
	env     EnvLookup
	version string

	// writeMu 串行化 Settings Update 写路径（generation/idempotency/落盘）。
	writeMu sync.Mutex
	// rawMu 保护 s.raw 字段的并发读写。写路径与 Public() 在 writeMu 内通过
	// storeRaw/loadRaw 交换/读取 raw；其余公共 getter 用 loadRaw 捕获不可变快照。
	// s.raw 一旦赋值就不再就地修改（总是整体替换），因此捕获引用后可安全读取。
	rawMu sync.RWMutex
	// settingsGen 是 settings 域的单调 generation；expected_generation 冲突检查与
	// idempotency 记录都依赖它。C6-P1 起从持久化 sidecar 恢复（见 configGenPath/
	// configChecksum），跨重启不丢。
	settingsGen uint64
	// idempotency 记录 idempotency_key -> actor + canonical patch fingerprint +
	// 上次结果，保证同 key 同 patch 不重复写；超过上限按 FIFO 淘汰。
	idempotency map[string]settingsIdemRecord
	idemOrder   []string
	// proxyGen 是 proxy 域的单调 generation，与 settingsGen 独立，供 proxy
	// profiles/groups 写路径做 expected_generation 冲突检查与 idempotency。C6-P1 起
	// 与 settingsGen 一起从持久化 sidecar 恢复。
	proxyGen uint64
	// configGenPath 是共享 config.json 资源的 fencing sidecar 路径（<config>.generation.json）。
	// 为空（LoadFromMap/无路径）时禁用 fencing：checkConfigFencingLocked 放行、
	// persistConfigFencingLocked 不落盘。C6-P1 只在真实 Go 写提交后创建 sidecar，
	// 默认 Python owner / Go flag off 不产生任何新文件。
	configGenPath string
	// configChecksum 是上次 Go 提交的 config.json 主文件内容的规范 SHA-256（raw
	// 内容，非提升后内存视图）。空 = 无基线（首写）。settings/proxy/account groups
	// 写共用一个 checksum：任何 config 写提交后都刷新它，保证写前 stale 检测一致。
	configChecksum string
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
	raw = promoteLegacySettings(raw)

	store := &Store{
		path:          path,
		raw:           raw,
		env:           env,
		version:       strings.TrimSpace(opts.Version),
		configGenPath: configGenerationPath(path),
	}
	// C6-P1：恢复持久化 generation/checksum fencing 状态。缺失 = 首写（gen 0，
	// 无基线）；损坏/不可读/校验和不匹配 = fail-closed（unavailableErr），写路径
	// 全部拒绝直到进程重启重建。读取不受影响。
	if marker, err := loadConfigFencing(path); err != nil {
		store.unavailableErr = err
	} else if marker != nil {
		store.settingsGen = marker.SettingsGen
		store.proxyGen = marker.ProxyGen
		store.configChecksum = marker.Checksum
	}
	if info, err := os.Stat(path); err == nil {
		store.loadedMtimeNs = info.ModTime().UnixNano()
	}
	if store.version == "" {
		store.version = version.Read(version.Resolve(opts.VersionPath))
	}
	if strings.TrimSpace(store.AuthKey()) == "" {
		return nil, fmt.Errorf("auth-key 未设置：请设置环境变量 %s 或在 config.json 中填写 auth-key", AuthKeyEnv)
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
	if strings.TrimSpace(store.AuthKey()) == "" {
		return nil, fmt.Errorf("auth-key 未设置：请设置环境变量 %s 或在配置中填写 auth-key", AuthKeyEnv)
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
	// 环境变量存在即参与优先级（含空白）：空白不得回退到文件里的合法 auth-key。
	if value, ok := s.lookupEnv(AuthKeyEnv); ok {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(asString(s.loadRaw()["auth-key"]))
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

// ConfiguredSolverURLs 只返回配置里的 solver_urls，未配置时为空，不注入运行时默认值。
func (s *Store) ConfiguredSolverURLs() []string {
	if s == nil {
		return []string{}
	}
	section := mapOf(s.loadRaw()["turnstile"])
	if section == nil {
		return []string{}
	}
	urls := normalizeSolverURLs(section["solver_urls"])
	if urls == nil {
		return []string{}
	}
	return urls
}

// SolverURLs 是运行时地址：配置为空时回落到 DefaultSolverURL。
func (s *Store) SolverURLs() []string {
	urls := s.ConfiguredSolverURLs()
	if len(urls) == 0 {
		return []string{DefaultSolverURL}
	}
	return urls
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

func (s *Store) GoChatCompletionsEnabled() bool {
	return s.goMigrateBool("chatgpt", "chat_completions", GoChatCompletionsEnv)
}

func (s *Store) GoMessagesEnabled() bool {
	return s.goMigrateBool("chatgpt", "messages", GoMessagesEnv)
}

func (s *Store) GoSearchEnabled() bool {
	return s.goMigrateBool("chatgpt", "search", GoSearchEnv)
}

// GoWriteEnabled 读取 Phase C 控制面域的 Go 写入 feature flag，默认关闭。
// 优先级：环境变量 CHATGPT2API_GO_WRITE_<DOMAIN>（存在且非空时覆盖）> config.json
// 的 go_migrate.<domain>.enabled。owner 状态机 active+go 与 flag 同时满足时
// control.Manager.CanWrite 才为真，保证默认保持 Python owner 只读行为。
func (s *Store) GoWriteEnabled(domain string) bool {
	if s == nil {
		return false
	}
	envKey := GoWriteEnvPrefix + strings.ToUpper(strings.NewReplacer("-", "_").Replace(strings.TrimSpace(domain)))
	if value, ok := s.lookupEnv(envKey); ok && strings.TrimSpace(value) != "" {
		return asBool(value, false)
	}
	section := mapOf(s.loadRaw()["go_migrate"])
	if section == nil {
		return false
	}
	entry := mapOf(section[strings.ToLower(strings.TrimSpace(domain))])
	if entry == nil {
		return false
	}
	value, ok := entry["enabled"]
	if !ok {
		return false
	}
	return asBool(value, false)
}

// GoLeaseTTLSeconds 读取 Phase C owner 写权租约有效时长（秒），默认 0（未配置时由
// control.DefaultLeaseTTL 提供默认值）。优先级：环境变量
// CHATGPT2API_GO_LEASE_TTL_SECONDS（存在且非空时覆盖）> config.json 的
// go_migrate.lease_ttl_seconds。配置为 0 或缺失时由组合根使用默认 TTL，保持既有
// flag-off / Python owner 只读行为不变。
func (s *Store) GoLeaseTTLSeconds() int64 {
	if s == nil {
		return 0
	}
	if value, ok := s.lookupEnv(GoLeaseEnvKey); ok && strings.TrimSpace(value) != "" {
		return int64(asInt(value, 0))
	}
	migration := mapOf(s.loadRaw()["go_migrate"])
	if migration == nil {
		return 0
	}
	return int64(asInt(migration["lease_ttl_seconds"], 0))
}

// CurlBridgeEndpoint/CurlBridgeToken 读取临时 curl_cffi helper 边界。
// 环境变量一旦存在（含空值）即覆盖配置，允许部署侧显式禁用。
func (s *Store) CurlBridgeEndpoint() string {
	if s == nil {
		return ""
	}
	if value, ok := s.lookupEnv(CurlBridgeEndpointEnv); ok {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(asString(s.curlBridgeSection()["endpoint"]))
}

func (s *Store) CurlBridgeToken() string {
	if s == nil {
		return ""
	}
	if value, ok := s.lookupEnv(CurlBridgeTokenEnv); ok {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(asString(s.curlBridgeSection()["token"]))
}

func (s *Store) curlBridgeSection() map[string]any {
	migration := mapOf(s.loadRaw()["go_migrate"])
	if migration == nil {
		return map[string]any{}
	}
	transport := mapOf(migration["transport"])
	if transport == nil {
		return map[string]any{}
	}
	section := mapOf(transport["curl_cffi"])
	if section == nil {
		return map[string]any{}
	}
	return section
}

func (s *Store) goMigrateBool(channelID, endpoint, envKey string) bool {
	if s == nil {
		return false
	}
	if envKey != "" {
		if value, ok := s.lookupEnv(envKey); ok && strings.TrimSpace(value) != "" {
			return asBool(value, false)
		}
	}
	section := mapOf(s.loadRaw()["go_migrate"])
	if section == nil {
		return false
	}
	channel := mapOf(section[channelID])
	if channel == nil {
		return false
	}
	value, ok := channel[endpoint]
	if !ok {
		return false
	}
	return asBool(value, false)
}

// ChannelEnvKey 对应 Python CHATGPT2API_<CHANNEL>_<FIELD>，例如
// CHATGPT2API_FIREFLY_ENABLED / CHATGPT2API_FIREFLY_VIDEO_ENABLED。
func ChannelEnvKey(channelID, key string) string {
	id := strings.ToUpper(strings.TrimSpace(channelID))
	field := strings.ToUpper(strings.TrimSpace(key))
	if id == "" || field == "" {
		return ""
	}
	return "CHATGPT2API_" + id + "_" + field
}

// ChannelValue 读路径：非空 env > channels.<id>.<key> > 历史平铺键 <id>_<key>。
// 环境变量存在但空白时按 Python Firefly 规范回落配置，不覆盖 nested/flat。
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
//
// C6-P1：Save 也是 config.json 写，必须过同样的 fencing 边界 —— 写前校验外部
// 改写（存在基线时拒绝 stale），写后刷新并原子提交 sidecar checksum（generation
// 不变，Save 不推进业务 generation）。sidecar 持久化失败同样 fail-closed。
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
	if err := s.checkConfigFencingLocked(); err != nil {
		return err
	}
	if err := s.writeConfigFile(ctx, path, s.loadRaw()); err != nil {
		return err
	}
	checksum, err := jsonio.Checksum(s.loadRaw())
	if err != nil {
		return s.fencingPersistFailLocked(err)
	}
	s.configChecksum = checksum
	if err := s.persistConfigFencingLocked(); err != nil {
		return s.fencingPersistFailLocked(err)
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
	return jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup())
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
	// 注入 Python ConfigStore.get() 的计算/默认字段（scalar + 渠道 flat + 分节归一化）。
	s.publicSettingsDefaults(public)
	public["turnstile"] = map[string]any{"solver_urls": s.ConfiguredSolverURLs()}
	public["backup"] = publicBackup(mapOf(public["backup"]))
	public["image_storage"] = publicImageStorage(mapOf(public["image_storage"]))
	public["ai_review"] = publicAIReview(mapOf(public["ai_review"]))
	if runtime := mapOf(public["proxy_runtime"]); runtime != nil {
		public["proxy_runtime"] = publicProxyRuntime(runtime)
	}
	if basic := mapOf(public["basic"]); basic != nil {
		public["basic"] = publicBasic(basic, public)
	}
	if migration := mapOf(public["go_migrate"]); migration != nil {
		public["go_migrate"] = publicGoMigrate(migration)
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

func normalizeSolverURLs(value any) []string {
	var raw []any
	switch typed := value.(type) {
	case string:
		for _, item := range strings.Split(typed, ",") {
			raw = append(raw, item)
		}
	case []any:
		raw = typed
	case []string:
		for _, item := range typed {
			raw = append(raw, item)
		}
	default:
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		url := strings.TrimRight(strings.TrimSpace(asString(item)), "/")
		if url == "" {
			continue
		}
		// 与 Python _normalize_solver_urls 对齐：不去重，保留原始顺序与重复项。
		out = append(out, url)
	}
	return out
}

func publicBackup(settings map[string]any) map[string]any {
	public := cloneMap(settings)
	if public == nil {
		public = map[string]any{}
	}
	secret := strings.TrimSpace(asString(public["secret_access_key"]))
	passphrase := strings.TrimSpace(asString(public["passphrase"]))
	public["secret_access_key"] = ""
	public["passphrase"] = ""
	public["has_secret_access_key"] = secret != ""
	public["has_passphrase"] = passphrase != ""
	return public
}

func publicImageStorage(settings map[string]any) map[string]any {
	public := cloneMap(settings)
	if public == nil {
		public = map[string]any{}
	}
	password := strings.TrimSpace(asString(public["webdav_password"]))
	public["webdav_password"] = ""
	public["has_webdav_password"] = password != ""
	return public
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

func publicGoMigrate(migration map[string]any) map[string]any {
	public := cloneMap(migration)
	transportSection := mapOf(public["transport"])
	if transportSection == nil {
		return public
	}
	transportPublic := cloneMap(transportSection)
	bridge := mapOf(transportPublic["curl_cffi"])
	if bridge == nil {
		return public
	}
	bridgePublic := cloneMap(bridge)
	token := strings.TrimSpace(asString(bridgePublic["token"]))
	bridgePublic["token"] = ""
	bridgePublic["has_token"] = token != ""
	transportPublic["curl_cffi"] = bridgePublic
	public["transport"] = transportPublic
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
	"clearance", "bearer", "passphrase", "access_key",
}

// sanitizePublicMap 是 Public() 的递归安全兜底：屏蔽未知嵌套敏感字段（子串匹配可覆盖
// 渠道前缀键，如 firefly_cookie / chatgpt_access_token），并把字符串中的代理 URL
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
