package config

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jiujiu532/jovemage/internal/proxy"
)

// 本文件覆盖 Phase C2 Proxy 域写核心（internal/config/proxy_write.go）：
// upsert/delete profile 与 group 的 writeMu + generation/idempotency + 原子写 +
// read-back/checksum/BackupError degraded + 引用保护。

func TestUpsertProxyProfileWritesAndAdvancesGeneration(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	result, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Name: "Office", Proxy: "http://alice:s3cret@10.0.0.8:8080", Enabled: true, Notes: "main",
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %d / prev %d", result.Generation, result.PreviousGeneration)
	}
	if result.Profile == nil || cleanString(result.Profile["id"]) != "office" {
		t.Fatalf("profile = %#v", result.Profile)
	}
	if len(result.Profiles) != 1 {
		t.Fatalf("profiles = %#v", result.Profiles)
	}
	raw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	profiles := rawProxyList(raw["proxy_profiles"])
	if len(profiles) != 1 || cleanString(profiles[0]["proxy"]) != "http://alice:s3cret@10.0.0.8:8080" {
		t.Fatalf("on-disk profiles = %#v", profiles)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup missing after upsert: %v", err)
	}
	if _, err := os.Stat(path + ".generation.json"); !os.IsNotExist(err) {
		t.Fatalf("proxy write must not create .generation.json sidecar: %v", err)
	}
}

func TestUpsertProxyProfileUpdatesExistingByID(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`)
	result, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://new:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
	raw, _ := readSettingsPrimary(path)
	profiles := rawProxyList(raw["proxy_profiles"])
	if len(profiles) != 1 {
		t.Fatalf("profiles = %#v", profiles)
	}
	if cleanString(profiles[0]["proxy"]) != "http://new:8080" {
		t.Fatalf("proxy not updated: %#v", profiles[0])
	}
	// name 缺省时沿用 id
	if cleanString(profiles[0]["name"]) != "office" {
		t.Fatalf("name = %#v", profiles[0]["name"])
	}
}

func TestUpsertProxyProfilePreservesUnknownFields(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":"","python_extension":{"keep":true},"custom_label":"legacy"}]}`)
	result, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://new:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Profile == nil || cleanString(result.Profile["proxy"]) != "http://new:8080" {
		t.Fatalf("result profile = %#v", result.Profile)
	}
	raw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	profiles := rawProxyList(raw["proxy_profiles"])
	if len(profiles) != 1 {
		t.Fatalf("profiles = %#v", profiles)
	}
	if profiles[0]["custom_label"] != "legacy" {
		t.Fatalf("unknown scalar field lost: %#v", profiles[0])
	}
	extension, ok := profiles[0]["python_extension"].(map[string]any)
	if !ok || extension["keep"] != true {
		t.Fatalf("unknown object field lost: %#v", profiles[0])
	}
}

func TestUpsertProxyProfileCreateOnlyConflict(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`)
	_, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", CreateOnly: true,
	}, ProxyWriteMeta{}, "admin")
	var validation *ProxyValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected ProxyValidationError, got %v", err)
	}
}

func TestUpsertProxyGroupWritesNodesAndClamps(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	result, err := store.UpsertProxyGroup(context.Background(), proxy.GroupInput{
		ID: "east", Name: "East", Strategy: "request_random", RotationIntervalMinutes: 10,
		Enabled: true,
		Nodes: []proxy.NodeInput{
			{ID: "n1", URL: "http://node:8080", ImageConcurrencyLimit: 99999},
		},
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Group == nil || cleanString(result.Group["id"]) != "east" {
		t.Fatalf("group = %#v", result.Group)
	}
	if len(result.Groups) != 1 {
		t.Fatalf("groups = %#v", result.Groups)
	}
	raw, _ := readSettingsPrimary(path)
	groups := rawProxyList(raw["proxy_groups"])
	if len(groups) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	group := groups[0]
	if asString(group["strategy"]) != "request_random" {
		t.Fatalf("strategy = %#v", group["strategy"])
	}
	nodes, _ := group["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("nodes = %#v", group["nodes"])
	}
	node := nodes[0].(map[string]any)
	// 99999 超上限 → clamp 到 MaxNodeImageConcurrency=10000
	if asInt(node["image_concurrency_limit"], -1) != proxy.MaxNodeImageConcurrency {
		t.Fatalf("image_concurrency_limit = %#v, want %d", node["image_concurrency_limit"], proxy.MaxNodeImageConcurrency)
	}
	if asString(node["url"]) != "http://node:8080" {
		t.Fatalf("node url = %#v", node["url"])
	}
}

func TestDeleteProxyProfileNotFound(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k"}`)
	_, err := store.DeleteProxyProfile(context.Background(), "ghost", nil, ProxyWriteMeta{}, "admin")
	var notFound *ProxyNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("expected ProxyNotFoundError, got %v", err)
	}
	if notFound.Kind != "profile" || notFound.ID != "ghost" {
		t.Fatalf("notFound = %#v", notFound)
	}
}

func TestDeleteProxyProfileReferenceProtectedByAccount(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`)
	accounts := []map[string]any{{"access_token": "tok", "proxy": "profile:office"}}
	_, err := store.DeleteProxyProfile(context.Background(), "office", accounts, ProxyWriteMeta{}, "admin")
	var reference *proxy.ReferenceError
	if !errors.As(err, &reference) {
		t.Fatalf("expected ReferenceError, got %v", err)
	}
	if reference.ReferencedBy != "account" {
		t.Fatalf("referenced_by = %q", reference.ReferencedBy)
	}
	// 文件不变
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["proxy_profiles"])) != 1 {
		t.Fatalf("profile must not be deleted: %#v", raw["proxy_profiles"])
	}
}

func TestDeleteProxyGroupReferenceProtectedByAccountGroup(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_groups":[{"id":"east","name":"East","strategy":"request_random","enabled":true,"nodes":[]}],"account_groups":[{"id":"sales","proxy":"group:east"}]}`)
	_, err := store.DeleteProxyGroup(context.Background(), "east", nil, ProxyWriteMeta{}, "admin")
	var reference *proxy.ReferenceError
	if !errors.As(err, &reference) {
		t.Fatalf("expected ReferenceError, got %v", err)
	}
	if reference.ReferencedBy != "account_group" {
		t.Fatalf("referenced_by = %q", reference.ReferencedBy)
	}
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["proxy_groups"])) != 1 {
		t.Fatalf("group must not be deleted: %#v", raw["proxy_groups"])
	}
}

func TestDeleteProxyProfileSucceedsWithoutReferences(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""},{"id":"spare","name":"Spare","proxy":"","enabled":true,"notes":""}]}`)
	result, err := store.DeleteProxyProfile(context.Background(), "office", nil, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Deleted != "office" {
		t.Fatalf("deleted = %q", result.Deleted)
	}
	if len(result.Profiles) != 1 || cleanString(result.Profiles[0]["id"]) != "spare" {
		t.Fatalf("profiles = %#v", result.Profiles)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["proxy_profiles"])) != 1 {
		t.Fatalf("on-disk profiles = %#v", raw["proxy_profiles"])
	}
}

func TestProxyWriteGenerationConflict(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	gen := uint64(99)
	_, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{ExpectedGeneration: &gen}, "admin")
	var conflict *GenerationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected GenerationConflictError, got %v", err)
	}
	if conflict.Expected != 99 || conflict.Current != 0 {
		t.Fatalf("conflict = %#v", conflict)
	}
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["proxy_profiles"])) != 0 {
		t.Fatalf("file must be unchanged on conflict: %#v", raw["proxy_profiles"])
	}
}

func TestProxyWriteIdempotencyReplayAndConflict(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	key := "proxy-op-1"
	item := proxy.ProfileInput{ID: "office", Proxy: "http://x:8080", Enabled: true}

	first, err := store.UpsertProxyProfile(context.Background(), item, ProxyWriteMeta{IdempotencyKey: key}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if first.Idempotent {
		t.Fatal("first call must not be marked idempotent")
	}
	if first.Generation != 1 {
		t.Fatalf("first generation = %d", first.Generation)
	}

	// 同 key 同 actor 同指纹：幂等重放，不重复写。
	second, err := store.UpsertProxyProfile(context.Background(), item, ProxyWriteMeta{IdempotencyKey: key}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !second.Idempotent {
		t.Fatal("replay must be marked idempotent")
	}
	if second.Generation != 1 {
		t.Fatalf("replay generation = %d, must not advance", second.Generation)
	}
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["proxy_profiles"])) != 1 {
		t.Fatalf("replay must not duplicate: %#v", raw["proxy_profiles"])
	}

	// 同 key 不同 actor：冲突。
	_, err = store.UpsertProxyProfile(context.Background(), item, ProxyWriteMeta{IdempotencyKey: key}, "other")
	var idem *IdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("expected IdempotencyConflictError, got %v", err)
	}
}

func TestUpsertProxyProfileValidationError(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k"}`)
	_, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{}, ProxyWriteMeta{}, "admin")
	var validation *proxy.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected proxy.ValidationError, got %v", err)
	}
}

func TestProxyWriteDegradedWhenBackupFails(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	// `.bak` 目标是目录：主文件替换成功后备份写失败 → BackupError → degraded。
	if err := os.Mkdir(path+".bak", 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatalf("degraded write must return a result, not an error: %v", err)
	}
	if !result.Degraded {
		t.Fatal("backup failure must be marked degraded")
	}
	// 主文件仍然成功替换并 read-back 校验通过。
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["proxy_profiles"])) != 1 {
		t.Fatalf("primary profiles = %#v", raw["proxy_profiles"])
	}
}

func TestProxyWriteReloadsExternalChanges(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`)
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","proxy_profiles":[{"id":"external","name":"External","proxy":"http://ext:8080","enabled":true,"notes":""}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store.loadedMtimeNs = 0

	result, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "new", Proxy: "http://new:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	profiles := rawProxyList(raw["proxy_profiles"])
	if len(profiles) != 2 {
		t.Fatalf("profiles = %#v", profiles)
	}
	if cleanString(profiles[0]["id"]) != "external" {
		t.Fatalf("external profile must be preserved first: %#v", profiles[0])
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
}

func TestProxyProfilesGroupsReadRaw(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"a","name":"A","proxy":"http://a:8080","enabled":true,"notes":""}],"proxy_groups":[{"id":"g","name":"G","strategy":"request_random","enabled":true,"nodes":[]}]}`)
	if profiles := store.ProxyProfiles(); len(profiles) != 1 || cleanString(profiles[0]["id"]) != "a" {
		t.Fatalf("ProxyProfiles = %#v", profiles)
	}
	if groups := store.ProxyGroups(); len(groups) != 1 || cleanString(groups[0]["id"]) != "g" {
		t.Fatalf("ProxyGroups = %#v", groups)
	}
	// nil 路径 Store 的 ProxyProfiles/ProxyGroups 不 panic
	pathless, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if profiles := pathless.ProxyProfiles(); len(profiles) != 0 {
		t.Fatalf("pathless ProxyProfiles = %#v", profiles)
	}
	if groups := pathless.ProxyGroups(); len(groups) != 0 {
		t.Fatalf("pathless ProxyGroups = %#v", groups)
	}
}
