package channels

import (
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
)

func TestResolveImageModelThreeChannelsFourLinesMatrix(t *testing.T) {
	t.Parallel()
	reg := Default()

	cases := []struct {
		input string
		want  ImageModelSpec
	}{
		// ChatGPT 单一可配置生图模型（默认 gpt-image-2.6，自动分流 web/codex，支持 image + edit）
		{
			input: "gpt-image-2.6",
			want: ImageModelSpec{
				ID:            "gpt-image-2.6",
				ChannelID:     "chatgpt",
				LineID:        "auto",
				OwnedBy:       "chatgpt2api",
				SupportsImage: true,
				SupportsEdit:  true,
			},
		},
		{
			input: "  GPT-IMAGE-2.6 ",
			want: ImageModelSpec{
				ID:            "gpt-image-2.6",
				ChannelID:     "chatgpt",
				LineID:        "auto",
				OwnedBy:       "chatgpt2api",
				SupportsImage: true,
				SupportsEdit:  true,
			},
		},

		// Vivify 线路（仅支持 image，不支持 edit）
		{
			input: "vivify-gpt-image-2",
			want: ImageModelSpec{
				ID:            "vivify-gpt-image-2",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "VIVIFY-GPT-IMAGE-2.5-FLARE",
			want: ImageModelSpec{
				ID:            "vivify-gpt-image-2.5-flare",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "vivify-gpt-image-2.5-sunburst",
			want: ImageModelSpec{
				ID:            "vivify-gpt-image-2.5-sunburst",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "vivify-gpt-image-1.5",
			want: ImageModelSpec{
				ID:            "vivify-gpt-image-1.5",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "vivify-nano-banana-pro",
			want: ImageModelSpec{
				ID:            "vivify-nano-banana-pro",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "vivify-nano-banana-2",
			want: ImageModelSpec{
				ID:            "vivify-nano-banana-2",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "vivify-wan-2.7-image",
			want: ImageModelSpec{
				ID:            "vivify-wan-2.7-image",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "vivify-flux-2",
			want: ImageModelSpec{
				ID:            "vivify-flux-2",
				ChannelID:     "vivify",
				LineID:        "vivify",
				OwnedBy:       "vivify",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},

		// igly 线路（仅支持 image，不支持 edit）
		{
			input: "igly-flash",
			want: ImageModelSpec{
				ID:            "igly-flash",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "igly-nano-banana-2-lite",
			want: ImageModelSpec{
				ID:            "igly-nano-banana-2-lite",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "igly-pro",
			want: ImageModelSpec{
				ID:            "igly-pro",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "igly-nano-banana-2",
			want: ImageModelSpec{
				ID:            "igly-nano-banana-2",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "IGLY-GPT-IMAGE-2.5",
			want: ImageModelSpec{
				ID:            "igly-gpt-image-2.5",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "igly-gpt-image-2",
			want: ImageModelSpec{
				ID:            "igly-gpt-image-2",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "igly-seedream-5-lite",
			want: ImageModelSpec{
				ID:            "igly-seedream-5-lite",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
		{
			input: "igly-seedream-5-pro",
			want: ImageModelSpec{
				ID:            "igly-seedream-5-pro",
				ChannelID:     "igly",
				LineID:        "igly",
				OwnedBy:       "igly",
				SupportsImage: true,
				SupportsEdit:  false,
			},
		},
	}

	for _, tc := range cases {
		got, ok := reg.ResolveImageModel(tc.input)
		if !ok {
			t.Fatalf("ResolveImageModel(%q) returned false, want %+v", tc.input, tc.want)
		}
		if got != tc.want {
			t.Fatalf("ResolveImageModel(%q) = %+v, want %+v", tc.input, got, tc.want)
		}
		if ch := reg.ChannelForModel(tc.input); ch != tc.want.ChannelID {
			t.Fatalf("ChannelForModel(%q) = %q, want %q", tc.input, ch, tc.want.ChannelID)
		}
	}
}

func TestResolveImageModelRejectsDeletedChatVideoAndUnknownModels(t *testing.T) {
	t.Parallel()
	reg := Default()

	rejected := []string{
		"",
		"   ",
		// 四个已删除渠道前缀模型
		"firefly-gpt-image-2",
		"FIREFLY-GPT-IMAGE-2",
		"firefly-gpt-image-1.5",
		"firefly-nano-banana-pro",
		"firefly-sora2-4s-16x9",
		"gptimage2-gpt-image-2",
		"gptimage2-gpt-image-2-thinking",
		"gptimage2-gpt-image-2-4k",
		"elss-gpt-image-2",
		"elss-dall-e-3",
		"tokshub-gpt-image-2",
		"tokshub-dall-e-3",
		// 已移除视频模型
		"sora2",
		"sora2-pro",
		"sora2-4s-16x9",
		"veo31",
		"veo31-ref",
		"veo31-fast",
		"kling-o3",
		"kling-o3-pro",
		"kling3",
		"seedance",
		"igly-kling3",
		// 已移除聊天文字模型
		"auto",
		"gpt-5",
		"gpt-5-1",
		"gpt-5-2",
		"gpt-5-3",
		"gpt-5-mini",
		"gpt-4o",
		"codex-gpt-5",
		// 未配置的旧 ChatGPT 模型名（未在 image_model_name 中配置时一律拒绝）
		"gpt-image-2",
		"gpt-image-1.5",
		"gpt-image-1",
		"codex-gpt-image-2",
		"codex-gpt-image-1.5",
		"codex-gpt-image-1",
		// 未注册的图片或未知模型（即使带保留渠道前缀也不得凭前缀盲目放行）
		"dall-e-3",
		"dall-e-2",
		"dall-e-99",
		"unknown-vendor-model-x",
		"vivify-unknown-model",
		"igly-unknown-model",
		"codex-unknown-image",
	}

	for _, model := range rejected {
		if spec, ok := reg.ResolveImageModel(model); ok {
			t.Fatalf("ResolveImageModel(%q) unexpectedly succeeded: %+v", model, spec)
		}
		if got := reg.ChannelForModel(model); got != UnknownID {
			t.Fatalf("ChannelForModel(%q) = %q, want %q (must never fall back to %q)", model, got, UnknownID, DefaultID)
		}
	}

	// nil Registry 安全边界
	var nilReg *Registry
	if _, ok := nilReg.ResolveImageModel("gpt-image-2.6"); ok {
		t.Fatal("nil Registry ResolveImageModel must return false")
	}
	if _, ok := nilReg.ResolveImageModelWithConfig(nil, "gpt-image-2.6"); ok {
		t.Fatal("nil Registry ResolveImageModelWithConfig must return false")
	}
	if got := nilReg.ChannelForModel("gpt-image-2.6"); got != UnknownID {
		t.Fatalf("nil Registry ChannelForModel = %q, want %q", got, UnknownID)
	}
}

func TestResolveImageModelWithConfigDynamicChatGPTModel(t *testing.T) {
	t.Parallel()
	reg := Default()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":         "test-auth",
		"image_model_name": "gpt-image-pro-next",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	spec, ok := reg.ResolveImageModelWithConfig(store, "  GPT-IMAGE-PRO-NEXT ")
	if !ok {
		t.Fatal("expected custom configured ChatGPT model to resolve")
	}
	want := ImageModelSpec{
		ID:            "gpt-image-pro-next",
		ChannelID:     "chatgpt",
		LineID:        "auto",
		OwnedBy:       "chatgpt2api",
		SupportsImage: true,
		SupportsEdit:  true,
	}
	if spec != want {
		t.Fatalf("ResolveImageModelWithConfig = %+v, want %+v", spec, want)
	}

	// 旧默认模型名在改配后不再命中，绝不回落默认渠道
	if _, ok := reg.ResolveImageModelWithConfig(store, "gpt-image-2.6"); ok {
		t.Fatal("unconfigured default model must not resolve once image_model_name is overridden")
	}
	// Vivify 与 igly 保持不变
	if vSpec, ok := reg.ResolveImageModelWithConfig(store, "vivify-gpt-image-2"); !ok || vSpec.ChannelID != "vivify" || vSpec.LineID != "vivify" {
		t.Fatalf("vivify resolution broken: %+v ok=%v", vSpec, ok)
	}
	if iSpec, ok := reg.ResolveImageModelWithConfig(store, "igly-gpt-image-2"); !ok || iSpec.ChannelID != "igly" || iSpec.LineID != "igly" {
		t.Fatalf("igly resolution broken: %+v ok=%v", iSpec, ok)
	}
}

func TestRetainedSameSeriesModelsDoNotCrossContaminate(t *testing.T) {
	t.Parallel()
	reg := Default()
	expected := map[string]struct {
		channel string
		line    string
		edit    bool
	}{
		"gpt-image-2.6":      {channel: "chatgpt", line: "auto", edit: true},
		"vivify-gpt-image-2": {channel: "vivify", line: "vivify", edit: false},
		"igly-gpt-image-2":   {channel: "igly", line: "igly", edit: false},
	}
	for model, want := range expected {
		spec, ok := reg.ResolveImageModel(strings.ToUpper(model))
		if !ok {
			t.Fatalf("retained model %q missing", model)
		}
		if spec.ID != model || spec.ChannelID != want.channel || spec.LineID != want.line || spec.SupportsEdit != want.edit {
			t.Fatalf("model %q resolved to %+v, want %+v", model, spec, want)
		}
	}
}
