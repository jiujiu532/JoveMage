package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// 本文件实现 C1 Settings 写路径的纯函数辅助：分节归一化、masked secret 保留、
// flat→namespace 同步/迁移、legacy basic 重建，以及 Public() 计算字段注入
// （Python ConfigStore.get() 对齐）。所有函数不直接触碰磁盘，便于单测。

// ---- 默认值（与 Python services/config.py 对齐）----

var defaultBackupInclude = map[string]any{
	"config":             true,
	"logs":               true,
	"dashboard_metrics":  true,
	"image_tasks":        true,
	"accounts_snapshot":  true,
	"auth_keys_snapshot": true,
	"images":             false,
}

var defaultImageStorageRootPath = DefaultWebDAVRootPath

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

const (
	DefaultChatGPTImageModelName    = "gpt-image-2.6"
	DefaultChatGPTWebUpstreamModel  = "auto"
	DefaultChatGPTCodexModel        = "gpt-6-luna"
	DefaultChatGPTCodexImageModel   = "gpt-image-2.6"
	DefaultChatGPTCodexTimeoutSecs  = 1200
	MinChatGPTCodexTimeoutSecs      = 30
	MaxChatGPTCodexTimeoutSecs      = 3600
	DefaultChatGPTAccountDailyLimit = 0

	DefaultImagePollInitialWaitSecs = 10
	DefaultImagePollIntervalSecs    = 5
	DefaultImagePollTimeoutSecs     = 300
)

var defaultThirdPartyAppsCanvasURL = "https://canvas.best"

// forbiddenChatGPTImageModelPrefixes 是禁止作为 ChatGPT 生图模型名前缀的已删除或他渠道前缀，防止跨渠道冲突。
var forbiddenChatGPTImageModelPrefixes = []string{
	"firefly-",
	"gptimage2-",
	"elss-",
	"tokshub-",
	"vivify-",
	"igly-",
}

// chatgptFlatKeys 定义 ChatGPT 生图与 Codex 热配置的顶层键与 channels.chatgpt.* 命名空间键映射。
var chatgptFlatKeys = []struct {
	flatKey string
	nsKey   string
}{
	{flatKey: "image_model_name", nsKey: "image_model_name"},
	{flatKey: "default_upstream_model_name", nsKey: "default_upstream_model_name"},
	{flatKey: "image_codex_model", nsKey: "codex_model"},
	{flatKey: "image_codex_image_model", nsKey: "codex_image_model"},
	{flatKey: "image_codex_timeout_secs", nsKey: "codex_timeout_secs"},
	{flatKey: "image_account_daily_limit", nsKey: "account_daily_limit"},
}

// ---- flat→namespace 键表（保留渠道 vivify）----

var vivifyFlatKeys = map[string]string{
	"vivify_enabled":             "enabled",
	"vivify_poll_interval_sec":   "poll_interval_sec",
	"vivify_gen_timeout_sec":     "gen_timeout_sec",
	"vivify_retry_max_attempts":  "retry_max_attempts",
	"vivify_default_model":       "default_model",
	"vivify_base_url":            "base_url",
	"vivify_credits_ttl_minutes": "credits_ttl_minutes",
}

// ---- 数值/字符串小工具 ----

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(val, minVal, maxVal int) int {
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func containsSpaceOrControl(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// validateChatGPTImageModelName 校验并归一化 ChatGPT 对外生图模型名：
// 去空白为空时回落默认 gpt-image-2.6；拒绝含空白、控制字符或跨渠道/已删渠道前缀。
func validateChatGPTImageModelName(raw any) (string, error) {
	if raw == nil {
		return DefaultChatGPTImageModelName, nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", &SettingsValidationError{Message: "image_model_name 必须是字符串"}
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return DefaultChatGPTImageModelName, nil
	}
	if containsSpaceOrControl(trimmed) {
		return "", &SettingsValidationError{Message: "image_model_name 不能包含空白或非法控制字符"}
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range forbiddenChatGPTImageModelPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return "", &SettingsValidationError{
				Message: fmt.Sprintf("image_model_name 不能使用其他渠道或已删除渠道前缀 %q", prefix),
			}
		}
	}
	return trimmed, nil
}

// validateModelTokenString 校验并归一化上游/Codex 模型名称：去空白为空回落 fallback，拒绝空白与控制字符。
func validateModelTokenString(fieldName string, raw any, fallback string) (string, error) {
	if raw == nil {
		return fallback, nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", &SettingsValidationError{Message: fieldName + " 必须是字符串"}
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return fallback, nil
	}
	if containsSpaceOrControl(trimmed) {
		return "", &SettingsValidationError{Message: fieldName + " 不能包含空白或非法控制字符"}
	}
	return trimmed, nil
}

func parseFlexibleInt(value any) (int, bool) {
	switch typed := value.(type) {
	case nil, bool:
		return 0, false
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return int(n), true
		}
		if f, err := typed.Float64(); err == nil {
			return int(f), true
		}
		return 0, false
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		if n, err := json.Number(trimmed).Int64(); err == nil {
			return int(n), true
		}
		if f, err := json.Number(trimmed).Float64(); err == nil {
			return int(f), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func normalizeChatGPTCodexTimeout(value any) int {
	n, ok := parseFlexibleInt(value)
	if !ok {
		return DefaultChatGPTCodexTimeoutSecs
	}
	return clampInt(n, MinChatGPTCodexTimeoutSecs, MaxChatGPTCodexTimeoutSecs)
}

func normalizeChatGPTDailyLimit(value any) int {
	n, ok := parseFlexibleInt(value)
	if !ok {
		return DefaultChatGPTAccountDailyLimit
	}
	return maxInt(0, n)
}

// normalizeImagePollTimeoutSecs 将生图轮询超时归一化为正整数秒（最小 1，默认 300）。
func normalizeImagePollTimeoutSecs(value any) int {
	n, ok := parseFlexibleInt(value)
	if !ok {
		return DefaultImagePollTimeoutSecs
	}
	return maxInt(1, n)
}

// normalizeImagePollIntervalSecs 将生图轮询间隔归一化为正整数秒（最小 1，默认 5），
// 与 ImagePollSettings() 的整数秒口径完全一致，避免小数截断导致配置展示与运行行为漂移。
func normalizeImagePollIntervalSecs(value any) int {
	n, ok := parseFlexibleInt(value)
	if !ok {
		return DefaultImagePollIntervalSecs
	}
	return maxInt(1, n)
}

// normalizeImagePollInitialWaitSecs 将生图首次轮询等待归一化为非负整数秒（最小 0，默认 10）。
func normalizeImagePollInitialWaitSecs(value any) int {
	n, ok := parseFlexibleInt(value)
	if !ok {
		return DefaultImagePollInitialWaitSecs
	}
	return maxInt(0, n)
}

func normalizeChatGPTFieldValue(flatKey string, raw any) (any, error) {
	switch flatKey {
	case "image_model_name":
		return validateChatGPTImageModelName(raw)
	case "default_upstream_model_name":
		return validateModelTokenString(flatKey, raw, DefaultChatGPTWebUpstreamModel)
	case "image_codex_model":
		return validateModelTokenString(flatKey, raw, DefaultChatGPTCodexModel)
	case "image_codex_image_model":
		return validateModelTokenString(flatKey, raw, DefaultChatGPTCodexImageModel)
	case "image_codex_timeout_secs":
		return normalizeChatGPTCodexTimeout(raw), nil
	case "image_account_daily_limit":
		return normalizeChatGPTDailyLimit(raw), nil
	default:
		return raw, nil
	}
}

// normalizeAndSyncChatGPTSettings 校验并双向同步 ChatGPT 生图模型、Codex 与日上限热配置：
//   - 本次 patch 仅修改顶层键 → 校验归一化后同步到 channels.chatgpt.*；
//   - 本次 patch 仅修改 channels.chatgpt.* → 校验归一化后同步到顶层键；
//   - 两者同时存在 → 顶层与命名空间值均校验，以顶层为准同步覆盖两端保持一致；
//   - 既有配置已包含任一侧字段 → 补齐另一侧保持一致；未配置时不额外创建空 channels.chatgpt 块。
func normalizeAndSyncChatGPTSettings(nextData, patch map[string]any) error {
	if nextData == nil {
		return nil
	}
	patchChannels := mapOf(patch["channels"])
	var patchChatGPTSections []map[string]any
	if patchChannels != nil {
		for rawKey, rawVal := range patchChannels {
			if strings.EqualFold(strings.TrimSpace(rawKey), "chatgpt") {
				if sec := mapOf(rawVal); sec != nil {
					patchChatGPTSections = append(patchChatGPTSections, sec)
				}
			}
		}
	}

	channelsMap := mapOf(nextData["channels"])
	var chatgptNode map[string]any
	if channelsMap != nil {
		chatgptNode = mapOf(channelsMap["chatgpt"])
	}

	ensureChatGPTNode := func() map[string]any {
		if channelsMap == nil {
			channelsMap = map[string]any{}
			nextData["channels"] = channelsMap
		}
		if chatgptNode == nil {
			chatgptNode = map[string]any{}
			channelsMap["chatgpt"] = chatgptNode
		}
		return chatgptNode
	}

	for _, pair := range chatgptFlatKeys {
		_, patchHasFlat := patch[pair.flatKey]
		patchHasNS := false
		for _, sec := range patchChatGPTSections {
			if rawNSVal, exists := sec[pair.nsKey]; exists {
				patchHasNS = true
				if _, err := normalizeChatGPTFieldValue(pair.flatKey, rawNSVal); err != nil {
					return err
				}
			}
		}

		if patchHasFlat || patchHasNS {
			var sourceVal any
			if patchHasFlat {
				sourceVal = nextData[pair.flatKey]
			} else {
				sourceVal = chatgptNode[pair.nsKey]
			}
			normalized, err := normalizeChatGPTFieldValue(pair.flatKey, sourceVal)
			if err != nil {
				return err
			}
			nextData[pair.flatKey] = normalized
			node := ensureChatGPTNode()
			node[pair.nsKey] = normalized
			continue
		}

		// 本次 patch 未修改该字段：若已有配置中某一侧存在，则同步归一化至两侧保持一致。
		flatVal, hasFlat := nextData[pair.flatKey]
		var nsVal any
		hasNS := false
		if chatgptNode != nil {
			nsVal, hasNS = chatgptNode[pair.nsKey]
		}
		if !hasFlat && !hasNS {
			continue
		}
		sourceVal := flatVal
		if hasNS {
			sourceVal = nsVal
		}
		normalized, err := normalizeChatGPTFieldValue(pair.flatKey, sourceVal)
		if err != nil {
			// 历史脏值在无关字段更新时不阻断写盘，按安全默认值兜底归一化。
			normalized, _ = normalizeChatGPTFieldValue(pair.flatKey, nil)
		}
		nextData[pair.flatKey] = normalized
		node := ensureChatGPTNode()
		node[pair.nsKey] = normalized
	}
	return nil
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

// normalizeImageStorageSettings 与 validateImageStorageSettings 已迁移至 image_storage.go（支持 P4 多节点 WebDAV 与独立保留策略）。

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

// normalizeSettingsSections 对候选 raw 的分节按序归一化：
// backup / image_storage（含校验）/ chat_completion_cache / third_party_apps /
// proxy_runtime（用 current 的既有 clearance 兜底 has_*）。
func normalizeSettingsSections(current, nextData map[string]any) error {
	if _, ok := nextData["image_poll_timeout_secs"]; ok {
		nextData["image_poll_timeout_secs"] = normalizeImagePollTimeoutSecs(nextData["image_poll_timeout_secs"])
	}
	if _, ok := nextData["image_poll_interval_secs"]; ok {
		nextData["image_poll_interval_secs"] = normalizeImagePollIntervalSecs(nextData["image_poll_interval_secs"])
	}
	if _, ok := nextData["image_poll_initial_wait_secs"]; ok {
		nextData["image_poll_initial_wait_secs"] = normalizeImagePollInitialWaitSecs(nextData["image_poll_initial_wait_secs"])
	}
	if _, ok := nextData["backup"]; ok {
		nextData["backup"] = normalizeBackupSettings(nextData["backup"])
	}
	if _, ok := nextData["image_storage"]; ok {
		if err := checkImageStorageOriginPasswordChange(nextData["image_storage"]); err != nil {
			return &SettingsValidationError{Message: err.Error()}
		}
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
	if runtimeSection, ok := nextData["proxy_runtime"]; ok {
		var prevClearance map[string]any
		if currentRuntime := mapOf(current["proxy_runtime"]); currentRuntime != nil {
			prevClearance = mapOf(normalizeProxyRuntimeSettings(currentRuntime, nil)["clearance"])
		}
		nextData["proxy_runtime"] = normalizeProxyRuntimeSettings(mapOf(runtimeSection), prevClearance)
	}
	if err := normalizeAndValidateC06Settings(nextData); err != nil {
		return err
	}
	return nil
}

func validateOptionalHTTPBaseURL(field string, raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", &SettingsValidationError{Message: field + " 必须是字符串"}
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return "", &SettingsValidationError{Message: field + " 不能包含非法控制字符"}
		}
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", nil
	}
	if containsSpaceOrControl(trimmed) {
		return "", &SettingsValidationError{Message: field + " 不能包含空白字符"}
	}
	if strings.ContainsAny(trimmed, "?#") {
		return "", &SettingsValidationError{Message: field + " 不能包含查询参数或片段"}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", &SettingsValidationError{Message: field + " 必须是合法的 http:// 或 https:// 地址"}
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(parsed.Hostname()) == "" {
		return "", &SettingsValidationError{Message: field + " 仅支持包含有效主机名的 http:// 或 https:// 地址"}
	}
	if parsed.User != nil {
		return "", &SettingsValidationError{Message: field + " 不允许内嵌用户名或密码"}
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func validateStrictMinInt(field string, raw any, minVal int) (int, error) {
	n, ok := parseFlexibleInt(raw)
	if !ok {
		return 0, &SettingsValidationError{Message: fmt.Sprintf("%s 必须是整数", field)}
	}
	if n < minVal {
		return 0, &SettingsValidationError{Message: fmt.Sprintf("%s 不能小于 %d", field, minVal)}
	}
	return n, nil
}

func validateStrictMinFloat(field string, raw any, minVal float64) (float64, error) {
	var f float64
	switch typed := raw.(type) {
	case float64:
		f = typed
	case int:
		f = float64(typed)
	case int64:
		f = float64(typed)
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, &SettingsValidationError{Message: fmt.Sprintf("%s 必须是有效数值", field)}
		}
		f = parsed
	case string:
		parsed, err := json.Number(strings.TrimSpace(typed)).Float64()
		if err != nil {
			return 0, &SettingsValidationError{Message: fmt.Sprintf("%s 必须是有效数值", field)}
		}
		f = parsed
	default:
		return 0, &SettingsValidationError{Message: fmt.Sprintf("%s 必须是有效数值", field)}
	}
	if f < minVal {
		return 0, &SettingsValidationError{Message: fmt.Sprintf("%s 不能小于 %.1f", field, minVal)}
	}
	return f, nil
}

func validateNullableBool(field string, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	b, ok := raw.(bool)
	if !ok {
		return nil, &SettingsValidationError{Message: field + " 必须是布尔值或 null"}
	}
	return b, nil
}

// normalizeAndValidateC06Settings 对 C06 顶层及 channels.{chatgpt,vivify,igly} 关键边界做服务端硬校验，
// 防止绕过前端校验将非法类型、越界数值或带 userinfo 的 base_url 写入 config.json。
func normalizeAndValidateC06Settings(nextData map[string]any) error {
	if rawBase, ok := nextData["base_url"]; ok {
		normalized, err := validateOptionalHTTPBaseURL("base_url", rawBase)
		if err != nil {
			return err
		}
		nextData["base_url"] = normalized
	}
	if rawRetry, ok := nextData["image_timeout_retry_secs"]; ok && rawRetry != nil {
		v, err := validateStrictMinInt("image_timeout_retry_secs", rawRetry, 1)
		if err != nil {
			return err
		}
		nextData["image_timeout_retry_secs"] = v
	}
	if rawSettle, ok := nextData["image_settle_secs"]; ok && rawSettle != nil {
		v, err := validateStrictMinFloat("image_settle_secs", rawSettle, 0.5)
		if err != nil {
			return err
		}
		nextData["image_settle_secs"] = v
	}
	if rawEnabled, ok := nextData["image_settle_enabled"]; ok && rawEnabled != nil {
		if _, isBool := rawEnabled.(bool); !isBool {
			return &SettingsValidationError{Message: "image_settle_enabled 必须是布尔值"}
		}
	}
	if rawVivifyBase, ok := nextData["vivify_base_url"]; ok {
		normalized, err := validateOptionalHTTPBaseURL("vivify_base_url", rawVivifyBase)
		if err != nil {
			return err
		}
		nextData["vivify_base_url"] = normalized
	}
	channelsMap := mapOf(nextData["channels"])
	if channelsMap == nil {
		return nil
	}
	for _, cid := range []string{"chatgpt", "vivify", "igly"} {
		section := mapOf(channelsMap[cid])
		if section == nil {
			continue
		}
		if rawProbe, ok := section["probe_interval_minutes"]; ok && rawProbe != nil {
			v, err := validateStrictMinInt("channels."+cid+".probe_interval_minutes", rawProbe, 1)
			if err != nil {
				return err
			}
			section["probe_interval_minutes"] = v
		}
		for _, triKey := range []string{"auto_remove_invalid", "auto_remove_exhausted"} {
			if rawTri, ok := section[triKey]; ok {
				v, err := validateNullableBool("channels."+cid+"."+triKey, rawTri)
				if err != nil {
					return err
				}
				section[triKey] = v
			}
		}
		if cid == "vivify" || cid == "igly" {
			if rawPoll, ok := section["poll_interval_sec"]; ok && rawPoll != nil {
				v, err := validateStrictMinFloat("channels."+cid+".poll_interval_sec", rawPoll, 0.001)
				if err != nil {
					return err
				}
				section["poll_interval_sec"] = v
			}
			for _, intKey := range []string{"gen_timeout_sec", "retry_max_attempts", "credits_ttl_minutes"} {
				if rawInt, ok := section[intKey]; ok && rawInt != nil {
					v, err := validateStrictMinInt("channels."+cid+"."+intKey, rawInt, 1)
					if err != nil {
						return err
					}
					section[intKey] = v
				}
			}
			if rawChBase, ok := section["base_url"]; ok {
				normalized, err := validateOptionalHTTPBaseURL("channels."+cid+".base_url", rawChBase)
				if err != nil {
					return err
				}
				section["base_url"] = normalized
			}
		}
	}
	return nil
}

// ---- masked secret 保留（Python _preserve_masked_secrets）----

// maskedSecretKeepPrevious 统一处理受保护秘密字段的增量回写：
// - 键缺失或提交脱敏哨兵（"********" / "[REDACTED]"）：沿用旧值（首次写入时旧值为 ""，自动净化不落盘）；
// - 提交空串 ""：若显式携带 has_* == false 则执行清空，否则留空沿用旧值；
// - 提交非空非哨兵新值：直接覆盖旧值（即使携带 has_* == true 也不吞掉新值）。
func maskedSecretKeepPrevious(incoming any, incomingExists bool, hasFlag any, hasFlagExists bool, previous string) string {
	if !incomingExists {
		return previous
	}
	text := strings.TrimSpace(asString(incoming))
	if text == SecretSentinel || text == "[REDACTED]" {
		return previous
	}
	if text == "" {
		if hasFlagExists && !asBool(hasFlag, true) {
			return ""
		}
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
		if next != nil {
			next = cloneMap(next)
			prevAccessKeyID := ""
			prevSecret := ""
			prevPassphrase := ""
			if prev != nil {
				prevAccessKeyID = strings.TrimSpace(asString(prev["access_key_id"]))
				prevSecret = strings.TrimSpace(asString(prev["secret_access_key"]))
				prevPassphrase = strings.TrimSpace(asString(prev["passphrase"]))
			}
			inAccessKey, hasInAccessKey := next["access_key_id"]
			flagAccessKey, hasFlagAccessKey := next["has_access_key_id"]
			next["access_key_id"] = maskedSecretKeepPrevious(inAccessKey, hasInAccessKey, flagAccessKey, hasFlagAccessKey, prevAccessKeyID)
			delete(next, "has_access_key_id")

			inSecret, hasInSecret := next["secret_access_key"]
			flagSecret, hasFlagSecret := next["has_secret_access_key"]
			next["secret_access_key"] = maskedSecretKeepPrevious(inSecret, hasInSecret, flagSecret, hasFlagSecret, prevSecret)
			delete(next, "has_secret_access_key")

			inPass, hasInPass := next["passphrase"]
			flagPass, hasFlagPass := next["has_passphrase"]
			next["passphrase"] = maskedSecretKeepPrevious(inPass, hasInPass, flagPass, hasFlagPass, prevPassphrase)
			delete(next, "has_passphrase")
			nextData["backup"] = next
		}
	}
	if nextStorage, ok := nextData["image_storage"]; ok {
		next := mapOf(nextStorage)
		prev := mapOf(previousData["image_storage"])
		if next != nil {
			next = cloneMap(next)
			preserveImageStorageNodeSecrets(prev, next)
			nextData["image_storage"] = next
		}
	}
	if nextReview, ok := nextData["ai_review"]; ok {
		next := mapOf(nextReview)
		prev := mapOf(previousData["ai_review"])
		if next != nil {
			next = cloneMap(next)
			prevAPIKey := ""
			if prev != nil {
				prevAPIKey = strings.TrimSpace(asString(prev["api_key"]))
			}
			inKey, hasInKey := next["api_key"]
			flagKey, hasFlagKey := next["has_api_key"]
			next["api_key"] = maskedSecretKeepPrevious(inKey, hasInKey, flagKey, hasFlagKey, prevAPIKey)
			delete(next, "has_api_key")
			nextData["ai_review"] = next
		}
	}
}

// ---- flat→namespace 同步与迁移 ----

func syncFlatIntoNamespace(nextData map[string]any, payload map[string]any) {
	syncChannelFlat(nextData, payload, "vivify", vivifyFlatKeys)
}

// syncChannelFlat 把本次提交的 flat 键回写进 nested；payload 未包含对应 flat 键时不创建空渠道块。
func syncChannelFlat(nextData map[string]any, payload map[string]any, channel string, flatKeys map[string]string) {
	hasAny := false
	for flatKey := range flatKeys {
		if _, ok := payload[flatKey]; ok {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return
	}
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
	migrateChannelFlat(nextData, "vivify", vivifyFlatKeys, &changed)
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

// ---- 渠道读路径（env > nested > flat）----

// channelConfigValue 读取保留渠道的配置值：非空 env 覆盖 > channels.<id>.<key> > <id>_<key>。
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
	if value, ok := section[key]; ok {
		return value
	}
	if value, ok := s.loadRaw()[flatKey]; ok {
		return value
	}
	return fallback
}

// ---- Public() 计算/默认字段注入 ----

// publicSettingsDefaults 就地注入计算/默认字段，覆盖 raw 中缺失或非法的值。
// 不处理 secret 脱敏（Public() 后续步骤负责），也不自动补出已移除渠道的默认块。
func (s *Store) publicSettingsDefaults(public map[string]any) {
	if public == nil || s == nil {
		return
	}
	// 在顶层 image_retention_days 被默认填充为 30 之前，保留原始配置值，
	// 以便 image_storage.local_retention_days 与 Store.ImageStorageConfig() 保持完全一致的回落语义。
	rawImageStorage := mapOf(public["image_storage"])
	rawTopRetention, hasRawTopRetention := public["image_retention_days"]

	public["refresh_account_interval_minute"] = maxInt(1, asInt(public["refresh_account_interval_minute"], 5))
	public["image_retention_days"] = maxInt(1, asInt(public["image_retention_days"], 30))
	public["log_retention_days"] = maxInt(1, asInt(public["log_retention_days"], 30))
	public["image_poll_timeout_secs"] = normalizeImagePollTimeoutSecs(public["image_poll_timeout_secs"])
	public["image_stream_timeout_secs"] = maxInt(1, asInt(public["image_stream_timeout_secs"], 300))
	public["image_poll_interval_secs"] = normalizeImagePollIntervalSecs(public["image_poll_interval_secs"])
	public["image_poll_initial_wait_secs"] = normalizeImagePollInitialWaitSecs(public["image_poll_initial_wait_secs"])
	public["image_account_concurrency"] = maxInt(1, asInt(public["image_account_concurrency"], 3))
	public["image_parallel_generation"] = asBool(public["image_parallel_generation"], true)

	// ChatGPT 生图模型、Codex 线路与单号每日软上限热配置（顶层与 channels.chatgpt.* 同步投影）
	imageModelName := s.ChatGPTImageModelName()
	webUpstreamModel := s.ChatGPTWebUpstreamModel()
	codexModel := s.ChatGPTCodexModel()
	codexImageModel := s.ChatGPTCodexImageModel()
	codexTimeoutSecs := s.ChatGPTCodexTimeoutSeconds()
	accountDailyLimit := s.ChatGPTAccountDailyLimit()

	public["image_model_name"] = imageModelName
	public["default_upstream_model_name"] = webUpstreamModel
	public["image_codex_model"] = codexModel
	public["image_codex_image_model"] = codexImageModel
	public["image_codex_timeout_secs"] = codexTimeoutSecs
	public["image_account_daily_limit"] = accountDailyLimit
	if channelsMap := mapOf(public["channels"]); channelsMap != nil {
		if chatgpt := mapOf(channelsMap["chatgpt"]); chatgpt != nil {
			chatgpt["image_model_name"] = imageModelName
			chatgpt["default_upstream_model_name"] = webUpstreamModel
			chatgpt["codex_model"] = codexModel
			chatgpt["codex_image_model"] = codexImageModel
			chatgpt["codex_timeout_secs"] = codexTimeoutSecs
			chatgpt["account_daily_limit"] = accountDailyLimit
		}
	}

	// Vivify（env > nested > flat）
	public["vivify_enabled"] = asBool(s.channelConfigValue("vivify", "enabled", false), false)
	public["vivify_poll_interval_sec"] = maxInt(1, asInt(s.channelConfigValue("vivify", "poll_interval_sec", 2), 2))
	public["vivify_gen_timeout_sec"] = maxInt(1, asInt(s.channelConfigValue("vivify", "gen_timeout_sec", 180), 180))
	public["vivify_retry_max_attempts"] = maxInt(1, asInt(s.channelConfigValue("vivify", "retry_max_attempts", 3), 3))
	public["vivify_default_model"] = orString(asString(s.channelConfigValue("vivify", "default_model", "")), "vivify-gpt-image-2")
	public["vivify_base_url"] = trimRightSlash(orString(asString(s.channelConfigValue("vivify", "base_url", "")), "https://vivify.video"))
	public["vivify_credits_ttl_minutes"] = maxInt(1, asInt(s.channelConfigValue("vivify", "credits_ttl_minutes", 30), 30))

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
	imgStorage := normalizeImageStorageSettings(public["image_storage"])
	if rawImageStorage == nil || rawImageStorage["local_retention_days"] == nil {
		if hasRawTopRetention && rawTopRetention != nil {
			if parsed, ok := parseNonNegativeInt(rawTopRetention); ok {
				imgStorage["local_retention_days"] = parsed
			}
		}
	}
	public["image_storage"] = imgStorage
	public["chat_completion_cache"] = normalizeChatCompletionCacheSettings(public["chat_completion_cache"])
	public["third_party_apps"] = normalizeThirdPartyAppsSettings(public["third_party_apps"])
	public["proxy_runtime"] = normalizeProxyRuntimeSettings(mapOf(public["proxy_runtime"]), nil)
	public["basic"] = legacyBasicFromSettings(public)
}
