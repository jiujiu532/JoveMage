package vivify

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// ModelSpec 描述经目录解析后的 Vivify 文生图模型与规范化参数。
type ModelSpec struct {
	ID            string
	ChannelModel  string
	UpstreamModel string
	Provider      string
	Size          string
	Resolution    string
	N             int
	UnitCredits   int
	TotalCredits  int
	Description   string
}

type modelFamily struct {
	ID          string
	Upstream    string
	Provider    string
	Description string
	Resolutions []string
	DefaultRes  string
	DefaultSize string
	CreditCost  map[string]int
}

// defaultCreditCost 是默认族按分辨率档位的单图积分消耗。
var defaultCreditCost = map[string]int{
	"1K": 6,
	"2K": 10,
	"4K": 16,
}

// registeredFamilies 严格对应 internal/channels/registry.go 中 vivify 登记的全部 8 个图片模型 ID。
// 不包含任何已移除渠道别名，未知模型绝不静默回落（R11）。
var registeredFamilies = []modelFamily{
	{
		ID:          "vivify-gpt-image-2",
		Upstream:    "gpt-image-2",
		Provider:    "kie",
		Description: "GPT Image 2 (vivify / kie)",
		Resolutions: []string{"1K", "2K", "4K"},
		DefaultRes:  "1K",
		DefaultSize: "1:1",
		CreditCost:  map[string]int{"1K": 6, "2K": 10, "4K": 16},
	},
	{
		ID:          "vivify-gpt-image-2.5-flare",
		Upstream:    "gpt-image-2.5-flare",
		Provider:    "fal",
		Description: "GPT Image 2.5 Flare (vivify / fal)",
		Resolutions: []string{"1K"},
		DefaultRes:  "1K",
		DefaultSize: "1:1",
		CreditCost:  map[string]int{"1K": 11},
	},
	{
		ID:          "vivify-gpt-image-2.5-sunburst",
		Upstream:    "gpt-image-2.5-sunburst",
		Provider:    "fal",
		Description: "GPT Image 2.5 Sunburst (vivify / fal)",
		Resolutions: []string{"1K"},
		DefaultRes:  "1K",
		DefaultSize: "1:1",
		CreditCost:  map[string]int{"1K": 11},
	},
	{
		ID:          "vivify-gpt-image-1.5",
		Upstream:    "gpt-image-1.5",
		Provider:    "kie",
		Description: "GPT Image 1.5 (vivify / kie)",
		Resolutions: []string{"1K", "2K", "4K"},
		DefaultRes:  "2K",
		DefaultSize: "3:2",
		CreditCost:  map[string]int{"1K": 6, "2K": 10, "4K": 16},
	},
	{
		ID:          "vivify-nano-banana-pro",
		Upstream:    "nano-banana-pro",
		Provider:    "kie",
		Description: "Nano Banana Pro (vivify / kie)",
		Resolutions: []string{"1K", "2K", "4K"},
		DefaultRes:  "2K",
		DefaultSize: "16:9",
		CreditCost:  map[string]int{"1K": 18, "2K": 18, "4K": 24},
	},
	{
		ID:          "vivify-nano-banana-2",
		Upstream:    "nano-banana-2",
		Provider:    "kie",
		Description: "Nano Banana 2 (vivify / kie)",
		Resolutions: []string{"1K", "2K", "4K"},
		DefaultRes:  "2K",
		DefaultSize: "16:9",
		CreditCost:  map[string]int{"1K": 8, "2K": 12, "4K": 18},
	},
	{
		ID:          "vivify-wan-2.7-image",
		Upstream:    "wan-2.7-image",
		Provider:    "kie",
		Description: "Wan 2.7 Image (vivify / kie)",
		Resolutions: []string{"1K", "2K"},
		DefaultRes:  "2K",
		DefaultSize: "16:9",
		CreditCost:  map[string]int{"1K": 5, "2K": 5, "4K": 5},
	},
	{
		ID:          "vivify-flux-2",
		Upstream:    "flux-2",
		Provider:    "kie",
		Description: "Flux 2 (vivify / kie)",
		Resolutions: []string{"1K", "2K"},
		DefaultRes:  "2K",
		DefaultSize: "16:9",
		CreditCost:  map[string]int{"1K": 14, "2K": 24, "4K": 24},
	},
}

// ListImageModels 返回 Vivify 显式登记的全部 8 个图片模型 ID 副本。
func ListImageModels() []string {
	out := make([]string, len(registeredFamilies))
	for i, fam := range registeredFamilies {
		out[i] = fam.ID
	}
	return out
}

func lookupFamily(modelID string) *modelFamily {
	target := strings.ToLower(strings.TrimSpace(modelID))
	if target == "" {
		return nil
	}
	for i := range registeredFamilies {
		if strings.EqualFold(registeredFamilies[i].ID, target) {
			return &registeredFamilies[i]
		}
	}
	return nil
}

// ResolveImageModel 严格在 Vivify 注册的 8 个精确模型目录内解析模型并映射 Size、Quality 与 N。
// 未登记的模型（含裸模型名、已删除渠道模型或未知 vivify-* 前缀）一律返回 false。
func ResolveImageModel(model, size, quality string, n int) (ModelSpec, bool) {
	fam := lookupFamily(model)
	if fam == nil {
		return ModelSpec{}, false
	}
	if n <= 0 {
		n = 1
	}

	fallbackRes := firstNonEmpty(fam.DefaultRes, DefaultResolution)
	rawRes := resolveRequestedResolution(quality, size, fallbackRes)
	res := clampFamilyResolution(fam, rawRes)

	fallbackSize := firstNonEmpty(fam.DefaultSize, DefaultSize)
	aspect := MapSize(size, fallbackSize)

	unitCost := unitCreditsForFamily(fam, res)
	return ModelSpec{
		ID:            fam.ID,
		ChannelModel:  fam.ID,
		UpstreamModel: firstNonEmpty(fam.Upstream, DefaultUpstreamModel),
		Provider:      firstNonEmpty(fam.Provider, DefaultProvider),
		Size:          aspect,
		Resolution:    res,
		N:             n,
		UnitCredits:   unitCost,
		TotalCredits:  unitCost * n,
		Description:   fam.Description,
	}, true
}

// BuildGeneratePayload 由已解析的模型规格、提示词与张数构造上游 /api/ai/generate 文生图请求体。
func BuildGeneratePayload(spec ModelSpec, prompt string, n int) (map[string]any, error) {
	trimmedPrompt := strings.TrimSpace(prompt)
	if trimmedPrompt == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	if spec.UpstreamModel == "" {
		return nil, fmt.Errorf("resolved model is required")
	}
	if n == 0 {
		n = spec.N
	}
	if n == 0 {
		n = 1
	}
	if n < MinGenerateCount || n > MaxGenerateCount {
		return nil, fmt.Errorf("n must be between %d and %d", MinGenerateCount, MaxGenerateCount)
	}

	unit := spec.UnitCredits
	if unit <= 0 {
		unit = defaultCreditCost[DefaultResolution]
	}
	credits := unit * n
	aspect := firstNonEmpty(spec.Size, DefaultSize)
	res := firstNonEmpty(spec.Resolution, DefaultResolution)
	provider := firstNonEmpty(spec.Provider, DefaultProvider)

	return map[string]any{
		"mediaType": MediaTypeImage,
		"scene":     SceneTextToImage,
		"provider":  provider,
		"model":     spec.UpstreamModel,
		"prompt":    trimmedPrompt,
		"options": map[string]any{
			"aspect_ratio": aspect,
			"resolution":   res,
			"n":            n,
		},
		"credits": credits,
	}, nil
}

func unitCreditsForFamily(fam *modelFamily, resolution string) int {
	res := MapResolution(resolution, DefaultResolution)
	table := defaultCreditCost
	if fam != nil && len(fam.CreditCost) > 0 {
		table = fam.CreditCost
	}
	if unit, ok := table[res]; ok && unit > 0 {
		return unit
	}
	if unit, ok := table[DefaultResolution]; ok && unit > 0 {
		return unit
	}
	return defaultCreditCost[DefaultResolution]
}

func minRegisteredCreditCost() int {
	minCost := 0
	for _, fam := range registeredFamilies {
		for _, cost := range fam.CreditCost {
			if cost <= 0 {
				continue
			}
			if minCost == 0 || cost < minCost {
				minCost = cost
			}
		}
	}
	if minCost <= 0 {
		return defaultCreditCost[DefaultResolution]
	}
	return minCost
}

func clampFamilyResolution(fam *modelFamily, resolution string) string {
	if fam == nil {
		return MapResolution(resolution, DefaultResolution)
	}
	fallback := firstNonEmpty(fam.DefaultRes, DefaultResolution)
	res := MapResolution(resolution, fallback)
	if len(fam.Resolutions) == 0 {
		return res
	}
	for _, allowed := range fam.Resolutions {
		if strings.EqualFold(allowed, res) {
			return allowed
		}
	}
	return MapResolution(fallback, DefaultResolution)
}

// resolveRequestedResolution 解析目标分辨率档位：
// 显式档位型 quality（如 1K/2K/4K/uhd）或像素尺寸推断（2K/4K）优先，兼容 standard/medium/low/high/hd。
func resolveRequestedResolution(quality, size, fallback string) string {
	qual := strings.TrimSpace(quality)
	fromSize := ResolutionFromSize(size)

	// 若 quality 显式指定了具体分辨率字面量（1K/2K/4K/UHD/ULTRA），直接采用。
	if explicit := explicitResolutionLiteral(qual); explicit != "" {
		return explicit
	}
	// 若 size 为高分辨率像素对（如 2048x2048 / 3840x2160），防止 high 把 4K 压低为 2K。
	if fromSize == "4K" && (qual == "" || isUnsetToken(qual) || strings.EqualFold(qual, "high") || strings.EqualFold(qual, "hd")) {
		return "4K"
	}
	if qual != "" && !isUnsetToken(qual) {
		return MapResolution(qual, fallback)
	}
	if fromSize != "" {
		return fromSize
	}
	return MapResolution(fallback, DefaultResolution)
}

func explicitResolutionLiteral(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "1K", "1024":
		return "1K"
	case "2K", "2048":
		return "2K"
	case "4K", "4096", "UHD", "ULTRA":
		return "4K"
	default:
		return ""
	}
}

func isUnsetToken(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "auto", "default", "none", "null":
		return true
	default:
		return false
	}
}

// MapResolution 将 OpenAI quality 或分辨率标记映射为 Vivify 1K/2K/4K 档位。
func MapResolution(raw, fallback string) string {
	token := strings.ToUpper(strings.TrimSpace(raw))
	if token == "" {
		token = strings.ToUpper(strings.TrimSpace(fallback))
	}
	switch token {
	case "HIGH", "HD", "HI", "2K", "2", "2048":
		return "2K"
	case "LOW", "DRAFT", "MEDIUM", "MED", "MID", "STANDARD", "1K", "1", "1024":
		return "1K"
	case "4K", "4", "4096", "UHD", "ULTRA":
		return "4K"
	case "AUTO", "DEFAULT", "NONE", "NULL":
		if fb := strings.ToUpper(strings.TrimSpace(fallback)); fb == "1K" || fb == "2K" || fb == "4K" {
			return fb
		}
		return DefaultResolution
	default:
		if fb := strings.ToUpper(strings.TrimSpace(fallback)); fb == "1K" || fb == "2K" || fb == "4K" {
			return fb
		}
		return DefaultResolution
	}
}

var pixelPairRe = regexp.MustCompile(`^(\d+)\s*[x×]\s*(\d+)$`)

func parsePixelPair(raw string) (int, int, bool) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	m := pixelPairRe.FindStringSubmatch(normalized)
	if m == nil {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(m[1])
	h, errH := strconv.Atoi(m[2])
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// ResolutionFromSize 从像素宽高（如 2048x2048、3840x2160）推断 1K/2K/4K 分辨率档位。
func ResolutionFromSize(size string) string {
	w, h, ok := parsePixelPair(size)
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
	case maxEdge > 1920:
		return "2K"
	default:
		return "1K"
	}
}

// MapSize 将 OpenAI 尺寸（如 1024x1024、1792x1024、1536x1024）或比例字符串映射为 Vivify 支持的宽高比。
func MapSize(size, fallback string) string {
	if strings.TrimSpace(fallback) == "" {
		fallback = DefaultSize
	}
	raw := strings.TrimSpace(size)
	if raw == "" {
		return fallback
	}
	low := strings.ToLower(strings.ReplaceAll(raw, "×", "x"))
	switch low {
	case "auto":
		return "auto"
	case "default":
		return fallback
	case "square":
		return "1:1"
	case "landscape":
		return "16:9"
	case "portrait":
		return "9:16"
	}

	if strings.Contains(raw, ":") || strings.Contains(raw, "：") {
		token := normalizeRatioToken(raw)
		if isSupportedRatio(token) {
			return token
		}
		parts := strings.Split(token, ":")
		if len(parts) == 2 {
			w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
			h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
			if errW == nil && errH == nil && w > 0 && h > 0 {
				return nearestRatio(w, h, fallback)
			}
		}
		return fallback
	}

	if alias, ok := pixelRatioAliases[low]; ok {
		return alias
	}
	if w, h, ok := parsePixelPair(low); ok {
		return nearestRatio(w, h, fallback)
	}
	return fallback
}

func normalizeRatioToken(text string) string {
	token := strings.TrimSpace(strings.ReplaceAll(text, "：", ":"))
	if strings.EqualFold(token, "auto") {
		return "auto"
	}
	parts := strings.Split(token, ":")
	if len(parts) != 2 {
		return token
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return token
	}
	return strconv.Itoa(w) + ":" + strconv.Itoa(h)
}

func isSupportedRatio(token string) bool {
	norm := normalizeRatioToken(token)
	if norm == "auto" {
		return true
	}
	for _, r := range SupportedRatios {
		if r == norm {
			return true
		}
	}
	return false
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	if a <= 0 {
		return 1
	}
	return a
}

func nearestRatio(width, height int, fallback string) string {
	if width <= 0 || height <= 0 {
		return fallback
	}
	g := gcd(width, height)
	exact := strconv.Itoa(width/g) + ":" + strconv.Itoa(height/g)
	if isSupportedRatio(exact) {
		return exact
	}
	target := float64(width) / float64(height)
	best := fallback
	bestDiff := math.Inf(1)
	for _, ratio := range SupportedRatios {
		parts := strings.Split(ratio, ":")
		rw, _ := strconv.Atoi(parts[0])
		rh, _ := strconv.Atoi(parts[1])
		if rh == 0 {
			continue
		}
		diff := math.Abs(target - float64(rw)/float64(rh))
		if diff < bestDiff {
			bestDiff = diff
			best = ratio
		}
	}
	return best
}

var pixelRatioAliases = map[string]string{
	"256x256":   "1:1",
	"512x512":   "1:1",
	"1024x1024": "1:1",
	"2048x2048": "1:1",
	"4096x4096": "1:1",
	"1792x1024": "16:9",
	"1920x1080": "16:9",
	"2560x1440": "16:9",
	"3840x2160": "16:9",
	"1024x1792": "9:16",
	"1080x1920": "9:16",
	"1440x2560": "9:16",
	"2160x3840": "9:16",
	"1024x768":  "4:3",
	"1600x1200": "4:3",
	"2048x1536": "4:3",
	"768x1024":  "3:4",
	"1200x1600": "3:4",
	"1536x2048": "3:4",
	"1536x1024": "3:2",
	"1024x682":  "3:2",
	"1024x1536": "2:3",
	"682x1024":  "2:3",
	"1280x1024": "5:4",
	"1600x1280": "5:4",
	"1024x1280": "4:5",
	"1280x1600": "4:5",
	"2048x1024": "2:1",
	"1920x960":  "2:1",
	"1024x2048": "1:2",
	"960x1920":  "1:2",
	"2520x1080": "21:9",
	"3440x1440": "21:9",
	"1080x2520": "9:21",
	"1440x3440": "9:21",
}
