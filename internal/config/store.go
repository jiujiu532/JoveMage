package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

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
	CurlBridgeEndpointEnv  = "CHATGPT2API_CURL_BRIDGE_ENDPOINT"
	CurlBridgeTokenEnv     = "CHATGPT2API_CURL_BRIDGE_TOKEN"

	// GoWriteEnvPrefix 是 Phase C 控制面域 Go 写入 feature flag 的环境变量前缀。
	// 完整变量形如 CHATGPT2API_GO_WRITE_SETTINGS / CHATGPT2API_GO_WRITE_AUTH_USERS。
	GoWriteEnvPrefix = "CHATGPT2API_GO_WRITE_"

	DefaultListen     = "127.0.0.1:8000"
	DefaultSolverURL  = "http://127.0.0.1:5072"
	DefaultConfigFile = "config.json"
)

// EnvLookup 与 os.LookupEnv 对齐：ok=true 表示环境变量存在（即使值为空白）。
type EnvLookup func(key string) (value string, ok bool)

// Store 是 Slice 0 的只读 ConfigStore：兼容 config.json、环境变量覆盖、
// 未知字段保留和 secret-safe projection，不接管 Python 写入。
type Store struct {
	path    string
	raw     map[string]any
	env     EnvLookup
	version string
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
		path:    path,
		raw:     raw,
		env:     env,
		version: strings.TrimSpace(opts.Version),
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
	return strings.TrimSpace(asString(s.raw["auth-key"]))
}

func (s *Store) BaseURL() string {
	if s == nil {
		return ""
	}
	if value := strings.TrimSpace(s.getenv(BaseURLEnv)); value != "" {
		return strings.TrimRight(value, "/")
	}
	return strings.TrimRight(strings.TrimSpace(asString(s.raw["base_url"])), "/")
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
	raw, ok := s.raw["log_levels"].([]any)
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
	section := mapOf(s.raw["turnstile"])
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
	channels := mapOf(s.raw["channels"])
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
	section := mapOf(s.raw["go_migrate"])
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
	migration := mapOf(s.raw["go_migrate"])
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
	section := mapOf(s.raw["go_migrate"])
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
	if value, ok := s.raw[id+"_"+field]; ok {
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
	return asInt(s.raw[key], fallback)
}

// Bool 读取顶层布尔配置。
func (s *Store) Bool(key string, fallback bool) bool {
	if s == nil {
		return fallback
	}
	return asBool(s.raw[key], fallback)
}

func (s *Store) ModelCatalog() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	section := mapOf(s.raw["model_catalog"])
	if section == nil {
		return map[string]any{}
	}
	return cloneMap(section)
}

func (s *Store) ImageGeneration() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	section := mapOf(s.raw["image_generation"])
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
	section := mapOf(s.raw["image_storage"])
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
func (s *Store) SaveContext(ctx context.Context) error {
	if s == nil {
		return fmt.Errorf("config: nil store cannot Save")
	}
	path := strings.TrimSpace(s.path)
	if path == "" {
		return fmt.Errorf("config: store has no file path; cannot Save")
	}
	return jsonio.WriteJSON(ctx, path, s.raw, jsonio.WithBackup())
}

// Raw 返回内部配置副本，保留未知字段；调用方不得假设它已脱敏。
func (s *Store) Raw() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	return cloneMap(s.raw)
}

// Public 是管理端/测试用的 secret-safe projection：去掉 auth-key，敏感字段改 has_*，
// 代理 URL 只保留掩码形式，未知嵌套敏感字段与代理凭据递归脱敏。
func (s *Store) Public() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	public := cloneMap(s.raw)
	delete(public, "auth-key")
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
	seen := map[string]struct{}{}
	for _, item := range raw {
		url := strings.TrimRight(strings.TrimSpace(asString(item)), "/")
		if url == "" {
			continue
		}
		if _, ok := seen[url]; ok {
			continue
		}
		seen[url] = struct{}{}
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
