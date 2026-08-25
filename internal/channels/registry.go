package channels

import (
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

type Registry struct {
	entries []Descriptor
}

func Default() *Registry {
	return New(builtin()...)
}

func New(entries ...Descriptor) *Registry {
	cloned := make([]Descriptor, 0, len(entries))
	for _, entry := range entries {
		cloned = append(cloned, entry.clone())
	}
	return &Registry{entries: cloned}
}

func (r *Registry) Get(id string) (Descriptor, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	if r == nil || key == "" {
		return Descriptor{}, false
	}
	for _, entry := range r.entries {
		if entry.ID == key {
			return entry.clone(), true
		}
	}
	return Descriptor{}, false
}

func (r *Registry) List() []Descriptor {
	if r == nil {
		return nil
	}
	out := make([]Descriptor, 0, len(r.entries))
	for _, entry := range r.entries {
		out = append(out, entry.clone())
	}
	return out
}

func (r *Registry) Live(cfg *config.Store, id string) (Descriptor, bool) {
	entry, ok := r.Get(id)
	if !ok {
		return Descriptor{}, false
	}
	return applyLive(cfg, entry), true
}

func (r *Registry) ListLive(cfg *config.Store) []Descriptor {
	out := make([]Descriptor, 0)
	for _, entry := range r.List() {
		out = append(out, applyLive(cfg, entry))
	}
	return out
}

func (r *Registry) ChannelForModel(modelID string) string {
	text := strings.ToLower(strings.TrimSpace(modelID))
	if text == "" {
		return DefaultID
	}
	for _, entry := range r.List() {
		if entry.IsDefault {
			continue
		}
		if strings.HasPrefix(text, entry.ID+"-") {
			return entry.ID
		}
	}
	if r.UnprefixedVideoModel(text) {
		return UnknownID
	}
	return DefaultID
}

// UnprefixedVideoModel 报告 model 是否为无前缀视频模型（如 sora2/veo31/kling-o3）。
// 这些模型没有渠道前缀，按注册表的 VideoModels/VideoFamilies 识别，避免落到默认 ChatGPT 文本 provider。
func (r *Registry) UnprefixedVideoModel(modelID string) bool {
	text := strings.ToLower(strings.TrimSpace(modelID))
	if text == "" {
		return false
	}
	for _, entry := range r.List() {
		if entry.IsDefault {
			continue
		}
		for _, vm := range entry.VideoModels {
			candidate := strings.ToLower(strings.TrimSpace(vm))
			if candidate != "" && (text == candidate || strings.HasPrefix(text, candidate+"-")) {
				return true
			}
		}
		for _, family := range entry.VideoFamilies {
			f := strings.ToLower(strings.TrimSpace(family))
			if f != "" && (text == f || strings.HasPrefix(text, f+"-")) {
				return true
			}
		}
	}
	return false
}

func (r *Registry) BypassIDs() map[string]struct{} {
	out := map[string]struct{}{}
	for _, entry := range r.List() {
		if !entry.IsDefault && entry.ID != "" {
			out[entry.ID] = struct{}{}
		}
	}
	return out
}

func applyLive(cfg *config.Store, entry Descriptor) Descriptor {
	if entry.IsDefault {
		entry.Enabled = true
	} else {
		entry.Enabled = cfg.ChannelEnabled(entry.ID, entry.Enabled)
	}
	caps := append([]string(nil), entry.Capabilities...)
	if entry.ID == "firefly" {
		videoEnabled := false
		if cfg != nil {
			videoEnabled = cfg.ChannelBool("firefly", "video_enabled", false)
		}
		if !videoEnabled {
			filtered := caps[:0]
			for _, cap := range caps {
				if cap != "video" {
					filtered = append(filtered, cap)
				}
			}
			caps = filtered
		}
	}
	entry.Capabilities = caps
	return entry
}

func builtin() []Descriptor {
	return []Descriptor{
		{
			ID:              "chatgpt",
			Name:            "ChatGPT",
			Icon:            "mdi:chat-outline",
			Color:           nil,
			IsDefault:       true,
			CredentialType:  "token",
			Registerable:    true,
			Capabilities:    []string{"chat", "image", "edit", "search"},
			Enabled:         true,
			ConfigNS:        "",
			MeterKind:       "quota",
			ShortName:       "ChatGPT",
			Owner:           "chatgpt2api",
			SettingsPanel:   "chatgpt",
			CredentialField: "access_token",
		},
		{
			ID:              "firefly",
			Name:            "Adobe Firefly",
			Icon:            "mdi:fire",
			Color:           "ember",
			CredentialType:  "cookie",
			Capabilities:    []string{"image", "edit", "video"},
			ConfigNS:        "channels.firefly",
			MeterKind:       "credits",
			ImageFamilies:   []string{"nano-banana", "gpt-image"},
			VideoFamilies:   []string{"sora2", "veo31", "kling"},
			ShortName:       "Firefly",
			Owner:           "adobe-firefly",
			ImportMode:      "firefly_cookie",
			SettingsPanel:   "firefly",
			CredentialField: "cookie",
			ImageModels: []string{
				"firefly-gpt-image-2",
				"firefly-gpt-image-1.5",
				"firefly-nano-banana-pro",
				"firefly-nano-banana",
				"firefly-nano-banana2",
			},
			VideoModels: []string{
				"sora2",
				"sora2-pro",
				"veo31",
				"veo31-ref",
				"veo31-fast",
				"kling-o3",
				"kling3",
			},
		},
		{
			ID:               "vivify",
			Name:             "Vivify",
			Icon:             "mdi:image-filter-center-focus",
			Color:            "violet",
			CredentialType:   "cookie",
			Registerable:     true,
			Capabilities:     []string{"image", "edit"},
			ConfigNS:         "channels.vivify",
			MeterKind:        "credits",
			ImageFamilies:    []string{"gpt-image"},
			ShortName:        "Vivify",
			SettingsPanel:    "vivify",
			CredentialField:  "session_token",
			NeedsTurnstile:   true,
			TurnstileSitekey: "0x4AAAAAAEOphfuI-BwV_UfQ",
			ImageModels:      []string{"vivify-gpt-image-2"},
		},
		{
			ID:              "gptimage2",
			Name:            "GPT Image 2",
			Icon:            "mdi:image-multiple-outline",
			Color:           "rose",
			CredentialType:  "cookie",
			Registerable:    true,
			Capabilities:    []string{"image"},
			ConfigNS:        "channels.gptimage2",
			MeterKind:       "credits",
			ImageFamilies:   []string{"gpt-image"},
			ShortName:       "GPT Image 2",
			SettingsPanel:   "gptimage2",
			CredentialField: "api_key",
			ImageModels: []string{
				"gptimage2-gpt-image-2",
				"gptimage2-gpt-image-2-thinking",
				"gptimage2-gpt-image-2-4k",
			},
		},
		{
			ID:               "igly",
			Name:             "igly",
			Icon:             "mdi:image-sync-outline",
			Color:            "cyan",
			CredentialType:   "cookie",
			Registerable:     true,
			Capabilities:     []string{"image", "video"},
			ConfigNS:         "channels.igly",
			MeterKind:        "credits",
			ImageFamilies:    []string{"nano-banana", "seedream", "gpt-image"},
			VideoFamilies:    []string{"seedance", "kling"},
			ShortName:        "igly",
			SettingsPanel:    "igly",
			CredentialField:  "session_token",
			NeedsTurnstile:   true,
			TurnstileSitekey: "0x4AAAAAAD9joh5IYgpZtFVH",
			TurnstileAction:  "auth-signup",
		},
		{
			ID:              "elss",
			Name:            "ELSS",
			Icon:            "mdi:lightning-bolt-circle",
			Color:           "teal",
			CredentialType:  "token",
			Registerable:    true,
			Capabilities:    []string{"image", "edit"},
			ConfigNS:        "channels.elss",
			MeterKind:       "credits",
			ImageFamilies:   []string{"gpt-image"},
			ShortName:       "ELSS",
			Owner:           "new-api",
			SettingsPanel:   "elss",
			CredentialField: "access_token",
			ImageModels:     []string{"gpt-image-2", "gpt-image-1", "dall-e-3", "dall-e-2"},
		},
		{
			ID:              "tokshub",
			Name:            "ToksHub",
			Icon:            "mdi:lightning-bolt-circle",
			Color:           "orange",
			CredentialType:  "token",
			Registerable:    true,
			Capabilities:    []string{"image", "edit"},
			ConfigNS:        "channels.tokshub",
			MeterKind:       "credits",
			ImageFamilies:   []string{"gpt-image"},
			ShortName:       "ToksHub",
			Owner:           "new-api",
			SettingsPanel:   "tokshub",
			CredentialField: "access_token",
			ImageModels:     []string{"gpt-image-2", "gpt-image-1", "dall-e-3", "dall-e-2"},
		},
	}
}
