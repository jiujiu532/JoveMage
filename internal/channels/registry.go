package channels

import (
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

// ImageModelSpec 描述显式注册图片模型的渠道归属、内部执行线路与操作能力。
type ImageModelSpec struct {
	ID            string
	ChannelID     string // "chatgpt" | "vivify" | "igly"
	LineID        string // "auto" | "web" | "codex" | "vivify" | "igly"
	OwnedBy       string
	SupportsImage bool
	SupportsEdit  bool
}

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

// ResolveImageModelWithConfig 在结合实时热配置（如 ChatGPT 可配置生图模型名）的注册表目录中
// 严格解析图片模型（大小写不敏感）。任何未显式登记的模型（含四个已删渠道模型、未配置旧模型名、
// 聊天模型、视频模型与未知模型）一律返回 false，绝不回落默认渠道。
func (r *Registry) ResolveImageModelWithConfig(cfg *config.Store, modelID string) (ImageModelSpec, bool) {
	target := strings.ToLower(strings.TrimSpace(modelID))
	if r == nil || target == "" {
		return ImageModelSpec{}, false
	}
	for _, entry := range r.entries {
		live := applyLive(cfg, entry)
		if !hasCapability(live.Capabilities, "image") {
			continue
		}
		supportsEdit := hasCapability(live.Capabilities, "edit")
		owner := firstNonEmpty(live.Owner, live.ID)
		for _, rawModel := range live.ImageModels {
			canonical := strings.TrimSpace(rawModel)
			if canonical == "" || !strings.EqualFold(canonical, target) {
				continue
			}
			lineID := live.ID
			if live.ID == DefaultID {
				lineID = "auto"
			}
			return ImageModelSpec{
				ID:            canonical,
				ChannelID:     live.ID,
				LineID:        lineID,
				OwnedBy:       owner,
				SupportsImage: true,
				SupportsEdit:  supportsEdit,
			}, true
		}
	}
	return ImageModelSpec{}, false
}

// ResolveImageModel 等价于 ResolveImageModelWithConfig(nil, modelID)。
func (r *Registry) ResolveImageModel(modelID string) (ImageModelSpec, bool) {
	return r.ResolveImageModelWithConfig(nil, modelID)
}

// ChannelForModel 基于显式图片模型目录解析模型所属渠道；未命中一律返回 UnknownID，绝不回落默认渠道（R11）。
func (r *Registry) ChannelForModel(modelID string) string {
	spec, ok := r.ResolveImageModel(modelID)
	if !ok {
		return UnknownID
	}
	return spec.ChannelID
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
	} else if cfg != nil {
		entry.Enabled = cfg.ChannelEnabled(entry.ID, entry.Enabled)
	}
	entry.Capabilities = append([]string(nil), entry.Capabilities...)
	entry.ImageModels = append([]string(nil), entry.ImageModels...)
	if entry.ID == DefaultID && cfg != nil {
		entry.ImageModels = []string{cfg.ChatGPTImageModelName()}
	}
	return entry
}

func builtin() []Descriptor {
	return []Descriptor{
		{
			ID:               "chatgpt",
			Name:             "ChatGPT",
			Icon:             "mdi:chat-outline",
			Color:            nil,
			IsDefault:        true,
			CredentialType:   "token",
			Registerable:     false,
			Capabilities:     []string{"image", "edit"},
			Enabled:          true,
			ConfigNS:         "",
			MeterKind:        "quota",
			ImageFamilies:    []string{"gpt-image"},
			ShortName:        "ChatGPT",
			Owner:            "chatgpt2api",
			SettingsPanel:    "chatgpt",
			CredentialField:  "access_token",
			NeedsTurnstile:   false,
			TurnstileSitekey: "",
			TurnstileAction:  "",
			ImageModels: []string{
				"gpt-image-2.6",
			},
		},
		{
			ID:               "vivify",
			Name:             "Vivify",
			Icon:             "mdi:image-filter-center-focus",
			Color:            "violet",
			CredentialType:   "cookie",
			Registerable:     false,
			Capabilities:     []string{"image"},
			ConfigNS:         "channels.vivify",
			MeterKind:        "credits",
			ImageFamilies:    []string{"gpt-image", "nano-banana", "wan", "flux"},
			ShortName:        "Vivify",
			Owner:            "vivify",
			SettingsPanel:    "vivify",
			CredentialField:  "session_token",
			NeedsTurnstile:   false,
			TurnstileSitekey: "",
			TurnstileAction:  "",
			ImageModels: []string{
				"vivify-gpt-image-2",
				"vivify-gpt-image-2.5-flare",
				"vivify-gpt-image-2.5-sunburst",
				"vivify-gpt-image-1.5",
				"vivify-nano-banana-pro",
				"vivify-nano-banana-2",
				"vivify-wan-2.7-image",
				"vivify-flux-2",
			},
		},
		{
			ID:               "igly",
			Name:             "igly",
			Icon:             "mdi:image-sync-outline",
			Color:            "cyan",
			CredentialType:   "cookie",
			Registerable:     false,
			Capabilities:     []string{"image"},
			ConfigNS:         "channels.igly",
			MeterKind:        "credits",
			ImageFamilies:    []string{"nano-banana", "seedream", "gpt-image"},
			ShortName:        "igly",
			Owner:            "igly",
			SettingsPanel:    "igly",
			CredentialField:  "session_token",
			NeedsTurnstile:   false,
			TurnstileSitekey: "",
			TurnstileAction:  "",
			ImageModels: []string{
				"igly-flash",
				"igly-nano-banana-2-lite",
				"igly-pro",
				"igly-nano-banana-2",
				"igly-gpt-image-2.5",
				"igly-gpt-image-2",
				"igly-seedream-5-lite",
				"igly-seedream-5-pro",
			},
		},
	}
}
