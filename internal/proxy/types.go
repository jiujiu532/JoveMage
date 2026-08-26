package proxy

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	StrategyRandom     = "request_random"
	StrategyRoundRobin = "round_robin"
	StrategyTimeWindow = "time_window"

	DefaultNodeImageConcurrency = 30
	MaxNodeImageConcurrency     = 10000
	MaxRotationMinutes          = 1440
)

type Group struct {
	ID                      string
	Name                    string
	Enabled                 *bool
	Disabled                bool
	Strategy                string
	RotationIntervalMinutes float64
	Notes                   string
	Nodes                   []Node
}

func (g Group) IsEnabled() bool {
	return flagEnabled(g.Enabled, g.Disabled)
}

type Node struct {
	ID                    string
	Name                  string
	URL                   string
	Enabled               *bool
	Disabled              bool
	ImageConcurrencyLimit int
	ImageConcurrencySet   bool
	Notes                 string
	LastLatencyMS         int
	FailCount             int
	LastError             string
	LastCheckedAt         time.Time
	LastErrorAt           time.Time
	CooldownUntil         time.Time
}

func (n Node) IsEnabled() bool {
	return flagEnabled(n.Enabled, n.Disabled)
}

type NamedProfile struct {
	ID    string
	Name  string
	Proxy string
	// NoProxy 与 Python ProxyProfileRequest.no_proxy 对齐：该 profile 直连跳过代理的
	// 域名列表，仅作配置保留与编辑回显，不参与本进程解析。
	NoProxy  string
	Enabled  *bool
	Disabled bool
	Notes    string
}

func (p NamedProfile) IsEnabled() bool {
	return flagEnabled(p.Enabled, p.Disabled)
}

type AccountGroup struct {
	ID           string
	Enabled      *bool
	Disabled     bool
	Proxy        string
	ProxyGroupID string
}

func (g AccountGroup) IsEnabled() bool {
	return flagEnabled(g.Enabled, g.Disabled)
}

func BoolPtr(v bool) *bool {
	return &v
}

func flagEnabled(enabled *bool, disabled bool) bool {
	if disabled {
		return false
	}
	if enabled != nil {
		return *enabled
	}
	return true
}

func resolvedEnable(enabled *bool, disabled bool) (on bool, flag *bool, off bool) {
	on = flagEnabled(enabled, disabled)
	return on, BoolPtr(on), !on
}

type RuntimeSettings struct {
	Enabled                 bool
	EgressMode              string
	ProxyURL                string
	ResourceProxyURL        string
	SkipSSLVerify           bool
	ResetSessionStatusCodes []int
	Clearance               ClearanceSettings
}

type AccountRef struct {
	Proxy   string
	GroupID string
}

type Isolation struct {
	Channel  string
	Resource string
}

func (g Group) Clone() Group {
	out := g
	if g.Nodes != nil {
		out.Nodes = make([]Node, len(g.Nodes))
		copy(out.Nodes, g.Nodes)
	}
	return out
}

func (p NamedProfile) Clone() NamedProfile { return p }

func (r RuntimeSettings) Clone() RuntimeSettings {
	out := r
	if r.ResetSessionStatusCodes != nil {
		out.ResetSessionStatusCodes = append([]int(nil), r.ResetSessionStatusCodes...)
	}
	out.Clearance = r.Clearance.Clone()
	return out
}

type PublicRuntimeSettings struct {
	Enabled                 bool                    `json:"enabled"`
	EgressMode              string                  `json:"egress_mode"`
	HasProxy                bool                    `json:"has_proxy"`
	MaskedProxyURL          string                  `json:"masked_proxy_url"`
	HasResourceProxy        bool                    `json:"has_resource_proxy"`
	MaskedResourceProxyURL  string                  `json:"masked_resource_proxy_url"`
	SkipSSLVerify           bool                    `json:"skip_ssl_verify"`
	ResetSessionStatusCodes []int                   `json:"reset_session_status_codes"`
	Clearance               PublicClearanceSettings `json:"clearance"`
}

func (r RuntimeSettings) Public() PublicRuntimeSettings {
	codes := append([]int(nil), r.ResetSessionStatusCodes...)
	if len(codes) == 0 {
		codes = []int{403}
	}
	return PublicRuntimeSettings{
		Enabled:                 r.Enabled,
		EgressMode:              r.normalizedEgressMode(),
		HasProxy:                strings.TrimSpace(r.ProxyURL) != "",
		MaskedProxyURL:          MaskProxyURL(r.ProxyURL),
		HasResourceProxy:        strings.TrimSpace(r.ResourceProxyURL) != "",
		MaskedResourceProxyURL:  MaskProxyURL(r.ResourceProxyURL),
		SkipSSLVerify:           r.SkipSSLVerify,
		ResetSessionStatusCodes: codes,
		Clearance:               r.Clearance.Public(),
	}
}

func (r RuntimeSettings) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.Public())
}

func (r RuntimeSettings) normalizedEgressMode() string {
	mode := strings.ToLower(strings.TrimSpace(r.EgressMode))
	if mode == EgressModeSingleProxy {
		return EgressModeSingleProxy
	}
	return EgressModeDirect
}

func normalizeStrategy(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case StrategyRoundRobin:
		return StrategyRoundRobin
	case StrategyTimeWindow:
		return StrategyTimeWindow
	default:
		return StrategyRandom
	}
}

func clampRotationMinutes(value float64) float64 {
	if value < 0 || value != value {
		return 0
	}
	if value > MaxRotationMinutes {
		return MaxRotationMinutes
	}
	return value
}

func clampConcurrencyValue(value int) int {
	if value < 0 {
		return 0
	}
	if value > MaxNodeImageConcurrency {
		return MaxNodeImageConcurrency
	}
	return value
}

func resolveImageConcurrency(limit int, set bool) (int, bool) {
	if !set && limit == 0 {
		return DefaultNodeImageConcurrency, false
	}
	return clampConcurrencyValue(limit), true
}

func nodeID(node Node, index int) string {
	if id := slugID(node.ID); id != "" {
		return id
	}
	if id := slugID(node.Name); id != "" {
		return id
	}
	return "node-" + itoa(index+1)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func isolationNorm(iso Isolation) Isolation {
	return Isolation{
		Channel:  strings.ToLower(strings.TrimSpace(iso.Channel)),
		Resource: strings.ToLower(strings.TrimSpace(iso.Resource)),
	}
}
