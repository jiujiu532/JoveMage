package channels

import (
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
)

func TestBuiltinRegistryFields(t *testing.T) {
	t.Parallel()
	reg := Default()
	ids := make([]string, 0)
	for _, entry := range reg.List() {
		ids = append(ids, entry.ID)
	}
	want := []string{"chatgpt", "firefly", "vivify", "gptimage2", "igly", "elss", "tokshub"}
	if len(ids) != len(want) {
		t.Fatalf("ids = %#v", ids)
	}
	for i, id := range want {
		if ids[i] != id {
			t.Fatalf("ids = %#v", ids)
		}
	}

	chatgpt, ok := reg.Get("chatgpt")
	if !ok || !chatgpt.IsDefault || chatgpt.CredentialType != "token" || chatgpt.MeterKind != "quota" {
		t.Fatalf("chatgpt = %#v", chatgpt)
	}
	if chatgpt.Owner != "chatgpt2api" || chatgpt.ConfigNS != "" {
		t.Fatalf("chatgpt owner/ns = %#v", chatgpt)
	}
	if !hasCapability(chatgpt.Capabilities, "chat") || !hasCapability(chatgpt.Capabilities, "image") || !hasCapability(chatgpt.Capabilities, "edit") {
		t.Fatalf("chatgpt capabilities = %#v", chatgpt.Capabilities)
	}
	if got := chatgpt.Public(); got["credential_field"] != "access_token" || got["settings_panel"] != "chatgpt" {
		t.Fatalf("chatgpt public = %#v", got)
	}
	firefly, _ := reg.Get("firefly")
	if firefly.ConfigNS != "channels.firefly" || firefly.Owner != "adobe-firefly" || firefly.ImportMode != "firefly_cookie" {
		t.Fatalf("firefly = %#v", firefly)
	}
	if firefly.CredentialType != "cookie" || firefly.MeterKind != "credits" {
		t.Fatalf("firefly credential/meter = %#v", firefly)
	}
	elss, _ := reg.Get("elss")
	if elss.Owner != "new-api" || elss.ConfigNS != "channels.elss" {
		t.Fatalf("elss = %#v", elss)
	}
	tokshub, _ := reg.Get("tokshub")
	if tokshub.Owner != "new-api" || tokshub.ConfigNS != "channels.tokshub" {
		t.Fatalf("tokshub = %#v", tokshub)
	}
}

func TestChannelForModelPrefixRouting(t *testing.T) {
	t.Parallel()
	reg := Default()
	cases := map[string]string{
		"firefly-nano-banana-pro": "firefly",
		"FIREFLY-GPT-IMAGE-2":     "firefly",
		"vivify-gpt-image-2":      "vivify",
		"gptimage2-gpt-image-2":   "gptimage2",
		"elss-gpt-image-2":        "elss",
		"tokshub-dall-e-3":        "tokshub",
		"gpt-4o":                  "chatgpt",
		"gpt-image-2":             "chatgpt",
		"":                        "chatgpt",
	}
	for model, want := range cases {
		if got := reg.ChannelForModel(model); got != want {
			t.Fatalf("ChannelForModel(%q)=%q want %q", model, got, want)
		}
	}
}

func TestChannelForModelUnprefixedVideoModels(t *testing.T) {
	t.Parallel()
	reg := Default()
	videoModels := map[string]string{
		"sora2":         UnknownID,
		"sora2-pro":     UnknownID,
		"sora2-4s-16x9": UnknownID,
		"veo31":         UnknownID,
		"veo31-ref":     UnknownID,
		"veo31-fast":    UnknownID,
		"kling-o3":      UnknownID,
		"kling3":        UnknownID,
		"seedance":      UnknownID,
		"kling-o3-pro":  UnknownID,
	}
	for model, want := range videoModels {
		if got := reg.ChannelForModel(model); got != want {
			t.Fatalf("ChannelForModel(%q)=%q want %q", model, got, want)
		}
		if !reg.UnprefixedVideoModel(model) {
			t.Fatalf("UnprefixedVideoModel(%q)=false want true", model)
		}
	}
	textModels := map[string]string{
		"gpt-5":                 "chatgpt",
		"auto":                  "chatgpt",
		"gpt-image-2":           "chatgpt",
		"firefly-sora2-4s-16x9": "firefly",
	}
	for model, want := range textModels {
		if got := reg.ChannelForModel(model); got != want {
			t.Fatalf("ChannelForModel(%q)=%q want %q", model, got, want)
		}
		if reg.UnprefixedVideoModel(model) {
			t.Fatalf("UnprefixedVideoModel(%q)=true want false", model)
		}
	}
}

func TestFireflyLiveProjectionHonorsEnvOverrides(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": false, "video_enabled": false},
		},
	}, func(key string) (string, bool) {
		switch key {
		case config.FireflyEnabledEnv:
			return "true", true
		case config.FireflyVideoEnabledEnv:
			return "on", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	firefly, ok := Default().Live(store, "firefly")
	if !ok {
		t.Fatal("missing firefly")
	}
	if !firefly.Enabled {
		t.Fatal("env should enable firefly projection")
	}
	if !hasCapability(firefly.Capabilities, "video") {
		t.Fatalf("env video_enabled should keep video capability: %#v", firefly.Capabilities)
	}

	blank, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": true, "video_enabled": true},
		},
	}, func(key string) (string, bool) {
		switch key {
		case config.FireflyEnabledEnv, config.FireflyVideoEnabledEnv:
			return "  ", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	live, _ := Default().Live(blank, "firefly")
	if !live.Enabled || !hasCapability(live.Capabilities, "video") {
		t.Fatalf("blank env must fall back to nested true: %#v", live)
	}
}

func TestRuntimeModelsRequireEnabledAndAvailableAccount(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": true, "video_enabled": true},
			"vivify":  map[string]any{"enabled": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []AccountSnapshot{
		{SourceType: "firefly", Status: "正常"},
		{SourceType: "vivify", Status: "限流"},
	}
	reg := Default()
	image := RuntimeModels(reg, store, accounts, "image")
	ids := modelIDs(image)
	if !contains(ids, "firefly-nano-banana") || contains(ids, "vivify-gpt-image-2") {
		t.Fatalf("image models = %#v", ids)
	}
	owners := map[string]string{}
	for _, item := range image {
		owners[item.ID] = item.OwnedBy
	}
	if owners["firefly-nano-banana"] != "adobe-firefly" {
		t.Fatalf("owner = %#v", owners)
	}

	disabled, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{"firefly": map[string]any{"enabled": false, "video_enabled": true}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := RuntimeModels(reg, disabled, accounts, "image"); len(got) != 0 {
		t.Fatalf("disabled image models = %#v", got)
	}
	video := RuntimeModels(reg, disabled, accounts, "video")
	if len(video) == 0 || video[0].ID != "firefly-sora2" {
		t.Fatalf("video-only runtime = %#v", video)
	}
}

func TestListOpenAIModelsDedupAndLegacyFields(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":          "test-auth",
		"firefly_enabled":   true,
		"vivify_enabled":    true,
		"gptimage2_enabled": true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := ListOpenAIModels(Default(), store, []AccountSnapshot{
		{SourceType: "firefly", Status: "正常"},
		{SourceType: "vivify", Status: "正常"},
		{SourceType: "gptimage2", Status: "正常"},
	})
	if payload["object"] != "list" {
		t.Fatalf("object = %#v", payload["object"])
	}
	data := payload["data"].([]map[string]any)
	seen := map[string]int{}
	owners := map[string]string{}
	for _, item := range data {
		id := item["id"].(string)
		seen[id]++
		owners[id] = item["owned_by"].(string)
		if item["object"] != "model" || item["root"] != id || item["parent"] != nil {
			t.Fatalf("legacy fields = %#v", item)
		}
		if _, ok := item["permission"].([]any); !ok {
			t.Fatalf("permission missing: %#v", item)
		}
	}
	if seen["gpt-5"] != 1 || seen["auto"] != 1 {
		t.Fatalf("base models missing/dup = %#v", seen)
	}
	if seen["firefly-nano-banana"] != 1 || owners["firefly-nano-banana"] != "adobe-firefly" {
		t.Fatalf("firefly owner/dedup = %#v %#v", seen, owners)
	}
	if owners["vivify-gpt-image-2"] != "vivify" {
		t.Fatalf("vivify owner = %#v", owners)
	}
	if owners["gptimage2-gpt-image-2"] != "gptimage2" {
		t.Fatalf("gptimage2 owner = %#v", owners)
	}
}

func TestPrefixedModelDedupAndOwner(t *testing.T) {
	t.Parallel()
	if got := prefixedModel("elss", "gpt-image-2"); got != "elss-gpt-image-2" {
		t.Fatalf("bare prefix = %q", got)
	}
	if got := prefixedModel("elss", "elss-gpt-image-2"); got != "elss-gpt-image-2" {
		t.Fatalf("already prefixed = %q", got)
	}
}

func TestPublicDescriptorCountsAndCredits(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":        "test-auth",
		"firefly_enabled": true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []map[string]any{
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "2026-08-01T12:00:00Z"},
		{"source_type": "oauth", "status": "正常"},
		{"source_type": "firefly", "status": "正常", "credits": map[string]any{"available": 800}, "last_remote_checked_at": "now"},
		{"source_type": "firefly", "status": "异常", "credits": map[string]any{"available": 100}},
	}
	listed := ListPublic(Default(), store, accounts, time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))
	byID := map[string]map[string]any{}
	for _, item := range listed {
		byID[item["id"].(string)] = item
	}
	if byID["chatgpt"]["account_count"] != 2 || byID["chatgpt"]["healthy_count"] != 1 {
		t.Fatalf("chatgpt counts = %#v", byID["chatgpt"])
	}
	if byID["firefly"]["account_count"] != 2 || byID["firefly"]["credits_total"] != 900 {
		t.Fatalf("firefly = %#v", byID["firefly"])
	}
	if _, ok := byID["chatgpt"]["credits_total"]; ok {
		t.Fatalf("chatgpt should not expose credits_total")
	}
	if byID["firefly"]["enabled"] != true {
		t.Fatalf("firefly enabled from legacy key = %#v", byID["firefly"])
	}
	if byID["chatgpt"]["freshness_kind"] != "token_check" || byID["firefly"]["freshness_kind"] != "cookie_refresh" {
		t.Fatalf("freshness kinds = %#v %#v", byID["chatgpt"]["freshness_kind"], byID["firefly"]["freshness_kind"])
	}
}

func modelIDs(items []ModelItem) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.ID)
	}
	return out
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestListOpenAIModelsHonorsCatalogOverridesAndConditionalImage(t *testing.T) {
	t.Parallel()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"model_catalog": map[string]any{
			"chat_models":      []any{"gpt-custom", "gpt-custom"},
			"image_api_models": []any{"studio-image"},
			"video_api_models": []any{"studio-video"},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := ListOpenAIModels(Default(), store, nil)
	data := payload["data"].([]map[string]any)
	seen := map[string]int{}
	for _, item := range data {
		seen[item["id"].(string)]++
	}
	if seen["gpt-custom"] != 1 || seen["studio-image"] != 1 || seen["studio-video"] != 1 {
		t.Fatalf("catalog override missing: %#v", seen)
	}
	if seen["gpt-5"] != 0 || seen["gpt-image-2"] != 0 {
		t.Fatalf("fallback leaked under explicit catalog: %#v", seen)
	}

	fallback, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	without := ListOpenAIModels(Default(), fallback, []AccountSnapshot{{SourceType: "firefly", Status: "正常"}})
	seen = map[string]int{}
	for _, item := range without["data"].([]map[string]any) {
		seen[item["id"].(string)]++
	}
	if seen["gpt-image-2"] != 0 {
		t.Fatalf("bypass-only accounts must not add gpt-image-2: %#v", seen)
	}
	withWeb := ListOpenAIModels(Default(), fallback, []AccountSnapshot{{SourceType: "web", Status: "正常"}})
	seen = map[string]int{}
	for _, item := range withWeb["data"].([]map[string]any) {
		seen[item["id"].(string)]++
	}
	if seen["gpt-image-2"] != 1 {
		t.Fatalf("web account should expose gpt-image-2: %#v", seen)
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
