package proxy

import (
	"strings"
)

type ResolveOptions struct {
	Account   AccountRef
	Explicit  string
	Resource  bool
	Upstream  bool
	Isolation Isolation
	Inflight  map[string]int
}

type resolvedRef struct {
	ProxyURL              string
	Source                string
	Terminal              bool
	Busy                  bool
	EgressKey             string
	EgressLabel           string
	GroupID               string
	GroupName             string
	NodeID                string
	NodeName              string
	ImageConcurrencyLimit int
}

// Resolver 按 Python precedence 解析：account > account-group > explicit > default > runtime。
type Resolver struct {
	registry *GroupRegistry
	selector *Selector
}

func NewResolver(registry *GroupRegistry, selector *Selector) *Resolver {
	if registry == nil {
		registry = NewGroupRegistry()
	}
	if selector == nil {
		selector = NewSelector(nil, nil)
	}
	return &Resolver{registry: registry, selector: selector}
}

func (r *Resolver) Resolve(opts ResolveOptions) RuntimeProfile {
	runtime := r.registry.Runtime()
	resource := opts.Resource

	runtimeRequired := opts.Upstream && runtime.Enabled && runtime.normalizedEgressMode() == EgressModeSingleProxy
	runtimeProxy := ""
	runtimeSource := "runtime"
	if runtimeRequired {
		if resource && strings.TrimSpace(runtime.ResourceProxyURL) != "" {
			runtimeProxy = strings.TrimSpace(runtime.ResourceProxyURL)
			runtimeSource = "runtime_resource"
		} else {
			runtimeProxy = strings.TrimSpace(runtime.ProxyURL)
		}
	}

	// unresolvedFallback 记录高层级（account_group / default）首个非空非 global/direct 但当前
	// 无可用节点（例如全节点冷却或禁用）的代理引用。若下层找到了有效代理则正常 fallback；
	// 若穿透所有层级仍无有效代理承接，必须以 Terminal:true 返回该未解析引用，严禁洗白为直连！
	var unresolvedFallback *resolvedRef
	rememberUnresolved := func(rawRef string, got resolvedRef) {
		if unresolvedFallback != nil {
			return
		}
		trimmed := strings.ToLower(strings.TrimSpace(rawRef))
		if trimmed == "" || trimmed == "global" || trimmed == SourceDirect {
			return
		}
		copied := got
		copied.Terminal = true
		unresolvedFallback = &copied
	}

	if acc := strings.TrimSpace(opts.Account.Proxy); acc != "" {
		got := r.resolveReference(acc, "account", true, opts.Isolation, opts.Inflight)
		if got.ProxyURL != "" || got.Terminal || got.Busy {
			return r.profileFrom(got, runtime, resource)
		}
	}

	if groupRef := r.accountGroupReference(opts.Account.GroupID); groupRef != "" {
		got := r.resolveReference(groupRef, "account_group", false, opts.Isolation, opts.Inflight)
		if got.ProxyURL != "" || got.Terminal || got.Busy {
			return r.profileFrom(got, runtime, resource)
		}
		rememberUnresolved(groupRef, got)
	}

	if explicit := strings.TrimSpace(opts.Explicit); explicit != "" {
		got := r.resolveReference(explicit, "explicit", true, opts.Isolation, opts.Inflight)
		if unresolvedFallback != nil && isDirectResolved(got) {
			// 高层级已绑定强制代理约束，绝不允许下层级 direct 覆盖并静默回退直连。
		} else if got.ProxyURL != "" || got.Terminal || got.Busy {
			return r.profileFrom(got, runtime, resource)
		}
	}

	if def := strings.TrimSpace(r.registry.DefaultReference()); def != "" {
		got := r.resolveReference(def, "default", false, opts.Isolation, opts.Inflight)
		if unresolvedFallback != nil && isDirectResolved(got) {
			// 高层级已绑定强制代理约束，绝不允许默认 direct 覆盖并静默回退直连。
		} else if got.ProxyURL != "" || got.Terminal || got.Busy {
			return r.profileFrom(got, runtime, resource)
		} else {
			rememberUnresolved(def, got)
		}
	}

	if runtimeProxy != "" && !strings.EqualFold(runtimeProxy, SourceDirect) {
		return r.profileFrom(resolvedRef{
			ProxyURL:    runtimeProxy,
			Source:      runtimeSource,
			Terminal:    true,
			EgressKey:   EgressKeyForProxy(runtimeProxy),
			EgressLabel: runtimeSource,
		}, runtime, resource)
	}

	if unresolvedFallback != nil {
		return r.profileFrom(*unresolvedFallback, runtime, resource)
	}

	if runtimeRequired {
		return r.profileFrom(resolvedRef{
			Source:      runtimeSource,
			Terminal:    true,
			EgressKey:   SourceDirect,
			EgressLabel: runtimeSource,
		}, runtime, resource)
	}

	return directProfile(SourceDirect, runtime, resource, false)
}

func (r *Resolver) resolveReference(value, source string, terminalWhenUnresolved bool, iso Isolation, inflight map[string]int) resolvedRef {
	raw := strings.TrimSpace(value)
	lower := strings.ToLower(raw)
	if raw == "" || lower == "global" {
		return resolvedRef{Source: source}
	}
	if lower == SourceDirect {
		return resolvedRef{Source: source + "_direct", Terminal: true, EgressKey: SourceDirect, EgressLabel: source + "_direct"}
	}
	if strings.HasPrefix(lower, "profile:") {
		proxy := r.resolveNamedProfile(raw[len("profile:"):])
		return resolvedRef{
			ProxyURL:    proxy,
			Source:      source + "_profile",
			Terminal:    proxy != "" || terminalWhenUnresolved,
			EgressKey:   EgressKeyForProxy(proxy),
			EgressLabel: source + "_profile",
		}
	}
	if strings.HasPrefix(lower, "group:") {
		sel, ok, busy := r.resolveGroup(raw[len("group:"):], iso, inflight)
		if busy {
			return resolvedRef{
				Source:    source + "_group",
				Busy:      true,
				GroupID:   slugID(stripPrefix(raw[len("group:"):], "group:")),
				EgressKey: "group:" + slugID(stripPrefix(raw[len("group:"):], "group:")),
			}
		}
		if !ok {
			return resolvedRef{
				Source:   source + "_group",
				Terminal: terminalWhenUnresolved,
			}
		}
		return resolvedRef{
			ProxyURL:              sel.ProxyURL,
			Source:                source + "_group",
			Terminal:              sel.ProxyURL != "" || terminalWhenUnresolved,
			EgressKey:             sel.EgressKey(),
			EgressLabel:           sel.EgressLabel(),
			GroupID:               sel.GroupID,
			GroupName:             sel.GroupName,
			NodeID:                sel.NodeID,
			NodeName:              sel.NodeName,
			ImageConcurrencyLimit: sel.ImageConcurrencyLimit,
		}
	}
	return resolvedRef{
		ProxyURL:    raw,
		Source:      source,
		Terminal:    true,
		EgressKey:   EgressKeyForProxy(raw),
		EgressLabel: source,
	}
}

func isDirectResolved(got resolvedRef) bool {
	if strings.TrimSpace(got.ProxyURL) != "" || got.Busy {
		return false
	}
	source := strings.ToLower(strings.TrimSpace(got.Source))
	return source == SourceDirect || strings.HasSuffix(source, "_direct")
}

func (r *Resolver) resolveNamedProfile(id string) string {
	profile, ok := r.registry.lookupNamedProfile(id)
	if !ok || !profile.IsEnabled() {
		return ""
	}
	return strings.TrimSpace(profile.Proxy)
}

func (r *Resolver) resolveGroup(id string, iso Isolation, inflight map[string]int) (Selection, bool, bool) {
	group, ok := r.registry.lookupGroup(id)
	if !ok || !group.IsEnabled() {
		return Selection{}, false, false
	}
	return r.selector.SelectAvailable(group, iso, inflight)
}

func (r *Resolver) accountGroupReference(groupID string) string {
	group, ok := r.registry.AccountGroup(groupID)
	if !ok || !group.IsEnabled() {
		return ""
	}
	if proxy := strings.TrimSpace(group.Proxy); proxy != "" {
		return proxy
	}
	if group.ProxyGroupID != "" {
		return "group:" + group.ProxyGroupID
	}
	return ""
}

func (r *Resolver) profileFrom(got resolvedRef, runtime RuntimeSettings, resource bool) RuntimeProfile {
	url := NormalizeProxyURL(got.ProxyURL)
	source := strings.TrimSpace(got.Source)
	if source == "" {
		source = SourceDirect
	}
	key := strings.TrimSpace(got.EgressKey)
	if key == "" {
		key = EgressKeyForProxy(url)
	}
	label := strings.TrimSpace(got.EgressLabel)
	if label == "" {
		label = source
	}
	return RuntimeProfile{
		ProxyURL:                url,
		ProxySource:             source,
		EgressKey:               key,
		EgressLabel:             label,
		ProxyGroupID:            got.GroupID,
		ProxyGroupName:          got.GroupName,
		ProxyNodeID:             got.NodeID,
		ProxyNodeName:           got.NodeName,
		ImageConcurrencyLimit:   max(0, got.ImageConcurrencyLimit),
		Resource:                resource,
		RuntimeEnabled:          runtime.Enabled,
		EgressMode:              runtime.normalizedEgressMode(),
		SkipSSLVerify:           runtime.SkipSSLVerify,
		ResetSessionStatusCodes: append([]int(nil), runtime.ResetSessionStatusCodes...),
		Clearance:               runtime.Clearance.Clone(),
		Terminal:                got.Terminal,
		Busy:                    got.Busy,
	}
}
