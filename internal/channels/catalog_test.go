package channels

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
)

func TestBuiltinRegistryThreeChannelsContract(t *testing.T) {
	t.Parallel()
	reg := Default()
	entries := reg.List()
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	want := []string{"chatgpt", "vivify", "igly"}
	if !slices.Equal(ids, want) {
		t.Fatalf("ids = %#v, want %#v", ids, want)
	}

	for _, deleted := range TargetDeletedChannelIDs {
		if _, ok := reg.Get(deleted); ok {
			t.Fatalf("deleted channel %q must not exist in Default()", deleted)
		}
	}

	chatgpt, ok := reg.Get("chatgpt")
	if !ok || !chatgpt.IsDefault || !chatgpt.Enabled || chatgpt.CredentialType != "token" || chatgpt.MeterKind != "quota" {
		t.Fatalf("chatgpt = %#v", chatgpt)
	}
	if chatgpt.Owner != "chatgpt2api" || chatgpt.ConfigNS != "" || chatgpt.SettingsPanel != "chatgpt" || chatgpt.CredentialField != "access_token" {
		t.Fatalf("chatgpt identity = %#v", chatgpt)
	}
	if !slices.Equal(chatgpt.Capabilities, []string{"image", "edit"}) {
		t.Fatalf("chatgpt capabilities = %#v", chatgpt.Capabilities)
	}
	if chatgpt.Registerable || chatgpt.NeedsTurnstile || chatgpt.TurnstileSitekey != "" || chatgpt.TurnstileAction != "" {
		t.Fatalf("chatgpt registration metadata must be cleared: %#v", chatgpt)
	}
	wantChatGPTModels := []string{
		"gpt-image-2.6",
	}
	if !slices.Equal(chatgpt.ImageModels, wantChatGPTModels) {
		t.Fatalf("chatgpt image models = %#v, want %#v", chatgpt.ImageModels, wantChatGPTModels)
	}

	vivify, ok := reg.Get("vivify")
	if !ok || vivify.IsDefault || vivify.CredentialType != "cookie" || vivify.CredentialField != "session_token" {
		t.Fatalf("vivify = %#v", vivify)
	}
	if vivify.ConfigNS != "channels.vivify" || vivify.MeterKind != "credits" || vivify.Owner != "vivify" || vivify.SettingsPanel != "vivify" {
		t.Fatalf("vivify config/owner = %#v", vivify)
	}
	if !slices.Equal(vivify.Capabilities, []string{"image"}) {
		t.Fatalf("vivify capabilities = %#v, want [image]", vivify.Capabilities)
	}
	if vivify.Registerable || vivify.NeedsTurnstile || vivify.TurnstileSitekey != "" {
		t.Fatalf("vivify turnstile/registerable must be cleared: %#v", vivify)
	}

	igly, ok := reg.Get("igly")
	if !ok || igly.IsDefault || igly.CredentialType != "cookie" || igly.CredentialField != "session_token" {
		t.Fatalf("igly = %#v", igly)
	}
	if igly.ConfigNS != "channels.igly" || igly.MeterKind != "credits" || igly.Owner != "igly" || igly.SettingsPanel != "igly" {
		t.Fatalf("igly config/owner = %#v", igly)
	}
	if !slices.Equal(igly.Capabilities, []string{"image"}) {
		t.Fatalf("igly capabilities = %#v, want [image]", igly.Capabilities)
	}
	if len(igly.VideoFamilies) != 0 || len(igly.VideoModels) != 0 {
		t.Fatalf("igly video fields must be empty: %#v", igly)
	}
	if igly.Registerable || igly.NeedsTurnstile || igly.TurnstileSitekey != "" || igly.TurnstileAction != "" {
		t.Fatalf("igly turnstile/registerable must be cleared: %#v", igly)
	}

	// 验证 Descriptor.Public() 即使面对手工填充旧字段的结构体也不暴露注册、Turnstile 密钥或视频字段
	synthetic := Descriptor{
		ID:               "vivify",
		Name:             "Vivify",
		Registerable:     true,
		NeedsTurnstile:   true,
		TurnstileSitekey: "secret-sitekey",
		TurnstileAction:  "auth-signup",
		VideoFamilies:    []string{"kling"},
		VideoModels:      []string{"kling3"},
		Capabilities:     []string{"image"},
		ImageModels:      []string{"vivify-gpt-image-2"},
	}
	pub := synthetic.Public()
	if pub["registerable"] != false || pub["needs_turnstile"] != false {
		t.Fatalf("public must force registerable=false and needs_turnstile=false: %#v", pub)
	}
	for _, bannedKey := range []string{"video_families", "video_models", "turnstile_sitekey", "turnstile_action"} {
		if _, exists := pub[bannedKey]; exists {
			t.Fatalf("public must not expose %q: %#v", bannedKey, pub)
		}
	}
}

func TestLiveProjectionHonorsConfigAndEnvOverrides(t *testing.T) {
	t.Parallel()
	vivifyEnabledEnv := config.ChannelEnvKey("vivify", "enabled")
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": false},
		},
	}, func(key string) (string, bool) {
		switch key {
		case vivifyEnabledEnv:
			return "true", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	vivify, ok := Default().Live(store, "vivify")
	if !ok || !vivify.Enabled {
		t.Fatalf("env should enable vivify projection: %#v", vivify)
	}

	blank, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
		},
	}, func(key string) (string, bool) {
		switch key {
		case vivifyEnabledEnv:
			return "  ", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	live, _ := Default().Live(blank, "vivify")
	if !live.Enabled {
		t.Fatalf("blank env must fall back to nested true: %#v", live)
	}
}

func TestListOpenAIModelsLineVisibilityAndNoLegacyLeak(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
		// 即使配置中残留旧目录字段，也不得把聊天、视频或已删渠道模型注入 /v1/models
		"model_catalog": map[string]any{
			"chat_models":      []any{"gpt-5", "auto"},
			"image_api_models": []any{"firefly-gpt-image-2", "studio-image"},
			"video_api_models": []any{"sora2", "veo31"},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := Default()

	// 1. 仅存在已删旧渠道账号或限流账号时，不得泄露任何模型（尤其不得回落暴露 chatgpt 模型）
	emptyPayload := ListOpenAIModels(reg, store, []AccountSnapshot{
		{SourceType: "firefly", Status: "正常"},
		{SourceType: "gptimage2", Status: "正常"},
		{SourceType: "elss", Status: "正常"},
		{SourceType: "tokshub", Status: "正常"},
		{SourceType: "vivify", Status: "限流"},
	})
	if items := emptyPayload["data"].([]map[string]any); len(items) != 0 {
		t.Fatalf("deleted or throttled accounts must expose 0 models, got %#v", items)
	}

	// 2. 仅导入 Web 账号时自动列出 ChatGPT 单一可配置生图模型（gpt-image-2.6）
	webOnly := ListOpenAIModels(reg, store, []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 3},
	})
	webIDs := openAIModelIDs(webOnly)
	if !slices.Equal(webIDs, []string{"gpt-image-2.6"}) {
		t.Fatalf("web-only models = %#v", webIDs)
	}

	// 3. 仅导入 Codex 账号时同样列出同一对外 ChatGPT 模型（自动分流）
	codexOnly := ListOpenAIModels(reg, store, []AccountSnapshot{
		{SourceType: "codex", IsCodex: true, Status: "正常", Quota: 3},
	})
	codexIDs := openAIModelIDs(codexOnly)
	if !slices.Equal(codexIDs, []string{"gpt-image-2.6"}) {
		t.Fatalf("codex-only models = %#v", codexIDs)
	}

	// 4. 三渠道四线路全部就绪时完整列出 1+8+8=17 个纯图片模型并校验 OpenAI 兼容字段与归属
	credits := 12.0
	allAccounts := []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 5},
		{SourceType: "codex", IsCodex: true, Status: "正常", Quota: 5},
		{SourceType: "vivify", Status: "正常", RemainingCredits: &credits},
		{SourceType: "igly", Status: "正常", RemainingCredits: &credits},
	}
	fullPayload := ListOpenAIModels(reg, store, allAccounts)
	if fullPayload["object"] != "list" {
		t.Fatalf("object = %#v", fullPayload["object"])
	}
	data := fullPayload["data"].([]map[string]any)
	if len(data) != 17 {
		t.Fatalf("expected 1+8+8=17 image models, got %d: %#v", len(data), openAIModelIDs(fullPayload))
	}
	owners := make(map[string]string, len(data))
	for _, item := range data {
		id := item["id"].(string)
		owners[id] = item["owned_by"].(string)
		if item["object"] != "model" || item["root"] != id || item["parent"] != nil {
			t.Fatalf("model envelope fields mismatch: %#v", item)
		}
		if _, ok := item["permission"].([]any); !ok {
			t.Fatalf("permission field missing: %#v", item)
		}
	}
	if owners["gpt-image-2.6"] != "chatgpt2api" {
		t.Fatalf("chatgpt owners = %#v", owners)
	}
	if owners["vivify-gpt-image-2"] != "vivify" || owners["igly-gpt-image-2"] != "igly" {
		t.Fatalf("vivify/igly owners = %#v", owners)
	}

	// 5. 禁用渠道后其模型立即从运行期目录移除，且 RuntimeModels 非 image 类型恒为空
	disabledStore, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": false},
			"igly":   map[string]any{"enabled": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	disabledIDs := openAIModelIDs(ListOpenAIModels(reg, disabledStore, allAccounts))
	if slices.Contains(disabledIDs, "vivify-gpt-image-2") || !slices.Contains(disabledIDs, "igly-gpt-image-2") {
		t.Fatalf("disabled vivify filter failed: %#v", disabledIDs)
	}
	if got := RuntimeModels(reg, store, allAccounts, "video"); len(got) != 0 {
		t.Fatalf("video RuntimeModels must always be empty, got %#v", got)
	}
}

func TestListAuthorizedImageModelsRespectsScopeAndWiring(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	credits := 8.0
	accounts := []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 4},
		{SourceType: "codex", Status: "正常", Quota: 4},
		{SourceType: "vivify", Status: "正常", RemainingCredits: &credits},
		{SourceType: "igly", Status: "正常", RemainingCredits: &credits},
	}
	reg := Default()

	// 受限密钥仅允许 vivify，且仅 chatgpt + vivify 已接线
	wired := map[string]bool{"chatgpt": true, "vivify": true, "igly": false}
	vivifyOnly := openAIModelIDs(ListAuthorizedImageModels(reg, store, accounts, []string{"vivify"}, wired))
	if len(vivifyOnly) != 8 || !slices.Contains(vivifyOnly, "vivify-gpt-image-2") {
		t.Fatalf("vivify scoped models = %#v", vivifyOnly)
	}

	// 受限密钥允许 igly，但 igly 未在 wiredChannels 中置为 true，不得对外列出未接线模型
	iglyUnwired := openAIModelIDs(ListAuthorizedImageModels(reg, store, accounts, []string{"igly"}, wired))
	if len(iglyUnwired) != 0 {
		t.Fatalf("unwired channel models must be hidden: %#v", iglyUnwired)
	}

	// 显式空切片 allowedChannels=[]string{} 代表零有效权限，不得退化为全部放行
	zeroScope := openAIModelIDs(ListAuthorizedImageModels(reg, store, accounts, []string{}, nil))
	if len(zeroScope) != 0 {
		t.Fatalf("empty allowedChannels slice must return 0 models, got %#v", zeroScope)
	}

	// 只要 chatgpt / chatgpt:web / chatgpt:codex 任一为 true 即视为 wired
	webLineOnlyWired := map[string]bool{"chatgpt": false, "chatgpt:web": true, "chatgpt:codex": false}
	chatWebWired := openAIModelIDs(ListAuthorizedImageModels(reg, store, accounts, []string{"chatgpt"}, webLineOnlyWired))
	if !slices.Equal(chatWebWired, []string{"gpt-image-2.6"}) {
		t.Fatalf("line-level wiring models = %#v", chatWebWired)
	}
	codexLineOnlyWired := map[string]bool{"chatgpt": false, "chatgpt:web": false, "chatgpt:codex": true}
	chatCodexWired := openAIModelIDs(ListAuthorizedImageModels(reg, store, accounts, []string{"chatgpt"}, codexLineOnlyWired))
	if !slices.Equal(chatCodexWired, []string{"gpt-image-2.6"}) {
		t.Fatalf("codex line wiring models = %#v", chatCodexWired)
	}
	allChatLinesOff := map[string]bool{"chatgpt": false, "chatgpt:web": false, "chatgpt:codex": false}
	if got := openAIModelIDs(ListAuthorizedImageModels(reg, store, accounts, []string{"chatgpt"}, allChatLinesOff)); len(got) != 0 {
		t.Fatalf("all chatgpt lines off must hide chatgpt model: %#v", got)
	}
}

func TestListAuthorizedImageModelsWithRoutesAndDynamicConfigModel(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":         "test-auth",
		"image_model_name": "gpt-image-custom-v3",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := Default()

	// 1. 仅存在普通 Web 账号：不限线路和仅限 web 可见自定义模型，仅限 codex 隐藏
	webOnlyAccs := []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 5},
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, webOnlyAccs, nil, nil, nil)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("auto routes with web account = %#v", got)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, webOnlyAccs, nil, []string{"web"}, nil)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("web route with web account = %#v", got)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, webOnlyAccs, nil, []string{"codex"}, nil)); len(got) != 0 {
		t.Fatalf("codex-only route must hide model when only web account exists: %#v", got)
	}

	// 2. 存在 JWT 识别的 Codex 账号（source_type=web + IsCodex=true）：仅限 codex 与仅限 web 均可见；
	//    若显式 line=="web" 则仅限 codex 不可见；若显式 line=="codex" 则仅限 web 不可见。
	jwtCodex := makeCatalogTestJWT(map[string]any{"client_id": codexOAuthClientID})
	rawSnaps := AccountsFromRaw([]map[string]any{
		{"source_type": "web", "access_token": jwtCodex, "status": "正常", "quota": 5},
	})
	if len(rawSnaps) != 1 || !rawSnaps[0].IsCodex {
		t.Fatalf("AccountsFromRaw did not detect IsCodex from JWT: %+v", rawSnaps)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, rawSnaps, nil, []string{"codex"}, nil)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("codex route with JWT codex account = %#v", got)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, rawSnaps, nil, []string{"web"}, nil)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("web route with non-pinned codex account = %#v", got)
	}

	pinnedWeb := []AccountSnapshot{{SourceType: "web", IsCodex: true, ExplicitLine: "web", Status: "正常", Quota: 5}}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, pinnedWeb, nil, []string{"codex"}, nil)); len(got) != 0 {
		t.Fatalf("explicit line=web must not satisfy codex-only route: %#v", got)
	}

	pinnedCodex := []AccountSnapshot{{SourceType: "codex", IsCodex: true, ExplicitLine: "codex", Status: "正常", Quota: 5}}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, pinnedCodex, nil, []string{"web"}, nil)); len(got) != 0 {
		t.Fatalf("explicit line=codex must not satisfy web-only route: %#v", got)
	}

	// 3. ExplicitLine=="auto" 与 "both"/"all" 统一识别为双线兼容
	explicitAuto := []AccountSnapshot{{SourceType: "web", IsCodex: false, ExplicitLine: "auto", Status: "正常", Quota: 5}}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, explicitAuto, nil, []string{"codex"}, nil)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("explicit line=auto must satisfy codex-only route: %#v", got)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, explicitAuto, nil, []string{"web"}, nil)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("explicit line=auto must satisfy web-only route: %#v", got)
	}

	// 4. isSpecWiredWithRoutes 按 allowedRoutes 精确检查 chatgpt:web / chatgpt:codex 接线状态
	bothAccounts := []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 5},
		{SourceType: "codex", IsCodex: true, Status: "正常", Quota: 5},
	}
	onlyWebWired := map[string]bool{"chatgpt": false, "chatgpt:web": true, "chatgpt:codex": false}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, bothAccounts, []string{"chatgpt"}, []string{"web"}, onlyWebWired)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("web-only route with chatgpt:web wired = %#v", got)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, bothAccounts, []string{"chatgpt"}, []string{"codex"}, onlyWebWired)); len(got) != 0 {
		t.Fatalf("codex-only route must hide model when only chatgpt:web is wired: %#v", got)
	}
	onlyCodexWired := map[string]bool{"chatgpt": false, "chatgpt:web": false, "chatgpt:codex": true}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, bothAccounts, []string{"chatgpt"}, []string{"codex"}, onlyCodexWired)); !slices.Equal(got, []string{"gpt-image-custom-v3"}) {
		t.Fatalf("codex-only route with chatgpt:codex wired = %#v", got)
	}
	if got := openAIModelIDs(ListAuthorizedImageModelsWithRoutes(reg, store, bothAccounts, []string{"chatgpt"}, []string{"web"}, onlyCodexWired)); len(got) != 0 {
		t.Fatalf("web-only route must hide model when only chatgpt:codex is wired: %#v", got)
	}
}

func makeCatalogTestJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return header + "." + payload + ".sig"
}

func TestModelCatalogImageOnlyAndLineStatuses(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": false},
			"igly":   map[string]any{"enabled": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 2},
		{SourceType: "igly", Status: "限流"},
	}
	catalog := ModelCatalog(Default(), store, accounts)
	if catalog["object"] != "model_catalog" || catalog["openai_models_endpoint"] != "/v1/models" {
		t.Fatalf("catalog header = %#v", catalog)
	}
	if _, hasChat := catalog["chat_models"]; hasChat {
		t.Fatalf("ModelCatalog must not expose chat_models: %#v", catalog)
	}
	if _, hasVideo := catalog["video_models"]; hasVideo {
		t.Fatalf("ModelCatalog must not expose video_models: %#v", catalog)
	}
	imageModels := catalog["image_models"].([]string)
	if !slices.Equal(imageModels, []string{"gpt-image-2.6"}) {
		t.Fatalf("image_models = %#v", imageModels)
	}
	lines := catalog["lines"].([]map[string]any)
	if len(lines) != 4 {
		t.Fatalf("expected 4 catalog lines, got %d: %#v", len(lines), lines)
	}
	statusByLine := map[string]string{}
	modelsByLine := map[string][]string{}
	for _, line := range lines {
		key := line["channel_id"].(string) + ":" + line["line_id"].(string)
		statusByLine[key] = line["status"].(string)
		modelsByLine[key] = line["models"].([]string)
	}
	if statusByLine["chatgpt:web"] != "ready" ||
		statusByLine["chatgpt:codex"] != "unconfigured" ||
		statusByLine["vivify:vivify"] != "disabled" ||
		statusByLine["igly:igly"] != "unavailable" {
		t.Fatalf("line statuses = %#v", statusByLine)
	}
	if !slices.Equal(modelsByLine["chatgpt:web"], []string{"gpt-image-2.6"}) ||
		!slices.Equal(modelsByLine["chatgpt:codex"], []string{"gpt-image-2.6"}) {
		t.Fatalf("chatgpt web/codex catalog line models = %#v", modelsByLine)
	}

	// 验证 IsCodex 与 ExplicitLine 精准统计 chatgpt:web 与 chatgpt:codex 账号数及自定义模型名：
	// 未显式锁定 line=="codex" 的 Codex 账号同时兼容走 Web（与 hasAvailableAccountForSpecWithRoutes 一致），
	// 显式锁定 line=="codex" 的账号仅计入 chatgpt:codex。
	customStore, err := config.LoadFromMap(map[string]any{
		"auth-key":         "test-auth",
		"image_model_name": "gpt-image-studio",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	customCatalog := ModelCatalog(Default(), customStore, []AccountSnapshot{
		{SourceType: "web", Status: "正常", Quota: 2},
		{SourceType: "web", IsCodex: true, Status: "正常", Quota: 2},
		{SourceType: "web", IsCodex: true, ExplicitLine: "web", Status: "正常", Quota: 2},
		{SourceType: "codex", IsCodex: true, ExplicitLine: "codex", Status: "正常", Quota: 2},
	})
	customLines := customCatalog["lines"].([]map[string]any)
	lineByKey := map[string]map[string]any{}
	for _, line := range customLines {
		lineByKey[line["channel_id"].(string)+":"+line["line_id"].(string)] = line
	}
	if lineByKey["chatgpt:web"]["configured_accounts"] != 3 || lineByKey["chatgpt:codex"]["configured_accounts"] != 2 {
		t.Fatalf("chatgpt line counts mismatch: web=%#v codex=%#v", lineByKey["chatgpt:web"], lineByKey["chatgpt:codex"])
	}
	if !slices.Equal(lineByKey["chatgpt:web"]["models"].([]string), []string{"gpt-image-studio"}) ||
		!slices.Equal(lineByKey["chatgpt:codex"]["models"].([]string), []string{"gpt-image-studio"}) {
		t.Fatalf("custom model not reflected on both chatgpt lines: %#v", lineByKey)
	}

	// Minor #3：AccountsFromRaw 补齐识别显式 client_id == codexOAuthClientID（即使未传 is_codex 且非 JWT）
	clientIDSnaps := AccountsFromRaw([]map[string]any{
		{"source_type": "web", "client_id": codexOAuthClientID, "status": "正常", "quota": 3},
	})
	if len(clientIDSnaps) != 1 || !clientIDSnaps[0].IsCodex {
		t.Fatalf("AccountsFromRaw must detect IsCodex from client_id: %+v", clientIDSnaps)
	}
}

func TestPublicDescriptorCountsCreditsAndStrictAttribution(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []map[string]any{
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "2026-08-01T12:00:00Z"},
		{"source_type": "codex", "status": "正常"},
		{"source_type": "vivify", "status": "正常", "credits": map[string]any{"available": 800}, "last_remote_checked_at": "2026-08-01T11:59:00Z"},
		{"channel_id": "vivify", "status": "异常", "credits": map[string]any{"available": 100}},
		{"source_type": "igly", "status": "正常", "remaining_credits": 250},
		// 已删除旧渠道或错配渠道的残留数据绝不能被算进 chatgpt 或其他保留渠道
		{"source_type": "firefly", "status": "正常", "credits": map[string]any{"available": 999}},
		{"source_type": "elss", "status": "正常"},
		{"source_type": "vivify", "channel_id": "chatgpt", "status": "正常"},
	}
	listed := ListPublic(Default(), store, accounts, time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	if len(listed) != 3 {
		t.Fatalf("expected 3 public channels, got %d: %#v", len(listed), listed)
	}
	byID := map[string]map[string]any{}
	for _, item := range listed {
		byID[item["id"].(string)] = item
	}
	if byID["chatgpt"]["account_count"] != 2 || byID["chatgpt"]["healthy_count"] != 1 {
		t.Fatalf("chatgpt counts = %#v", byID["chatgpt"])
	}
	if _, ok := byID["chatgpt"]["credits_total"]; ok {
		t.Fatalf("chatgpt should not expose credits_total")
	}
	if byID["vivify"]["account_count"] != 2 || byID["vivify"]["healthy_count"] != 1 || byID["vivify"]["credits_total"] != 900 {
		t.Fatalf("vivify = %#v", byID["vivify"])
	}
	if byID["igly"]["account_count"] != 1 || byID["igly"]["credits_total"] != 250 {
		t.Fatalf("igly = %#v", byID["igly"])
	}
	if byID["chatgpt"]["freshness_kind"] != "token_check" ||
		byID["vivify"]["freshness_kind"] != "cookie_refresh" ||
		byID["igly"]["freshness_kind"] != "cookie_refresh" {
		t.Fatalf("freshness kinds = chatgpt:%v vivify:%v igly:%v",
			byID["chatgpt"]["freshness_kind"], byID["vivify"]["freshness_kind"], byID["igly"]["freshness_kind"])
	}
}

func TestPoolCountsFreshnessWindowAndNormalStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":                        "test-auth",
		"refresh_account_interval_minute": 5,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []map[string]any{
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "2026-08-01T12:00:00Z"},
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "2026-08-01T11:58:00Z"},
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "now"},
		{"source_type": "web", "status": "active", "last_remote_checked_at": "2026-08-01T12:00:00Z"},
		{"source_type": "web", "status": "正常"},
	}
	listed := ListPublic(Default(), store, accounts, now)
	byID := map[string]map[string]any{}
	for _, item := range listed {
		byID[item["id"].(string)] = item
	}
	if byID["chatgpt"]["normal_count"] != 4 {
		t.Fatalf("normal_count should ignore active: %#v", byID["chatgpt"])
	}
	if byID["chatgpt"]["healthy_count"] != 2 {
		t.Fatalf("healthy_count should require parseable freshness window: %#v", byID["chatgpt"])
	}
}

func openAIModelIDs(payload map[string]any) []string {
	raw, _ := payload["data"].([]map[string]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if id, ok := item["id"].(string); ok {
			out = append(out, id)
		}
	}
	return out
}
