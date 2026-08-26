package proxy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestLoadGroupRegistryParsesAllSections(t *testing.T) {
	raw := map[string]any{
		"proxy_profiles": []any{
			map[string]any{
				"id": "office", "name": "Office", "proxy": "http://user:pass@office:8080",
				"enabled": true, "notes": "main office",
			},
			map[string]any{ // name-only profile 也应收敛为 slug id
				"name": "Backup Exit", "proxy": "socks5://backup:1080",
			},
		},
		"proxy_groups": []any{
			map[string]any{
				"id": "east", "name": "East", "strategy": "round_robin",
				"rotation_interval_minutes": 5, "enabled": true,
				"nodes": []any{
					map[string]any{"id": "n1", "name": "N1", "url": "socks://10.0.0.1:1080", "image_concurrency_limit": 4},
					map[string]any{"name": "N2", "url": "http://n2:1"},
					map[string]any{"name": "N3", "url": "http://n3:1", "image_concurrency": 7},
					map[string]any{"name": "N4", "url": "http://n4:1", "max_image_concurrency": 9},
				},
			},
		},
		"account_groups": []any{
			map[string]any{"id": "sales", "enabled": true, "proxy": "group:east", "notes": "sales"},
			map[string]any{"id": "finance", "enabled": false, "proxy_group_id": "east"},
		},
		"proxy":          "http://default:9090",
		"fallback_proxy": "group:east",
		"proxy_runtime": map[string]any{
			"enabled": true, "egress_mode": "single_proxy",
			"proxy_url": "http://runtime:7000", "resource_proxy_url": "http://resource:7001",
			"skip_ssl_verify":            true,
			"reset_session_status_codes": []any{403, 500, 403},
			"clearance": map[string]any{
				"enabled": true, "mode": "flaresolverr", "cf_cookies": "a=b", "cf_clearance": "tok",
				"user_agent": "UA", "flaresolverr_url": "http://solver:8191",
				"timeout_sec": 30, "refresh_interval": 120,
			},
		},
	}

	reg := LoadGroupRegistry(raw)

	profiles := reg.NamedProfiles()
	if len(profiles) != 2 {
		t.Fatalf("profiles = %d, want 2", len(profiles))
	}
	byID := map[string]NamedProfile{}
	for _, p := range profiles {
		byID[p.ID] = p
	}
	if office, ok := byID["office"]; !ok {
		t.Fatalf("missing office profile: %#v", byID)
	} else if office.Proxy != "http://user:pass@office:8080" {
		t.Fatalf("office proxy = %q", office.Proxy)
	}
	if backup, ok := byID["backup-exit"]; !ok {
		t.Fatalf("missing name-derived profile id backup-exit: %#v", byID)
	} else if backup.Proxy != "socks5h://backup:1080" {
		t.Fatalf("backup proxy = %q", backup.Proxy)
	}

	groups := reg.Groups()
	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(groups))
	}
	group := groups[0]
	if group.ID != "east" || group.Strategy != StrategyRoundRobin || group.RotationIntervalMinutes != 5 {
		t.Fatalf("group = %+v", group)
	}
	if len(group.Nodes) != 4 {
		t.Fatalf("nodes = %d, want 4", len(group.Nodes))
	}
	if group.Nodes[0].URL != "socks5h://10.0.0.1:1080" {
		t.Fatalf("node0 url = %q", group.Nodes[0].URL)
	}
	if group.Nodes[0].ImageConcurrencyLimit != 4 || !group.Nodes[0].ImageConcurrencySet {
		t.Fatalf("node0 concurrency = %+v", group.Nodes[0])
	}
	if group.Nodes[1].ImageConcurrencyLimit != DefaultNodeImageConcurrency || group.Nodes[1].ImageConcurrencySet {
		t.Fatalf("node1 should use default concurrency, got %+v", group.Nodes[1])
	}
	if group.Nodes[2].ImageConcurrencyLimit != 7 || !group.Nodes[2].ImageConcurrencySet {
		t.Fatalf("node2 image_concurrency alias = %+v", group.Nodes[2])
	}
	if group.Nodes[3].ImageConcurrencyLimit != 9 || !group.Nodes[3].ImageConcurrencySet {
		t.Fatalf("node3 max_image_concurrency alias = %+v", group.Nodes[3])
	}

	accountGroups := reg.Snapshot().AccountGroups
	if len(accountGroups) != 2 {
		t.Fatalf("account groups = %d, want 2", len(accountGroups))
	}
	sales, ok := reg.AccountGroup("sales")
	if !ok || !sales.IsEnabled() || sales.Proxy != "group:east" {
		t.Fatalf("sales account group = %+v ok=%v", sales, ok)
	}
	finance, ok := reg.AccountGroup("finance")
	if !ok || finance.IsEnabled() {
		t.Fatalf("finance account group = %+v ok=%v", finance, ok)
	}
	if finance.ProxyGroupID != "east" {
		t.Fatalf("finance proxy_group_id = %q", finance.ProxyGroupID)
	}

	if got := reg.DefaultReference(); got != "http://default:9090" {
		t.Fatalf("default ref = %q", got)
	}
	if got := reg.FallbackReference(); got != "group:east" {
		t.Fatalf("fallback ref = %q", got)
	}

	runtime := reg.Runtime()
	if !runtime.Enabled || runtime.EgressMode != EgressModeSingleProxy || !runtime.SkipSSLVerify {
		t.Fatalf("runtime = %+v", runtime)
	}
	if runtime.ProxyURL != "http://runtime:7000" || runtime.ResourceProxyURL != "http://resource:7001" {
		t.Fatalf("runtime urls = %q / %q", runtime.ProxyURL, runtime.ResourceProxyURL)
	}
	if !reflect.DeepEqual(runtime.ResetSessionStatusCodes, []int{403, 500}) {
		t.Fatalf("reset codes = %v", runtime.ResetSessionStatusCodes)
	}
	if !runtime.Clearance.Enabled || runtime.Clearance.Mode != ClearanceModeFlareSolverr {
		t.Fatalf("clearance = %+v", runtime.Clearance)
	}
	if runtime.Clearance.CFCookies != "a=b" || runtime.Clearance.CFClearance != "tok" {
		t.Fatalf("clearance secrets = %q/%q", runtime.Clearance.CFCookies, runtime.Clearance.CFClearance)
	}
	if runtime.Clearance.TimeoutSec != 30 || runtime.Clearance.RefreshInterval != 120 {
		t.Fatalf("clearance timers = %+v", runtime.Clearance)
	}
}

func TestLoadGroupRegistryEmptyAndNil(t *testing.T) {
	for _, raw := range []map[string]any{nil, {}} {
		reg := LoadGroupRegistry(raw)
		if len(reg.NamedProfiles()) != 0 || len(reg.Groups()) != 0 || len(reg.Snapshot().AccountGroups) != 0 {
			t.Fatalf("empty registry should have no entities: %#v", reg.Snapshot())
		}
		if reg.DefaultReference() != "" || reg.FallbackReference() != "" {
			t.Fatalf("empty refs = %q/%q", reg.DefaultReference(), reg.FallbackReference())
		}
		runtime := reg.Runtime()
		if runtime.Enabled || runtime.EgressMode != EgressModeDirect {
			t.Fatalf("empty runtime = %+v", runtime)
		}
		if !reflect.DeepEqual(runtime.ResetSessionStatusCodes, []int{403}) {
			t.Fatalf("empty reset codes = %v", runtime.ResetSessionStatusCodes)
		}
	}
}

func TestLoadGroupRegistrySkipsInvalidEntries(t *testing.T) {
	raw := map[string]any{
		"proxy_profiles": []any{
			"not-a-map",
			map[string]any{"id": "", "name": "", "proxy": ""},
			map[string]any{"id": "good", "proxy": "http://good:8080"},
			nil,
		},
		"proxy_groups": []any{
			map[string]any{"id": "", "name": ""},
			map[string]any{
				"id": "g", "nodes": []any{
					"junk",
					map[string]any{"id": "n", "url": "http://n:1"},
				},
			},
		},
		"account_groups": []any{
			map[string]any{"id": "", "proxy": "http://x:1"},
			map[string]any{"id": "ag", "proxy": "http://ag:1"},
		},
	}
	reg := LoadGroupRegistry(raw)
	profiles := reg.NamedProfiles()
	if len(profiles) != 1 || profiles[0].ID != "good" {
		t.Fatalf("profiles = %#v", profiles)
	}
	groups := reg.Groups()
	if len(groups) != 1 || len(groups[0].Nodes) != 1 || groups[0].Nodes[0].ID != "n" {
		t.Fatalf("groups = %#v", groups)
	}
	accountGroups := reg.Snapshot().AccountGroups
	if len(accountGroups) != 1 || accountGroups[0].ID != "ag" {
		t.Fatalf("account groups = %#v", accountGroups)
	}
}

func TestLoadGroupRegistryDoesNotMutateInput(t *testing.T) {
	raw := map[string]any{
		"proxy_profiles": []any{map[string]any{"id": "p", "proxy": "http://p:1"}},
		"proxy_groups": []any{map[string]any{
			"id": "g", "nodes": []any{map[string]any{"id": "n", "url": "http://n:1"}},
		}},
		"proxy": "http://default:1", "fallback_proxy": "group:g",
		"proxy_runtime": map[string]any{"enabled": true, "egress_mode": "single_proxy"},
	}
	before := cloneRawForTest(raw)
	_ = LoadGroupRegistry(raw)
	if !reflect.DeepEqual(before, raw) {
		t.Fatal("loader must not mutate the input raw map")
	}
}

func TestLoadGroupRegistryKeepsRawInternallyAndPublicRedacts(t *testing.T) {
	raw := map[string]any{
		"proxy_profiles": []any{
			map[string]any{"id": "office", "proxy": "socks5://bob:hunter2@127.0.0.1:1080"},
		},
		"proxy_groups": []any{
			map[string]any{
				"id": "east",
				"nodes": []any{
					map[string]any{"id": "n1", "url": "http://alice:s3cret@10.0.0.8:8080"},
				},
			},
		},
		"account_groups": []any{
			map[string]any{"id": "sales", "proxy": "http://carol:pw@1.1.1.1:9"},
		},
		"proxy":          "http://dave:token@2.2.2.2:9",
		"fallback_proxy": "http://erin:pass@3.3.3.3:9",
		"proxy_runtime": map[string]any{
			"enabled": true, "egress_mode": "single_proxy",
			"proxy_url": "http://eve:pass@runtime:7000",
			"clearance": map[string]any{
				"enabled": true, "mode": "flaresolverr", "cf_cookies": "cf_clearance=secret-cookie",
				"cf_clearance": "clearance-token", "flaresolverr_url": "http://solver:8191",
			},
		},
	}
	reg := LoadGroupRegistry(raw)

	// 内部必须保留原始 URL（admin-only 编辑读取兼容：不因装载而丢失 userinfo）。
	if got, ok := reg.NamedProfile("office"); !ok || !strings.Contains(got.Proxy, "hunter2") {
		t.Fatalf("registry must keep raw profile url: %+v ok=%v", got, ok)
	}
	if got, _ := reg.Group("east"); !strings.Contains(got.Nodes[0].URL, "s3cret") {
		t.Fatalf("registry must keep raw node url: %+v", got.Nodes[0])
	}
	if got, _ := reg.AccountGroup("sales"); !strings.Contains(got.Proxy, "carol:pw") {
		t.Fatalf("registry must keep raw account-group proxy: %+v", got)
	}
	if !strings.Contains(reg.DefaultReference(), "dave:token") {
		t.Fatalf("registry must keep raw default ref: %q", reg.DefaultReference())
	}
	if !strings.Contains(reg.FallbackReference(), "erin:pass") {
		t.Fatalf("registry must keep raw fallback ref: %q", reg.FallbackReference())
	}
	if !strings.Contains(reg.Runtime().ProxyURL, "eve:pass") {
		t.Fatalf("registry must keep raw runtime url: %q", reg.Runtime().ProxyURL)
	}

	// public 投影必须脱敏。
	rawJSON, err := json.Marshal(reg.Snapshot().Public())
	if err != nil {
		t.Fatal(err)
	}
	text := string(rawJSON)
	for _, secret := range []string{
		"hunter2", "s3cret", "carol:pw", "dave:token", "erin:pass", "eve:pass",
		"secret-cookie", "clearance-token", "http://solver:8191",
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("public snapshot leaked %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("expected masked urls, got %s", text)
	}
	var public PublicRegistrySnapshot
	if err := json.Unmarshal(rawJSON, &public); err != nil {
		t.Fatal(err)
	}
	if public.FallbackRef == "" || strings.Contains(public.FallbackRef, "erin:pass") {
		t.Fatalf("fallback_ref must be masked, got %q", public.FallbackRef)
	}
}

func TestLoadGroupRegistryLoadedRegistryResolvesOffline(t *testing.T) {
	raw := map[string]any{
		"proxy_profiles": []any{
			map[string]any{"id": "office", "proxy": "http://office:8080"},
		},
		"proxy_groups": []any{
			map[string]any{
				"id": "east", "nodes": []any{
					map[string]any{"id": "n1", "url": "http://east:1080"},
				},
			},
		},
		"account_groups": []any{
			map[string]any{"id": "sales", "proxy": "group:east"},
		},
		"proxy": "http://default:9090",
	}
	reg := LoadGroupRegistry(raw)
	core := NewCore()
	core.Registry = reg
	core.Resolver = NewResolver(reg, core.Selector)

	profile := core.Resolver.Resolve(ResolveOptions{Explicit: "profile:office"})
	if profile.ProxyURL != "http://office:8080" || profile.ProxySource != "explicit_profile" {
		t.Fatalf("profile resolve = %+v", profile)
	}
	group := core.Resolver.Resolve(ResolveOptions{Explicit: "group:east"})
	if group.ProxyURL != "http://east:1080" || group.ProxyGroupID != "east" {
		t.Fatalf("group resolve = %+v", group)
	}
	account := core.Resolver.Resolve(ResolveOptions{Account: AccountRef{GroupID: "sales"}})
	if account.ProxyURL != "http://east:1080" || account.ProxySource != "account_group_group" {
		t.Fatalf("account group resolve = %+v", account)
	}
	def := core.Resolver.Resolve(ResolveOptions{Upstream: true})
	if def.ProxyURL != "http://default:9090" || def.ProxySource != "default" {
		t.Fatalf("default resolve = %+v", def)
	}
	// 全程纯内存解析，无网络请求、无文件写入。
}

func TestLoadGroupRegistryAcceptsStringNumbers(t *testing.T) {
	raw := map[string]any{
		"proxy_groups": []any{map[string]any{
			"id": "east", "rotation_interval_minutes": "5",
			"nodes": []any{map[string]any{"id": "n1", "url": "http://n:1", "image_concurrency_limit": "4"}},
		}},
	}
	group, ok := LoadGroupRegistry(raw).Group("east")
	if !ok {
		t.Fatal("missing group")
	}
	if group.RotationIntervalMinutes != 5 || len(group.Nodes) != 1 || group.Nodes[0].ImageConcurrencyLimit != 4 {
		t.Fatalf("string numeric fields = %+v", group)
	}
}

func TestLoadGroupRegistryAcceptsNativeTypedSlices(t *testing.T) {
	// 直接以 Go 原生类型（[]map[string]any / []int / []string）构造 raw，
	// 不经 JSON 解码：loader 对两种形态都要容忍。
	raw := map[string]any{
		"proxy_profiles": []map[string]any{
			{"id": "p", "proxy": "http://p:1"},
		},
		"proxy_groups": []map[string]any{
			{"id": "g", "nodes": []map[string]any{
				{"id": "n", "url": "http://n:1"},
			}},
		},
		"account_groups": []map[string]any{
			{"id": "ag", "proxy": "http://ag:1"},
		},
		"proxy_runtime": map[string]any{
			"enabled":                    true,
			"reset_session_status_codes": []int{403, 500, 403},
		},
		"proxy":          "http://default:1",
		"fallback_proxy": "group:g",
	}
	reg := LoadGroupRegistry(raw)
	if len(reg.NamedProfiles()) != 1 || reg.NamedProfiles()[0].ID != "p" {
		t.Fatalf("native profiles = %#v", reg.NamedProfiles())
	}
	if len(reg.Groups()) != 1 || len(reg.Groups()[0].Nodes) != 1 {
		t.Fatalf("native groups = %#v", reg.Groups())
	}
	if len(reg.Snapshot().AccountGroups) != 1 {
		t.Fatalf("native account groups = %#v", reg.Snapshot().AccountGroups)
	}
	runtime := reg.Runtime()
	if !runtime.Enabled || !reflect.DeepEqual(runtime.ResetSessionStatusCodes, []int{403, 500}) {
		t.Fatalf("native runtime = %+v", runtime)
	}
	if reg.DefaultReference() != "http://default:1" || reg.FallbackReference() != "group:g" {
		t.Fatalf("native refs = %q/%q", reg.DefaultReference(), reg.FallbackReference())
	}
}

func cloneRawForTest(raw map[string]any) map[string]any {
	rawJSON, err := json.Marshal(raw)
	if err != nil {
		panic(err)
	}
	var out map[string]any
	if err := json.Unmarshal(rawJSON, &out); err != nil {
		panic(err)
	}
	return out
}
