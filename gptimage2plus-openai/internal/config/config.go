package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for the OpenAI-compatible proxy (gptimage2.plus).
type Config struct {
	// Listen address, e.g. ":8788"
	Addr string
	// Optional API key required by clients (Authorization: Bearer <key>).
	// Empty means no auth on the proxy side.
	APIKey string

	// Upstream base URL of gptimage2.plus
	BaseURL string

	// Account credentials (NextAuth credentials provider).
	Email    string
	Password string

	// Optional pre-set NextAuth session cookie value.
	// Cookie name is usually __Secure-next-auth.session-token.
	// If set, email/password login is skipped until cookie expires.
	SessionToken string
	// Optional override for session cookie name.
	SessionCookie string

	// Default generation options
	DefaultModel    string
	DefaultSize     string // 1024x1024 | 1024x1536 | 1536x1024 | auto
	DefaultQuality  string // low | medium | high
	DefaultToolSlug string // text-to-image etc.

	// Polling
	PollInterval time.Duration
	PollTimeout  time.Duration

	// HTTP client timeout for single request
	HTTPTimeout time.Duration
}

func FromEnv() Config {
	return Config{
		Addr:            env("GPTIMAGE2PLUS_ADDR", ":8788"),
		APIKey:          env("GPTIMAGE2PLUS_API_KEY", ""),
		BaseURL:         strings.TrimRight(env("GPTIMAGE2PLUS_BASE_URL", "https://gptimage2.plus"), "/"),
		Email:           env("GPTIMAGE2PLUS_EMAIL", ""),
		Password:        env("GPTIMAGE2PLUS_PASSWORD", ""),
		SessionToken:    env("GPTIMAGE2PLUS_SESSION_TOKEN", ""),
		SessionCookie:   env("GPTIMAGE2PLUS_SESSION_COOKIE", "__Secure-next-auth.session-token"),
		DefaultModel:    env("GPTIMAGE2PLUS_MODEL", "gpt-image-2"),
		DefaultSize:     env("GPTIMAGE2PLUS_SIZE", "1024x1024"),
		DefaultQuality:  env("GPTIMAGE2PLUS_QUALITY", "medium"),
		DefaultToolSlug: env("GPTIMAGE2PLUS_TOOL_SLUG", "text-to-image"),
		PollInterval:    durationEnv("GPTIMAGE2PLUS_POLL_INTERVAL", 2*time.Second),
		PollTimeout:     durationEnv("GPTIMAGE2PLUS_POLL_TIMEOUT", 5*time.Minute),
		HTTPTimeout:     durationEnv("GPTIMAGE2PLUS_HTTP_TIMEOUT", 90*time.Second),
	}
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
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	return def
}
