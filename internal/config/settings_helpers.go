package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 本文件实现 C1 Settings 写路径的纯函数辅助：分节归一化、masked secret 保留、
// flat→namespace 同步/迁移、legacy basic 重建，以及 Public() 计算字段注入
// （Python ConfigStore.get() 对齐）。所有函数不直接触碰磁盘，便于单测。

// ---- 默认值（与 Python services/config.py 对齐）----

var defaultBackupInclude = map[string]any{
	"config":             true,
	"register":           true,
	"cpa":                true,
	"sub2api":            true,
	"logs":               true,
	"dashboard_metrics":  true,
	"image_tasks":        true,
	"accounts_snapshot":  true,
	"auth_keys_snapshot": true,
	"images":             false,
}

var defaultImageStorageRootPath = "chatgpt2api/images"

var defaultChatCompletionCache = map[string]any{
	"enabled":                  true,
	"ttl_seconds":              60,
	"max_entries":              256,
	"dedupe_inflight":          true,
	"stream_cache":             true,
	"normalize_messages":       true,
	"drop_adjacent_duplicates": true,
	"drop_assistant_history":   false,
}

var defaultImageErrorMessages = map[string]any{
	"fallback":           "图片生成请求失败，请稍后重试。",
	"quota":              "图片账号额度已用完，请稍后再试或联系管理员。",
	"no_account":         "当前图片账号暂不可用，可能是账号池、并发或上游波动，请稍后重试。",
	"local_busy":         "当前没有可用的图片账号或账号并发已满，请稍后重试。",
	"unsupported_model":  "当前模型不支持图片生成，请检查 model 参数。",
	"poll_timeout":       "图片任务暂未返回结果，可能仍在排队或上游处理较慢，请重试。",
	"stream_interrupted": "图片生成连接中断，可能是上游服务繁忙或网络波动，请重试。",
	"connection_failed":  "连接上游图片服务失败，可能是网络或代理波动，请重试。",
	"connection_timeout": "连接上游图片服务超时，请稍后重试。",
	"token_invalid":      "图片生成账号状态异常，请稍后重试。",
	"text_reply":         "上游返回了文本说明，未生成图片。请调整提示词或重试。",
}

const defaultProxyRuntimeUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"

var defaultThirdPartyAppsCanvasURL = "https://canvas.best"

const domainBanMatchMinLen = 8

// ---- flat→namespace 键表（Python FIREFLY/VIVIFY/GPTIMAGE2_FLAT_CONFIG_KEYS）----

// fireflyFlatKeys 映射 firefly_* 平铺键 → channels.firefly.* 内字段名。
var fireflyFlatKeys = map[string]string{
	"firefly_enabled":                 "enabled",
	"firefly_poll_interval_sec":       "poll_interval_sec",
	"firefly_gen_timeout_sec":         "gen_timeout_sec",
	"firefly_retry_max_attempts":      "retry_max_attempts",
	"firefly_refresh_interval_hours":  "refresh_interval_hours",
	"firefly_default_model":           "default_model",
	"firefly_video_enabled":           "video_enabled",
	"firefly_video_poll_interval_sec": "video_poll_interval_sec",
	"firefly_video_timeout_sec":       "video_timeout_sec",
	"firefly_video_default_model":     "video_default_model",
}

var vivifyFlatKeys = map[string]string{
	"vivify_enabled":             "enabled",
	"vivify_poll_interval_sec":   "poll_interval_sec",
	"vivify_gen_timeout_sec":     "gen_timeout_sec",
	"vivify_retry_max_attempts":  "retry_max_attempts",
	"vivify_default_model":       "default_model",
	"vivify_base_url":            "base_url",
	"vivify_credits_ttl_minutes": "credits_ttl_minutes",
}

var gptimage2FlatKeys = map[string]string{
	"gptimage2_enabled":             "enabled",
	"gptimage2_poll_interval_sec":   "poll_interval_sec",
	"gptimage2_gen_timeout_sec":     "gen_timeout_sec",
	"gptimage2_retry_max_attempts":  "retry_max_attempts",
	"gptimage2_base_url":            "base_url",
	"gptimage2_credits_ttl_minutes": "credits_ttl_minutes",
}

// ---- 数值/字符串小工具 ----

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func asFloat(value any, fallback float64) float64 {
	switch typed := value.(type) {
	case nil:
		return fallback
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		n, err := typed.Float64()
		if err != nil {
			return fallback
		}
		return n
	case string:
		var n float64
		if _, err := fmt.Sscanf(strings.TrimSpace(typed), "%g", &n); err != nil {
			return fallback
		}
		return n
	default:
		return fallback
	}
}

// orString 返回非空字符串，否则 fallback（Python `x or default`）。
func orString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func trimRightSlash(value string) string {
	return strings.TrimRight(strings.TrimSpace(value), "/")
}

// ---- 分节归一化 ----

func normalizeBackupInclude(value any) map[string]any {
	source := mapOf(value)
	out := make(map[string]any, len(defaultBackupInclude))
	for key, def := range defaultBackupInclude {
		v := def
		if source != nil {
			if _, ok := source[key]; ok {
				v = asBool(source[key], asBool(def, false))
			}
		}
		out[key] = v
	}
	return out
}

func normalizeBackupSettings(value any) map[string]any {
	source := mapOf(value)
	if source == nil {
		source = map[string]any{}
	}
	prefix := strings.Trim(strings.TrimSpace(asString(source["prefix"])), "/")
	if prefix == "" {
		prefix = "backups"
	}
	return map[string]any{
		"enabled":           asBool(source["enabled"], false),
		"provider":          "cloudflare_r2",
		"account_id":        strings.TrimSpace(asString(source["account_id"])),
		"access_key_id":     strings.TrimSpace(asString(source["access_key_id"])),
		"secret_access_key": strings.TrimSpace(asString(source["secret_access_key"])),
		"bucket":            strings.TrimSpace(asString(source["bucket"])),
		"prefix":            prefix,
		"interval_minutes":  maxInt(1, asInt(source["interval_minutes"], 360)),
		"rotation_keep":     maxInt(0, asInt(source["rotation_keep"], 10)),
		"encrypt":           asBool(source["encrypt"], false),
		"passphrase":        strings.TrimSpace(asString(source["passphrase"])),
		"include":           normalizeBackupInclude(source["include"]),
	}
}

func normalizeImageStorageSettings(value any) map[string]any {
	source := mapOf(value)
	if source == nil {
		source = map[string]any{}
	}
	mode := strings.ToLower(strings.TrimSpace(asString(source["mode"])))
	if mode != "local" && mode != "webdav" && mode != "both" {
		mode = "local"
	}
	enabled := asBool(source["enabled"], false)
	if !enabled {
		mode = "local"
	}
	rootPath := strings.Trim(strings.TrimSpace(asString(source["webdav_root_path"])), "/")
	if rootPath == "" {
		rootPath = defaultImageStorageRootPath
	}
	return map[string]any{
		"enabled":          enabled,
		"mode":             mode,
		"webdav_url":       trimRightSlash(asString(source["webdav_url"])),
		"webdav_username":  strings.TrimSpace(asString(source["webdav_username"])),
		"webdav_password":  strings.TrimSpace(asString(source["webdav_password"])),
		"webdav_root_path": rootPath,
		"public_base_url":  trimRightSlash(asString(source["public_base_url"])),
	}
}

func validateImageStorageSettings(settings map[string]any) error {
	if !asBool(settings["enabled"], false) {
		return nil
	}
	if strings.TrimSpace(asString(settings["webdav_url"])) == "" {
		return fmt.Errorf("启用 WebDAV 图片存储后必须填写 WebDAV URL")
	}
	if strings.TrimSpace(asString(settings["webdav_password"])) == "" {
		return fmt.Errorf("启用 WebDAV 图片存储后必须填写 WebDAV 密码")
	}
	return nil
}

func normalizeChatCompletionCacheSettings(value any) map[string]any {
	source := mapOf(value)
	if source == nil {
		source = map[string]any{}
	}
	return map[string]any{
		"enabled":                  asBool(source["enabled"], asBool(defaultChatCompletionCache["enabled"], true)),
		"ttl_seconds":              maxInt(0, asInt(source["ttl_seconds"], asInt(defaultChatCompletionCache["ttl_seconds"], 60))),
		"max_entries":              maxInt(1, asInt(source["max_entries"], asInt(defaultChatCompletionCache["max_entries"], 256))),
		"dedupe_inflight":          asBool(source["dedupe_inflight"], asBool(defaultChatCompletionCache["dedupe_inflight"], true)),
		"stream_cache":             asBool(source["stream_cache"], asBool(defaultChatCompletionCache["stream_cache"], true)),
		"normalize_messages":       asBool(source["normalize_messages"], asBool(defaultChatCompletionCache["normalize_messages"], true)),
		"drop_adjacent_duplicates": asBool(source["drop_adjacent_duplicates"], asBool(defaultChatCompletionCache["drop_adjacent_duplicates"], true)),
		"drop_assistant_history":   asBool(source["drop_assistant_history"], asBool(defaultChatCompletionCache["drop_assistant_history"], false)),
	}
}

func normalizeThirdPartyAppsSettings(value any) map[string]any {
	source := mapOf(value)
	if source == nil {
		source = map[string]any{}
	}
	canvas := mapOf(source["infinite_canvas"])
	if canvas == nil {
		canvas = map[string]any{}
	}
	url := strings.TrimSpace(asString(canvas["url"]))
	if url == "" {
		url = defaultThirdPartyAppsCanvasURL
	}
	return map[string]any{
		"infinite_canvas": map[string]any{
			"enabled": asBool(canvas["enabled"], false),
			"url":     url,
		},
	}
}

func normalizeStatusCodes(value any) []any {
	var items []any
	switch typed := value.(type) {
	case []any:
		items = typed
	case []int:
		for _, n := range typed {
			items = append(items, n)
		}
	case []json.Number:
		for _, n := range typed {
			items = append(items, n)
		}
	default:
		return []any{403}
	}
	out := make([]any, 0, len(items))
	seen := map[int]struct{}{}
	for _, item := range items {
		if _, isBool := item.(bool); isBool {
			continue
		}
		status := asInt(item, 0)
		if status < 100 || status > 599 {
			continue
		}
		if _, ok := seen[status]; ok {
			continue
		}
		seen[status] = struct{}{}
		out = append(out, status)
	}
	if len(out) == 0 {
		return []any{403}
	}
	return out
}

func normalizeProxyRuntimeSettings(source map[string]any, previousClearance map[string]any) map[string]any {
	if source == nil {
		source = map[string]any{}
	}
	clearanceSource := mapOf(source["clearance"])
	if clearanceSource == nil {
		clearanceSource = map[string]any{}
	}
	if previousClearance == nil {
		previousClearance = map[string]any{}
	}

	egressMode := strings.ToLower(strings.TrimSpace(asString(source["egress_mode"])))
	if egressMode != "direct" && egressMode != "single_proxy" {
		egressMode = "direct"
	}
	clearanceMode := strings.ToLower(strings.TrimSpace(asString(clearanceSource["mode"])))
	if clearanceMode != "none" && clearanceMode != "manual" && clearanceMode != "flaresolverr" {
		clearanceMode = "none"
	}
	userAgent := strings.TrimSpace(asString(clearanceSource["user_agent"]))
	if userAgent == "" {
		userAgent = defaultProxyRuntimeUserAgent
	}
	browser := strings.TrimSpace(asString(clearanceSource["browser"]))
	if browser == "" {
		browser = "chrome"
	}

	cfCookies := strings.TrimSpace(asString(clearanceSource["cf_cookies"]))
	cfClearance := strings.TrimSpace(asString(clearanceSource["cf_clearance"]))
	if cfCookies == "" && asBool(clearanceSource["has_cf_cookies"], false) {
		cfCookies = strings.TrimSpace(asString(previousClearance["cf_cookies"]))
	}
	if cfClearance == "" && asBool(clearanceSource["has_cf_clearance"], false) {
		cfClearance = strings.TrimSpace(asString(previousClearance["cf_clearance"]))
	}

	return map[string]any{
		"enabled":                    asBool(source["enabled"], false),
		"egress_mode":                egressMode,
		"proxy_url":                  strings.TrimSpace(asString(source["proxy_url"])),
		"resource_proxy_url":         strings.TrimSpace(asString(source["resource_proxy_url"])),
		"skip_ssl_verify":            asBool(source["skip_ssl_verify"], false),
		"reset_session_status_codes": normalizeStatusCodes(source["reset_session_status_codes"]),
		"clearance": map[string]any{
			"enabled":          asBool(clearanceSource["enabled"], false),
			"mode":             clearanceMode,
			"cf_cookies":       cfCookies,
			"cf_clearance":     cfClearance,
			"user_agent":       userAgent,
			"browser":          browser,
			"flaresolverr_url": strings.TrimSpace(asString(clearanceSource["flaresolverr_url"])),
			"timeout_sec":      maxInt(1, asInt(clearanceSource["timeout_sec"], 60)),
			"refresh_interval": maxInt(60, asInt(clearanceSource["refresh_interval"], 3600)),
			"warm_up_on_start": asBool(clearanceSource["warm_up_on_start"], false),
		},
	}
}

func normalizeLogLevels(value any) []any {
	items, ok := value.([]any)
	if !ok {
		return []any{}
	}
	allowed := map[string]struct{}{"debug": {}, "info": {}, "warning": {}, "error": {}}
	out := make([]any, 0, len(items))
	for _, item := range items {
		level := strings.ToLower(strings.TrimSpace(asString(item)))
		if _, ok := allowed[level]; ok {
			out = append(out, level)
		}
	}
	return out
}

func normalizeSensitiveWords(value any) []any {
	items, ok := value.([]any)
	if !ok {
		return []any{}
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		word := strings.TrimSpace(asString(item))
		if word != "" {
			out = append(out, word)
		}
	}
	return out
}

func normalizeBanRuleList(value any) []any {
	var raw []any
	switch typed := value.(type) {
	case []any:
		raw = typed
	case []map[string]any:
		for _, item := range typed {
			raw = append(raw, item)
		}
	default:
		return []any{}
	}
	out := make([]any, 0, len(raw))
	for _, item := range raw {
		rule := mapOf(item)
		if rule == nil {
			continue
		}
		match := strings.TrimSpace(asString(rule["match"]))
		if len(match) < domainBanMatchMinLen {
			continue
		}
		entry := map[string]any{
			"match":   match,
			"enabled": asBool(rule["enabled"], true),
		}
		if rid := strings.TrimSpace(asString(rule["id"])); rid != "" {
			entry["id"] = rid
		}
		out = append(out, entry)
	}
	return out
}

// normalizeDomainBanRules 按渠道分桶；旧全局 list 归 chatgpt 桶（Python 语义）。
func normalizeDomainBanRules(value any) map[string]any {
	if source := mapOf(value); source != nil {
		out := map[string]any{}
		for bucket, items := range source {
			key := strings.ToLower(strings.TrimSpace(asString(bucket)))
			if key == "" {
				continue
			}
			out[key] = normalizeBanRuleList(items)
		}
		if _, ok := out["global"]; !ok {
			out["global"] = []any{}
		}
		if _, ok := out["chatgpt"]; !ok {
			out["chatgpt"] = []any{}
		}
		return out
	}
	if list, ok := value.([]any); ok {
		return map[string]any{"global": []any{}, "chatgpt": normalizeBanRuleList(list)}
	}
	if list, ok := value.([]map[string]any); ok {
		arr := make([]any, 0, len(list))
		for _, item := range list {
			arr = append(arr, item)
		}
		return map[string]any{"global": []any{}, "chatgpt": normalizeBanRuleList(arr)}
	}
	return map[string]any{"global": []any{}, "chatgpt": []any{}}
}

func normalizeImageErrorMessages(value any) map[string]any {
	source := mapOf(value)
	messages := make(map[string]any, len(defaultImageErrorMessages))
	for key, def := range defaultImageErrorMessages {
		msg := asString(def)
		if source != nil {
			if custom := strings.TrimSpace(asString(source[key])); custom != "" {
				msg = custom
			}
		}
		messages[key] = msg
	}
	return messages
}

func normalizeUpscaleEngine(value any) string {
	engine := strings.ToLower(strings.TrimSpace(asString(value)))
	if engine != "sharp_lanczos3" && engine != "pillow_lanczos" {
		return "sharp_lanczos3"
	}
	return engine
}

// normalizeSettingsSections 按 Python update() 对候选 raw 的分节归一化顺序执行：
// backup / image_storage（含校验）/ chat_completion_cache / third_party_apps /
// domain_ban_rules / proxy_runtime（用 current 的既有 clearance 兜底 has_*）。
func normalizeSettingsSections(current, nextData map[string]any) error {
	if _, ok := nextData["backup"]; ok {
		nextData["backup"] = normalizeBackupSettings(nextData["backup"])
	}
	if _, ok := nextData["image_storage"]; ok {
		normalized := normalizeImageStorageSettings(nextData["image_storage"])
		if err := validateImageStorageSettings(normalized); err != nil {
			return &SettingsValidationError{Message: err.Error()}
		}
		nextData["image_storage"] = normalized
	}
	if _, ok := nextData["chat_completion_cache"]; ok {
		nextData["chat_completion_cache"] = normalizeChatCompletionCacheSettings(nextData["chat_completion_cache"])
	}
	if _, ok := nextData["third_party_apps"]; ok {
		nextData["third_party_apps"] = normalizeThirdPartyAppsSettings(nextData["third_party_apps"])
	}
	if _, ok := nextData["domain_ban_rules"]; ok {
		nextData["domain_ban_rules"] = normalizeDomainBanRules(nextData["domain_ban_rules"])
	}
	if runtimeSection, ok := nextData["proxy_runtime"]; ok {
		var prevClearance map[string]any
		if currentRuntime := mapOf(current["proxy_runtime"]); currentRuntime != nil {
			prevClearance = mapOf(normalizeProxyRuntimeSettings(currentRuntime, nil)["clearance"])
		}
		nextData["proxy_runtime"] = normalizeProxyRuntimeSettings(mapOf(runtimeSection), prevClearance)
	}
	return nil
}

// ---- masked secret 保留（Python _preserve_masked_secrets）----

func maskedSecretKeepPrevious(incoming, hasFlag any, previous string) string {
	text := strings.TrimSpace(asString(incoming))
	if text == "" || text == SecretSentinel || asBool(hasFlag, false) {
		return previous
	}
	return text
}

// isMaskedProxy 判断代理 URL 是否携带脱敏标记（proxy.MaskProxyCredentials 的
// userinfo 掩码）。回写时检测到掩码值应保留旧值，避免把 [REDACTED] 当真值落盘。
func isMaskedProxy(text string) bool {
	return strings.Contains(text, "[REDACTED]@")
}

// preserveMaskedProxies 防止 Public() 的脱敏投影被回写成 raw：当 incoming 的
// proxy / fallback_proxy / proxy_runtime.proxy_url / resource_proxy_url 是掩码
// 值时，用 previous 的原始值替换（与 masked secret 保留同一语义）。
func preserveMaskedProxies(previousData, nextData map[string]any) {
	for _, key := range []string{"proxy", "fallback_proxy"} {
		if incoming, ok := nextData[key]; ok {
			text := strings.TrimSpace(asString(incoming))
			if isMaskedProxy(text) {
				if prev, ok := previousData[key]; ok {
					nextData[key] = prev
				} else {
					nextData[key] = ""
				}
			}
		}
	}
	nextRuntime := mapOf(nextData["proxy_runtime"])
	if nextRuntime == nil {
		return
	}
	prevRuntime := mapOf(previousData["proxy_runtime"])
	for _, key := range []string{"proxy_url", "resource_proxy_url"} {
		incoming, ok := nextRuntime[key]
		if !ok {
			continue
		}
		text := strings.TrimSpace(asString(incoming))
		if !isMaskedProxy(text) {
			continue
		}
		if prevRuntime != nil {
			if prev, ok := prevRuntime[key]; ok {
				nextRuntime[key] = prev
				continue
			}
		}
		nextRuntime[key] = ""
	}
}

func preserveMaskedSecrets(previousData, nextData map[string]any) {
	if nextBackup, ok := nextData["backup"]; ok {
		next := mapOf(nextBackup)
		prev := mapOf(previousData["backup"])
		if next != nil && prev != nil {
			next = cloneMap(next)
			next["secret_access_key"] = maskedSecretKeepPrevious(next["secret_access_key"], next["has_secret_access_key"], strings.TrimSpace(asString(prev["secret_access_key"])))
			delete(next, "has_secret_access_key")
			next["passphrase"] = maskedSecretKeepPrevious(next["passphrase"], next["has_passphrase"], strings.TrimSpace(asString(prev["passphrase"])))
			delete(next, "has_passphrase")
			nextData["backup"] = next
		}
	}
	if nextStorage, ok := nextData["image_storage"]; ok {
		next := mapOf(nextStorage)
		prev := mapOf(previousData["image_storage"])
		if next != nil && prev != nil {
			next = cloneMap(next)
			next["webdav_password"] = maskedSecretKeepPrevious(next["webdav_password"], next["has_webdav_password"], strings.TrimSpace(asString(prev["webdav_password"])))
			delete(next, "has_webdav_password")
			nextData["image_storage"] = next
		}
	}
	if nextReview, ok := nextData["ai_review"]; ok {
		next := mapOf(nextReview)
		prev := mapOf(previousData["ai_review"])
		if next != nil && prev != nil {
			next = cloneMap(next)
			next["api_key"] = maskedSecretKeepPrevious(next["api_key"], next["has_api_key"], strings.TrimSpace(asString(prev["api_key"])))
			delete(next, "has_api_key")
			nextData["ai_review"] = next
		}
	}
}

// ---- flat→namespace 同步与迁移 ----

func syncFlatIntoNamespace(nextData map[string]any, payload map[string]any) {
	syncChannelFlat(nextData, payload, "firefly", fireflyFlatKeys)
	syncChannelFlat(nextData, payload, "vivify", vivifyFlatKeys)
	syncChannelFlat(nextData, payload, "gptimage2", gptimage2FlatKeys)
}

// syncChannelFlat 把本次提交的 flat 键无条件回写进 nested（review D3：UI 写 flat 要生效）。
func syncChannelFlat(nextData map[string]any, payload map[string]any, channel string, flatKeys map[string]string) {
	channels := mapOf(nextData["channels"])
	if channels == nil {
		channels = map[string]any{}
		nextData["channels"] = channels
	}
	node := mapOf(channels[channel])
	if node == nil {
		node = map[string]any{}
		channels[channel] = node
	}
	for flatKey, nsKey := range flatKeys {
		if value, ok := payload[flatKey]; ok {
			node[nsKey] = value
		}
	}
}

func migrateFlatToNamespace(nextData map[string]any) (map[string]any, bool) {
	changed := false
	migrateChannelFlat(nextData, "firefly", fireflyFlatKeys, &changed)
	migrateChannelFlat(nextData, "vivify", vivifyFlatKeys, &changed)
	migrateChannelFlat(nextData, "gptimage2", gptimage2FlatKeys, &changed)
	return nextData, changed
}

// migrateChannelFlat 幂等：nested 已有字段不覆盖；默认保留 flat 键（drop_flat=False）。
func migrateChannelFlat(nextData map[string]any, channel string, flatKeys map[string]string, changed *bool) {
	channels := mapOf(nextData["channels"])
	var node map[string]any
	if channels != nil {
		node = mapOf(channels[channel])
	}
	flatPresent := false
	for flatKey := range flatKeys {
		if _, ok := nextData[flatKey]; ok {
			flatPresent = true
			break
		}
	}
	if !flatPresent && (node == nil || len(node) == 0) {
		return
	}
	if channels == nil {
		channels = map[string]any{}
		nextData["channels"] = channels
	}
	if node == nil {
		node = map[string]any{}
		channels[channel] = node
	}
	for flatKey, nsKey := range flatKeys {
		value, ok := nextData[flatKey]
		if !ok {
			continue
		}
		if _, exists := node[nsKey]; !exists {
			node[nsKey] = value
			*changed = true
		}
	}
}

// legacyBasicFromSettings 重建 basic 段（Python _legacy_basic_from_settings）。
func legacyBasicFromSettings(settings map[string]any) map[string]any {
	basic := map[string]any{}
	if existing := mapOf(settings["basic"]); existing != nil {
		basic = cloneMap(existing)
	}
	basic["proxy"] = strings.TrimSpace(asString(settings["proxy"]))
	basic["base_url"] = trimRightSlash(asString(settings["base_url"]))

	var rawHours any
	if v, ok := settings["image_retention_days"]; ok {
		rawHours = v
	} else if v, ok := basic["image_expire_hours"]; ok {
		rawHours = v
	} else {
		rawHours = 30
	}
	hours := asInt(rawHours, 30)
	// Python：0/空 → 30（or 30）；负值 → max(1, 负值) = 1。
	if hours == 0 {
		hours = 30
	}
	basic["image_expire_hours"] = maxInt(1, hours)
	return basic
}

// ---- 渠道读路径（env > nested > flat，gptimage2 例外 flat 优先）----

// channelConfigValue 对齐 Python _firefly_config_value/_vivify_config_value/
// _gptimage2_config_value：env 非空覆盖；gptimage2 平铺键优先，其余 nested 优先。
func (s *Store) channelConfigValue(channelID, key string, fallback any) any {
	if s == nil {
		return fallback
	}
	if envKey := ChannelEnvKey(channelID, key); envKey != "" {
		if value, ok := s.lookupEnv(envKey); ok && strings.TrimSpace(value) != "" {
			return value
		}
	}
	section := s.ChannelSection(channelID)
	flatKey := channelID + "_" + key
	if channelID == "gptimage2" {
		if value, ok := s.loadRaw()[flatKey]; ok {
			return value
		}
		if value, ok := section[key]; ok {
			return value
		}
		return fallback
	}
	if value, ok := section[key]; ok {
		return value
	}
	if value, ok := s.loadRaw()[flatKey]; ok {
		return value
	}
	return fallback
}

// ---- Public() 计算/默认字段注入（Python ConfigStore.get() 对齐）----

// publicSettingsDefaults 就地注入 Python get() 注入的计算/default 字段，覆盖 raw
// 中缺失或非法的值。不处理 secret 脱敏（Public() 后续步骤负责）、turnstile
// （Public() 单独投影）、ai_review/go_migrate/proxy/fallback_proxy（Public() 负责）。
func (s *Store) publicSettingsDefaults(public map[string]any) {
	if public == nil || s == nil {
		return
	}

	public["refresh_account_interval_minute"] = asInt(public["refresh_account_interval_minute"], 5)
	public["image_retention_days"] = maxInt(1, asInt(public["image_retention_days"], 30))
	public["log_retention_days"] = maxInt(1, asInt(public["log_retention_days"], 30))
	public["image_poll_timeout_secs"] = maxInt(1, asInt(public["image_poll_timeout_secs"], 120))
	public["image_stream_timeout_secs"] = maxInt(1, asInt(public["image_stream_timeout_secs"], 300))
	public["image_poll_interval_secs"] = maxFloat(0.5, asFloat(public["image_poll_interval_secs"], 10.0))
	public["image_poll_initial_wait_secs"] = maxFloat(0.0, asFloat(public["image_poll_initial_wait_secs"], 10.0))
	public["image_account_concurrency"] = maxInt(1, asInt(public["image_account_concurrency"], 3))
	public["image_parallel_generation"] = asBool(public["image_parallel_generation"], true)

	// Firefly（env > nested > flat）
	public["firefly_enabled"] = asBool(s.channelConfigValue("firefly", "enabled", false), false)
	public["firefly_poll_interval_sec"] = maxInt(1, asInt(s.channelConfigValue("firefly", "poll_interval_sec", 3), 3))
	public["firefly_gen_timeout_sec"] = maxInt(1, asInt(s.channelConfigValue("firefly", "gen_timeout_sec", 180), 180))
	public["firefly_retry_max_attempts"] = maxInt(1, asInt(s.channelConfigValue("firefly", "retry_max_attempts", 3), 3))
	public["firefly_refresh_interval_hours"] = maxInt(1, asInt(s.channelConfigValue("firefly", "refresh_interval_hours", 15), 15))
	public["firefly_default_model"] = orString(asString(s.channelConfigValue("firefly", "default_model", "")), "firefly-nano-banana-pro")
	public["firefly_video_enabled"] = asBool(s.channelConfigValue("firefly", "video_enabled", false), false)
	public["firefly_video_poll_interval_sec"] = maxInt(1, asInt(s.channelConfigValue("firefly", "video_poll_interval_sec", 3), 3))
	public["firefly_video_timeout_sec"] = maxInt(1, asInt(s.channelConfigValue("firefly", "video_timeout_sec", 600), 600))
	public["firefly_video_default_model"] = orString(asString(s.channelConfigValue("firefly", "video_default_model", "")), "firefly-sora2-4s-16x9")

	// Vivify（env > nested > flat）
	public["vivify_enabled"] = asBool(s.channelConfigValue("vivify", "enabled", false), false)
	public["vivify_poll_interval_sec"] = maxInt(1, asInt(s.channelConfigValue("vivify", "poll_interval_sec", 2), 2))
	public["vivify_gen_timeout_sec"] = maxInt(1, asInt(s.channelConfigValue("vivify", "gen_timeout_sec", 180), 180))
	public["vivify_retry_max_attempts"] = maxInt(1, asInt(s.channelConfigValue("vivify", "retry_max_attempts", 3), 3))
	public["vivify_default_model"] = orString(asString(s.channelConfigValue("vivify", "default_model", "")), "vivify-gpt-image-2")
	public["vivify_base_url"] = trimRightSlash(orString(asString(s.channelConfigValue("vivify", "base_url", "")), "https://vivify.video"))
	public["vivify_credits_ttl_minutes"] = maxInt(1, asInt(s.channelConfigValue("vivify", "credits_ttl_minutes", 30), 30))

	// GPTImage2（env > flat > nested，Python _gptimage2_config_value）
	public["gptimage2_enabled"] = asBool(s.channelConfigValue("gptimage2", "enabled", false), false)
	public["gptimage2_base_url"] = trimRightSlash(orString(asString(s.channelConfigValue("gptimage2", "base_url", "")), "https://gptimage2.ai"))
	public["gptimage2_poll_interval_sec"] = maxInt(1, asInt(s.channelConfigValue("gptimage2", "poll_interval_sec", 2), 2))
	public["gptimage2_gen_timeout_sec"] = maxInt(1, asInt(s.channelConfigValue("gptimage2", "gen_timeout_sec", 180), 180))
	public["gptimage2_retry_max_attempts"] = maxInt(1, asInt(s.channelConfigValue("gptimage2", "retry_max_attempts", 3), 3))
	public["gptimage2_credits_ttl_minutes"] = maxInt(1, asInt(s.channelConfigValue("gptimage2", "credits_ttl_minutes", 30), 30))

	public["image_remove_conversation_after_result"] = asBool(public["image_remove_conversation_after_result"], false)
	public["image_error_friendly_enabled"] = asBool(public["image_error_friendly_enabled"], false)
	public["image_error_messages"] = normalizeImageErrorMessages(public["image_error_messages"])
	public["image_upscale_enabled"] = asBool(public["image_upscale_enabled"], false)
	public["image_upscale_engine"] = normalizeUpscaleEngine(public["image_upscale_engine"])
	public["auto_remove_invalid_accounts"] = asBool(public["auto_remove_invalid_accounts"], false)
	public["auto_remove_rate_limited_accounts"] = asBool(public["auto_remove_rate_limited_accounts"], false)
	public["unreachable_threshold"] = maxInt(1, asInt(public["unreachable_threshold"], 3))

	public["log_levels"] = normalizeLogLevels(public["log_levels"])
	public["sensitive_words"] = normalizeSensitiveWords(public["sensitive_words"])
	public["global_system_prompt"] = strings.TrimSpace(asString(public["global_system_prompt"]))
	// fallback_proxy 默认投影：未配置时注入空串（Python get() 语义），has_* 由 Public() 计算。
	public["fallback_proxy"] = strings.TrimSpace(asString(public["fallback_proxy"]))

	// 分节：归一化后再由 Public() 脱敏
	public["backup"] = normalizeBackupSettings(public["backup"])
	public["image_storage"] = normalizeImageStorageSettings(public["image_storage"])
	public["chat_completion_cache"] = normalizeChatCompletionCacheSettings(public["chat_completion_cache"])
	public["third_party_apps"] = normalizeThirdPartyAppsSettings(public["third_party_apps"])
	public["domain_ban_rules"] = normalizeDomainBanRules(public["domain_ban_rules"])
	public["proxy_runtime"] = normalizeProxyRuntimeSettings(mapOf(public["proxy_runtime"]), nil)
	public["basic"] = legacyBasicFromSettings(public)
}
