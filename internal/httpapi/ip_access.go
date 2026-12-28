package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
)

// IPListRule 描述单层（全局业务级或单把应用密钥级）IP/CIDR 黑白名单规则（P1-Q2 / Q4）。
//   - Allow 为空表示该层不额外限制来源；非空时请求 IP 必须命中其中至少一项；
//   - Deny 命中任意一项即拒绝（黑名单优先于白名单）；
//   - 支持 IPv4、IPv6 与 CIDR 网段（如 192.168.1.0/24、2001:db8::/32）。
type IPListRule struct {
	Allow []string
	Deny  []string
}

// IsEmpty 返回该层规则是否未配置任何白名单或黑名单条目。
func (r IPListRule) IsEmpty() bool {
	return len(r.Allow) == 0 && len(r.Deny) == 0
}

// IPAccessSnapshot 是单次请求使用的一致性访问控制策略快照（包含全局业务级与密钥级两层规则）。
type IPAccessSnapshot struct {
	Global IPListRule
	Key    IPListRule
}

// IsEmpty 返回快照两层规则是否均为空。
func (s IPAccessSnapshot) IsEmpty() bool {
	return s.Global.IsEmpty() && s.Key.IsEmpty()
}

// IPAccessPolicyProvider 是 P1 向 P3 交接的可替换策略来源接口：
//   - 按稳定应用密钥 ID（严禁传明文密钥）获取单次请求的一致策略快照；
//   - 未配置时返回空快照与 nil 错误，不影响既有鉴权；
//   - 读取失败或返回损坏规则时不得当作空策略放行，必须以脱敏 503 拒绝。
type IPAccessPolicyProvider interface {
	SnapshotForKey(ctx context.Context, keyID string) (IPAccessSnapshot, error)
}

// IPAccessPolicyFunc 将函数适配为 IPAccessPolicyProvider，便于测试注入与轻量接线。
type IPAccessPolicyFunc func(ctx context.Context, keyID string) (IPAccessSnapshot, error)

func (f IPAccessPolicyFunc) SnapshotForKey(ctx context.Context, keyID string) (IPAccessSnapshot, error) {
	if f == nil {
		return IPAccessSnapshot{}, nil
	}
	return f(ctx, keyID)
}

type noopIPAccessPolicyProvider struct{}

func (noopIPAccessPolicyProvider) SnapshotForKey(context.Context, string) (IPAccessSnapshot, error) {
	return IPAccessSnapshot{}, nil
}

type compiledIPMatcher struct {
	prefixes []netip.Prefix
}

func compileIPMatcher(entries []string) (*compiledIPMatcher, error) {
	if len(entries) == 0 {
		return &compiledIPMatcher{}, nil
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for idx, raw := range entries {
		prefix, err := parseIPOrCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid IP/CIDR rule at index %d: %w", idx, err)
		}
		prefixes = append(prefixes, prefix)
	}
	return &compiledIPMatcher{prefixes: prefixes}, nil
}

func (m *compiledIPMatcher) empty() bool {
	return m == nil || len(m.prefixes) == 0
}

func (m *compiledIPMatcher) contains(addr netip.Addr) bool {
	if m == nil || len(m.prefixes) == 0 || !addr.IsValid() {
		return false
	}
	norm := addr.Unmap()
	for _, p := range m.prefixes {
		if p.Contains(norm) {
			return true
		}
	}
	return false
}

// parseIPOrCIDR 解析单个 IPv4/IPv6 地址或 CIDR 网段并归一化（IPv4-mapped IPv6 转为 IPv4）。
// 严格拒绝空条目、前后空白及带 IPv6 %zone 的非法规则。
func parseIPOrCIDR(raw string) (netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Prefix{}, errors.New("empty IP/CIDR entry")
	}
	if trimmed != raw {
		return netip.Prefix{}, errors.New("IP/CIDR entry must not contain leading or trailing whitespace")
	}
	if strings.Contains(trimmed, "/") {
		prefix, err := netip.ParsePrefix(trimmed)
		if err != nil {
			return netip.Prefix{}, err
		}
		addr := prefix.Addr()
		if addr.Zone() != "" {
			return netip.Prefix{}, errors.New("IPv6 zone is not allowed in CIDR rule")
		}
		if addr.Is4In6() {
			bits := prefix.Bits() - 96
			if bits < 0 || bits > 32 {
				return netip.Prefix{}, errors.New("invalid IPv4-mapped IPv6 CIDR prefix length")
			}
			return netip.PrefixFrom(addr.Unmap(), bits).Masked(), nil
		}
		return prefix.Masked(), nil
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return netip.Prefix{}, err
	}
	if addr.Zone() != "" {
		return netip.Prefix{}, errors.New("IPv6 zone is not allowed in IP rule")
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// ValidateIPListRule 校验单层 IP/CIDR 黑白名单规则语法（供 P3 管理 API 与单元测试复用）。
func ValidateIPListRule(rule IPListRule) error {
	if _, err := compileIPMatcher(rule.Allow); err != nil {
		return fmt.Errorf("allow list: %w", err)
	}
	if _, err := compileIPMatcher(rule.Deny); err != nil {
		return fmt.Errorf("deny list: %w", err)
	}
	return nil
}

// ValidateIPAccessSnapshot 校验完整双层访问控制快照（全局与密钥层）。
func ValidateIPAccessSnapshot(snap IPAccessSnapshot) error {
	if err := ValidateIPListRule(snap.Global); err != nil {
		return fmt.Errorf("global policy: %w", err)
	}
	if err := ValidateIPListRule(snap.Key); err != nil {
		return fmt.Errorf("key policy: %w", err)
	}
	return nil
}

// ClientIPResolver 根据显式配置的可信反向代理列表解析请求真实客户端 IP：
//   - 未配置可信代理或传输对端不在可信代理集合内时，直接返回传输对端 IP，绝不采信 X-Forwarded-For / X-Real-IP；
//   - 对端命中可信代理后，从右向左（从可信端向外）解析 X-Forwarded-For，跳过可信代理跳数，返回首个非可信合法 IP；
//   - 若缺失 X-Forwarded-For，则回退解析 X-Real-IP；所有结果均经 Unmap 归一化。
type ClientIPResolver struct {
	trusted *compiledIPMatcher
}

// NewClientIPResolver 构造可信代理真实 IP 解析器；任一可信代理条目非法即返回错误。
func NewClientIPResolver(trustedProxies []string) (*ClientIPResolver, error) {
	matcher, err := compileIPMatcher(trustedProxies)
	if err != nil {
		return nil, fmt.Errorf("trusted proxies: %w", err)
	}
	return &ClientIPResolver{trusted: matcher}, nil
}

// Resolve 解析请求的真实客户端 IP（归一化后）；无法解析合法 IP 时返回 ok=false。
func (r *ClientIPResolver) Resolve(req *http.Request) (netip.Addr, bool) {
	if req == nil {
		return netip.Addr{}, false
	}
	peer, ok := parseRemoteAddrIP(req.RemoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	if r == nil || r.trusted.empty() || !r.trusted.contains(peer) {
		return peer, true
	}

	// 对端属于可信反向代理：只要存在 X-Forwarded-For 头，严格解析该链且绝不静默回退 X-Real-IP。
	xffValues := req.Header.Values("X-Forwarded-For")
	if len(xffValues) > 0 {
		hops, ok := splitForwardedForStrict(xffValues)
		if !ok || len(hops) == 0 {
			return netip.Addr{}, false
		}
		var lastValidTrusted netip.Addr
		for i := len(hops) - 1; i >= 0; i-- {
			hopAddr, valid := parseForwardedIP(hops[i])
			if !valid {
				// 遇到空跳、带 %zone 或不可解析的脏跳立即停止并 fail-closed。
				return netip.Addr{}, false
			}
			if !r.trusted.contains(hopAddr) {
				return hopAddr, true
			}
			lastValidTrusted = hopAddr
		}
		if lastValidTrusted.IsValid() {
			return lastValidTrusted, true
		}
		return netip.Addr{}, false
	}

	// 缺失 X-Forwarded-For 时，回退严格解析 X-Real-IP：存在多个头或含逗号的多值直接 fail-closed。
	realIPValues := req.Header.Values("X-Real-IP")
	if len(realIPValues) > 0 {
		if len(realIPValues) != 1 || strings.Contains(realIPValues[0], ",") {
			return netip.Addr{}, false
		}
		realAddr, valid := parseForwardedIP(realIPValues[0])
		if !valid {
			return netip.Addr{}, false
		}
		return realAddr, true
	}

	return peer, true
}

func parseRemoteAddrIP(remoteAddr string) (netip.Addr, bool) {
	trimmed := strings.TrimSpace(remoteAddr)
	if trimmed == "" {
		return netip.Addr{}, false
	}
	host := strings.Trim(trimmed, "[]")
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	// 传输层 RemoteAddr（如链路本地 IPv6 fe80::1%eth0）剥离网卡 zone 后归一化，避免绕过 CIDR 匹配。
	return addr.WithZone("").Unmap(), true
}

// parseForwardedIP 解析转发头中的单跳 IP：严格拒绝带 IPv6 %zone 或非法格式的地址（fail-closed）。
func parseForwardedIP(raw string) (netip.Addr, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// splitForwardedForStrict 拆分全部 X-Forwarded-For 头，保留空段：遇到空头或双逗号/尾随逗号空跳立即返回 ok=false。
func splitForwardedForStrict(headers []string) ([]string, bool) {
	out := make([]string, 0, len(headers)*2)
	for _, h := range headers {
		if strings.TrimSpace(h) == "" {
			return nil, false
		}
		for _, part := range strings.Split(h, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				return nil, false
			}
			out = append(out, trimmed)
		}
	}
	return out, len(out) > 0
}

// EvaluateIPAccess 对归一化客户端 IP 执行全局业务级 + 密钥级两层黑白名单裁决：
//  1. 任一层规则格式损坏 → 返回错误（调用方必须按 503 fail-closed，绝不放行）；
//  2. 两层规则均为空 → 直接放行；
//  3. 存在非空规则但客户端 IP 不可解析 → fail-closed 拒绝；
//  4. 任一黑名单（全局或密钥）命中即拒绝；
//  5. 全局白名单非空时必须命中，密钥白名单非空时亦必须命中（密钥无法突破全局限制）。
func EvaluateIPAccess(clientIP netip.Addr, hasClientIP bool, snap IPAccessSnapshot) (bool, error) {
	globalAllow, err := compileIPMatcher(snap.Global.Allow)
	if err != nil {
		return false, fmt.Errorf("global allow: %w", err)
	}
	globalDeny, err := compileIPMatcher(snap.Global.Deny)
	if err != nil {
		return false, fmt.Errorf("global deny: %w", err)
	}
	keyAllow, err := compileIPMatcher(snap.Key.Allow)
	if err != nil {
		return false, fmt.Errorf("key allow: %w", err)
	}
	keyDeny, err := compileIPMatcher(snap.Key.Deny)
	if err != nil {
		return false, fmt.Errorf("key deny: %w", err)
	}

	if globalAllow.empty() && globalDeny.empty() && keyAllow.empty() && keyDeny.empty() {
		return true, nil
	}
	if !hasClientIP || !clientIP.IsValid() || clientIP.Zone() != "" {
		return false, nil
	}

	ip := clientIP.Unmap()
	if globalDeny.contains(ip) || keyDeny.contains(ip) {
		return false, nil
	}
	if !globalAllow.empty() && !globalAllow.contains(ip) {
		return false, nil
	}
	if !keyAllow.empty() && !keyAllow.contains(ip) {
		return false, nil
	}
	return true, nil
}

type trustedProxyState struct {
	resolver *ClientIPResolver
	err      error
}

// NewSQLIPAccessPolicyProvider 将 *auth.SQLIPPolicyStore 适配为入站 IPAccessPolicyProvider，
// 保持 P1 fail-closed 语义且不引入 httpapi <-> auth 循环依赖。
func NewSQLIPAccessPolicyProvider(store *auth.SQLIPPolicyStore) IPAccessPolicyProvider {
	if store == nil {
		return noopIPAccessPolicyProvider{}
	}
	return IPAccessPolicyFunc(func(ctx context.Context, keyID string) (IPAccessSnapshot, error) {
		snap, err := store.SnapshotForKey(ctx, keyID)
		if err != nil {
			return IPAccessSnapshot{}, err
		}
		return IPAccessSnapshot{
			Global: IPListRule{
				Allow: snap.Global.Allow,
				Deny:  snap.Global.Deny,
			},
			Key: IPListRule{
				Allow: snap.Key.Allow,
				Deny:  snap.Key.Deny,
			},
		}, nil
	})
}

// SetTrustedProxies 原子替换入站真实 IP 解析器（供启动预热、管理写刷新与备份恢复后热更新）。
// 若传入非法可信代理条目，将置位解析错误使后续规则裁决 fail-closed（503），绝不静默降级为盲信转发头。
func (s *Server) SetTrustedProxies(trustedProxies []string) error {
	if s == nil {
		return nil
	}
	copied := append([]string(nil), trustedProxies...)
	resolver, err := NewClientIPResolver(copied)
	s.trustedState.Store(&trustedProxyState{
		resolver: resolver,
		err:      err,
	})
	s.runtimeMu.Lock()
	s.TrustedProxies = copied
	s.clientIPResolver = resolver
	s.trustedProxyErr = err
	s.runtimeMu.Unlock()
	return err
}

// SetIPAccessPolicy 原子更新入站 IP/CIDR 策略提供方。
func (s *Server) SetIPAccessPolicy(provider IPAccessPolicyProvider) {
	if s == nil {
		return
	}
	s.runtimeMu.Lock()
	s.IPAccessPolicy = provider
	s.runtimeMu.Unlock()
}

func (s *Server) currentTrustedProxyState() (*ClientIPResolver, error) {
	if s == nil {
		return nil, nil
	}
	if st := s.trustedState.Load(); st != nil {
		return st.resolver, st.err
	}
	s.runtimeMu.RLock()
	resolver := s.clientIPResolver
	err := s.trustedProxyErr
	s.runtimeMu.RUnlock()
	return resolver, err
}

// enforceBusinessIPAccess 在应用 API Key 鉴权成功后执行全局+密钥级 IP/CIDR 黑白名单校验。
//   - 若规则放行返回 true；
//   - 若被名单拒绝，写出对应域（OpenAI / FastAPI）脱敏 403（绝不泄露名单）并返回 false；
//   - 若可信代理配置损坏、策略提供方读取失败或规则损坏，写出对应域脱敏 503 并返回 false（绝不当作空策略放行）。
func (s *Server) enforceBusinessIPAccess(w http.ResponseWriter, r *http.Request, identity *auth.Identity, openAIEnvelope bool) bool {
	if s == nil {
		return true
	}
	resolver, proxyErr := s.currentTrustedProxyState()
	if proxyErr != nil {
		if s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event":      "trusted_proxies_config_invalid",
				"path":       r.URL.Path,
				"request_id": observability.RequestIDFrom(r.Context()),
			})
		}
		s.writeIPAccessError(w, r, http.StatusServiceUnavailable, "access_policy_unavailable", "server_error",
			"Access policy is temporarily unavailable", "访问控制策略暂不可用", openAIEnvelope)
		return false
	}
	provider := s.ipAccessPolicy()
	keyID := ""
	if identity != nil {
		keyID = strings.TrimSpace(identity.ID)
	}
	snap, err := provider.SnapshotForKey(r.Context(), keyID)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event":      "ip_access_policy_load_failed",
				"path":       r.URL.Path,
				"request_id": observability.RequestIDFrom(r.Context()),
			})
		}
		s.writeIPAccessError(w, r, http.StatusServiceUnavailable, "access_policy_unavailable", "server_error",
			"Access policy is temporarily unavailable", "访问控制策略暂不可用", openAIEnvelope)
		return false
	}
	if snap.IsEmpty() {
		return true
	}

	clientIP, hasClientIP := resolver.Resolve(r)
	allowed, evalErr := EvaluateIPAccess(clientIP, hasClientIP, snap)
	if evalErr != nil {
		if s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event":      "ip_access_policy_invalid",
				"path":       r.URL.Path,
				"request_id": observability.RequestIDFrom(r.Context()),
			})
		}
		s.writeIPAccessError(w, r, http.StatusServiceUnavailable, "access_policy_unavailable", "server_error",
			"Access policy is temporarily unavailable", "访问控制策略暂不可用", openAIEnvelope)
		return false
	}
	if !allowed {
		s.writeIPAccessError(w, r, http.StatusForbidden, "ip_not_allowed", "permission_error",
			"Request IP is not allowed", "当前请求 IP 不在允许访问范围内", openAIEnvelope)
		return false
	}
	return true
}

func (s *Server) writeIPAccessError(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	code string,
	errType string,
	openAIMsg string,
	fastAPIMsg string,
	openAIEnvelope bool,
) {
	if openAIEnvelope {
		protocol.WriteJSONFor(w, r.Method, status, map[string]any{
			"error": map[string]any{
				"message": openAIMsg,
				"type":    errType,
				"param":   nil,
				"code":    code,
			},
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": fastAPIMsg,
			"code":  code,
		},
	})
}

func (s *Server) ipAccessPolicy() IPAccessPolicyProvider {
	if s == nil {
		return noopIPAccessPolicyProvider{}
	}
	s.runtimeMu.RLock()
	provider := s.IPAccessPolicy
	s.runtimeMu.RUnlock()
	if provider != nil {
		return provider
	}
	return noopIPAccessPolicyProvider{}
}
