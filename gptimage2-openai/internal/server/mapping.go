package server

import (
	"math"
	"strings"
)

// gpt-image-2 size options from frontend model config (reverse-engineered).
// UI shows these ratios; "auto" is for image-to-image only.
var supportedRatios = []string{
	"1:1",
	"1:2", "2:1",
	"1:3", "3:1",
	"2:3", "3:2",
	"3:4", "4:3",
	"4:5", "5:4",
	"9:16", "16:9",
	"9:21", "21:9",
}

// mapSize converts OpenAI size / ratio into gptimage2 size (aspect ratio).
// Accepts:
//   - site ratios: "1:1", "16:9", "9:16", "auto", ...
//   - OpenAI pixel sizes: "1024x1024", "1792x1024", ...
//   - any "WxH" → snapped to nearest supported ratio
func mapSize(size string, defaultSize string) string {
	s := strings.TrimSpace(size)
	if s == "" {
		return defaultSize
	}
	low := strings.ToLower(s)
	if low == "auto" {
		return "auto"
	}
	// already ratio
	if strings.Contains(s, ":") {
		if isSupportedRatio(s) || strings.EqualFold(s, "auto") {
			return normalizeRatioToken(s)
		}
		// e.g. "16:10" → snap
		parts := strings.Split(s, ":")
		if len(parts) == 2 {
			var w, h int
			if _, err := parseInt(parts[0], &w); err == nil {
				if _, err := parseInt(parts[1], &h); err == nil && w > 0 && h > 0 {
					return nearestRatio(w, h, defaultSize)
				}
			}
		}
		return s
	}
	// known OpenAI / common pixel aliases
	switch strings.ToLower(s) {
	case "256x256", "512x512", "1024x1024", "2048x2048", "4096x4096":
		return "1:1"
	case "1792x1024", "1920x1080", "2560x1440", "3840x2160":
		return "16:9"
	case "1024x1792", "1080x1920", "1440x2560", "2160x3840":
		return "9:16"
	case "1024x768", "1600x1200", "2048x1536":
		return "4:3"
	case "768x1024", "1200x1600", "1536x2048":
		return "3:4"
	case "1536x1024", "1024x682": // ~3:2
		return "3:2"
	case "1024x1536", "682x1024":
		return "2:3"
	case "1280x1024", "1600x1280":
		return "5:4"
	case "1024x1280", "1280x1600":
		return "4:5"
	case "2048x1024", "1920x960":
		return "2:1"
	case "1024x2048", "960x1920":
		return "1:2"
	case "2520x1080", "3440x1440":
		return "21:9"
	case "1080x2520", "1440x3440":
		return "9:21"
	}
	// generic WxH
	parts := strings.Split(low, "x")
	if len(parts) == 2 {
		return ratioFromPixels(parts[0], parts[1], defaultSize)
	}
	return s
}

func isSupportedRatio(s string) bool {
	s = normalizeRatioToken(s)
	for _, r := range supportedRatios {
		if r == s {
			return true
		}
	}
	return false
}

func normalizeRatioToken(s string) string {
	// keep auto as-is; ratios as w:h without spaces
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "auto") {
		return "auto"
	}
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return s
	}
	var w, h int
	if _, err := parseInt(strings.TrimSpace(parts[0]), &w); err != nil {
		return s
	}
	if _, err := parseInt(strings.TrimSpace(parts[1]), &h); err != nil {
		return s
	}
	return itoa(w) + ":" + itoa(h)
}

func ratioFromPixels(ws, hs, def string) string {
	var w, h int
	if _, err := parseInt(ws, &w); err != nil || w <= 0 {
		return def
	}
	if _, err := parseInt(hs, &h); err != nil || h <= 0 {
		return def
	}
	return nearestRatio(w, h, def)
}

// nearestRatio picks the supported ratio closest in aspect to w/h.
func nearestRatio(w, h int, def string) string {
	if w <= 0 || h <= 0 {
		return def
	}
	// exact reduce first
	g := gcd(w, h)
	exact := itoa(w/g) + ":" + itoa(h/g)
	if isSupportedRatio(exact) {
		return exact
	}
	target := float64(w) / float64(h)
	best := def
	bestDiff := math.MaxFloat64
	for _, r := range supportedRatios {
		parts := strings.Split(r, ":")
		var rw, rh int
		_, _ = parseInt(parts[0], &rw)
		_, _ = parseInt(parts[1], &rh)
		diff := math.Abs(target - float64(rw)/float64(rh))
		if diff < bestDiff {
			bestDiff = diff
			best = r
		}
	}
	return best
}

func parseInt(s string, out *int) (int, error) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errInvalid
		}
		n = n*10 + int(c-'0')
	}
	*out = n
	return n, nil
}

var errInvalid = errStr("invalid int")

type errStr string

func (e errStr) Error() string { return string(e) }

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// mapQuality converts OpenAI quality to gptimage2 low|medium|high.
// Site UI currently only exposes 低/中, but frontend model config + API still accept high.
// OpenAI: standard|hd  (also accept low|medium|high|auto)
func mapQuality(q, def string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "":
		return def
	case "standard", "medium", "med", "mid", "中":
		return "medium"
	case "hd", "high", "hi", "高":
		return "high"
	case "low", "draft", "低":
		return "low"
	case "auto":
		return def
	default:
		return strings.ToLower(q)
	}
}

// mapResolution accepts 1K/2K/4K or aliases.
// Note: free tier credits (5) only cover 1K medium x1 for gpt-image-2.
func mapResolution(r, def string) string {
	switch strings.ToUpper(strings.TrimSpace(r)) {
	case "":
		return def
	case "1K", "1", "1024":
		return "1K"
	case "2K", "2", "2048":
		return "2K"
	case "4K", "4", "4096":
		return "4K"
	default:
		return def
	}
}

// normalizeModel strips provider prefix if present.
func normalizeModel(model, def string) string {
	m := strings.TrimSpace(model)
	if m == "" || m == "dall-e-2" || m == "dall-e-3" || m == "gpt-image-1" {
		return def
	}
	if i := strings.LastIndex(m, "/"); i >= 0 {
		return m[i+1:]
	}
	return m
}
