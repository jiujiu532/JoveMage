package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const (
	SourceDirect = "direct"

	EgressModeDirect      = "direct"
	EgressModeSingleProxy = "single_proxy"
)

var (
	// ErrProxyRequired 表示出口策略显式要求走代理，但当前没有解析出有效代理地址。
	ErrProxyRequired = errors.New("outbound proxy is required")
	// ErrProxyUnavailable 表示出口代理配置缺失、不可用或语法非法，严禁静默退回直连。
	ErrProxyUnavailable = errors.New("outbound proxy is unavailable")
	// ErrProxyBusy 表示代理节点组全部达到并发上限，当前出口繁忙。
	ErrProxyBusy = errors.New("outbound proxy pool is busy")
)

// EgressError 描述出口代理校验失败的脱敏可诊断错误。
type EgressError struct {
	Source string
	Busy   bool
	Reason string
}

func (e *EgressError) Error() string {
	if e == nil {
		return ""
	}
	source := strings.TrimSpace(e.Source)
	if source == "" {
		source = SourceDirect
	}
	reason := MaskProxyCredentials(strings.TrimSpace(e.Reason))
	if e.Busy {
		if reason == "" {
			reason = "all proxy nodes are busy"
		}
		return fmt.Sprintf("proxy egress busy (source=%s): %s", source, reason)
	}
	if reason == "" {
		reason = "no usable proxy egress"
	}
	return fmt.Sprintf("proxy egress unavailable (source=%s): %s", source, reason)
}

func (e *EgressError) Is(target error) bool {
	if e == nil {
		return false
	}
	if e.Busy {
		return target == ErrProxyBusy || target == ErrProxyUnavailable
	}
	return target == ErrProxyUnavailable || target == ErrProxyRequired
}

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
	if strings.TrimSpace(p.ProxyURL) != "" || p.Busy {
		return false
	}
	if p.RequiresProxy() {
		return true
	}
	if !p.Terminal {
		return false
	}
	source := strings.ToLower(strings.TrimSpace(p.ProxySource))
	if source == "" || source == SourceDirect || strings.HasSuffix(source, "_direct") {
		return false
	}
	return strings.HasSuffix(source, "_group") || strings.HasSuffix(source, "_profile")
}

// IsExplicitDirect 报告当前出口是否由账号、分组或调用方显式指定为 direct 直连。
func (p RuntimeProfile) IsExplicitDirect() bool {
	source := strings.ToLower(strings.TrimSpace(p.ProxySource))
	return strings.HasSuffix(source, "_direct")
}

// RequiresProxy 报告当前解析出的出口策略是否要求必须通过代理出站（严禁静默直连）。
// 命中场景包括：已解析出非空 ProxyURL、节点池 Busy、Terminal 引用未解析出节点、
// 或全局开启了 single_proxy 模式且未显式指定 direct。
func (p RuntimeProfile) RequiresProxy() bool {
	if p.IsExplicitDirect() {
		return false
	}
	if strings.TrimSpace(p.ProxyURL) != "" {
		return true
	}
	if p.Busy {
		return true
	}
	source := strings.ToLower(strings.TrimSpace(p.ProxySource))
	if p.Terminal && source != "" && source != SourceDirect {
		return true
	}
	if p.RuntimeEnabled && strings.EqualFold(strings.TrimSpace(p.EgressMode), EgressModeSingleProxy) {
		return true
	}
	return false
}

// ValidateEgress 校验出口配置是否允许发起出站请求。
// 当策略要求走代理但节点全忙、引用失效、全局 single_proxy 缺代理地址或 URL 语法非法时，
// 明确返回 *EgressError（匹配 ErrProxyBusy / ErrProxyUnavailable / ErrProxyRequired），绝不放行直连。
func (p RuntimeProfile) ValidateEgress() error {
	if p.Busy {
		return &EgressError{
			Source: p.ProxySource,
			Busy:   true,
			Reason: "all selectable proxy nodes are at concurrency limit",
		}
	}
	if !p.RequiresProxy() {
		return nil
	}
	rawURL := strings.TrimSpace(p.ProxyURL)
	if rawURL == "" {
		return &EgressError{
			Source: p.ProxySource,
			Reason: "egress policy requires proxy but no active proxy URL is available",
		}
	}
	normalized := NormalizeProxyURL(rawURL)
	parsed, err := url.Parse(normalized)
	if err != nil || parsed == nil || strings.TrimSpace(parsed.Host) == "" {
		return &EgressError{
			Source: p.ProxySource,
			Reason: "resolved proxy URL is malformed",
		}
	}
	switch strings.ToLower(strings.TrimSpace(parsed.Scheme)) {
	case "http", "https", "socks5", "socks5h":
		return nil
	default:
		return &EgressError{
			Source: p.ProxySource,
			Reason: fmt.Sprintf("unsupported proxy scheme %q", parsed.Scheme),
		}
	}
}

// TransportProxy 返回可直接绑定到 transport.Request 的规范化代理地址与 RequireProxy 标志。
func (p RuntimeProfile) TransportProxy() (proxyURL string, requireProxy bool, err error) {
	if err := p.ValidateEgress(); err != nil {
		return "", true, err
	}
	reqProxy := p.RequiresProxy()
	if !reqProxy {
		return "", false, nil
	}
	return NormalizeProxyURL(p.ProxyURL), true, nil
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
