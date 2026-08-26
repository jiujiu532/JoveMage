package proxy

import (
	"errors"
	"strings"
	"testing"
)

// 本文件覆盖 Phase C2 Proxy 域的纯函数：NormalizeProfileItem / NormalizeGroupItem
// 与 CheckDeleteReference 引用保护（账号/账号组/默认出口/fallback/runtime）。

func TestNormalizeProfileItemDerivesIDFromName(t *testing.T) {
	item, err := NormalizeProfileItem(ProfileInput{Name: "Office HQ", Proxy: "socks5://user:pw@host:1080", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if item["id"] != "office-hq" {
		t.Fatalf("id = %v", item["id"])
	}
	if item["name"] != "Office HQ" {
		t.Fatalf("name = %v", item["name"])
	}
	if item["proxy"] != "socks5h://user:pw@host:1080" {
		t.Fatalf("proxy = %v", item["proxy"])
	}
	if item["enabled"] != true {
		t.Fatalf("enabled = %v", item["enabled"])
	}
	if item["no_proxy"] != "" || item["notes"] != "" {
		t.Fatalf("no_proxy/notes = %#v", item)
	}
}

func TestNormalizeProfileItemRequiresIDOrName(t *testing.T) {
	_, err := NormalizeProfileItem(ProfileInput{})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected ValidationError, got %v", err)
	}
}

func TestNormalizeGroupItemDerivesNodeIDsAndClamps(t *testing.T) {
	item, err := NormalizeGroupItem(GroupInput{
		Name:     "East Pool",
		Strategy: "request_random",
		Nodes: []NodeInput{
			{Name: "Node A", URL: "http://a:8080", ImageConcurrencyLimit: 99999},
			{URL: "http://b:8080", ImageConcurrencyLimit: 3},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if item["id"] != "east-pool" {
		t.Fatalf("id = %v", item["id"])
	}
	if item["strategy"] != "request_random" {
		t.Fatalf("strategy = %v", item["strategy"])
	}
	nodes, ok := item["nodes"].([]any)
	if !ok || len(nodes) != 2 {
		t.Fatalf("nodes = %#v", item["nodes"])
	}
	first := nodes[0].(map[string]any)
	if first["id"] != "node-a" || first["name"] != "Node A" {
		t.Fatalf("first node = %#v", first)
	}
	// 99999 超上限 → clamp 到 MaxNodeImageConcurrency
	if first["image_concurrency_limit"] != MaxNodeImageConcurrency {
		t.Fatalf("first node clamp = %#v", first["image_concurrency_limit"])
	}
	second := nodes[1].(map[string]any)
	if second["id"] != "node-2" {
		t.Fatalf("second node fallback id = %#v", second["id"])
	}
	if second["image_concurrency_limit"] != 3 {
		t.Fatalf("second node concurrency = %#v", second["image_concurrency_limit"])
	}
}

func TestNormalizeGroupItemAssignsUniqueIDsForDuplicateNodeNames(t *testing.T) {
	item, err := NormalizeGroupItem(GroupInput{
		ID: "east",
		Nodes: []NodeInput{
			{Name: "Edge", URL: "http://one:8080"},
			{Name: "Edge", URL: "http://two:8080"},
			{ID: "edge-2", URL: "http://three:8080"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	nodes := item["nodes"].([]any)
	got := []string{
		nodes[0].(map[string]any)["id"].(string),
		nodes[1].(map[string]any)["id"].(string),
		nodes[2].(map[string]any)["id"].(string),
	}
	want := []string{"edge", "edge-2", "edge-2-2"}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("node ids = %v, want %v", got, want)
		}
	}
}

func TestCheckDeleteReferenceNone(t *testing.T) {
	raw := map[string]any{
		"proxy_groups": []any{map[string]any{"id": "east"}},
		"proxy_runtime": map[string]any{
			"proxy_url":          "http://runtime:7000",
			"resource_proxy_url": "http://resource:7001",
		},
	}
	if err := CheckDeleteReference(raw, nil, "profile", "office"); err != nil {
		t.Fatalf("unreferenced delete must pass: %v", err)
	}
	if err := CheckDeleteReference(raw, nil, "group", "west"); err != nil {
		t.Fatalf("unreferenced group delete must pass: %v", err)
	}
}

func TestCheckDeleteReferenceAccountProxy(t *testing.T) {
	raw := map[string]any{}
	accounts := []map[string]any{{"proxy": "profile:office"}, {"proxy": ""}}
	err := CheckDeleteReference(raw, accounts, "profile", "office")
	var reference *ReferenceError
	if !errors.As(err, &reference) {
		t.Fatalf("expected ReferenceError, got %v", err)
	}
	if reference.Kind != "profile" || reference.ID != "office" || reference.ReferencedBy != "account" {
		t.Fatalf("reference = %#v", reference)
	}
}

func TestCheckDeleteReferenceAccountGroupProxyGroupID(t *testing.T) {
	raw := map[string]any{
		"account_groups": []any{
			map[string]any{"id": "sales", "proxy": "", "proxy_group_id": "group:east"},
		},
	}
	err := CheckDeleteReference(raw, nil, "group", "east")
	var reference *ReferenceError
	if !errors.As(err, &reference) {
		t.Fatalf("expected ReferenceError, got %v", err)
	}
	if reference.ReferencedBy != "account_group" {
		t.Fatalf("referenced_by = %q", reference.ReferencedBy)
	}
}

func TestCheckDeleteReferenceDefaultAndFallback(t *testing.T) {
	for _, key := range []string{"proxy", "fallback_proxy"} {
		raw := map[string]any{key: "group:east"}
		err := CheckDeleteReference(raw, nil, "group", "east")
		var reference *ReferenceError
		if !errors.As(err, &reference) {
			t.Fatalf("%s: expected ReferenceError, got %v", key, err)
		}
		if reference.ReferencedBy != "default_proxy" {
			t.Fatalf("%s referenced_by = %q", key, reference.ReferencedBy)
		}
	}
	// basic.proxy 同样视为默认出口。
	raw := map[string]any{"basic": map[string]any{"proxy": "profile:office"}}
	err := CheckDeleteReference(raw, nil, "profile", "office")
	var reference *ReferenceError
	if !errors.As(err, &reference) {
		t.Fatalf("basic.proxy: expected ReferenceError, got %v", err)
	}
	if reference.ReferencedBy != "default_proxy" {
		t.Fatalf("basic.proxy referenced_by = %q", reference.ReferencedBy)
	}
}

func TestCheckDeleteReferenceRuntimeProxy(t *testing.T) {
	for _, key := range []string{"proxy_url", "resource_proxy_url"} {
		raw := map[string]any{"proxy_runtime": map[string]any{key: "profile:office"}}
		err := CheckDeleteReference(raw, nil, "profile", "office")
		var reference *ReferenceError
		if !errors.As(err, &reference) {
			t.Fatalf("%s: expected ReferenceError, got %v", key, err)
		}
		if reference.ReferencedBy != "runtime_proxy" {
			t.Fatalf("%s referenced_by = %q", key, reference.ReferencedBy)
		}
	}
}

func TestCheckDeleteReferencePrefixInsensitive(t *testing.T) {
	// 引用大小写/前缀归一化：Profile:OFFICE 应命中 profile:office。
	raw := map[string]any{}
	accounts := []map[string]any{{"proxy": "Profile:OFFICE"}}
	if err := CheckDeleteReference(raw, accounts, "profile", "office"); err == nil {
		t.Fatal("prefix-insensitive reference must be caught")
	}
	// 同前缀但不同 id 不拦截。
	raw = map[string]any{"proxy": "profile:other"}
	if err := CheckDeleteReference(raw, nil, "profile", "office"); err != nil {
		t.Fatalf("different id must pass: %v", err)
	}
}

func TestRegistryReloadFromConfigKeepsPointerAndReplacesState(t *testing.T) {
	registry := RegistryFromConfig(map[string]any{
		"proxy_profiles": []any{map[string]any{"id": "old", "proxy": "http://old:8080"}},
		"fallback_proxy": "profile:old",
	})
	original := registry
	registry.ReloadFromConfig(map[string]any{
		"proxy_profiles": []any{map[string]any{"id": "new", "proxy": "http://new:8080"}},
		"fallback_proxy": "profile:new",
	})
	if registry != original {
		t.Fatal("ReloadFromConfig must retain the registry pointer")
	}
	if _, ok := registry.NamedProfile("old"); ok {
		t.Fatal("old profile survived replacement")
	}
	if profile, ok := registry.NamedProfile("new"); !ok || profile.Proxy != "http://new:8080" {
		t.Fatalf("new profile = %+v ok=%v", profile, ok)
	}
	if got := registry.FallbackReference(); got != "profile:new" {
		t.Fatalf("fallback = %q", got)
	}
}

func TestRegistryFromConfigLoadsAndRedacts(t *testing.T) {
	raw := map[string]any{
		"proxy_profiles": []any{
			map[string]any{"id": "office", "name": "Office", "proxy": "http://alice:s3cret@10.0.0.8:8080", "enabled": true},
		},
		"proxy_groups": []any{
			map[string]any{
				"id": "east", "name": "East", "strategy": "round_robin", "enabled": true,
				"nodes": []any{map[string]any{"id": "n1", "name": "n1", "url": "http://bob:pw@10.0.0.9:8080", "enabled": true, "image_concurrency_limit": float64(4)}},
			},
		},
		"account_groups": []any{map[string]any{"id": "sales", "proxy": "group:east"}},
	}
	reg := RegistryFromConfig(raw)
	profiles := reg.NamedProfiles()
	if len(profiles) != 1 || profiles[0].ID != "office" || profiles[0].NoProxy != "" {
		t.Fatalf("profiles = %#v", profiles)
	}
	groups := reg.Groups()
	if len(groups) != 1 || groups[0].ID != "east" || groups[0].Strategy != "round_robin" {
		t.Fatalf("groups = %#v", groups)
	}
	if len(groups[0].Nodes) != 1 || groups[0].Nodes[0].ImageConcurrencyLimit != 4 {
		t.Fatalf("group nodes = %#v", groups[0].Nodes)
	}
	accountGroup, ok := reg.AccountGroup("sales")
	if !ok || accountGroup.Proxy != "group:east" {
		t.Fatalf("account_group = %#v ok=%v", accountGroup, ok)
	}
	// 公共投影必须脱敏 URL userinfo。
	snapshot := reg.Snapshot().Public()
	text := strings.Join([]string{snapshot.NamedProfiles[0].MaskedURL, snapshot.Groups[0].Nodes[0].MaskedURL}, " ")
	if strings.Contains(text, "s3cret") || strings.Contains(text, "bob:pw") {
		t.Fatalf("public projection leaked secret: %s", text)
	}
}
