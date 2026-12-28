package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func TestProbeProxyThroughMockProxyAndNoDirectFallback(t *testing.T) {
	proxyUser := "probe-operator"
	proxyPass := "pr0be-s3cret-pw"
	mockProxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)
	upstream.Handle("GET", "/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	gt := transport.NewGoTransport()
	defer func() { _ = gt.Close() }()

	prober := NewProber(gt, clock.Now)

	// 1. 代理可用且鉴权正确 -> 真实经由代理抵达本地探测端点
	res := prober.Probe(context.Background(), ProbeRequest{
		ProxyURL:  mockProxy.ProxyURL(),
		TargetURL: upstream.BaseURL() + "/healthz",
		Timeout:   3 * time.Second,
	})
	if !res.Reachable || res.Status != http.StatusNoContent {
		t.Fatalf("expected reachable 204, got %+v", res)
	}
	if upstream.Count() != 1 || len(mockProxy.Records()) != 1 {
		t.Fatalf("expected 1 proxied request, upstream=%d proxy=%d", upstream.Count(), len(mockProxy.Records()))
	}
	rawJSON, _ := json.Marshal(res)
	testkit.AssertNoSecrets(t, "probe success result", string(rawJSON), proxyUser, proxyPass)

	// 2. 空代理地址 -> 立即拒绝，0 出站
	upstream.Reset()
	emptyRes := ProbeProxy(context.Background(), gt, "", upstream.BaseURL()+"/healthz", time.Second)
	if emptyRes.Reachable || upstream.Count() != 0 {
		t.Fatalf("empty proxy must not connect directly: %+v upstream=%d", emptyRes, upstream.Count())
	}

	// 3. 代理故障（502）与鉴权失败（407） -> 不可达、0 上游直连、脱敏原因零凭据泄露
	mockProxy.SetAvailable(false)
	failRes := prober.Probe(context.Background(), ProbeRequest{
		ProxyURL:  mockProxy.ProxyURL(),
		TargetURL: upstream.BaseURL() + "/healthz",
		Timeout:   2 * time.Second,
	})
	if failRes.Reachable || failRes.Reason == "" {
		t.Fatalf("expected unreachable with diagnostic reason, got %+v", failRes)
	}
	if upstream.Count() != 0 {
		t.Fatalf("failed proxy probe must never hit upstream directly, count=%d", upstream.Count())
	}
	failJSON, _ := json.Marshal(failRes)
	testkit.AssertNoSecrets(t, "probe 502 result", string(failJSON), proxyUser, proxyPass)

	mockProxy.SetAvailable(true)
	badAuthProxy := strings.Replace(mockProxy.ProxyURL(), proxyPass, "bad-secret-987", 1)
	authFailRes := ProbeProxy(context.Background(), gt, badAuthProxy, upstream.BaseURL()+"/healthz", 2*time.Second)
	if authFailRes.Reachable {
		t.Fatalf("expected 407 auth failure to be unreachable, got %+v", authFailRes)
	}
	if upstream.Count() != 0 {
		t.Fatalf("407 proxy probe must never hit upstream directly, count=%d", upstream.Count())
	}
	authFailJSON, _ := json.Marshal(authFailRes)
	testkit.AssertNoSecrets(t, "probe 407 result", string(authFailJSON), proxyUser, "bad-secret-987")
}

func TestProberProbeNodeUpdatesHealthTrackerWithControlledClock(t *testing.T) {
	proxyUser := "node-admin"
	proxyPass := "node-s3cret"
	mockProxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)
	upstream.Handle("GET", "/ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC))
	reg := NewGroupRegistry()
	if _, err := reg.CreateGroup(Group{
		ID:       "hk",
		Strategy: StrategyRoundRobin,
		Nodes: []Node{
			{ID: "n1", URL: mockProxy.ProxyURL()},
		},
	}); err != nil {
		t.Fatal(err)
	}
	health := NewHealthTracker(HealthConfig{Cooldown: 2 * time.Minute, Now: clock.Now})
	gt := transport.NewGoTransport()
	defer func() { _ = gt.Close() }()

	prober := &Prober{
		Transport: gt,
		Now:       clock.Now,
		Health:    health,
		Timeout:   2 * time.Second,
	}
	iso := Isolation{Channel: "chatgpt", Resource: "image"}

	mockProxy.SetAvailable(false)
	res, err := prober.ProbeNode(context.Background(), reg, "hk", "n1", upstream.BaseURL()+"/ping", iso, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reachable {
		t.Fatalf("expected node unreachable, got %+v", res)
	}
	snap := health.Status("hk", "n1", iso)
	if snap.Status != "cooldown" || snap.FailCount != 1 {
		t.Fatalf("expected health cooldown, got %+v", snap)
	}
	testkit.AssertNoSecrets(t, "health last error", snap.LastError, proxyUser, proxyPass)

	// 推进时钟恢复并重新探测成功
	clock.Advance(3 * time.Minute)
	mockProxy.SetAvailable(true)
	res, err = prober.ProbeNode(context.Background(), reg, "hk", "n1", upstream.BaseURL()+"/ping", iso, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Reachable {
		t.Fatalf("expected node reachable after recovery, got %+v", res)
	}
	snap = health.Status("hk", "n1", iso)
	if snap.Status != "ok" || snap.FailCount != 0 {
		t.Fatalf("expected health ok, got %+v", snap)
	}
}

func TestRuntimeProfileRequiresProxyAndValidateEgress(t *testing.T) {
	// 1. 默认未开启代理 -> 允许直连
	core := newTestCore(t)
	plainDirect := core.Resolver.Resolve(ResolveOptions{Upstream: true})
	if plainDirect.RequiresProxy() {
		t.Fatalf("default direct should not require proxy: %+v", plainDirect)
	}
	if err := plainDirect.ValidateEgress(); err != nil {
		t.Fatalf("default direct ValidateEgress = %v", err)
	}

	// 2. 全局开启 single_proxy，但未配置有效 ProxyURL -> 必须报错拒绝，严禁静默当直连！
	core.Registry.SetRuntime(RuntimeSettings{
		Enabled:    true,
		EgressMode: EgressModeSingleProxy,
		ProxyURL:   "",
	})
	missingGlobal := core.Resolver.Resolve(ResolveOptions{Upstream: true})
	if !missingGlobal.RequiresProxy() {
		t.Fatalf("single_proxy mode without URL must still require proxy: %+v", missingGlobal)
	}
	if err := missingGlobal.ValidateEgress(); !errors.Is(err, ErrProxyUnavailable) || !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("expected ErrProxyUnavailable/ErrProxyRequired for empty single_proxy, got %v", err)
	}

	// 3. 显式指定 direct 覆盖全局 single_proxy -> 允许直连
	explicitDirect := core.Resolver.Resolve(ResolveOptions{Explicit: "direct", Upstream: true})
	if !explicitDirect.IsExplicitDirect() || explicitDirect.RequiresProxy() {
		t.Fatalf("explicit direct must not require proxy: %+v", explicitDirect)
	}
	if err := explicitDirect.ValidateEgress(); err != nil {
		t.Fatalf("explicit direct ValidateEgress = %v", err)
	}

	// 4. 账号绑定了不存在或已禁用的 group/profile -> Terminal 且无 URL -> 拒绝直连！
	unresolvedAccount := core.Resolver.Resolve(ResolveOptions{
		Account:  AccountRef{Proxy: "group:nonexistent"},
		Upstream: true,
	})
	if !unresolvedAccount.RequiresProxy() {
		t.Fatalf("unresolved account proxy group must require proxy: %+v", unresolvedAccount)
	}
	if err := unresolvedAccount.ValidateEgress(); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("unresolved account proxy group ValidateEgress = %v", err)
	}

	// 5. 节点组并发占满 Busy -> 返回 ErrProxyBusy & ErrProxyUnavailable
	mustGroup(t, core, Group{
		ID: "busy-pool",
		Nodes: []Node{
			{ID: "n1", URL: "http://127.0.0.1:8080", ImageConcurrencyLimit: 1},
		},
	})
	busyProfile := core.Resolver.Resolve(ResolveOptions{
		Explicit: "group:busy-pool",
		Inflight: map[string]int{"group:busy-pool:n1": 1},
	})
	if !busyProfile.RequiresProxy() {
		t.Fatalf("busy group must require proxy: %+v", busyProfile)
	}
	if err := busyProfile.ValidateEgress(); !errors.Is(err, ErrProxyBusy) || !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("busy group ValidateEgress = %v", err)
	}

	// 6. 有效代理与非法协议校验 + 脱敏
	validProfile := core.Resolver.Resolve(ResolveOptions{
		Explicit: "socks5://alice:top-secret-pw@127.0.0.1:1080",
	})
	proxyURL, reqProxy, err := validProfile.TransportProxy()
	if err != nil || !reqProxy || proxyURL != "socks5h://alice:top-secret-pw@127.0.0.1:1080" {
		t.Fatalf("TransportProxy = (%q, %v, %v)", proxyURL, reqProxy, err)
	}

	badScheme := RuntimeProfile{
		ProxyURL:    "ftp://alice:top-secret-pw@127.0.0.1:21",
		ProxySource: "account",
		Terminal:    true,
	}
	err = badScheme.ValidateEgress()
	if !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable for ftp proxy, got %v", err)
	}
	testkit.AssertNoSecrets(t, "bad scheme egress error", err.Error(), "alice", "top-secret-pw")
}

func TestResolverAllNodesCooldownOrDisabledNeverFallsBackDirect(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC))
	reg := NewGroupRegistry()
	health := NewHealthTracker(HealthConfig{Cooldown: 5 * time.Minute, Now: clock.Now})
	sel := NewSelector(health, clock.Now)
	resolver := NewResolver(reg, sel)
	leases := NewLeaseManager(resolver, clock.Now)
	defer leases.Close()

	if _, err := reg.UpsertGroup(Group{
		ID:       "hk",
		Strategy: StrategyRoundRobin,
		Nodes: []Node{
			{ID: "n1", URL: "http://127.0.0.1:18081"},
			{ID: "n2", URL: "http://127.0.0.1:18082"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	iso := Isolation{Channel: "chatgpt", Resource: "image"}

	// 将组内全部节点打入故障冷却，并配置为全局默认出口（无下层有效 fallback）
	health.RecordFailure("hk", "n1", iso, 50, "connect refused")
	health.RecordFailure("hk", "n2", iso, 50, "connect refused")
	reg.SetDefaultReference("group:hk")

	defProfile := resolver.Resolve(ResolveOptions{Upstream: true, Isolation: iso})
	if !defProfile.Terminal || !defProfile.RequiresProxy() || defProfile.ProxyURL != "" {
		t.Fatalf("all-cooldown default group must stay terminal/requires-proxy, got %+v", defProfile)
	}
	if err := defProfile.ValidateEgress(); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("ValidateEgress must block direct fallback when default group is all in cooldown, got %v", err)
	}
	if _, _, err := defProfile.TransportProxy(); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("TransportProxy must block direct fallback, got %v", err)
	}
	if _, err := leases.Acquire(context.Background(), AcquireOptions{
		Resolve: ResolveOptions{Upstream: true, Isolation: iso},
	}); !errors.Is(err, ErrNoProxyNode) {
		t.Fatalf("LeaseManager.Acquire must return ErrNoProxyNode instead of direct lease, got %v", err)
	}

	// 同理：account_group 绑定的命名 profile 被禁用且无默认出口时，也严禁退回直连
	reg.SetDefaultReference("")
	if _, err := reg.UpsertNamedProfile(NamedProfile{
		ID:      "office",
		Proxy:   "http://127.0.0.1:18083",
		Enabled: BoolPtr(false),
	}); err != nil {
		t.Fatal(err)
	}
	reg.SetAccountGroup(AccountGroup{ID: "vip", Proxy: "profile:office"})
	agProfile := resolver.Resolve(ResolveOptions{
		Account:  AccountRef{GroupID: "vip"},
		Upstream: true,
	})
	if !agProfile.Terminal || !agProfile.RequiresProxy() {
		t.Fatalf("disabled profile on account_group without fallback must require proxy: %+v", agProfile)
	}
	if err := agProfile.ValidateEgress(); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable for unresolved account_group, got %v", err)
	}

	// 验证单字段 userinfo 与非白名单协议（socks4://）在 ProbeProxy / MaskProxyURL 中零泄露
	s4Res := ProbeProxy(context.Background(), nil, "socks4://s4user:s4secret@127.0.0.1:1080", "http://127.0.0.1:9/ping", time.Second)
	s4JSON, _ := json.Marshal(s4Res)
	testkit.AssertNoSecrets(t, "socks4 probe result", string(s4JSON), "s4user", "s4secret")

	singleTokRes := ProbeProxy(context.Background(), nil, "http://bareproxysecret@127.0.0.1:1", "http://127.0.0.1:9/ping", 300*time.Millisecond)
	singleJSON, _ := json.Marshal(singleTokRes)
	testkit.AssertNoSecrets(t, "single-field userinfo probe result", string(singleJSON), "bareproxysecret")
}
