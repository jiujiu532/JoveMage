package proxy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/transport"
)

const DefaultProbeTimeout = 10 * time.Second

// ProbeRequest 描述一次代理出口连通性探测输入。
type ProbeRequest struct {
	ProxyURL  string
	TargetURL string
	Timeout   time.Duration
}

// ProbeResult 描述代理连通性探测的只读脱敏结果（绝不含代理 userinfo 明文）。
type ProbeResult struct {
	Reachable   bool      `json:"reachable"`
	Status      int       `json:"status,omitempty"`
	LatencyMS   int       `json:"latency_ms"`
	MaskedProxy string    `json:"masked_proxy"`
	Reason      string    `json:"reason,omitempty"`
	CheckedAt   time.Time `json:"checked_at"`
}

// Prober 使用纯 Go transport.Transport 与可控时钟检测代理出口连通性。
type Prober struct {
	Transport     transport.Transport
	Now           func() time.Time
	DefaultTarget string
	Timeout       time.Duration
	Health        *HealthTracker
}

// NewProber 创建代理连通性检测器。tr 为 nil 时每次探测使用临时纯 Go GoTransport；now 为 nil 时使用 time.Now。
func NewProber(tr transport.Transport, now func() time.Time) *Prober {
	return &Prober{
		Transport: tr,
		Now:       now,
		Timeout:   DefaultProbeTimeout,
	}
}

// ProbeProxy 通过指定代理访问探测目标 URL，返回可达性、耗时与脱敏诊断原因。
// 当 proxyURL 为空或代理不可用时立即返回不可达，严禁回退直连探测目标。
func ProbeProxy(ctx context.Context, tr transport.Transport, proxyURL, probeTargetURL string, timeout time.Duration) ProbeResult {
	p := &Prober{
		Transport: tr,
		Timeout:   timeout,
	}
	return p.Probe(ctx, ProbeRequest{
		ProxyURL:  proxyURL,
		TargetURL: probeTargetURL,
		Timeout:   timeout,
	})
}

func (p *Prober) clockNow() time.Time {
	if p != nil && p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// Probe 执行一次代理连通性探测，强制开启 RequireProxy 防止任何直连泄露。
func (p *Prober) Probe(ctx context.Context, req ProbeRequest) ProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	startedClock := p.clockNow()
	startedWall := time.Now()

	rawProxy := strings.TrimSpace(req.ProxyURL)
	masked := MaskProxyURL(rawProxy)
	if rawProxy == "" {
		return ProbeResult{
			Reachable:   false,
			MaskedProxy: "",
			Reason:      "proxy URL is required",
			CheckedAt:   startedClock,
		}
	}

	target := strings.TrimSpace(req.TargetURL)
	if target == "" && p != nil {
		target = strings.TrimSpace(p.DefaultTarget)
	}
	if target == "" {
		return ProbeResult{
			Reachable:   false,
			MaskedProxy: masked,
			Reason:      "probe target URL is required",
			CheckedAt:   startedClock,
		}
	}

	timeout := req.Timeout
	if timeout <= 0 && p != nil {
		timeout = p.Timeout
	}
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}

	normalizedProxy := NormalizeProxyURL(rawProxy)
	tr := transport.Transport(nil)
	if p != nil {
		tr = p.Transport
	}
	var owned *transport.GoTransport
	if tr == nil {
		owned = transport.NewGoTransport(transport.GoTransportOptions{
			DialTimeout: timeout,
		})
		tr = owned
		defer func() { _ = owned.Close() }()
	}

	resp, err := tr.Do(ctx, transport.Request{
		Method:          "GET",
		URL:             target,
		Proxy:           normalizedProxy,
		RequireProxy:    true,
		FollowRedirects: transport.BoolPtr(true),
		Timeout:         timeout,
	})

	finishedClock := p.clockNow()
	latencyMS := int(finishedClock.Sub(startedClock) / time.Millisecond)
	if latencyMS <= 0 {
		latencyMS = int(time.Since(startedWall) / time.Millisecond)
	}
	if latencyMS < 0 {
		latencyMS = 0
	}

	if err != nil {
		return ProbeResult{
			Reachable:   false,
			LatencyMS:   latencyMS,
			MaskedProxy: masked,
			Reason:      sanitizeProbeReason(err.Error(), rawProxy, normalizedProxy),
			CheckedAt:   finishedClock,
		}
	}

	if resp.Status < 200 || resp.Status >= 400 {
		return ProbeResult{
			Reachable:   false,
			Status:      resp.Status,
			LatencyMS:   latencyMS,
			MaskedProxy: masked,
			Reason:      fmt.Sprintf("probe target returned HTTP %d", resp.Status),
			CheckedAt:   finishedClock,
		}
	}

	return ProbeResult{
		Reachable:   true,
		Status:      resp.Status,
		LatencyMS:   latencyMS,
		MaskedProxy: masked,
		CheckedAt:   finishedClock,
	}
}

// ProbeNode 对注册表中的指定代理组节点执行连通性探测，并按结果联动更新 HealthTracker。
func (p *Prober) ProbeNode(ctx context.Context, reg *GroupRegistry, groupID, nodeID, probeTargetURL string, iso Isolation, timeout time.Duration) (ProbeResult, error) {
	if reg == nil {
		return ProbeResult{}, ErrGroupNotFound
	}
	group, ok := reg.Group(groupID)
	if !ok {
		return ProbeResult{}, ErrGroupNotFound
	}
	wantNode := slugID(nodeID)
	var targetNode *Node
	for i := range group.Nodes {
		if slugID(group.Nodes[i].ID) == wantNode {
			targetNode = &group.Nodes[i]
			break
		}
	}
	if targetNode == nil {
		return ProbeResult{}, fmt.Errorf("proxy node %q not found in group %q", wantNode, group.ID)
	}

	res := p.Probe(ctx, ProbeRequest{
		ProxyURL:  targetNode.URL,
		TargetURL: probeTargetURL,
		Timeout:   timeout,
	})
	if p != nil && p.Health != nil {
		if res.Reachable {
			p.Health.RecordSuccess(group.ID, targetNode.ID, iso, res.LatencyMS)
		} else {
			p.Health.RecordFailure(group.ID, targetNode.ID, iso, res.LatencyMS, res.Reason)
		}
	}
	return res, nil
}

func sanitizeProbeReason(reason string, proxyCandidates ...string) string {
	cleaned := MaskProxyCredentials(strings.TrimSpace(reason))
	for _, candidate := range proxyCandidates {
		c := strings.TrimSpace(candidate)
		if c == "" {
			continue
		}
		// 若候选代理含 user:pass@，额外提取 user/pass 做子串兜底屏蔽。
		if at := strings.Index(c, "@"); at > 0 {
			prefix := c[:at]
			if idx := strings.Index(prefix, "://"); idx >= 0 {
				prefix = prefix[idx+3:]
			}
			for _, part := range strings.SplitN(prefix, ":", 2) {
				if p := strings.TrimSpace(part); p != "" {
					cleaned = strings.ReplaceAll(cleaned, p, "[REDACTED]")
				}
			}
		}
	}
	return observability.RedactAuth(cleaned, 300)
}
