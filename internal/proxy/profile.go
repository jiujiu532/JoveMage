package proxy

import (
	"encoding/json"
	"strings"
)

const (
	SourceDirect = "direct"

	EgressModeDirect      = "direct"
	EgressModeSingleProxy = "single_proxy"
)

// RuntimeProfile 是解析后的不可变出口描述。内部可持有完整 proxy_url；
// JSON / Public 投影必须走脱敏路径，禁止回传密码或完整敏感 URL。
type RuntimeProfile struct {
	ProxyURL                string
	ProxySource             string
	EgressKey               string
	EgressLabel             string
	ProxyGroupID            string
	ProxyGroupName          string
	ProxyNodeID             string
	ProxyNodeName           string
	ImageConcurrencyLimit   int
	ImageEgressReserved     bool
	ImageEgressWaitMS       int
	Resource                bool
	RuntimeEnabled          bool
	EgressMode              string
	SkipSSLVerify           bool
	ResetSessionStatusCodes []int
	Clearance               ClearanceSettings
	Terminal                bool
	Busy                    bool
}

type PublicProfile struct {
	ProxySource           string `json:"proxy_source"`
	EgressKey             string `json:"egress_key"`
	EgressLabel           string `json:"egress_label"`
	ProxyGroupID          string `json:"proxy_group_id,omitempty"`
	ProxyGroupName        string `json:"proxy_group_name,omitempty"`
	ProxyNodeID           string `json:"proxy_node_id,omitempty"`
	ProxyNodeName         string `json:"proxy_node_name,omitempty"`
	ImageConcurrencyLimit int    `json:"image_concurrency_limit"`
	ImageEgressReserved   bool   `json:"image_egress_reserved"`
	ImageEgressWaitMS     int    `json:"image_egress_wait_ms"`
	Resource              bool   `json:"resource"`
	RuntimeEnabled        bool   `json:"runtime_enabled"`
	EgressMode            string `json:"egress_mode"`
	SkipSSLVerify         bool   `json:"skip_ssl_verify"`
	HasProxy              bool   `json:"has_proxy"`
	MaskedURL             string `json:"masked_url"`
	ClearanceEnabled      bool   `json:"clearance_enabled"`
	ClearanceMode         string `json:"clearance_mode"`
	HasCFCookies          bool   `json:"has_cf_cookies"`
	HasCFClearance        bool   `json:"has_cf_clearance"`
}

func (p RuntimeProfile) Clone() RuntimeProfile {
	out := p
	if p.ResetSessionStatusCodes != nil {
		out.ResetSessionStatusCodes = append([]int(nil), p.ResetSessionStatusCodes...)
	}
	return out
}

func (p RuntimeProfile) ClearanceEnabled() bool {
	mode := p.Clearance.Mode
	return p.RuntimeEnabled && p.Clearance.Enabled && (mode == ClearanceModeManual || mode == ClearanceModeFlareSolverr)
}

func (p RuntimeProfile) UnresolvedTerminal() bool {
	if !p.Terminal || strings.TrimSpace(p.ProxyURL) != "" || p.Busy {
		return false
	}
	source := strings.ToLower(strings.TrimSpace(p.ProxySource))
	if source == "" || source == SourceDirect || strings.HasSuffix(source, "_direct") {
		return false
	}
	return strings.HasSuffix(source, "_group") || strings.HasSuffix(source, "_profile")
}

func (p RuntimeProfile) Public() PublicProfile {
	source := strings.TrimSpace(p.ProxySource)
	if source == "" {
		source = SourceDirect
	}
	egressMode := strings.TrimSpace(p.EgressMode)
	if egressMode == "" {
		egressMode = EgressModeDirect
	}
	label := strings.TrimSpace(p.EgressLabel)
	if label == "" {
		label = source
	}
	return PublicProfile{
		ProxySource:           source,
		EgressKey:             maskEgressKey(p.EgressKey),
		EgressLabel:           label,
		ProxyGroupID:          p.ProxyGroupID,
		ProxyGroupName:        p.ProxyGroupName,
		ProxyNodeID:           p.ProxyNodeID,
		ProxyNodeName:         p.ProxyNodeName,
		ImageConcurrencyLimit: max(0, p.ImageConcurrencyLimit),
		ImageEgressReserved:   p.ImageEgressReserved,
		ImageEgressWaitMS:     max(0, p.ImageEgressWaitMS),
		Resource:              p.Resource,
		RuntimeEnabled:        p.RuntimeEnabled,
		EgressMode:            egressMode,
		SkipSSLVerify:         p.SkipSSLVerify,
		HasProxy:              strings.TrimSpace(p.ProxyURL) != "",
		MaskedURL:             MaskProxyURL(p.ProxyURL),
		ClearanceEnabled:      p.ClearanceEnabled(),
		ClearanceMode:         p.Clearance.normalizedMode(),
		HasCFCookies:          strings.TrimSpace(p.Clearance.CFCookies) != "",
		HasCFClearance:        strings.TrimSpace(p.Clearance.CFClearance) != "",
	}
}

func (p RuntimeProfile) MarshalJSON() ([]byte, error) {
	return json.Marshal(p.Public())
}

// PublicRuntimeStatus 对齐 Python proxy_service.get_runtime_status() 的只读投影。
// 只输出解析后的非敏感字段；proxy userinfo / cookie / clearance / flaresolverr url 一律不回传。
type PublicRuntimeStatus struct {
	Enabled               bool     `json:"enabled"`
	EgressMode            string   `json:"egress_mode"`
	ProxySource           string   `json:"proxy_source"`
	EgressKey             string   `json:"egress_key"`
	EgressLabel           string   `json:"egress_label"`
	ImageConcurrencyLimit int      `json:"image_concurrency_limit"`
	HasProxy              bool     `json:"has_proxy"`
	SkipSSLVerify         bool     `json:"skip_ssl_verify"`
	ClearanceEnabled      bool     `json:"clearance_enabled"`
	ClearanceMode         string   `json:"clearance_mode"`
	HasClearanceBundle    bool     `json:"has_clearance_bundle"`
	CachedClearanceHosts  []string `json:"cached_clearance_hosts"`
}

// publicRuntimeStatus 把解析后的 RuntimeProfile 投影为运行状态。
// egress_key 经 maskEgressKey 脱敏，避免回传 proxy URL userinfo；clearance 只输出布尔事实。
func publicRuntimeStatus(profile RuntimeProfile) PublicRuntimeStatus {
	source := strings.TrimSpace(profile.ProxySource)
	if source == "" {
		source = SourceDirect
	}
	egressMode := strings.TrimSpace(profile.EgressMode)
	if egressMode == "" {
		egressMode = EgressModeDirect
	}
	label := strings.TrimSpace(profile.EgressLabel)
	if label == "" {
		label = source
	}
	return PublicRuntimeStatus{
		Enabled:               profile.RuntimeEnabled,
		EgressMode:            egressMode,
		ProxySource:           source,
		EgressKey:             maskEgressKey(profile.EgressKey),
		EgressLabel:           label,
		ImageConcurrencyLimit: max(0, profile.ImageConcurrencyLimit),
		HasProxy:              strings.TrimSpace(profile.ProxyURL) != "",
		SkipSSLVerify:         profile.SkipSSLVerify,
		ClearanceEnabled:      profile.ClearanceEnabled(),
		ClearanceMode:         profile.Clearance.normalizedMode(),
		HasClearanceBundle:    false,
		CachedClearanceHosts:  []string{},
	}
}

func directProfile(source string, runtime RuntimeSettings, resource bool, terminal bool) RuntimeProfile {
	if strings.TrimSpace(source) == "" {
		source = SourceDirect
	}
	return RuntimeProfile{
		ProxySource:             source,
		EgressKey:               SourceDirect,
		EgressLabel:             source,
		Resource:                resource,
		RuntimeEnabled:          runtime.Enabled,
		EgressMode:              runtime.normalizedEgressMode(),
		SkipSSLVerify:           runtime.SkipSSLVerify,
		ResetSessionStatusCodes: append([]int(nil), runtime.ResetSessionStatusCodes...),
		Clearance:               runtime.Clearance.Clone(),
		Terminal:                terminal,
	}
}
