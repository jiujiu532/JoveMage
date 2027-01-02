package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeProxyURL(t *testing.T) {
	cases := map[string]string{
		"socks://127.0.0.1:1080":            "socks5h://127.0.0.1:1080",
		"socks5://user:pass@127.0.0.1:1080": "socks5h://user:pass@127.0.0.1:1080",
		"socks5h://127.0.0.1:1080":          "socks5h://127.0.0.1:1080",
		"http://127.0.0.1:8080":             "http://127.0.0.1:8080",
		"127.0.0.1:8080":                    "http://127.0.0.1:8080",
		"127.0.0.1:8080:alice:s3cret":       "http://alice:s3cret@127.0.0.1:8080",
		"  SOCKS5://127.0.0.1:1080  ":       "socks5h://127.0.0.1:1080",
		"":                                  "",
	}
	for in, want := range cases {
		if got := NormalizeProxyURL(in); got != want {
			t.Fatalf("NormalizeProxyURL(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMaskProxyURLHidesPassword(t *testing.T) {
	raw := "socks5://alice:s3cret@10.0.0.8:1080"
	masked := MaskProxyURL(raw)
	if strings.Contains(masked, "s3cret") || strings.Contains(masked, "alice:s3cret") {
		t.Fatalf("masked still has secret: %s", masked)
	}
	if !strings.Contains(masked, "[REDACTED]@") {
		t.Fatalf("expected redacted userinfo, got %s", masked)
	}
	if !strings.HasPrefix(masked, "socks5h://") {
		t.Fatalf("normalized scheme missing: %s", masked)
	}
}

func TestMaskProxyCredentialsOnlyMasksWhenPresent(t *testing.T) {
	cases := map[string]string{
		"http://user:pass@127.0.0.1:8080":                             "http://[REDACTED]@127.0.0.1:8080",
		"http://user:p@ss@w0rd@127.0.0.1:8080":                        "http://[REDACTED]@127.0.0.1:8080",
		"https://dav:sec@ret@dav.example.com/root?email=a@b.com#x@y":  "https://[REDACTED]@dav.example.com/root?email=a@b.com#x@y",
		"socks5://alice:s3cr@et@10.0.0.8:1080":                        "socks5://[REDACTED]@10.0.0.8:1080",
		"127.0.0.1:8080:alice:s3cret":                                 "http://[REDACTED]@127.0.0.1:8080",
		"http://proxy.example:8080":                                   "http://proxy.example:8080",
		"https://example.com/path@keep?email=user@example.com":        "https://example.com/path@keep?email=user@example.com",
		"127.0.0.1:8080":                                              "127.0.0.1:8080",
		"socks5h://127.0.0.1:1080":                                    "socks5h://127.0.0.1:1080",
		"":                                                            "",
		"plain text":                                                  "plain text",
	}
	for in, want := range cases {
		if got := MaskProxyCredentials(in); got != want {
			t.Fatalf("MaskProxyCredentials(%q)=%q want %q", in, got, want)
		}
	}
	if masked := MaskProxyURL("http://u:p@ss@10.0.0.9:8080"); strings.Contains(masked, "p@ss") || masked != "http://[REDACTED]@10.0.0.9:8080" {
		t.Fatalf("MaskProxyURL with @ in password = %q", masked)
	}
}

func TestPublicProfileOmitsRawURLAndSecrets(t *testing.T) {
	profile := RuntimeProfile{
		ProxyURL:       "http://alice:s3cret@127.0.0.1:8080",
		ProxySource:    "account",
		EgressKey:      EgressKeyForProxy("http://alice:s3cret@127.0.0.1:8080"),
		EgressLabel:    "account",
		RuntimeEnabled: true,
		Clearance: ClearanceSettings{
			Enabled:     true,
			Mode:        ClearanceModeManual,
			CFCookies:   "cf_clearance=secret-cookie",
			CFClearance: "clearance-token",
		},
	}
	public := profile.Public()
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "s3cret") || strings.Contains(text, "secret-cookie") || strings.Contains(text, "clearance-token") {
		t.Fatalf("public json leaked secret: %s", text)
	}
	if public.MaskedURL == "" || strings.Contains(public.MaskedURL, "s3cret") {
		t.Fatalf("masked url = %q", public.MaskedURL)
	}
	if !public.HasProxy || !public.HasCFCookies || !public.HasCFClearance || !public.ClearanceEnabled {
		t.Fatalf("public flags = %+v", public)
	}
	if strings.Contains(public.EgressKey, "s3cret") {
		t.Fatalf("egress key leaked password: %s", public.EgressKey)
	}
}

func TestResolverPrecedence(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID:       "east",
		Strategy: StrategyRoundRobin,
		Nodes: []Node{
			{ID: "n1", URL: "socks5://east-a:1080"},
			{ID: "n2", URL: "socks5://east-b:1080"},
		},
	})
	mustNamed(t, core, NamedProfile{ID: "office", Proxy: "http://office:8080"})
	core.Registry.SetAccountGroup(AccountGroup{ID: "sales", Proxy: "group:east"})
	core.Registry.SetDefaultReference("http://default:9090")
	core.Registry.SetRuntime(RuntimeSettings{
		Enabled:    true,
		EgressMode: EgressModeSingleProxy,
		ProxyURL:   "http://runtime:7000",
	})

	accountWins := core.Resolver.Resolve(ResolveOptions{
		Account:  AccountRef{Proxy: "profile:office", GroupID: "sales"},
		Explicit: "http://explicit:1",
		Upstream: true,
	})
	if accountWins.ProxySource != "account_profile" || accountWins.ProxyURL != "http://office:8080" {
		t.Fatalf("account precedence = %+v", accountWins)
	}

	groupWins := core.Resolver.Resolve(ResolveOptions{
		Account:  AccountRef{GroupID: "sales"},
		Explicit: "http://explicit:1",
		Upstream: true,
	})
	if groupWins.ProxySource != "account_group_group" || groupWins.ProxyGroupID != "east" {
		t.Fatalf("account-group precedence = %+v", groupWins)
	}

	explicitWins := core.Resolver.Resolve(ResolveOptions{
		Explicit: "direct",
		Upstream: true,
	})
	if explicitWins.ProxySource != "explicit_direct" || explicitWins.ProxyURL != "" || !explicitWins.Terminal {
		t.Fatalf("explicit direct = %+v", explicitWins)
	}

	defaultWins := core.Resolver.Resolve(ResolveOptions{Upstream: true})
	if defaultWins.ProxyURL != "http://default:9090" || defaultWins.ProxySource != "default" {
		t.Fatalf("default precedence = %+v", defaultWins)
	}

	core.Registry.SetDefaultReference("")
	runtimeWins := core.Resolver.Resolve(ResolveOptions{Upstream: true})
	if runtimeWins.ProxyURL != "http://runtime:7000" || runtimeWins.ProxySource != "runtime" {
		t.Fatalf("runtime precedence = %+v", runtimeWins)
	}
}

func TestResolverAccountUnresolvedIsTerminal(t *testing.T) {
	core := newTestCore(t)
	core.Registry.SetDefaultReference("http://default:9090")
	core.Registry.SetAccountGroup(AccountGroup{ID: "sales", Proxy: "group:missing"})

	account := core.Resolver.Resolve(ResolveOptions{
		Account: AccountRef{Proxy: "group:nope", GroupID: "sales"},
	})
	if !account.Terminal || account.ProxyURL != "" || account.ProxySource != "account_group" {
		t.Fatalf("account unresolved should be terminal, got %+v", account)
	}

	fallback := core.Resolver.Resolve(ResolveOptions{
		Account: AccountRef{GroupID: "sales"},
	})
	if fallback.ProxyURL != "http://default:9090" || fallback.ProxySource != "default" {
		t.Fatalf("account-group unresolved should fallback, got %+v", fallback)
	}
}

func TestResolverEmptyAndCustomAndDirect(t *testing.T) {
	core := newTestCore(t)
	empty := core.Resolver.Resolve(ResolveOptions{})
	if empty.ProxyURL != "" || empty.EgressKey != SourceDirect {
		t.Fatalf("empty = %+v", empty)
	}
	custom := core.Resolver.Resolve(ResolveOptions{Explicit: "127.0.0.1:8080:user:pass"})
	if custom.ProxyURL != "http://user:pass@127.0.0.1:8080" || custom.ProxySource != "explicit" {
		t.Fatalf("custom = %+v", custom)
	}
	if strings.Contains(custom.Public().MaskedURL, "pass") {
		t.Fatalf("custom public leaked password")
	}
}

func TestSelectorStrategiesAndCooldown(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	health := NewHealthTracker(HealthConfig{Cooldown: time.Minute, Now: func() time.Time { return now }})
	selector := NewSelector(health, func() time.Time { return now })
	registry := NewGroupRegistry()
	resolver := NewResolver(registry, selector)

	rr, err := registry.UpsertGroup(Group{
		ID:       "rr",
		Strategy: StrategyRoundRobin,
		Nodes: []Node{
			{ID: "a", URL: "http://a:1"},
			{ID: "b", URL: "http://b:1"},
			{ID: "c", URL: "http://c:1", Disabled: true},
			{ID: "d", URL: ""},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for i := 0; i < 4; i++ {
		sel, ok := selector.Select(rr, Isolation{})
		if !ok {
			t.Fatal("expected rr selection")
		}
		got = append(got, sel.NodeID)
	}
	if want := []string{"a", "b", "a", "b"}; !equalStrings(got, want) {
		t.Fatalf("round robin = %v want %v", got, want)
	}

	health.RecordFailure("rr", "a", Isolation{Channel: "chatgpt", Resource: "image"}, 12, "boom")
	skipped, ok := selector.Select(rr, Isolation{Channel: "chatgpt", Resource: "image"})
	if !ok || skipped.NodeID != "b" {
		t.Fatalf("cooldown skip = %+v ok=%v", skipped, ok)
	}
	other, ok := selector.Select(rr, Isolation{Channel: "vivify", Resource: "image"})
	if !ok || other.NodeID != "a" {
		t.Fatalf("health isolation leaked: %+v", other)
	}

	window, err := registry.UpsertGroup(Group{
		ID:                      "win",
		Strategy:                StrategyTimeWindow,
		RotationIntervalMinutes: 5,
		Nodes: []Node{
			{ID: "w1", URL: "http://w1:1"},
			{ID: "w2", URL: "http://w2:1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := selector.Select(window, Isolation{Channel: "chatgpt"})
	second, _ := selector.Select(window, Isolation{Channel: "chatgpt"})
	if first.NodeID != second.NodeID {
		t.Fatalf("time window should stick within interval: %s vs %s", first.NodeID, second.NodeID)
	}
	now = now.Add(5 * time.Minute)
	third, _ := selector.Select(window, Isolation{Channel: "chatgpt"})
	if third.NodeID == first.NodeID {
		t.Fatalf("time window should rotate after interval, still %s", third.NodeID)
	}

	otherGroup, err := registry.UpsertGroup(Group{
		ID:       "other",
		Strategy: StrategyRoundRobin,
		Nodes: []Node{
			{ID: "x", URL: "http://x:1"},
			{ID: "y", URL: "http://y:1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	selA, _ := selector.Select(rr, Isolation{Channel: "chatgpt"})
	selB, _ := selector.Select(otherGroup, Isolation{Channel: "chatgpt"})
	if selA.GroupID == selB.GroupID {
		t.Fatal("groups must stay isolated")
	}
	_ = resolver
}

func TestLeaseConcurrencyCancelAndDoubleRelease(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID:       "pool",
		Strategy: StrategyRoundRobin,
		Nodes: []Node{
			{ID: "only", URL: "http://only:1", ImageConcurrencyLimit: 1},
		},
	})
	opts := AcquireOptions{
		Resolve:   ResolveOptions{Explicit: "group:pool"},
		WaitEvery: 5 * time.Millisecond,
	}
	first, err := core.Leases.Acquire(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Profile.ImageEgressReserved || first.Profile.ProxyNodeID != "only" {
		t.Fatalf("first lease = %+v", first.Profile)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := core.Leases.Acquire(ctx, opts); !errors.Is(err, ErrLeaseTimeout) && !errors.Is(err, ErrAcquireCanceled) {
		t.Fatalf("expected timeout/cancel, got %v", err)
	}

	cancelCtx, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := core.Leases.Acquire(cancelCtx, opts)
		done <- err
	}()
	time.Sleep(15 * time.Millisecond)
	cancel2()
	if err := <-done; !errors.Is(err, ErrAcquireCanceled) && !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v", err)
	}

	first.Release()
	first.Release()
	second, err := core.Leases.Acquire(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	second.Release()
}

func TestLeasePanicPathReleases(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID: "pool",
		Nodes: []Node{
			{ID: "only", URL: "http://only:1", ImageConcurrencyLimit: 1},
		},
	})
	opts := AcquireOptions{Resolve: ResolveOptions{Explicit: "group:pool"}}
	recovered := false
	func() {
		defer func() {
			if recover() != nil {
				recovered = true
			}
		}()
		lease, err := core.Leases.Acquire(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		panic("boom")
	}()
	if !recovered {
		t.Fatal("expected panic recover")
	}
	lease, err := core.Leases.Acquire(context.Background(), opts)
	if err != nil {
		t.Fatalf("slot should be free after panic release: %v", err)
	}
	lease.Release()
}

func TestLeaseWaitThenAcquire(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID: "pool",
		Nodes: []Node{
			{ID: "only", URL: "http://only:1", ImageConcurrencyLimit: 1},
		},
	})
	opts := AcquireOptions{
		Resolve:   ResolveOptions{Explicit: "group:pool"},
		WaitEvery: 5 * time.Millisecond,
	}
	held, err := core.Leases.Acquire(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	var waited atomic.Int64
	start := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		close(start)
		lease, err := core.Leases.Acquire(context.Background(), opts)
		if err != nil {
			errCh <- err
			return
		}
		waited.Store(int64(lease.WaitMS))
		lease.Release()
		errCh <- nil
	}()
	<-start
	time.Sleep(20 * time.Millisecond)
	held.Release()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if waited.Load() <= 0 {
		t.Fatalf("expected wait_ms > 0, got %d", waited.Load())
	}
}

func TestHealthCooldownDoesNotWriteConfig(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	core := NewCore()
	core.Health = NewHealthTracker(HealthConfig{Cooldown: time.Minute, Now: func() time.Time { return now }})
	core.Selector = NewSelector(core.Health, func() time.Time { return now })
	core.Resolver = NewResolver(core.Registry, core.Selector)
	mustGroup(t, core, Group{
		ID: "g",
		Nodes: []Node{
			{ID: "n1", URL: "http://n1:1"},
			{ID: "n2", URL: "http://n2:1"},
		},
	})
	before, _ := core.Registry.Group("g")
	core.Health.RecordFailure("g", "n1", Isolation{Channel: "chatgpt"}, 30, "timeout")
	after, _ := core.Registry.Group("g")
	if after.Nodes[0].FailCount != before.Nodes[0].FailCount {
		t.Fatal("health must not mutate registry snapshot")
	}
	overlay := core.Health.Overlay(after, Isolation{Channel: "chatgpt"}, now)
	if overlay.Nodes[0].FailCount != 1 || overlay.Nodes[0].CooldownUntil.IsZero() {
		t.Fatalf("overlay = %+v", overlay.Nodes[0])
	}
	status := core.Health.Status("g", "n1", Isolation{Channel: "chatgpt"})
	if status.Status != "cooldown" {
		t.Fatalf("status = %+v", status)
	}
	now = now.Add(time.Minute)
	if core.Health.Status("g", "n1", Isolation{Channel: "chatgpt"}).Status == "cooldown" {
		t.Fatal("cooldown should expire")
	}
}

func TestGroupRegistryNormalizeAndSnapshot(t *testing.T) {
	reg := NewGroupRegistry()
	group, err := reg.CreateGroup(Group{
		Name:                    "East Pool",
		Strategy:                "ROUND_ROBIN",
		RotationIntervalMinutes: 2000,
		Nodes: []Node{
			{Name: "Alpha", URL: "socks://10.0.0.1:1080", ImageConcurrencyLimit: 0},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "east-pool" || group.Strategy != StrategyRoundRobin || group.RotationIntervalMinutes != MaxRotationMinutes {
		t.Fatalf("normalized group = %+v", group)
	}
	if !group.IsEnabled() || group.Nodes[0].URL != "socks5h://10.0.0.1:1080" {
		t.Fatalf("node normalize = %+v", group.Nodes[0])
	}
	if group.Nodes[0].ImageConcurrencyLimit != DefaultNodeImageConcurrency {
		t.Fatalf("default concurrency = %d", group.Nodes[0].ImageConcurrencyLimit)
	}
	if _, err := reg.CreateGroup(Group{ID: "east-pool"}); !errors.Is(err, ErrGroupAlreadyExists) {
		t.Fatalf("dup = %v", err)
	}
	snap := reg.Snapshot()
	if len(snap.Groups) != 1 {
		t.Fatalf("snapshot groups = %d", len(snap.Groups))
	}
}

func TestConcurrentLeaseIsolation(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID:       "a",
		Strategy: StrategyRoundRobin,
		Nodes:    []Node{{ID: "n", URL: "http://a:1", ImageConcurrencyLimit: 1}},
	})
	mustGroup(t, core, Group{
		ID:       "b",
		Strategy: StrategyRoundRobin,
		Nodes:    []Node{{ID: "n", URL: "http://b:1", ImageConcurrencyLimit: 1}},
	})
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			lease, err := core.Leases.Acquire(context.Background(), AcquireOptions{
				Resolve: ResolveOptions{Explicit: "group:" + id, Isolation: Isolation{Channel: id}},
			})
			if err != nil {
				t.Errorf("%s: %v", id, err)
				return
			}
			defer lease.Release()
			if lease.Profile.ProxyGroupID != id {
				t.Errorf("group = %s want %s", lease.Profile.ProxyGroupID, id)
			}
		}(id)
	}
	wg.Wait()
}

func TestLeaseDirectAndEmptySucceed(t *testing.T) {
	core := newTestCore(t)
	direct, err := core.Leases.Acquire(context.Background(), AcquireOptions{
		Resolve: ResolveOptions{Explicit: "direct"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if direct.Profile.ProxyURL != "" || !direct.Profile.Terminal || direct.Profile.ImageEgressReserved {
		t.Fatalf("direct lease = %+v", direct.Profile)
	}
	direct.Release()

	empty, err := core.Leases.Acquire(context.Background(), AcquireOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if empty.Profile.ProxyURL != "" || empty.Profile.ImageEgressReserved {
		t.Fatalf("empty lease = %+v", empty.Profile)
	}
	empty.Release()

	if _, err := core.Leases.Acquire(context.Background(), AcquireOptions{
		Resolve: ResolveOptions{Explicit: "group:missing"},
	}); !errors.Is(err, ErrNoProxyNode) {
		t.Fatalf("unresolved group = %v", err)
	}
	if _, err := core.Leases.Acquire(context.Background(), AcquireOptions{
		Resolve: ResolveOptions{Explicit: "profile:missing"},
	}); !errors.Is(err, ErrNoProxyNode) {
		t.Fatalf("unresolved profile = %v", err)
	}
}

func TestExplicitZeroConcurrencyUnlimited(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID: "zero",
		Nodes: []Node{{
			ID:                    "n",
			URL:                   "http://n:1",
			ImageConcurrencyLimit: 0,
			ImageConcurrencySet:   true,
		}},
	})
	group, _ := core.Registry.Group("zero")
	if group.Nodes[0].ImageConcurrencyLimit != 0 || !group.Nodes[0].ImageConcurrencySet {
		t.Fatalf("explicit 0 not preserved: %+v", group.Nodes[0])
	}
	var leases []*Lease
	for i := 0; i < 3; i++ {
		lease, err := core.Leases.Acquire(context.Background(), AcquireOptions{
			Resolve: ResolveOptions{Explicit: "group:zero"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if lease.Profile.ImageEgressReserved {
			t.Fatalf("unlimited node should not reserve: %+v", lease.Profile)
		}
		leases = append(leases, lease)
	}
	for _, lease := range leases {
		lease.Release()
	}
}

func TestEnabledFalseDisablesEntities(t *testing.T) {
	core := newTestCore(t)
	mustGroup(t, core, Group{
		ID:      "off",
		Enabled: BoolPtr(false),
		Nodes:   []Node{{ID: "n", URL: "http://off:1"}},
	})
	got, _ := core.Registry.Group("off")
	if got.IsEnabled() {
		t.Fatalf("group enabled:false must disable: %+v", got)
	}
	if _, err := core.Leases.Acquire(context.Background(), AcquireOptions{
		Resolve: ResolveOptions{Explicit: "group:off"},
	}); !errors.Is(err, ErrNoProxyNode) {
		t.Fatalf("disabled group err = %v", err)
	}

	mustNamed(t, core, NamedProfile{ID: "hidden", Proxy: "http://hidden:1", Enabled: BoolPtr(false)})
	named := core.Resolver.Resolve(ResolveOptions{Explicit: "profile:hidden"})
	if named.ProxyURL != "" || !named.Terminal {
		t.Fatalf("disabled named profile = %+v", named)
	}

	core.Registry.SetAccountGroup(AccountGroup{ID: "sales", Enabled: BoolPtr(false), Proxy: "http://sales:1"})
	core.Registry.SetDefaultReference("http://default:9")
	fallback := core.Resolver.Resolve(ResolveOptions{Account: AccountRef{GroupID: "sales"}})
	if fallback.ProxyURL != "http://default:9" {
		t.Fatalf("disabled account group should fallback, got %+v", fallback)
	}

	mustGroup(t, core, Group{
		ID: "mixed",
		Nodes: []Node{
			{ID: "dead", URL: "http://dead:1", Enabled: BoolPtr(false)},
			{ID: "live", URL: "http://live:1"},
		},
	})
	sel := core.Resolver.Resolve(ResolveOptions{Explicit: "group:mixed"})
	if sel.ProxyNodeID != "live" {
		t.Fatalf("disabled node should be skipped, got %+v", sel)
	}
}

func TestChineseGroupNameSlug(t *testing.T) {
	reg := NewGroupRegistry()
	group, err := reg.CreateGroup(Group{
		Name:  "华东出口",
		Nodes: []Node{{Name: "主节点", URL: "socks5://10.0.0.1:1080"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if group.ID != "华东出口" {
		t.Fatalf("chinese group id = %q", group.ID)
	}
	if group.Nodes[0].ID != "主节点" {
		t.Fatalf("chinese node id = %q", group.Nodes[0].ID)
	}
	loaded, ok := reg.Group("华东出口")
	if !ok || loaded.Name != "华东出口" {
		t.Fatalf("lookup chinese group = %+v ok=%v", loaded, ok)
	}
}

func TestSnapshotPublicRedactsSecrets(t *testing.T) {
	reg := NewGroupRegistry()
	if _, err := reg.UpsertGroup(Group{
		ID: "east",
		Nodes: []Node{{
			ID:  "n1",
			URL: "http://alice:s3cret@10.0.0.8:8080",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UpsertNamedProfile(NamedProfile{
		ID:    "office",
		Proxy: "socks5://bob:hunter2@127.0.0.1:1080",
	}); err != nil {
		t.Fatal(err)
	}
	reg.SetAccountGroup(AccountGroup{ID: "sales", Proxy: "http://carol:pw@1.1.1.1:9"})
	reg.SetDefaultReference("http://dave:token@2.2.2.2:9")
	reg.SetRuntime(RuntimeSettings{
		Enabled:          true,
		EgressMode:       EgressModeSingleProxy,
		ProxyURL:         "http://eve:pass@runtime:7000",
		ResourceProxyURL: "http://frank:pass@resource:7001",
		Clearance: ClearanceSettings{
			Enabled:         true,
			Mode:            ClearanceModeFlareSolverr,
			CFCookies:       "cf_clearance=secret-cookie",
			CFClearance:     "clearance-token",
			UserAgent:       "Mozilla/5.0 secret-ua",
			FlareSolverrURL: "http://solver:8191",
		},
	})
	raw, err := json.Marshal(reg.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"s3cret", "hunter2", "carol:pw", "dave:token", "eve:pass", "frank:pass", "secret-cookie", "clearance-token", "secret-ua", "http://solver:8191"} {
		if strings.Contains(text, secret) {
			t.Fatalf("snapshot json leaked %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("expected masked urls, got %s", text)
	}
}

func TestRuntimeResourceProxyAndLeaseCloseWakesWaiter(t *testing.T) {
	core := newTestCore(t)
	core.Registry.SetRuntime(RuntimeSettings{
		Enabled:          true,
		EgressMode:       EgressModeSingleProxy,
		ProxyURL:         "http://runtime:7000",
		ResourceProxyURL: "http://resource:7001",
	})
	plain := core.Resolver.Resolve(ResolveOptions{Upstream: true})
	if plain.ProxyURL != "http://runtime:7000" || plain.ProxySource != "runtime" {
		t.Fatalf("runtime proxy = %+v", plain)
	}
	resource := core.Resolver.Resolve(ResolveOptions{Upstream: true, Resource: true})
	if resource.ProxyURL != "http://resource:7001" || resource.ProxySource != "runtime_resource" {
		t.Fatalf("resource proxy = %+v", resource)
	}

	mustGroup(t, core, Group{
		ID: "pool",
		Nodes: []Node{{
			ID:                    "only",
			URL:                   "http://only:1",
			ImageConcurrencyLimit: 1,
		}},
	})
	opts := AcquireOptions{
		Resolve:   ResolveOptions{Explicit: "group:pool"},
		WaitEvery: 5 * time.Millisecond,
	}
	held, err := core.Leases.Acquire(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	errCh := make(chan error, 1)
	go func() {
		_, err := core.Leases.Acquire(context.Background(), opts)
		errCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	core.Leases.Close()
	if err := <-errCh; !errors.Is(err, ErrLeaseClosed) {
		t.Fatalf("close wake = %v", err)
	}
}

func newTestCore(t *testing.T) *Core {
	t.Helper()
	core := NewCore()
	t.Cleanup(func() { core.Leases.Close() })
	return core
}

func mustGroup(t *testing.T, core *Core, group Group) {
	t.Helper()
	if _, err := core.Registry.UpsertGroup(group); err != nil {
		t.Fatal(err)
	}
}

func mustNamed(t *testing.T, core *Core, profile NamedProfile) {
	t.Helper()
	if _, err := core.Registry.UpsertNamedProfile(profile); err != nil {
		t.Fatal(err)
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestRuntimeStatusPublicRedactsSecrets(t *testing.T) {
	reg := NewGroupRegistry()
	reg.SetRuntime(RuntimeSettings{
		Enabled:          true,
		EgressMode:       EgressModeSingleProxy,
		ProxyURL:         "http://eve:pass@runtime:7000",
		ResourceProxyURL: "http://frank:pass@resource:7001",
		Clearance: ClearanceSettings{
			Enabled:         true,
			Mode:            ClearanceModeFlareSolverr,
			CFCookies:       "cf_clearance=secret-cookie",
			CFClearance:     "clearance-token",
			UserAgent:       "Mozilla/5.0 secret-ua",
			FlareSolverrURL: "http://solver:8191",
		},
	})
	status := reg.RuntimeStatus()

	if !status.Enabled || status.EgressMode != EgressModeSingleProxy {
		t.Fatalf("status = %#v", status)
	}
	if status.ProxySource != "runtime" {
		t.Fatalf("proxy_source = %q", status.ProxySource)
	}
	if !status.HasProxy {
		t.Fatalf("has_proxy = %v", status.HasProxy)
	}
	if !status.ClearanceEnabled || status.ClearanceMode != ClearanceModeFlareSolverr {
		t.Fatalf("clearance = %#v", status)
	}
	if status.HasClearanceBundle || len(status.CachedClearanceHosts) != 0 {
		t.Fatalf("clearance bundle = %#v", status.CachedClearanceHosts)
	}

	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"eve:pass", "frank:pass", "secret-cookie", "clearance-token", "secret-ua", "http://solver:8191", "dave:token"} {
		if strings.Contains(text, secret) {
			t.Fatalf("runtime status json leaked %q: %s", secret, text)
		}
	}
	if !strings.Contains(status.EgressKey, "[REDACTED]@") {
		t.Fatalf("egress_key must be masked, got %q", status.EgressKey)
	}
}

func TestRuntimeStatusDirectWhenDisabled(t *testing.T) {
	reg := NewGroupRegistry() // runtime 默认 disabled + direct
	status := reg.RuntimeStatus()
	if status.Enabled {
		t.Fatalf("disabled runtime enabled = %v", status.Enabled)
	}
	if status.ProxySource != SourceDirect || status.EgressMode != EgressModeDirect {
		t.Fatalf("direct status = %#v", status)
	}
	if status.HasProxy {
		t.Fatalf("direct status has_proxy = %v", status.HasProxy)
	}
	if status.EgressKey != SourceDirect {
		t.Fatalf("direct egress_key = %q", status.EgressKey)
	}
}

func TestRuntimeStatusDefaultReferenceWinsOverRuntime(t *testing.T) {
	reg := NewGroupRegistry()
	reg.SetRuntime(RuntimeSettings{Enabled: true, EgressMode: EgressModeSingleProxy, ProxyURL: "http://eve:pass@runtime:7000"})
	reg.SetDefaultReference("http://dave:token@2.2.2.2:9")
	status := reg.RuntimeStatus()
	if status.ProxySource != "default" {
		t.Fatalf("proxy_source = %q", status.ProxySource)
	}
	if status.EgressLabel != "default" {
		t.Fatalf("egress_label = %q", status.EgressLabel)
	}
	if !status.HasProxy || strings.Contains(status.EgressKey, "dave:token") {
		t.Fatalf("status = %#v egress_key=%q", status, status.EgressKey)
	}
}

func TestResolverAccountGroupUnavailableFailClosedEvenWhenDefaultIsDirect(t *testing.T) {
	assertFailClosed := func(t *testing.T, label string, core *Core, opts ResolveOptions) {
		t.Helper()
		profile := core.Resolver.Resolve(opts)
		if !profile.RequiresProxy() {
			t.Fatalf("%s: expected RequiresProxy()==true, got %+v", label, profile)
		}
		if profile.IsExplicitDirect() {
			t.Fatalf("%s: must NOT fall back to explicit direct, got %+v", label, profile)
		}
		if !profile.UnresolvedTerminal() {
			t.Fatalf("%s: expected UnresolvedTerminal()==true, got %+v", label, profile)
		}
		proxyURL, reqProxy, err := profile.TransportProxy()
		if err == nil || !reqProxy || proxyURL != "" {
			t.Fatalf("%s: TransportProxy() = (%q, %v, %v), want error and requireProxy=true", label, proxyURL, reqProxy, err)
		}
		if !errors.Is(err, ErrProxyUnavailable) || !errors.Is(err, ErrProxyRequired) {
			t.Fatalf("%s: expected ErrProxyUnavailable/ErrProxyRequired, got %v", label, err)
		}
		if _, leaseErr := core.Leases.Acquire(context.Background(), AcquireOptions{Resolve: opts}); !errors.Is(leaseErr, ErrNoProxyNode) {
			t.Fatalf("%s: LeaseManager.Acquire expected ErrNoProxyNode, got %v", label, leaseErr)
		}
	}

	// (a) 账号组绑定了不可用代理组 + 默认出口为空 -> 拒绝出站
	t.Run("account_group_unavailable_empty_default", func(t *testing.T) {
		core := newTestCore(t)
		mustGroup(t, core, Group{
			ID:      "disabled-pool",
			Enabled: BoolPtr(false),
			Nodes:   []Node{{ID: "n1", URL: "http://n1:8080"}},
		})
		core.Registry.SetAccountGroup(AccountGroup{ID: "sales", Proxy: "group:disabled-pool"})
		core.Registry.SetDefaultReference("")
		assertFailClosed(t, "empty default", core, ResolveOptions{Account: AccountRef{GroupID: "sales"}, Upstream: true})
	})

	// (b) 账号组绑定了不可用代理组/配置/全节点冷却 + 默认出口为显式 "direct" -> 同样必须 fail-closed 拒绝出站
	t.Run("account_group_unavailable_explicit_direct_default", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
		core := NewCore()
		t.Cleanup(func() { core.Leases.Close() })
		core.Health = NewHealthTracker(HealthConfig{Cooldown: 5 * time.Minute, Now: func() time.Time { return now }})
		core.Selector = NewSelector(core.Health, func() time.Time { return now })
		core.Resolver = NewResolver(core.Registry, core.Selector)
		core.Leases = NewLeaseManager(core.Resolver, func() time.Time { return now })

		mustGroup(t, core, Group{
			ID:    "cool-pool",
			Nodes: []Node{{ID: "n1", URL: "http://n1:8080"}},
		})
		iso := Isolation{Channel: "chatgpt", Resource: "image"}
		core.Health.RecordFailure("cool-pool", "n1", iso, 100, "timeout")

		mustNamed(t, core, NamedProfile{ID: "off-profile", Proxy: "http://off:8080", Enabled: BoolPtr(false)})
		core.Registry.SetDefaultReference(SourceDirect)

		// 1. 代理组全节点冷却
		core.Registry.SetAccountGroup(AccountGroup{ID: "g-cool", Proxy: "group:cool-pool"})
		assertFailClosed(t, "cooled group + default direct", core, ResolveOptions{
			Account:   AccountRef{GroupID: "g-cool"},
			Isolation: iso,
			Upstream:  true,
		})

		// 2. 代理组不存在
		core.Registry.SetAccountGroup(AccountGroup{ID: "g-missing", Proxy: "group:does-not-exist"})
		assertFailClosed(t, "missing group + default direct", core, ResolveOptions{
			Account:  AccountRef{GroupID: "g-missing"},
			Upstream: true,
		})

		// 3. 命名代理配置禁用
		core.Registry.SetAccountGroup(AccountGroup{ID: "g-profile", Proxy: "profile:off-profile"})
		assertFailClosed(t, "disabled profile + default direct", core, ResolveOptions{
			Account:  AccountRef{GroupID: "g-profile"},
			Upstream: true,
		})

		// 4. 下层级 explicit 为 direct 时，同样不得覆盖高层级账号组的强制代理约束
		assertFailClosed(t, "missing group + explicit direct + default direct", core, ResolveOptions{
			Account:  AccountRef{GroupID: "g-missing"},
			Explicit: SourceDirect,
			Upstream: true,
		})
	})

	// (c) 高层级账号组代理不可用，但下层级 explicit 或 default 是有效代理 -> 允许经由有效代理承接
	t.Run("account_group_unavailable_falls_back_to_valid_lower_proxy", func(t *testing.T) {
		core := newTestCore(t)
		core.Registry.SetAccountGroup(AccountGroup{ID: "sales", Proxy: "group:missing"})
		core.Registry.SetDefaultReference(SourceDirect)

		viaExplicit := core.Resolver.Resolve(ResolveOptions{
			Account:  AccountRef{GroupID: "sales"},
			Explicit: "http://explicit-backup:8080",
			Upstream: true,
		})
		proxyURL, reqProxy, err := viaExplicit.TransportProxy()
		if err != nil || !reqProxy || proxyURL != "http://explicit-backup:8080" {
			t.Fatalf("explicit valid proxy fallback = (%q, %v, %v), profile=%+v", proxyURL, reqProxy, err, viaExplicit)
		}

		// 若 explicit 是 direct 但 default 有有效代理，则跳过 explicit direct 由 default 有效代理承接
		core.Registry.SetDefaultReference("http://default-backup:9090")
		viaDefault := core.Resolver.Resolve(ResolveOptions{
			Account:  AccountRef{GroupID: "sales"},
			Explicit: SourceDirect,
			Upstream: true,
		})
		proxyURL, reqProxy, err = viaDefault.TransportProxy()
		if err != nil || !reqProxy || proxyURL != "http://default-backup:9090" {
			t.Fatalf("default valid proxy fallback = (%q, %v, %v), profile=%+v", proxyURL, reqProxy, err, viaDefault)
		}
	})

	// (d) 高层级账号组自身显式指定 direct -> 正常直连放行
	t.Run("account_group_explicit_direct_still_allows_direct", func(t *testing.T) {
		core := newTestCore(t)
		core.Registry.SetAccountGroup(AccountGroup{ID: "direct-group", Proxy: SourceDirect})
		core.Registry.SetDefaultReference("http://default:9090")

		profile := core.Resolver.Resolve(ResolveOptions{
			Account:  AccountRef{GroupID: "direct-group"},
			Upstream: true,
		})
		proxyURL, reqProxy, err := profile.TransportProxy()
		if err != nil || reqProxy || proxyURL != "" || !profile.IsExplicitDirect() {
			t.Fatalf("explicit direct account group = (%q, %v, %v), profile=%+v", proxyURL, reqProxy, err, profile)
		}
	})
}
