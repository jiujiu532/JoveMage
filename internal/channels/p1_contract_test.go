package channels

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// p1StrictContract 控制 P1 目标契约测试是否作为硬阻断门禁运行。
// - JOVEMAGE_CONTRACT_STRICT=1：任何尚未达到终态契约的断言直接 t.Errorf 失败（用于捕获 P1 红灯基线及 P2–P8 逐包验收）。
// - 默认未开启：真实执行每一项契约检查，已满足项做硬回归保护，未满足项输出结构化 [P1-BASELINE-GAP] 记录。
func p1StrictContract() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("JOVEMAGE_CONTRACT_STRICT")))
	return v == "1" || v == "true" || v == "yes"
}

func recordContractGap(t *testing.T, phase, code, detail string) {
	t.Helper()
	if p1StrictContract() {
		t.Errorf("[%s][%s] %s", phase, code, detail)
		return
	}
	t.Logf("[P1-BASELINE-GAP][%s][%s] %s", phase, code, detail)
}

func TestP1Contract_ChannelRegistryThreeChannelsAndFourDeleted(t *testing.T) {
	reg := Default()
	entries := reg.List()

	gotIDs := make([]string, 0, len(entries))
	byID := make(map[string]Descriptor, len(entries))
	for _, entry := range entries {
		gotIDs = append(gotIDs, entry.ID)
		byID[entry.ID] = entry
	}

	// 1. 四个已删除渠道不得存在于注册表中（R11 / AC11）。
	for _, deletedID := range TargetDeletedChannelIDs {
		if _, exists := byID[deletedID]; exists {
			recordContractGap(t, "P6/P8", "R11_DELETED_CHANNEL_PRESENT",
				"deleted channel "+deletedID+" is still registered in channels.Default()")
		}
	}

	// 2. 三个保留渠道必须全部存在且顺序/集合精确匹配（R12 / R13）。
	for _, retainedID := range TargetRetainedChannelIDs {
		if _, exists := byID[retainedID]; !exists {
			// 基线已包含这三项，若丢失属于立即回归错误，即使非 strict 也直接失败。
			t.Fatalf("retained channel %q missing from channels.Default(): got=%v", retainedID, gotIDs)
		}
	}
	if len(gotIDs) != len(TargetRetainedChannelIDs) {
		recordContractGap(t, "P5/P6", "R11_CHANNEL_COUNT_MISMATCH",
			"expected exactly 3 channels [chatgpt vivify igly], got "+strings.Join(gotIDs, ","))
	}

	// 3. 任何保留渠道均不得声明可注册、Turnstile 打码或已移除的非图片能力（R1 / R2）。
	for _, retainedID := range TargetRetainedChannelIDs {
		desc := byID[retainedID]
		pub := desc.Public()
		if desc.Registerable || pub["registerable"] == true {
			recordContractGap(t, "P5/P8", "R1_CHANNEL_REGISTERABLE",
				"channel "+retainedID+" still exposes registerable=true")
		}
		if desc.NeedsTurnstile || desc.TurnstileSitekey != "" || pub["needs_turnstile"] == true {
			recordContractGap(t, "P5/P8", "R1_CHANNEL_TURNSTILE_METADATA",
				"channel "+retainedID+" still exposes turnstile registration metadata")
		}
		for _, forbiddenCap := range TargetForbiddenCapabilities {
			if slices.Contains(desc.Capabilities, forbiddenCap) {
				recordContractGap(t, "P5/P6", "R2_FORBIDDEN_CAPABILITY",
					"channel "+retainedID+" still declares forbidden capability "+forbiddenCap)
			}
		}
		if len(desc.VideoModels) > 0 || len(desc.VideoFamilies) > 0 {
			recordContractGap(t, "P5/P6", "R2_VIDEO_METADATA_PRESENT",
				"channel "+retainedID+" still declares video models/families")
		}
	}

	// 4. 三渠道四线路能力矩阵核对（R12 / R13）：
	// chatgpt 必须同时支持 image + edit，对外暴露单一可配置生图模型（默认 gpt-image-2.6），
	// 并在 ModelCatalog.lines 中显式维护 web 与 codex 两条内部执行线路；
	// vivify 与 igly 仅支持 image，不支持 edit。
	if chatDesc, ok := byID["chatgpt"]; ok {
		if !slices.Contains(chatDesc.Capabilities, "image") || !slices.Contains(chatDesc.Capabilities, "edit") {
			recordContractGap(t, "P5/P6", "R12_CHATGPT_IMAGE_EDIT_CAPS",
				"chatgpt must declare image and edit capabilities")
		}
		if len(chatDesc.ImageModels) != 1 || chatDesc.ImageModels[0] != "gpt-image-2.6" {
			recordContractGap(t, "P6", "R12_CHATGPT_SINGLE_CONFIGURABLE_MODEL",
				"chatgpt Descriptor.ImageModels expected [gpt-image-2.6], got "+strings.Join(chatDesc.ImageModels, ","))
		}
		catalog := ModelCatalog(reg, nil, nil)
		rawLines, _ := catalog["lines"].([]map[string]any)
		hasWebLine := false
		hasCodexLine := false
		for _, line := range rawLines {
			if line["channel_id"] == "chatgpt" && line["line_id"] == "web" {
				hasWebLine = true
			}
			if line["channel_id"] == "chatgpt" && line["line_id"] == "codex" {
				hasCodexLine = true
			}
		}
		if !hasWebLine || !hasCodexLine {
			recordContractGap(t, "P6", "R12_CHATGPT_DUAL_LINES_IN_CATALOG",
				"ModelCatalog lines does not expose both chatgpt:web and chatgpt:codex lines")
		}
	}
	for _, imageOnlyID := range []string{"vivify", "igly"} {
		desc := byID[imageOnlyID]
		if !slices.Contains(desc.Capabilities, "image") {
			t.Fatalf("channel %s lost required image capability", imageOnlyID)
		}
		if slices.Contains(desc.Capabilities, "edit") {
			recordContractGap(t, "P5/P6", "R13_UNSUPPORTED_EDIT_DECLARED",
				"channel "+imageOnlyID+" must not declare edit capability in v1")
		}
		if len(desc.ImageModels) == 0 {
			recordContractGap(t, "P6", "R13_EMPTY_IMAGE_MODELS",
				"channel "+imageOnlyID+" has empty Descriptor.ImageModels in registry")
		}
	}
}

func TestP1Contract_ModelCatalogImageOnlyAndNoUnknownFallback(t *testing.T) {
	reg := Default()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "admin-only-placeholder",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("load isolated config: %v", err)
	}

	credits := 10.0
	accounts := []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 5},
		{SourceType: "vivify", Status: "正常", RemainingCredits: &credits},
		{SourceType: "igly", Status: "正常", RemainingCredits: &credits},
	}

	// 1. /v1/models 输出不得包含聊天文字模型或视频模型（AC3）。
	openAIList := ListOpenAIModels(reg, store, accounts)
	rawItems, _ := openAIList["data"].([]map[string]any)
	modelIDs := make([]string, 0, len(rawItems))
	for _, item := range rawItems {
		if id, ok := item["id"].(string); ok {
			modelIDs = append(modelIDs, id)
		}
	}
	for _, modelID := range modelIDs {
		lower := strings.ToLower(modelID)
		if strings.HasPrefix(lower, "gpt-5") || lower == "gpt-4o" || lower == "auto" {
			recordContractGap(t, "P5", "R2_CHAT_MODEL_IN_V1_MODELS",
				"chat model "+modelID+" still appears in /v1/models")
			break
		}
	}
	for _, modelID := range modelIDs {
		lower := strings.ToLower(modelID)
		if strings.Contains(lower, "sora") || strings.Contains(lower, "veo") || strings.Contains(lower, "kling") {
			recordContractGap(t, "P5", "R2_VIDEO_MODEL_IN_V1_MODELS",
				"video model "+modelID+" still appears in /v1/models")
			break
		}
	}

	// 2. 管理端 ModelCatalog 不得再暴露 chat_models / video_models（R2 / AC3）。
	adminCatalog := ModelCatalog(reg, store, accounts)
	if chatList, ok := adminCatalog["chat_models"].([]string); ok && len(chatList) > 0 {
		recordContractGap(t, "P5/P7", "R2_ADMIN_CATALOG_HAS_CHAT_MODELS",
			"ModelCatalog still exposes non-empty chat_models")
	}
	if _, hasVideoKey := adminCatalog["video_models"]; hasVideoKey {
		recordContractGap(t, "P5/P7", "R2_ADMIN_CATALOG_HAS_VIDEO_MODELS",
			"ModelCatalog still exposes video_models field")
	}

	// 3. 未知模型、未配置的旧模型名与四个已删渠道前缀模型绝不能回落到默认渠道 chatgpt（R11 / AC11）。
	mustRejectModels := []string{
		"firefly-gpt-image-2",
		"firefly-nano-banana-pro",
		"gptimage2-gpt-image-2",
		"elss-gpt-image-2",
		"tokshub-gpt-image-2",
		"gpt-image-2",
		"codex-gpt-image-2",
		"unknown-vendor-model-x",
		"sora2",
	}
	for _, invalidModel := range mustRejectModels {
		gotChannel := reg.ChannelForModel(invalidModel)
		if gotChannel != UnknownID {
			recordContractGap(t, "P5/P6", "R11_INVALID_MODEL_NOT_UNKNOWN",
				"model "+invalidModel+" resolved to channel "+gotChannel+" instead of UnknownID")
		}
	}

	// 4. 保留渠道的合法生图模型精确命中各自渠道（R11 / AC11）。
	if got := reg.ChannelForModel("gpt-image-2.6"); got != "chatgpt" {
		t.Fatalf("expected gpt-image-2.6 -> chatgpt, got %q", got)
	}
	if got := reg.ChannelForModel("vivify-gpt-image-2"); got != "vivify" {
		t.Fatalf("expected vivify-gpt-image-2 -> vivify, got %q", got)
	}
}
