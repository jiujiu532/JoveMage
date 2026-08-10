package server

import (
	"math"
	"strings"
)

// plus 站合法 size：auto | 1024x1024 | 1024x1536 | 1536x1024
var plusSizes = map[string]string{
	"auto":       "auto",
	"1024x1024":  "1024x1024",
	"1024x1536":  "1024x1536",
	"1536x1024":  "1536x1024",
	"1:1":        "1024x1024",
	"square":     "1024x1024",
	"2:3":        "1024x1536",
	"portrait":   "1024x1536",
	"3:2":        "1536x1024",
	"landscape":  "1536x1024",
	"9:16":       "1024x1536",
	"16:9":       "1536x1024",
	"1024x1792":  "1024x1536",
	"1792x1024":  "1536x1024",
	"256x256":    "1024x1024",
	"512x512":    "1024x1024",
	"2048x2048":  "1024x1024",
}

// mapSize converts OpenAI / free-form size into plus-accepted pixel size.
func mapSize(size, def string) string {
	s := strings.TrimSpace(size)
	if s == "" {
		return def
	}
	low := strings.ToLower(s)
	if v, ok := plusSizes[low]; ok {
		return v
	}
	// already exact
	if _, ok := plusSizes[s]; ok {
		return s
	}
	// generic WxH → nearest of three fixed sizes
	parts := strings.Split(low, "x")
	if len(parts) == 2 {
		var w, h int
		if _, err := parseInt(parts[0], &w); err == nil {
			if _, err := parseInt(parts[1], &h); err == nil && w > 0 && h > 0 {
				return nearestPlusSize(w, h)
			}
		}
	}
	// ratio w:h
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		if len(parts) == 2 {
			var w, h int
			if _, err := parseInt(strings.TrimSpace(parts[0]), &w); err == nil {
				if _, err := parseInt(strings.TrimSpace(parts[1]), &h); err == nil && w > 0 && h > 0 {
					return nearestPlusSize(w, h)
				}
			}
		}
	}
	return def
}

func nearestPlusSize(w, h int) string {
	target := float64(w) / float64(h)
	candidates := []struct {
		token string
		ratio float64
	}{
		{"1024x1024", 1.0},
		{"1024x1536", 1024.0 / 1536.0},
		{"1536x1024", 1536.0 / 1024.0},
	}
	best := "1024x1024"
	bestDiff := math.MaxFloat64
	for _, c := range candidates {
		diff := math.Abs(target - c.ratio)
		if diff < bestDiff {
			bestDiff = diff
			best = c.token
		}
	}
	return best
}

// mapQuality converts OpenAI quality to plus low|medium|high.
// OpenAI: standard|hd ; also accept low|medium|high|fast
func mapQuality(q, def string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "":
		return def
	case "standard", "medium", "med", "mid", "中", "normal":
		return "medium"
	case "hd", "high", "hi", "高":
		return "high"
	case "low", "draft", "fast", "低":
		return "low"
	case "auto":
		return def
	default:
		return strings.ToLower(q)
	}
}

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

// mapToolSlug picks plus toolSlug; default text-to-image / ai-image-editor for edit.
func mapToolSlug(slug, def string, isEdit bool) string {
	s := strings.TrimSpace(slug)
	if s != "" {
		return s
	}
	if isEdit {
		return "ai-image-editor"
	}
	if def != "" {
		return def
	}
	return "text-to-image"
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
