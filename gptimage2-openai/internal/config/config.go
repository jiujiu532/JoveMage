package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for the OpenAI-compatible proxy.
type Config struct {
	// Listen address, e.g. ":8787"
	Addr string
	// Optional API key required by clients (Authorization: Bearer <key>).
	// Empty means no auth on the proxy side.
	APIKey string

	// Upstream base URL of gptimage2.im
	BaseURL string

	// Account credentials for gptimage2.im (email login).
	Email    string
	Password string

	// Optional pre-set session cookie value for __Secure-better-auth.session_token.
	// If set, email/password login is skipped until cookie expires.
	SessionToken string

	// Default generation options
	DefaultModel      string
	DefaultProvider   string
	DefaultSize       string
	DefaultResolution string
	DefaultQuality    string

	// Polling
	PollInterval time.Duration
	PollTimeout  time.Duration

	// HTTP client timeout for single request
	HTTPTimeout time.Duration
}

func FromEnv() Config {
	cfg := Config{
		Addr:              env("GPTIMAGE2_ADDR", ":8787"),
		APIKey:            env("GPTIMAGE2_API_KEY", ""),
		BaseURL:           strings.TrimRight(env("GPTIMAGE2_BASE_URL", "https://gptimage2.im"), "/"),
		Email:             env("GPTIMAGE2_EMAIL", ""),
		Password:          env("GPTIMAGE2_PASSWORD", ""),
		SessionToken:      env("GPTIMAGE2_SESSION_TOKEN", ""),
		DefaultModel:      env("GPTIMAGE2_MODEL", "gpt-image-2"),
		DefaultProvider:   env("GPTIMAGE2_PROVIDER", "evolink"),
		DefaultSize:       env("GPTIMAGE2_SIZE", "1:1"),
		DefaultResolution: env("GPTIMAGE2_RESOLUTION", "1K"),
		DefaultQuality:    env("GPTIMAGE2_QUALITY", "medium"),
		PollInterval:      durationEnv("GPTIMAGE2_POLL_INTERVAL", 5*time.Second),
		PollTimeout:       durationEnv("GPTIMAGE2_POLL_TIMEOUT", 5*time.Minute),
		HTTPTimeout:       durationEnv("GPTIMAGE2_HTTP_TIMEOUT", 60*time.Second),
	}
	return cfg
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func durationEnv(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	// allow plain seconds
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	return def
}
