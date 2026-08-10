package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for the kie.ai OpenAI-compatible proxy.
type Config struct {
	Addr   string
	APIKey string // client-facing auth; empty = no check

	// Upstream
	BaseURL   string // https://api.kie.ai
	UploadURL string // https://kieai.redpandaai.co

	// Multi-key pool: comma / semicolon / whitespace separated
	APIKeys []string

	// Defaults
	DefaultModel      string
	DefaultSize       string // aspect ratio, e.g. 1:1
	DefaultResolution string // 1K|2K|4K
	DefaultOutputFmt  string // png|jpg

	// Polling
	PollInterval time.Duration
	PollTimeout  time.Duration
	HTTPTimeout  time.Duration

	// Minimum remaining credits required to pick a key (0 = any > 0)
	MinCredits int
}

func FromEnv() Config {
	keys := parseKeys(firstNonEmpty(
		os.Getenv("KIE_API_KEYS"),
		os.Getenv("KIE_API_KEY"),
	))
	return Config{
		Addr:              env("KIE_ADDR", ":8788"),
		APIKey:            env("KIE_PROXY_API_KEY", env("KIE_OPENAI_API_KEY", "")),
		BaseURL:           strings.TrimRight(env("KIE_BASE_URL", "https://api.kie.ai"), "/"),
		UploadURL:         strings.TrimRight(env("KIE_UPLOAD_URL", "https://kieai.redpandaai.co"), "/"),
		APIKeys:           keys,
		DefaultModel:      env("KIE_MODEL", "gpt-image-2"),
		DefaultSize:       env("KIE_SIZE", "1:1"),
		DefaultResolution: env("KIE_RESOLUTION", "1K"),
		DefaultOutputFmt:  env("KIE_OUTPUT_FORMAT", "png"),
		PollInterval:      durationEnv("KIE_POLL_INTERVAL", 3*time.Second),
		PollTimeout:       durationEnv("KIE_POLL_TIMEOUT", 10*time.Minute),
		HTTPTimeout:       durationEnv("KIE_HTTP_TIMEOUT", 90*time.Second),
		MinCredits:        intEnv("KIE_MIN_CREDITS", 1),
	}
}

func parseKeys(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	// support comma / semicolon / whitespace / newline
	replacer := strings.NewReplacer(";", ",", "\n", ",", "\r", ",", "\t", ",", " ", ",")
	parts := strings.Split(replacer.Replace(raw), ",")
	out := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func durationEnv(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	return def
}

func intEnv(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}
