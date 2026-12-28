package igly

import (
	"strconv"
	"strings"
)

// ResolvedModel 描述经渠道目录精确解析后的 igly 上游模型调用参数与单张积分成本。
type ResolvedModel struct {
	ChannelModel string
	Alias        string
	Queued       bool
	Aspect       string
	Resolution   string
	Credits      int
}

type modelSpec struct {
	alias      string
	queued     bool
	channelIDs []string
	cost       map[string]int
	defaultRes string
}

// modelSpecs 严格对齐 channels.Default() 中 igly 登记的全部 8 个显式图片模型，
// 不保留任何未登记隐式别名或任何视频模型（R11 / R13）。
var modelSpecs = []modelSpec{
	{
		alias:      "flash",
		queued:     false,
		channelIDs: []string{"igly-flash", "igly-nano-banana-2-lite"},
		cost:       map[string]int{"1K": 10, "2K": 10, "4K": 10},
		defaultRes: "1K",
	},
	{
		alias:      "pro",
		queued:     false,
		channelIDs: []string{"igly-pro", "igly-nano-banana-2"},
		cost:       map[string]int{"1K": 15, "2K": 20, "4K": 30},
		defaultRes: "1K",
	},
	{
		alias:      "gpt-image-2.5",
		queued:     true,
		channelIDs: []string{"igly-gpt-image-2.5", "igly-gpt-image-2"},
		cost:       map[string]int{"1K": 15, "2K": 25, "4K": 40},
		defaultRes: "1K",
	},
	{
		alias:      "seedream-5-lite",
		queued:     true,
		channelIDs: []string{"igly-seedream-5-lite"},
		cost:       map[string]int{"2K": 10, "4K": 15},
		defaultRes: "2K",
	},
	{
		alias:      "seedream-5-pro",
		queued:     true,
		channelIDs: []string{"igly-seedream-5-pro"},
		cost:       map[string]int{"1K": 15, "2K": 25, "4K": 25},
		defaultRes: "1K",
	},
}

// ListImageModels 按 channels.Default() 注册顺序返回 igly 支持的全部 8 个图片模型 ID。
func ListImageModels() []string {
	out := make([]string, 0, 8)
	for _, spec := range modelSpecs {
		out = append(out, spec.channelIDs...)
	}
	return out
}

// ResolveImageModel 严格在 8 个已登记的 igly-* 图片模型中解析目标模型及尺寸/清晰度映射（大小写不敏感）。
// 任何未知模型、无 igly- 前缀模型（如裸 gpt-image-2）或视频模型均返回 nil。
func ResolveImageModel(model, size, quality string) *ResolvedModel {
	target := strings.ToLower(strings.TrimSpace(model))
	if target == "" || !strings.HasPrefix(target, ChannelPrefix) {
		return nil
	}
	for i := range modelSpecs {
		spec := &modelSpecs[i]
		for _, registeredID := range spec.channelIDs {
			if strings.ToLower(registeredID) != target {
				continue
			}
			res := ResolveResolution(size, quality, spec.defaultRes)
			if _, supported := spec.cost[res]; !supported {
				res = spec.defaultRes
			}
			return &ResolvedModel{
				ChannelModel: registeredID,
				Alias:        spec.alias,
				Queued:       spec.queued,
				Aspect:       MapAspect(size, DefaultAspect),
				Resolution:   res,
				Credits:      spec.cost[res],
			}
		}
	}
	return nil
}

// ResolveResolution 从 quality 与 size 参数解析上游支持的清晰度档位（"1K" | "2K" | "4K"）。
func ResolveResolution(size, quality, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "1k", "low", "standard", "sd":
		return "1K"
	case "2k", "medium", "hd", "high":
		return "2K"
	case "4k", "ultra":
		return "4K"
	}

	switch strings.ToUpper(strings.TrimSpace(size)) {
	case "1K":
		return "1K"
	case "2K":
		return "2K"
	case "4K":
		return "4K"
	}

	if res := resolutionFromPixels(size); res != "" {
		return res
	}
	if strings.TrimSpace(fallback) == "" {
		return DefaultResolution
	}
	return fallback
}

func parsePixelDimensions(size string) (width, height int, ok bool) {
	raw := strings.ToLower(strings.TrimSpace(size))
	raw = strings.ReplaceAll(raw, "×", "x")
	parts := strings.Split(raw, "x")
	if len(parts) != 2 {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func resolutionFromPixels(size string) string {
	w, h, ok := parsePixelDimensions(size)
	if !ok {
		return ""
	}
	maxEdge := w
	if h > maxEdge {
		maxEdge = h
	}
	switch {
	case maxEdge >= 3840:
		return "4K"
	case maxEdge >= 2048:
		return "2K"
	case maxEdge >= 1024:
		return "1K"
	default:
		return ""
	}
}

// MapAspect 将 OpenAI 像素尺寸（如 1024x1024、1536x1024）或显式比例（如 16:9）映射为 igly aspectRatio。
func MapAspect(size, fallback string) string {
	if strings.TrimSpace(fallback) == "" {
		fallback = DefaultAspect
	}
	raw := strings.TrimSpace(size)
	if raw == "" || strings.EqualFold(raw, "auto") {
		return fallback
	}
	if strings.Contains(raw, ":") {
		parts := strings.Split(raw, ":")
		if len(parts) == 2 {
			w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
			h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
			if errW == nil && errH == nil && w > 0 && h > 0 {
				g := gcd(w, h)
				return strconv.Itoa(w/g) + ":" + strconv.Itoa(h/g)
			}
		}
		return fallback
	}
	if w, h, ok := parsePixelDimensions(raw); ok {
		g := gcd(w, h)
		return strconv.Itoa(w/g) + ":" + strconv.Itoa(h/g)
	}
	return fallback
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

// GeneratePayload 构造 igly tRPC 单张图片生成请求载荷（不包含上游禁止的 n 字段）。
func GeneratePayload(resolved *ResolvedModel, prompt, clientRequestID string) map[string]any {
	body := map[string]any{
		"prompt":       prompt,
		"model":        resolved.Alias,
		"aspectRatio":  resolved.Aspect,
		"resolution":   resolved.Resolution,
		"stylePreset":  DefaultStylePreset,
		"colorPalette": DefaultColorPalette,
		"rawMode":      false,
	}
	if resolved.Queued {
		body["clientRequestId"] = strings.TrimSpace(clientRequestID)
	}
	return body
}
