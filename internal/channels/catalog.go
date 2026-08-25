package channels

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

type AccountSnapshot struct {
	SourceType        string
	Status            string
	Quota             float64
	RemainingCredits  *float64
	ImageQuotaUnknown bool
}

type ModelItem struct {
	ID      string
	OwnedBy string
}

var fallbackChatModels = []string{
	"auto",
	"gpt-5",
	"gpt-5-1",
	"gpt-5-2",
	"gpt-5-3",
	"gpt-5-3-mini",
	"gpt-5-5",
	"gpt-5-mini",
}

func ListOpenAIModels(reg *Registry, cfg *config.Store, accounts []AccountSnapshot) map[string]any {
	if reg == nil {
		reg = Default()
	}
	items := make([]map[string]any, 0)
	seen := map[string]struct{}{}
	appendModel := func(id, owner string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		if owner == "" {
			owner = "chatgpt2api"
		}
		items = append(items, map[string]any{
			"id":         id,
			"object":     "model",
			"created":    0,
			"owned_by":   owner,
			"permission": []any{},
			"root":       id,
			"parent":     nil,
		})
	}

	for _, model := range configuredChatModels(cfg) {
		appendModel(model, "chatgpt2api")
	}
	for _, model := range RuntimeModels(reg, cfg, accounts, "image") {
		appendModel(model.ID, model.OwnedBy)
	}
	for _, model := range RuntimeModels(reg, cfg, accounts, "video") {
		appendModel(model.ID, model.OwnedBy)
	}
	for _, model := range configuredVideoModels(cfg) {
		appendModel(model, "chatgpt2api")
	}
	for _, model := range configuredImageModels(cfg, accounts) {
		appendModel(model, "chatgpt2api")
	}
	return map[string]any{"object": "list", "data": items}
}

// ModelCatalog 生成管理台 GET /api/model-catalog 的契约：chat/image/video 模型目录、
// 来源与能力开关。与 Python services/model_catalog_service.get_model_catalog() 对齐。
func ModelCatalog(reg *Registry, cfg *config.Store, accounts []AccountSnapshot) map[string]any {
	if reg == nil {
		reg = Default()
	}
	chatModels, chatSource := catalogChatModels(cfg)
	imageModels, imageSource := catalogImageModels(reg, cfg, accounts)
	videoModels, videoSource := catalogVideoModels(reg, cfg, accounts)

	allModels := make([]string, 0, len(chatModels)+len(imageModels)+len(videoModels))
	allModels = appendUniqueStrings(allModels, chatModels)
	allModels = appendUniqueStrings(allModels, imageModels)
	allModels = appendUniqueStrings(allModels, videoModels)

	imageUpscale := false
	if cfg != nil {
		imageUpscale = cfg.Bool("image_upscale_enabled", false)
	}
	return map[string]any{
		"object":                 "model_catalog",
		"chat_models":            chatModels,
		"image_models":           imageModels,
		"video_models":           videoModels,
		"all_models":             allModels,
		"capabilities":           map[string]any{"image_upscale": imageUpscale},
		"source":                 map[string]any{"chat": chatSource, "image": imageSource, "video": videoSource},
		"openai_models_endpoint": "/v1/models",
	}
}

func catalogChatModels(cfg *config.Store) ([]string, string) {
	catalog := map[string]any{}
	if cfg != nil {
		catalog = cfg.ModelCatalog()
	}
	if models := uniqueStrings(catalog["chat_models"]); len(models) > 0 {
		return models, "config"
	}
	combined := make([]string, 0)
	for _, key := range []string{"base_chat_models", "specialized_chat_models", "image_capable_chat_models"} {
		combined = appendUniqueStrings(combined, uniqueStrings(catalog[key]))
	}
	if len(combined) > 0 {
		return combined, "config"
	}
	return append([]string(nil), fallbackChatModels...), "fallback"
}

func catalogImageModels(reg *Registry, cfg *config.Store, accounts []AccountSnapshot) ([]string, string) {
	catalog := map[string]any{}
	imageGen := map[string]any{}
	if cfg != nil {
		catalog = cfg.ModelCatalog()
		imageGen = cfg.ImageGeneration()
	}
	configured := make([]string, 0)
	for _, source := range []any{
		imageGen["model_options"],
		catalog["image_api_models"],
		imageGen["supported_models"],
	} {
		models := uniqueStrings(source)
		if len(models) > 0 {
			configured = appendUniqueStrings(configured, models)
		}
	}
	models := make([]string, 0)
	source := "fallback"
	if len(configured) > 0 {
		models = appendUniqueStrings(models, configured)
		source = "config"
	} else if hasDefaultImageAccount(accounts) {
		models = append(models, "gpt-image-2")
		source = "accounts"
	} else {
		models = append(models, "gpt-image-2")
		source = "fallback"
	}
	for _, item := range RuntimeModels(reg, cfg, accounts, "image") {
		models = appendUniqueStrings(models, []string{item.ID})
	}
	return models, source
}

func catalogVideoModels(reg *Registry, cfg *config.Store, accounts []AccountSnapshot) ([]string, string) {
	var configured []string
	if cfg != nil {
		configured = uniqueStrings(cfg.ModelCatalog()["video_api_models"])
	}
	if len(configured) > 0 {
		return configured, "config"
	}
	runtime := RuntimeModels(reg, cfg, accounts, "video")
	if len(runtime) > 0 {
		models := make([]string, 0, len(runtime))
		for _, item := range runtime {
			models = appendUniqueStrings(models, []string{item.ID})
		}
		return models, "runtime"
	}
	return []string{}, "empty"
}

func appendUniqueStrings(dst, src []string) []string {
	seen := make(map[string]struct{}, len(dst))
	for _, item := range dst {
		seen[item] = struct{}{}
	}
	out := append([]string(nil), dst...)
	for _, item := range src {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func configuredChatModels(cfg *config.Store) []string {
	catalog := map[string]any{}
	if cfg != nil {
		catalog = cfg.ModelCatalog()
	}
	if models := uniqueStrings(catalog["chat_models"]); len(models) > 0 {
		return models
	}
	combined := make([]string, 0)
	for _, key := range []string{"base_chat_models", "specialized_chat_models", "image_capable_chat_models"} {
		combined = append(combined, uniqueStrings(catalog[key])...)
	}
	if len(combined) > 0 {
		return uniqueStrings(combined)
	}
	return append([]string(nil), fallbackChatModels...)
}

func configuredImageModels(cfg *config.Store, accounts []AccountSnapshot) []string {
	catalog := map[string]any{}
	imageGen := map[string]any{}
	if cfg != nil {
		catalog = cfg.ModelCatalog()
		imageGen = cfg.ImageGeneration()
	}
	for _, source := range []any{
		imageGen["model_options"],
		catalog["image_api_models"],
		imageGen["supported_models"],
	} {
		models := uniqueStrings(source)
		if len(models) > 0 {
			return models
		}
	}
	if hasDefaultImageAccount(accounts) {
		return []string{"gpt-image-2"}
	}
	return nil
}

func configuredVideoModels(cfg *config.Store) []string {
	if cfg == nil {
		return nil
	}
	return uniqueStrings(cfg.ModelCatalog()["video_api_models"])
}

func uniqueStrings(raw any) []string {
	switch typed := raw.(type) {
	case []string:
		out := make([]string, 0, len(typed))
		seen := map[string]struct{}{}
		for _, item := range typed {
			id := strings.TrimSpace(item)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
		return out
	case []any:
		out := make([]string, 0, len(typed))
		seen := map[string]struct{}{}
		for _, item := range typed {
			id := strings.TrimSpace(asCatalogString(item))
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
		return out
	default:
		return nil
	}
}

func hasDefaultImageAccount(accounts []AccountSnapshot) bool {
	bypass := Default().BypassIDs()
	for _, account := range accounts {
		source := NormalizeSourceType(account.SourceType)
		if _, ok := bypass[source]; ok {
			continue
		}
		if AccountAvailable(account, bypass) {
			return true
		}
	}
	return false
}

func RuntimeModels(reg *Registry, cfg *config.Store, accounts []AccountSnapshot, kind string) []ModelItem {
	if reg == nil {
		reg = Default()
	}
	out := make([]ModelItem, 0)
	bypass := reg.BypassIDs()
	for _, entry := range reg.ListLive(cfg) {
		if entry.IsDefault || !hasCapability(entry.Capabilities, kind) {
			continue
		}
		if kind != "video" && !entry.Enabled {
			continue
		}
		if !hasAvailableAccount(accounts, entry.ID, bypass) {
			continue
		}
		values := entry.ImageModels
		if kind == "video" {
			values = entry.VideoModels
		}
		for _, value := range values {
			model := prefixedModel(entry.ID, value)
			if model == "" {
				continue
			}
			out = append(out, ModelItem{ID: model, OwnedBy: firstNonEmpty(entry.Owner, entry.ID)})
		}
	}
	return out
}

func prefixedModel(channelID, model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	prefix := strings.ToLower(channelID) + "-"
	if strings.HasPrefix(strings.ToLower(model), prefix) {
		return model
	}
	return channelID + "-" + model
}

func hasCapability(caps []string, kind string) bool {
	for _, cap := range caps {
		if cap == kind {
			return true
		}
	}
	return false
}

func hasAvailableAccount(accounts []AccountSnapshot, channelID string, bypass map[string]struct{}) bool {
	for _, account := range accounts {
		if NormalizeSourceType(account.SourceType) != channelID {
			continue
		}
		if AccountAvailable(account, bypass) {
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
	status := strings.TrimSpace(account.Status)
	switch status {
	case "禁用", "限流", "异常", "invalid", "disabled", "deleted":
		return false
	}
	source := NormalizeSourceType(account.SourceType)
	if _, ok := bypass[source]; ok {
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
		snap := AccountSnapshot{
			SourceType:        asCatalogString(item["source_type"]),
			Status:            asCatalogString(item["status"]),
			Quota:             asCatalogFloat(item["quota"]),
			ImageQuotaUnknown: asCatalogBool(item["image_quota_unknown"]),
		}
		if _, ok := item["remaining_credits"]; ok && item["remaining_credits"] != nil && item["remaining_credits"] != "" {
			value := asCatalogFloat(item["remaining_credits"])
			snap.RemainingCredits = &value
		}
		out = append(out, snap)
	}
	return out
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
