package server

import (
	"strings"
)

// mapSize converts OpenAI size / ratio into aspect ratio for kie.
func mapSize(size string, defaultSize string) string {
	s := strings.TrimSpace(size)
	if s == "" {
		return defaultSize
	}
	if strings.Contains(s, ":") {
		return s
	}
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

// mapResolution accepts 1K/2K/4K or aliases.
// quality can also hint: hd → prefer higher default only when resolution empty (handled by caller).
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

// estimateCredits is a soft cost for pool selection (not billing truth).
// GPT Image 2 site: 1K=6, 2K=10, 4K=16 — use as baseline; other models similar order.
func estimateCredits(resolution string, n int) int {
	if n < 1 {
		n = 1
	}
	base := 6
	switch strings.ToUpper(resolution) {
	case "2K":
		base = 10
	case "4K":
		base = 16
	}
	return base * n
}
