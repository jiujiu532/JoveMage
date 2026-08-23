package firefly

import (
	"strconv"
	"strings"
)

const (
	DefaultImageModel      = "firefly-nano-banana-pro"
	DefaultImageResolution = "2k"
	DefaultImageRatio      = "16x9"
	DefaultVideoModel      = "firefly-sora2"
)

type ImageModel struct {
	Family           string
	Resolution       string
	Ratio            string
	AspectRatio      string
	Width            int
	Height           int
	ModelID          string
	ModelVersion     string
	UpstreamModel    string
	FullID           string
	PixelTable       string
	OutputResolution string
	Description      string
}

func (m ImageModel) GPTFamily() bool {
	return m.PixelTable == "gpt" || m.ModelID == "gpt-image"
}

type VideoModel struct {
	Family         string
	Engine         string
	Duration       int
	Ratio          string
	AspectRatio    string
	Resolution     string
	Width          int
	Height         int
	ModelID        string
	ModelVersion   string
	UpstreamModel  string
	FullID         string
	GenerateAudio  bool
	MaxInputImages int
	ReferenceMode  string
	Description    string
}

type imageFamilySpec struct {
	upstream   string
	modelID    string
	version    string
	pixelTable string
	ratios     []string
	label      string
}

type videoFamilySpec struct {
	family         string
	prefix         string
	upstream       string
	modelID        string
	version        string
	engine         string
	durations      []int
	resolutions    []string
	resolutionInID bool
	audio          bool
	refMode        string
	label          string
}

var imageFamilies = map[string]imageFamilySpec{
	"firefly-gpt-image-2": {
		upstream: "openai:firefly:gpt-image", modelID: "gpt-image", version: "2",
		pixelTable: "gpt", ratios: gptRatios(), label: "Firefly GPT Image 2",
	},
	"firefly-gpt-image-1.5": {
		upstream: "openai:firefly:gpt-image", modelID: "gpt-image", version: "1.5",
		pixelTable: "gpt", ratios: gptRatios(), label: "Firefly GPT Image 1.5",
	},
	"firefly-nano-banana-pro": {
		upstream: "google:firefly:colligo:nano-banana-pro", modelID: "gemini-flash", version: "nano-banana-2",
		pixelTable: "nano", ratios: commonRatios(), label: "Firefly Nano Banana Pro",
	},
	"firefly-nano-banana": {
		upstream: "google:firefly:colligo:nano-banana-pro", modelID: "gemini-flash", version: "nano-banana-2",
		pixelTable: "nano", ratios: commonRatios(), label: "Firefly Nano Banana",
	},
	"firefly-nano-banana2": {
		upstream: "google:firefly:colligo:nano-banana-pro", modelID: "gemini-flash", version: "nano-banana-3",
		pixelTable: "nano", ratios: append(commonRatios(), "1x8", "1x4", "4x1", "8x1"), label: "Firefly Nano Banana 2",
	},
}

var imageFamilyOrder = []string{
	"firefly-gpt-image-2",
	"firefly-gpt-image-1.5",
	"firefly-nano-banana-pro",
	"firefly-nano-banana",
	"firefly-nano-banana2",
}

var videoFamilies = []videoFamilySpec{
	{family: "sora2", prefix: "firefly-sora2", upstream: "openai:firefly:colligo:sora2", modelID: "sora", version: "sora-2", engine: "sora2", durations: []int{4, 8, 12}, resolutions: []string{"720p"}, label: "Sora 2"},
	{family: "sora2-pro", prefix: "firefly-sora2-pro", upstream: "openai:firefly:colligo:sora2-pro", modelID: "sora", version: "sora-2", engine: "sora2", durations: []int{4, 8, 12}, resolutions: []string{"720p"}, label: "Sora 2 Pro"},
	{family: "veo31", prefix: "firefly-veo31", upstream: "google:firefly:colligo:veo31", modelID: "veo", version: "3.1-generate", engine: "veo31-standard", durations: []int{4, 6, 8}, resolutions: []string{"720p", "1080p"}, resolutionInID: true, label: "Veo 3.1"},
	{family: "veo31-ref", prefix: "firefly-veo31-ref", upstream: "google:firefly:colligo:veo31", modelID: "veo", version: "3.1-generate", engine: "veo31-standard", durations: []int{4, 6, 8}, resolutions: []string{"720p", "1080p"}, resolutionInID: true, refMode: "image", label: "Veo 3.1 Reference"},
	{family: "veo31-fast", prefix: "firefly-veo31-fast", upstream: "google:firefly:colligo:veo31-fast", modelID: "veo", version: "3.1-fast-generate", engine: "veo31-fast", durations: []int{4, 6, 8}, resolutions: []string{"720p", "1080p"}, resolutionInID: true, label: "Veo 3.1 Fast"},
	{family: "kling-o3", prefix: "firefly-kling-o3", upstream: "kling:firefly:colligo:o3", modelID: "kling", version: "kling_o3_pro_reference_to_video", engine: "kling-o3", durations: []int{5, 15}, resolutions: []string{"1080p"}, label: "Kling O3"},
	{family: "kling3", prefix: "firefly-kling3", upstream: "kling:firefly:colligo:3.0", modelID: "kling", version: "kling_v3_standard_i2v", engine: "kling3", durations: []int{5, 10, 15}, resolutions: []string{"720p"}, audio: true, label: "Kling 3.0"},
}

func commonRatios() []string { return []string{"1x1", "16x9", "9x16", "4x3", "3x4"} }
func gptRatios() []string {
	return []string{"1x1", "5x4", "9x16", "21x9", "16x9", "3x2", "4x3", "4x5", "3x4", "2x3"}
}

func ListImageFamilies() []string {
	return append([]string(nil), imageFamilyOrder...)
}

func ListVideoFamilies() []string {
	out := make([]string, 0, len(videoFamilies))
	for _, spec := range videoFamilies {
		out = append(out, spec.family)
	}
	return out
}

func ResolveImageModel(modelID, size string) (ImageModel, error) {
	raw := strings.ToLower(strings.TrimSpace(modelID))
	family := DefaultImageModel
	resolution := DefaultImageResolution
	ratio := DefaultImageRatio
	if raw != "" {
		if parsed, ok := parseFullImageID(raw); ok {
			family, resolution, ratio = parsed.family, parsed.resolution, parsed.ratio
			if strings.TrimSpace(size) != "" {
				resolution, ratio = inferImageSize(size, family)
			}
		} else if spec, ok := imageFamilies[raw]; ok {
			_ = spec
			family = raw
			resolution, ratio = inferImageSize(size, family)
		} else {
			return ImageModel{}, ValidationError("unknown firefly image model")
		}
	}
	spec, ok := imageFamilies[family]
	if !ok {
		return ImageModel{}, ValidationError("unknown firefly image model")
	}
	if !contains(spec.ratios, ratio) {
		if contains(spec.ratios, DefaultImageRatio) {
			ratio = DefaultImageRatio
		} else {
			ratio = spec.ratios[0]
		}
	}
	if resolution != "1k" && resolution != "2k" && resolution != "4k" {
		resolution = DefaultImageResolution
	}
	width, height := imagePixels(spec.pixelTable, resolution, ratio)
	if width == 0 || height == 0 {
		return ImageModel{}, ValidationError("unsupported firefly image size")
	}
	aspect := RatioToColon(ratio)
	return ImageModel{
		Family:           family,
		Resolution:       resolution,
		Ratio:            ratio,
		AspectRatio:      aspect,
		Width:            width,
		Height:           height,
		ModelID:          spec.modelID,
		ModelVersion:     spec.version,
		UpstreamModel:    spec.upstream,
		FullID:           family + "-" + resolution + "-" + ratio,
		PixelTable:       spec.pixelTable,
		OutputResolution: strings.ToUpper(resolution),
		Description:      spec.label + " (" + strings.ToUpper(resolution) + " " + aspect + ")",
	}, nil
}

func ResolveVideoModel(modelID, size string) (VideoModel, error) {
	raw := strings.ToLower(strings.TrimSpace(modelID))
	if raw == "" {
		raw = DefaultVideoModel
	}
	spec, ok := videoSpecByID(raw)
	if !ok {
		return VideoModel{}, ValidationError("unknown firefly video model")
	}
	duration := spec.durations[0]
	ratio := "16x9"
	resolution := spec.resolutions[0]
	if parsed, ok := parseVideoID(raw, spec); ok {
		duration, ratio, resolution = parsed.duration, parsed.ratio, parsed.resolution
	}
	if !containsInt(spec.durations, duration) {
		return VideoModel{}, ValidationError("unsupported firefly video duration")
	}
	if spec.resolutionInID && strings.TrimSpace(size) != "" {
		if override := inferVideoResolution(size); override != "" && contains(spec.resolutions, override) {
			resolution = override
		}
	}
	width, height := videoPixels(resolution, ratio)
	fullID := spec.prefix + "-" + strconv.Itoa(duration) + "s-" + ratio
	if spec.resolutionInID {
		fullID += "-" + resolution
	}
	return VideoModel{
		Family:         spec.family,
		Engine:         spec.engine,
		Duration:       duration,
		Ratio:          ratio,
		AspectRatio:    RatioToColon(ratio),
		Resolution:     resolution,
		Width:          width,
		Height:         height,
		ModelID:        spec.modelID,
		ModelVersion:   spec.version,
		UpstreamModel:  spec.upstream,
		FullID:         fullID,
		GenerateAudio:  spec.audio,
		MaxInputImages: maxInputImages(spec.family),
		ReferenceMode:  spec.refMode,
		Description:    spec.label,
	}, nil
}

func RatioToColon(ratio string) string {
	text := normalizeRatio(ratio)
	if strings.Contains(text, ":") {
		return text
	}
	return strings.ReplaceAll(text, "x", ":")
}

func RatioToSuffix(ratio string) string {
	text := normalizeRatio(ratio)
	if strings.Contains(text, "x") && !strings.Contains(text, ":") {
		return text
	}
	return strings.ReplaceAll(text, ":", "x")
}

func maxInputImages(family string) int {
	switch family {
	case "veo31-ref":
		return 3
	case "veo31", "veo31-fast", "kling-o3", "kling3":
		return 2
	default:
		return 1
	}
}

type parsedImageID struct {
	family     string
	resolution string
	ratio      string
}

func parseFullImageID(raw string) (parsedImageID, bool) {
	keys := make([]string, 0, len(imageFamilies))
	for key := range imageFamilies {
		keys = append(keys, key)
	}
	sortByLen(keys)
	for _, family := range keys {
		prefix := family + "-"
		if !strings.HasPrefix(raw, prefix) {
			continue
		}
		rest := raw[len(prefix):]
		res, ratio, ok := strings.Cut(rest, "-")
		if !ok {
			continue
		}
		if res != "1k" && res != "2k" && res != "4k" {
			continue
		}
		if !contains(imageFamilies[family].ratios, ratio) {
			continue
		}
		return parsedImageID{family: family, resolution: res, ratio: ratio}, true
	}
	return parsedImageID{}, false
}

func inferImageSize(size, family string) (string, string) {
	spec := imageFamilies[family]
	text := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(size, "×", "x")))
	if text == "1k" || text == "2k" || text == "4k" {
		ratio := DefaultImageRatio
		if !contains(spec.ratios, ratio) {
			ratio = spec.ratios[0]
		}
		return text, ratio
	}
	if w, h, ok := parseWxH(text); ok {
		table := "nano"
		if spec.pixelTable == "gpt" {
			table = "gpt"
		}
		for _, res := range []string{"1k", "2k", "4k"} {
			for _, ratio := range spec.ratios {
				pw, ph := imagePixels(table, res, ratio)
				if pw == w && ph == h {
					return res, ratio
				}
			}
		}
		ratio := ratioFromAspect(w, h)
		if !contains(spec.ratios, ratio) {
			ratio = DefaultImageRatio
		}
		longEdge := w
		if h > longEdge {
			longEdge = h
		}
		res := "1k"
		if longEdge >= 3000 {
			res = "4k"
		} else if longEdge >= 1600 {
			res = "2k"
		}
		return res, ratio
	}
	return DefaultImageResolution, DefaultImageRatio
}

func imagePixels(table, resolution, ratio string) (int, int) {
	ratio = RatioToSuffix(ratio)
	if table == "gpt" {
		return gptPixels(resolution, ratio)
	}
	return nanoPixels(resolution, ratio)
}

func nanoPixels(resolution, ratio string) (int, int) {
	table := map[string]map[string][2]int{
		"1k": {"1x1": {1024, 1024}, "16x9": {1360, 768}, "9x16": {768, 1360}, "4x3": {1152, 864}, "3x4": {864, 1152}, "1x8": {384, 3072}, "1x4": {512, 2048}, "4x1": {2048, 512}, "8x1": {3072, 384}},
		"2k": {"1x1": {2048, 2048}, "16x9": {2752, 1536}, "9x16": {1536, 2752}, "4x3": {2048, 1536}, "3x4": {1536, 2048}, "1x8": {768, 6144}, "1x4": {1024, 4096}, "4x1": {4096, 1024}, "8x1": {6144, 768}},
		"4k": {"1x1": {4096, 4096}, "16x9": {5504, 3072}, "9x16": {3072, 5504}, "4x3": {4096, 3072}, "3x4": {3072, 4096}, "1x8": {1536, 12288}, "1x4": {2048, 8192}, "4x1": {8192, 2048}, "8x1": {12288, 1536}},
	}
	if row, ok := table[resolution]; ok {
		if px, ok := row[ratio]; ok {
			return px[0], px[1]
		}
	}
	return 2752, 1536
}

func gptPixels(resolution, ratio string) (int, int) {
	table := map[string]map[string][2]int{
		"1k": {"1x1": {1024, 1024}, "5x4": {1120, 896}, "9x16": {720, 1280}, "21x9": {1456, 624}, "16x9": {1280, 720}, "4x3": {1152, 864}, "3x2": {1248, 832}, "4x5": {896, 1120}, "3x4": {864, 1152}, "2x3": {832, 1248}},
		"2k": {"1x1": {2048, 2048}, "5x4": {2240, 1792}, "9x16": {1440, 2560}, "21x9": {3024, 1296}, "16x9": {2560, 1440}, "4x3": {2304, 1728}, "3x2": {2496, 1664}, "4x5": {1792, 2240}, "3x4": {1728, 2304}, "2x3": {1664, 2496}},
		"4k": {"1x1": {2880, 2880}, "5x4": {3200, 2560}, "9x16": {2160, 3840}, "21x9": {3696, 1584}, "16x9": {3840, 2160}, "4x3": {3264, 2448}, "3x2": {3504, 2336}, "4x5": {2560, 3200}, "3x4": {2448, 3264}, "2x3": {2336, 3504}},
	}
	if row, ok := table[resolution]; ok {
		if px, ok := row[ratio]; ok {
			return px[0], px[1]
		}
	}
	return 0, 0
}

func videoPixels(resolution, ratio string) (int, int) {
	aspect := RatioToColon(ratio)
	switch resolution {
	case "1080p":
		if aspect == "9:16" {
			return 1080, 1920
		}
		return 1920, 1080
	default:
		if aspect == "9:16" {
			return 720, 1280
		}
		return 1280, 720
	}
}

func videoSpecByID(raw string) (videoFamilySpec, bool) {
	specs := append([]videoFamilySpec(nil), videoFamilies...)
	for i := 0; i < len(specs); i++ {
		for j := i + 1; j < len(specs); j++ {
			if len(specs[j].prefix) > len(specs[i].prefix) || (len(specs[j].prefix) == len(specs[i].prefix) && len(specs[j].family) > len(specs[i].family)) {
				specs[i], specs[j] = specs[j], specs[i]
			}
		}
	}
	for _, spec := range specs {
		if raw == spec.family || raw == spec.prefix || strings.HasPrefix(raw, spec.prefix+"-") {
			return spec, true
		}
	}
	return videoFamilySpec{}, false
}

type parsedVideoID struct {
	duration   int
	ratio      string
	resolution string
}

func parseVideoID(raw string, spec videoFamilySpec) (parsedVideoID, bool) {
	rest := strings.TrimPrefix(raw, spec.prefix+"-")
	if rest == raw || rest == "" {
		return parsedVideoID{}, false
	}
	parts := strings.Split(rest, "-")
	if len(parts) < 2 {
		return parsedVideoID{}, false
	}
	durText := strings.TrimSuffix(parts[0], "s")
	duration, err := strconv.Atoi(durText)
	if err != nil {
		return parsedVideoID{}, false
	}
	ratio := RatioToSuffix(parts[1])
	resolution := spec.resolutions[0]
	if spec.resolutionInID && len(parts) >= 3 {
		resolution = parts[2]
	}
	return parsedVideoID{duration: duration, ratio: ratio, resolution: resolution}, true
}

func inferVideoResolution(size string) string {
	text := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(size, "×", "x")))
	if text == "720p" || text == "1080p" {
		return text
	}
	if w, h, ok := parseWxH(text); ok {
		longEdge := w
		if h > longEdge {
			longEdge = h
		}
		if longEdge >= 1600 {
			return "1080p"
		}
		return "720p"
	}
	return ""
}

func parseWxH(text string) (int, int, bool) {
	left, right, ok := strings.Cut(text, "x")
	if !ok {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(left)
	h, errH := strconv.Atoi(right)
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func ratioFromAspect(w, h int) string {
	aspect := float64(w) / float64(h)
	candidates := []struct {
		id  string
		val float64
	}{
		{"1x1", 1}, {"16x9", 16.0 / 9}, {"9x16", 9.0 / 16}, {"4x3", 4.0 / 3}, {"3x4", 3.0 / 4},
	}
	best := candidates[0]
	bestDelta := absFloat(aspect - best.val)
	for _, item := range candidates[1:] {
		delta := absFloat(aspect - item.val)
		if delta < bestDelta {
			best, bestDelta = item, delta
		}
	}
	return best.id
}

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func containsInt(items []int, want int) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func sortByLen(items []string) {
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if len(items[j]) > len(items[i]) {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
}

func normalizeRatio(ratio string) string {
	text := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(ratio, "×", "x")))
	if text == "" {
		return "16x9"
	}
	return text
}
