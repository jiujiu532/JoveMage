package proxy

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const (
	ClearanceModeNone         = "none"
	ClearanceModeManual       = "manual"
	ClearanceModeFlareSolverr = "flaresolverr"
)

// ClearanceClient 是 FlareSolverr / 手动清障的端口。Slice 2 不实现真实网络调用。
type ClearanceClient interface {
	Get(ctx context.Context, req ClearanceRequest) (ClearanceBundle, error)
}

type ClearanceRequest struct {
	TargetURL string
	ProxyURL  string
	Timeout   time.Duration
}

type ClearanceBundle struct {
	TargetHost string
	ProxyURL   string
	Cookies    map[string]string
	UserAgent  string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

type ClearanceSettings struct {
	Enabled         bool
	Mode            string
	CFCookies       string
	CFClearance     string
	UserAgent       string
	FlareSolverrURL string
	RefreshInterval int
	TimeoutSec      int
}

func (c ClearanceSettings) Clone() ClearanceSettings {
	return c
}

type PublicClearanceSettings struct {
	Enabled            bool   `json:"enabled"`
	Mode               string `json:"mode"`
	HasCFCookies       bool   `json:"has_cf_cookies"`
	HasCFClearance     bool   `json:"has_cf_clearance"`
	HasUserAgent       bool   `json:"has_user_agent"`
	HasFlareSolverrURL bool   `json:"has_flaresolverr_url"`
	RefreshInterval    int    `json:"refresh_interval"`
	TimeoutSec         int    `json:"timeout_sec"`
}

func (c ClearanceSettings) Public() PublicClearanceSettings {
	return PublicClearanceSettings{
		Enabled:            c.Enabled,
		Mode:               c.normalizedMode(),
		HasCFCookies:       strings.TrimSpace(c.CFCookies) != "",
		HasCFClearance:     strings.TrimSpace(c.CFClearance) != "",
		HasUserAgent:       strings.TrimSpace(c.UserAgent) != "",
		HasFlareSolverrURL: strings.TrimSpace(c.FlareSolverrURL) != "",
		RefreshInterval:    c.RefreshInterval,
		TimeoutSec:         c.TimeoutSec,
	}
}

func (c ClearanceSettings) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.Public())
}

func (c ClearanceSettings) normalizedMode() string {
	mode := strings.ToLower(strings.TrimSpace(c.Mode))
	switch mode {
	case ClearanceModeManual, ClearanceModeFlareSolverr:
		return mode
	default:
		return ClearanceModeNone
	}
}

func normalizeClearance(in ClearanceSettings) ClearanceSettings {
	out := in
	out.Mode = out.normalizedMode()
	out.CFCookies = strings.TrimSpace(out.CFCookies)
	out.CFClearance = strings.TrimSpace(out.CFClearance)
	out.UserAgent = strings.TrimSpace(out.UserAgent)
	out.FlareSolverrURL = strings.TrimSpace(out.FlareSolverrURL)
	if out.TimeoutSec < 1 {
		out.TimeoutSec = 60
	}
	if out.RefreshInterval < 0 {
		out.RefreshInterval = 0
	}
	return out
}
