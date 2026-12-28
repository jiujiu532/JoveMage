package channels

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

// codexOAuthClientID 是 ChatGPT Codex OAuth 应用的公开 client_id，用于仅从账号自身 JWT 只读识别 Codex 账号。
const codexOAuthClientID = "app_EMoamEEZ73f0CkXaXp7hrann"

type AccountSnapshot struct {
	SourceType        string
	ChannelID         string
	ExplicitLine      string
	IsCodex           bool
	Status            string
	Disabled          bool
	FreshKnownZero    bool
	Quota             float64
	RemainingCredits  *float64
	ImageQuotaUnknown bool
}

type ModelItem struct {
	ID      string
	OwnedBy string
}

// ListOpenAIModels 生成 GET /v1/models 响应载荷，仅列出当前启用渠道、存在可用账号、
// 且经 ResolveImageModel 校验合法的纯图片模型（不含任何聊天文字或视频模型）。
func ListOpenAIModels(reg *Registry, cfg *config.Store, accounts []AccountSnapshot) map[string]any {
	return ListAuthorizedImageModels(reg, cfg, accounts, nil, nil)
}

// ListAuthorizedImageModels 按密钥授权渠道白名单（allowedChannels）与可选已接线渠道/线路集合（wiredChannels）
// 过滤并返回 OpenAI 兼容的纯图片模型列表（不限制 ChatGPT 内部线路）。
func ListAuthorizedImageModels(
	reg *Registry,
	cfg *config.Store,
	accounts []AccountSnapshot,
	allowedChannels []string,
	wiredChannels map[string]bool,
) map[string]any {
	return ListAuthorizedImageModelsWithRoutes(reg, cfg, accounts, allowedChannels, nil, wiredChannels)
}

// ListAuthorizedImageModelsWithRoutes 在 ListAuthorizedImageModels 基础上增加可选的 allowedRoutes（"web" / "codex"）
// 过滤，返回 OpenAI 兼容的纯图片模型列表。
// - allowedChannels == nil 表示不限制渠道范围；非 nil（含空切片）则严格限制在白名单渠道内。
// - allowedRoutes == nil 或空切片表示同时允许 web 与 codex 线路（自动分流）。
// - wiredChannels == nil 表示不额外过滤接线状态。
func ListAuthorizedImageModelsWithRoutes(
	reg *Registry,
	cfg *config.Store,
	accounts []AccountSnapshot,
	allowedChannels []string,
	allowedRoutes []string,
	wiredChannels map[string]bool,
) map[string]any {
	specs := RuntimeImageModelsWithRoutes(reg, cfg, accounts, allowedChannels, allowedRoutes, wiredChannels)
	items := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		owner := spec.OwnedBy
		if owner == "" {
			owner = spec.ChannelID
		}
		items = append(items, map[string]any{
			"id":         spec.ID,
			"object":     "model",
			"created":    0,
			"owned_by":   owner,
			"permission": []any{},
			"root":       spec.ID,
			"parent":     nil,
		})
	}
	return map[string]any{"object": "list", "data": items}
}

// RuntimeImageModels 计算当前启用渠道、获准且对应线路存在可用账号的全部合法图片模型规格（不限制 ChatGPT 线路）。
func RuntimeImageModels(
	reg *Registry,
	cfg *config.Store,
	accounts []AccountSnapshot,
	allowedChannels []string,
	wiredChannels map[string]bool,
) []ImageModelSpec {
	return RuntimeImageModelsWithRoutes(reg, cfg, accounts, allowedChannels, nil, wiredChannels)
}

// RuntimeImageModelsWithRoutes 计算当前启用渠道、获准且在 allowedRoutes 约束下存在可用账号的全部合法图片模型规格。
func RuntimeImageModelsWithRoutes(
	reg *Registry,
	cfg *config.Store,
	accounts []AccountSnapshot,
	allowedChannels []string,
	allowedRoutes []string,
	wiredChannels map[string]bool,
) []ImageModelSpec {
	if reg == nil {
		reg = Default()
	}
	var allowSet map[string]bool
	if allowedChannels != nil {
		allowSet = make(map[string]bool, len(allowedChannels))
		for _, ch := range allowedChannels {
			key := strings.ToLower(strings.TrimSpace(ch))
			if key != "" {
				allowSet[key] = true
			}
		}
	}

	bypass := reg.BypassIDs()
	out := make([]ImageModelSpec, 0)
	seen := make(map[string]struct{})
	for _, entry := range reg.ListLive(cfg) {
		if !entry.Enabled || !hasCapability(entry.Capabilities, "image") {
			continue
		}
		if allowSet != nil && !allowSet[entry.ID] {
			continue
		}
		for _, rawModel := range entry.ImageModels {
			spec, ok := reg.ResolveImageModelWithConfig(cfg, rawModel)
			if !ok || spec.ChannelID != entry.ID || !spec.SupportsImage {
				continue
			}
			if !isSpecWiredWithRoutes(wiredChannels, spec, allowedRoutes) {
				continue
			}
			if !hasAvailableAccountForSpecWithRoutes(reg, accounts, bypass, spec, allowedRoutes) {
				continue
			}
			lowerID := strings.ToLower(spec.ID)
			if _, dup := seen[lowerID]; dup {
				continue
			}
			seen[lowerID] = struct{}{}
			out = append(out, spec)
		}
	}
	return out
}

// RuntimeModels 返回运行期可用的纯图片模型项；对任何非 "image" 类型一律返回空切片（R2 移除视频与文字目录）。
func RuntimeModels(reg *Registry, cfg *config.Store, accounts []AccountSnapshot, kind string) []ModelItem {
	if strings.ToLower(strings.TrimSpace(kind)) != "image" {
		return nil
	}
	specs := RuntimeImageModels(reg, cfg, accounts, nil, nil)
	out := make([]ModelItem, 0, len(specs))
	for _, spec := range specs {
		out = append(out, ModelItem{
			ID:      spec.ID,
			OwnedBy: firstNonEmpty(spec.OwnedBy, spec.ChannelID),
		})
	}
	return out
}

// ModelCatalog 生成管理台 GET /api/model-catalog 载荷：仅输出纯图片模型目录与三渠道四线路可用性状态，
// 彻底移除 chat_models 与 video_models（R2、AC3）。
func ModelCatalog(reg *Registry, cfg *config.Store, accounts []AccountSnapshot) map[string]any {
	return ModelCatalogWithWired(reg, cfg, accounts, nil)
}

// ModelCatalogWithWired 按可选接线表 wiredChannels 生成管理台模型目录载荷，与 /v1/models 及 ImageService 保持严格一致。
func ModelCatalogWithWired(
	reg *Registry,
	cfg *config.Store,
	accounts []AccountSnapshot,
	wiredChannels map[string]bool,
) map[string]any {
	if reg == nil {
		reg = Default()
	}
	specs := RuntimeImageModels(reg, cfg, accounts, nil, wiredChannels)
	imageModels := make([]string, 0, len(specs))
	for _, spec := range specs {
		imageModels = append(imageModels, spec.ID)
	}
	imageSource := "empty"
	if len(imageModels) > 0 {
		imageSource = "runtime"
	}

	return map[string]any{
		"object":                 "model_catalog",
		"image_models":           imageModels,
		"all_models":             append([]string(nil), imageModels...),
		"lines":                  catalogLines(reg, cfg, accounts, wiredChannels),
		"source":                 map[string]any{"image": imageSource},
		"openai_models_endpoint": "/v1/models",
	}
}

func catalogLines(reg *Registry, cfg *config.Store, accounts []AccountSnapshot, wiredChannels map[string]bool) []map[string]any {
	bypass := reg.BypassIDs()
	type lineKey struct {
		channelID string
		lineID    string
	}
	type lineBucket struct {
		channelID     string
		lineID        string
		enabled       bool
		wired         bool
		supportsImage bool
		supportsEdit  bool
		models        []string
	}

	order := make([]lineKey, 0, 4)
	buckets := make(map[lineKey]*lineBucket, 4)
	for _, entry := range reg.ListLive(cfg) {
		if !hasCapability(entry.Capabilities, "image") {
			continue
		}
		if entry.ID == DefaultID {
			chatModels := make([]string, 0, len(entry.ImageModels))
			supportsEdit := hasCapability(entry.Capabilities, "edit")
			for _, rawModel := range entry.ImageModels {
				spec, ok := reg.ResolveImageModelWithConfig(cfg, rawModel)
				if !ok || spec.ChannelID != entry.ID {
					continue
				}
				chatModels = append(chatModels, spec.ID)
			}
			for _, lineID := range []string{"web", "codex"} {
				key := lineKey{channelID: entry.ID, lineID: lineID}
				buckets[key] = &lineBucket{
					channelID:     entry.ID,
					lineID:        lineID,
					enabled:       entry.Enabled,
					wired:         isLineWired(wiredChannels, entry.ID, lineID),
					supportsImage: true,
					supportsEdit:  supportsEdit,
					models:        append([]string(nil), chatModels...),
				}
				order = append(order, key)
			}
			continue
		}
		for _, rawModel := range entry.ImageModels {
			spec, ok := reg.ResolveImageModelWithConfig(cfg, rawModel)
			if !ok || spec.ChannelID != entry.ID {
				continue
			}
			key := lineKey{channelID: spec.ChannelID, lineID: spec.LineID}
			bucket, exists := buckets[key]
			if !exists {
				bucket = &lineBucket{
					channelID:     spec.ChannelID,
					lineID:        spec.LineID,
					enabled:       entry.Enabled,
					wired:         isSpecWired(wiredChannels, spec),
					supportsImage: spec.SupportsImage,
					supportsEdit:  spec.SupportsEdit,
					models:        make([]string, 0, len(entry.ImageModels)),
				}
				buckets[key] = bucket
				order = append(order, key)
			}
			bucket.models = append(bucket.models, spec.ID)
		}
	}

	out := make([]map[string]any, 0, len(order))
	for _, key := range order {
		bucket := buckets[key]
		configured, available := countAccountsForLine(reg, accounts, bypass, bucket.channelID, bucket.lineID)
		status := "ready"
		switch {
		case !bucket.enabled:
			status = "disabled"
		case !bucket.wired:
			status = "unavailable"
		case configured == 0:
			status = "unconfigured"
		case available == 0:
			status = "unavailable"
		}
		out = append(out, map[string]any{
			"channel_id":          bucket.channelID,
			"line_id":             bucket.lineID,
			"enabled":             bucket.enabled,
			"wired":               bucket.wired,
			"configured_accounts": configured,
			"available_accounts":  available,
			"status":              status,
			"supports_image":      bucket.supportsImage,
			"supports_edit":       bucket.supportsEdit,
			"models":              bucket.models,
		})
	}
	return out
}

func isLineWired(wiredChannels map[string]bool, channelID, lineID string) bool {
	if wiredChannels == nil {
		return true
	}
	if wired, hasLine := wiredChannels[channelID+":"+lineID]; hasLine {
		return wired
	}
	return wiredChannels[channelID]
}

func isSpecWired(wiredChannels map[string]bool, spec ImageModelSpec) bool {
	return isSpecWiredWithRoutes(wiredChannels, spec, nil)
}

// isSpecWiredWithRoutes 结合密钥 allowedRoutes 判断目标模型规格的渠道/线路是否已接线，
// 避免仅授权 web 或 codex 线路的密钥看到未接线线路上的 ChatGPT 模型。
func isSpecWiredWithRoutes(wiredChannels map[string]bool, spec ImageModelSpec, allowedRoutes []string) bool {
	if wiredChannels == nil {
		return true
	}
	if spec.ChannelID == DefaultID && spec.LineID == "auto" {
		allowWeb, allowCodex := resolveAllowedRoutes(allowedRoutes)
		if !allowWeb && !allowCodex {
			return false
		}
		if allowWeb && isLineWired(wiredChannels, DefaultID, "web") {
			return true
		}
		if allowCodex && isLineWired(wiredChannels, DefaultID, "codex") {
			return true
		}
		return allowWeb && allowCodex && wiredChannels[DefaultID+":auto"]
	}
	return isLineWired(wiredChannels, spec.ChannelID, spec.LineID)
}

func resolveAllowedRoutes(allowedRoutes []string) (allowWeb, allowCodex bool) {
	if len(allowedRoutes) == 0 {
		return true, true
	}
	for _, raw := range allowedRoutes {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "web":
			allowWeb = true
		case "codex":
			allowCodex = true
		}
	}
	return allowWeb, allowCodex
}

func hasAvailableAccountForSpecWithRoutes(
	reg *Registry,
	accounts []AccountSnapshot,
	bypass map[string]struct{},
	spec ImageModelSpec,
	allowedRoutes []string,
) bool {
	if spec.ChannelID == DefaultID && spec.LineID == "auto" {
		allowWeb, allowCodex := resolveAllowedRoutes(allowedRoutes)
		if !allowWeb && !allowCodex {
			return false
		}
		for _, account := range accounts {
			acctChannel, acctSource, ok := resolveAccountChannelAndSource(reg, account.SourceType, account.ChannelID)
			if !ok || acctChannel != DefaultID {
				continue
			}
			if !AccountAvailable(account, bypass) {
				continue
			}
			if allowWeb && allowCodex {
				return true
			}
			explicit := strings.ToLower(strings.TrimSpace(account.ExplicitLine))
			if allowCodex && !allowWeb {
				if explicit == "web" {
					continue
				}
				if explicit == "codex" || explicit == "both" || explicit == "all" || explicit == "auto" {
					return true
				}
				if account.IsCodex || acctSource == "codex" || acctSource == "chatgpt" {
					return true
				}
				continue
			}
			// 仅限 web：排除显式固定 line=="codex" 的账号，其余可用 ChatGPT 账号均可走 web 线路。
			if explicit == "codex" {
				continue
			}
			return true
		}
		return false
	}
	return hasAvailableAccountForSpec(reg, accounts, bypass, spec)
}

func hasAvailableAccountForSpec(reg *Registry, accounts []AccountSnapshot, bypass map[string]struct{}, spec ImageModelSpec) bool {
	_, available := countAccountsForLine(reg, accounts, bypass, spec.ChannelID, spec.LineID)
	return available > 0
}

func countAccountsForLine(reg *Registry, accounts []AccountSnapshot, bypass map[string]struct{}, channelID, lineID string) (configured, available int) {
	for _, account := range accounts {
		acctChannel, acctSource, ok := resolveAccountChannelAndSource(reg, account.SourceType, account.ChannelID)
		if !ok || acctChannel != channelID {
			continue
		}
		if !accountSourceMatchesLine(acctSource, account.ExplicitLine, account.IsCodex, channelID, lineID) {
			continue
		}
		configured++
		if AccountAvailable(account, bypass) {
			available++
		}
	}
	return configured, available
}

func resolveAccountChannelAndSource(reg *Registry, rawSourceType, rawChannelID string) (channelID, sourceType string, ok bool) {
	if reg == nil {
		reg = Default()
	}
	src := strings.ToLower(strings.TrimSpace(rawSourceType))
	ch := strings.ToLower(strings.TrimSpace(rawChannelID))

	deriveChannel := func(source string) (string, bool) {
		switch source {
		case "web", "codex", "chatgpt":
			if _, exists := reg.Get(DefaultID); exists {
				return DefaultID, true
			}
			return "", false
		default:
			if entry, exists := reg.Get(source); exists && !entry.IsDefault {
				return entry.ID, true
			}
			return "", false
		}
	}

	if ch != "" {
		entry, exists := reg.Get(ch)
		if !exists {
			return "", "", false
		}
		if src == "" {
			if entry.IsDefault {
				return entry.ID, "web", true
			}
			return entry.ID, entry.ID, true
		}
		derived, valid := deriveChannel(src)
		if !valid || derived != entry.ID {
			return "", "", false
		}
		return entry.ID, src, true
	}

	if src == "" {
		if _, exists := reg.Get(DefaultID); exists {
			return DefaultID, "web", true
		}
		return "", "", false
	}
	derived, valid := deriveChannel(src)
	if !valid {
		return "", "", false
	}
	return derived, src, true
}

func accountSourceMatchesLine(sourceType, explicitLine string, isCodex bool, channelID, lineID string) bool {
	if channelID == DefaultID {
		if explicit := strings.ToLower(strings.TrimSpace(explicitLine)); explicit != "" {
			if explicit == "both" || explicit == "all" || explicit == "auto" {
				return true
			}
			return explicit == lineID
		}
		switch lineID {
		case "codex":
			return isCodex || sourceType == "codex" || sourceType == "chatgpt"
		case "web":
			// 未显式锁定 line=="codex" 时，Codex 账号同样兼容走 Web 线路，与 hasAvailableAccountForSpecWithRoutes 保持一致。
			return sourceType == "web" || sourceType == "chatgpt" || sourceType == "codex" || isCodex
		default:
			return false
		}
	}
	return sourceType == channelID
}

func hasCapability(caps []string, kind string) bool {
	for _, cap := range caps {
		if cap == kind {
			return true
		}
	}
	return false
}

func NormalizeSourceType(value string) string {
	text := strings.ToLower(strings.TrimSpace(value))
	if text == "" {
		return "web"
	}
	return text
}

func AccountAvailable(account AccountSnapshot, bypass map[string]struct{}) bool {
	if account.Disabled || account.FreshKnownZero {
		return false
	}
	status := strings.TrimSpace(account.Status)
	switch status {
	case "禁用", "限流", "异常", "invalid", "disabled", "deleted":
		return false
	}
	source := NormalizeSourceType(account.SourceType)
	ch := strings.ToLower(strings.TrimSpace(account.ChannelID))
	_, isBypassSource := bypass[source]
	_, isBypassChannel := bypass[ch]
	if isBypassSource || isBypassChannel {
		if account.RemainingCredits != nil && *account.RemainingCredits <= 0 {
			return false
		}
		if status == "正常" || status == "active" || status == "" {
			return true
		}
		if account.RemainingCredits != nil && *account.RemainingCredits > 0 {
			return true
		}
		return account.Quota > 0
	}
	if account.ImageQuotaUnknown {
		return true
	}
	return status == "正常" || account.Quota > 0
}

func AccountsFromRaw(items []map[string]any) []AccountSnapshot {
	out := make([]AccountSnapshot, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		disabled := false
		if rawEnabled, exists := item["enabled"]; exists && rawEnabled != nil && !asCatalogBoolDefault(rawEnabled, true) {
			disabled = true
		}
		snap := AccountSnapshot{
			SourceType:        asCatalogString(item["source_type"]),
			ChannelID:         asCatalogString(item["channel_id"]),
			ExplicitLine:      asCatalogString(item["line"]),
			Status:            asCatalogString(item["status"]),
			Disabled:          disabled,
			Quota:             asCatalogFloat(item["quota"]),
			ImageQuotaUnknown: asCatalogBool(item["image_quota_unknown"]),
		}
		rawIsCodex, hasIsCodex := item["is_codex"]
		isCodex := strings.EqualFold(snap.SourceType, "codex") ||
			strings.EqualFold(asCatalogString(item["client_id"]), codexOAuthClientID)
		if hasIsCodex && rawIsCodex != nil {
			isCodex = isCodex || asCatalogBool(rawIsCodex)
		} else if !isCodex {
			tok := asCatalogString(item["access_token"])
			if tok == "" {
				tok = asCatalogString(item["accessToken"])
			}
			if tok != "" && extractJWTClientID(tok) == codexOAuthClientID {
				isCodex = true
			}
		}
		snap.IsCodex = isCodex
		if _, ok := item["remaining_credits"]; ok && item["remaining_credits"] != nil && item["remaining_credits"] != "" {
			value := asCatalogFloat(item["remaining_credits"])
			snap.RemainingCredits = &value
		}
		out = append(out, snap)
	}
	return out
}

// extractJWTClientID 仅做标准 base64url 只读解码以提取 JWT payload 中的 client_id。
func extractJWTClientID(token string) string {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 || parts[1] == "" {
		return ""
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil || claims == nil {
		return ""
	}
	if cid := asCatalogString(claims["client_id"]); cid != "" {
		return cid
	}
	if authSection, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		return asCatalogString(authSection["client_id"])
	}
	return ""
}

func asCatalogString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

func asCatalogFloat(value any) float64 {
	switch typed := value.(type) {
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
		n, _ := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return n
	default:
		return 0
	}
}

func asCatalogBool(value any) bool {
	return asCatalogBoolDefault(value, false)
}

func asCatalogBoolDefault(value any, def bool) bool {
	switch typed := value.(type) {
	case nil:
		return def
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
		case "0", "false", "no", "off":
			return false
		default:
			return def
		}
	default:
		return def
	}
}
