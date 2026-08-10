package server

import (
	"strings"
)

// mapSize converts OpenAI size / ratio into gptimage2 size (aspect ratio).
func mapSize(size string, defaultSize string) string {
	s := strings.TrimSpace(size)
	if s == "" {
		return defaultSize
	}
	// already ratio
	if strings.Contains(s, ":") {
		return s
	}
	// OpenAI pixel sizes → nearest ratio
	switch s {
	case "256x256", "512x512", "1024x1024":
		return "1:1"
	case "1792x1024", "1536x1024":
		return "16:9"
	case "1024x1792", "1024x1536":
		return "9:16"
	case "1024x768":
		return "4:3"
	case "768x1024":
		return "3:4"
	default:
		// try parse WxH
		parts := strings.Split(strings.ToLower(s), "x")
		if len(parts) == 2 {
			return ratioFromPixels(parts[0], parts[1], defaultSize)
		}
		return s
	}
}

func ratioFromPixels(ws, hs, def string) string {
	var w, h int
	if _, err := parseInt(ws, &w); err != nil || w <= 0 {
		return def
	}
	if _, err := parseInt(hs, &h); err != nil || h <= 0 {
		return def
	}
	g := gcd(w, h)
	return itoa(w/g) + ":" + itoa(h/g)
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
		// if size was like "1024x1024" passed wrongly, ignore
		return def
	}
}

// normalizeModel strips provider prefix if present.
func normalizeModel(model, def string) string {
	m := strings.TrimSpace(model)
	if m == "" || m == "dall-e-2" || m == "dall-e-3" || m == "gpt-image-1" {
		// map common OpenAI model names to site default
		return def
	}
	// allow "evolink/gpt-image-2"
	if i := strings.LastIndex(m, "/"); i >= 0 {
		return m[i+1:]
	}
	return m
}
