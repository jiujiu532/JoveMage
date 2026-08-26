package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newFileStore 在临时目录写 config.json 并加载，供 Update 写路径测试。
func newFileStore(t *testing.T, body string) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

func TestFilterSettingsPatchWhitelist(t *testing.T) {
	filtered := FilterSettingsPatch(map[string]any{
		"base_url":        "http://x",
		"unknown_key":     1,
		"firefly_enabled": true,
	})
	if len(filtered) != 2 {
		t.Fatalf("filtered len = %d: %#v", len(filtered), filtered)
	}
	if _, ok := filtered["unknown_key"]; ok {
		t.Fatalf("unknown key must be dropped: %#v", filtered)
	}
	if _, ok := filtered["base_url"]; !ok {
		t.Fatalf("base_url must be kept: %#v", filtered)
	}
	if _, ok := filtered["firefly_enabled"]; !ok {
		t.Fatalf("firefly_enabled must be kept: %#v", filtered)
	}
}

func TestUpdateEmptyPatchDoesNotWrite(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	before, _ := os.ReadFile(path)

	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 0 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %d / prev %d", result.Generation, result.PreviousGeneration)
	}
	if result.ApplyMode != ApplyModeHot {
		t.Fatalf("apply_mode = %q", result.ApplyMode)
	}
	if result.Idempotent {
		t.Fatal("empty patch must not be idempotent replay")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("empty patch must not write config.json")
	}
}

func TestUpdateOnlyUnknownKeysIsNoop(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	before, _ := os.ReadFile(path)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"totally_unknown": 1,
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("unknown-only patch must not write config.json")
	}
}

func TestUpdateFlatMergeWritesAndReloads(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old","image_retention_days":5}`)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url":             "http://new",
		"image_retention_days": 15,
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %d / prev %d", result.Generation, result.PreviousGeneration)
	}
	if result.Degraded {
		t.Fatal("clean write must not be degraded")
	}

	raw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw["base_url"] != "http://new" {
		t.Fatalf("base_url on disk = %#v", raw["base_url"])
	}
	if asInt(raw["image_retention_days"], 0) != 15 {
		t.Fatalf("image_retention_days on disk = %#v", raw["image_retention_days"])
	}

	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BaseURL() != "http://new" {
		t.Fatalf("reloaded base_url = %q", reloaded.BaseURL())
	}
}

func TestUpdateChannelsOneLevelMerge(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","channels":{"firefly":{"enabled":true,"poll_interval_sec":3},"chatgpt":{"enabled":true}}}`)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"channels": map[string]any{"firefly": map[string]any{"enabled": false}},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	channels := mapOf(result.Config["channels"])
	if channels == nil {
		t.Fatalf("channels missing: %#v", result.Config)
	}
	firefly := mapOf(channels["firefly"])
	if firefly == nil {
		t.Fatalf("firefly channel missing: %#v", channels)
	}
	if asBool(firefly["enabled"], true) != false {
		t.Fatalf("firefly.enabled = %#v", firefly["enabled"])
	}
	if asInt(firefly["poll_interval_sec"], 0) != 3 {
		t.Fatalf("firefly.poll_interval_sec lost: %#v", firefly)
	}
	if _, ok := channels["chatgpt"]; !ok {
		t.Fatalf("chatgpt channel lost: %#v", channels)
	}
	// 磁盘读回同样保留
	raw, _ := readSettingsPrimary(path)
	rawFirefly := mapOf(mapOf(raw["channels"])["firefly"])
	if asBool(rawFirefly["enabled"], true) != false {
		t.Fatalf("disk firefly.enabled = %#v", rawFirefly)
	}
	if asInt(rawFirefly["poll_interval_sec"], 0) != 3 {
		t.Fatalf("disk firefly.poll_interval_sec lost: %#v", rawFirefly)
	}
}

func TestUpdateTurnstileOnlySolverURLs(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","turnstile":{"solver_urls":["http://old:5072"]}}`)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"turnstile": map[string]any{"solver_urls": "http://new:5072", "capsolver_key": "secret"},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	turnstile := mapOf(result.Config["turnstile"])
	if turnstile == nil {
		t.Fatalf("turnstile missing: %#v", result.Config)
	}
	if _, ok := turnstile["capsolver_key"]; ok {
		t.Fatalf("turnstile legacy key must not be written: %#v", turnstile)
	}
	urls := normalizeSolverURLs(turnstile["solver_urls"])
	if len(urls) != 1 || urls[0] != "http://new:5072" {
		t.Fatalf("solver_urls = %#v", urls)
	}
}

func TestUpdatePreservesMaskedSecrets(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","backup":{"enabled":true,"secret_access_key":"real-secret","passphrase":"real-pass"}}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"backup": map[string]any{
			"enabled":               false,
			"secret_access_key":     SecretSentinel,
			"has_secret_access_key": true,
			"passphrase":            "",
			"has_passphrase":        true,
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	backup := mapOf(raw["backup"])
	if asString(backup["secret_access_key"]) != "real-secret" {
		t.Fatalf("secret_access_key must be preserved: %#v", backup)
	}
	if asString(backup["passphrase"]) != "real-pass" {
		t.Fatalf("passphrase must be preserved: %#v", backup)
	}
	if _, ok := backup["has_secret_access_key"]; ok {
		t.Fatalf("has_* flag must be popped from raw: %#v", backup)
	}
	if asBool(backup["enabled"], true) != false {
		t.Fatalf("enabled must still apply: %#v", backup)
	}

	// 显式新值覆盖旧值。
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"backup": map[string]any{"secret_access_key": "new-secret"},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = readSettingsPrimary(path)
	if asString(mapOf(raw["backup"])["secret_access_key"]) != "new-secret" {
		t.Fatalf("explicit new secret must replace: %#v", mapOf(raw["backup"]))
	}
}

func TestUpdateGenerationConflict(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	gen := uint64(99)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{
		Patch:              map[string]any{"base_url": "http://new"},
		ExpectedGeneration: &gen,
	}, "admin")
	var conflict *GenerationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected GenerationConflictError, got %v", err)
	}
	if conflict.Expected != 99 || conflict.Current != 0 {
		t.Fatalf("conflict = %#v", conflict)
	}
	raw, _ := readSettingsPrimary(path)
	if raw["base_url"] != "http://old" {
		t.Fatalf("file must be unchanged on conflict: %#v", raw["base_url"])
	}
}

func TestUpdateIdempotencyReplayAndConflict(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	key := "op-1"
	patch := map[string]any{"base_url": "http://new"}

	first, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: patch, IdempotencyKey: key}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if first.Idempotent {
		t.Fatal("first call must not be marked idempotent")
	}
	if first.Generation != 1 {
		t.Fatalf("first generation = %d", first.Generation)
	}

	// 同 key 同 actor 同 patch：幂等重放，不重复写。
	second, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: patch, IdempotencyKey: key}, "admin")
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
	if raw["base_url"] != "http://new" {
		t.Fatalf("replay must not change content: %#v", raw["base_url"])
	}

	// 同 key 不同 actor：冲突。
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: patch, IdempotencyKey: key}, "other")
	var idem *IdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("expected IdempotencyConflictError, got %v", err)
	}
}

func TestUpdateImageStorageValidationError(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","image_storage":{"enabled":false,"mode":"local"}}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_storage": map[string]any{"enabled": true, "mode": "webdav"},
	}}, "admin")
	var validation *SettingsValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected SettingsValidationError, got %v", err)
	}
	raw, _ := readSettingsPrimary(path)
	if asBool(mapOf(raw["image_storage"])["enabled"], true) != false {
		t.Fatalf("file must be unchanged on validation error: %#v", raw["image_storage"])
	}
}

func TestUpdateSyncsFlatKeysIntoChannelNamespace(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","channels":{"firefly":{"enabled":false,"poll_interval_sec":3}}}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"firefly_enabled": true,
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	firefly := mapOf(mapOf(raw["channels"])["firefly"])
	if asBool(firefly["enabled"], false) != true {
		t.Fatalf("nested firefly.enabled must be synced: %#v", firefly)
	}
	if asBool(raw["firefly_enabled"], false) != true {
		t.Fatalf("flat firefly_enabled must be preserved: %#v", raw["firefly_enabled"])
	}
	if asInt(firefly["poll_interval_sec"], 0) != 3 {
		t.Fatalf("unrelated nested field lost: %#v", firefly)
	}
}

func TestUpdateReloadsExternalChanges(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://external"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 强制让 reloadIfChangedLocked 判定文件已变（避免依赖文件系统 mtime 精度）。
	store.loadedMtimeNs = 0

	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_retention_days": 7,
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	if raw["base_url"] != "http://external" {
		t.Fatalf("external base_url must be preserved: %#v", raw["base_url"])
	}
	if asInt(raw["image_retention_days"], 0) != 7 {
		t.Fatalf("patched field must apply: %#v", raw["image_retention_days"])
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
}

func TestUpdateDegradedWhenBackupWriteFails(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	// 让 `.bak` 目标是目录：主文件替换成功后备份写失败 → BackupError → degraded。
	if err := os.Mkdir(path+".bak", 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err != nil {
		t.Fatalf("degraded write must return a result, not an error: %v", err)
	}
	if !result.Degraded {
		t.Fatal("backup failure must be marked degraded")
	}
	if result.ApplyMode != ApplyModeDegraded {
		t.Fatalf("apply_mode = %q, want %q", result.ApplyMode, ApplyModeDegraded)
	}
	// 主文件仍然成功替换并 read-back 校验通过。
	raw, _ := readSettingsPrimary(path)
	if raw["base_url"] != "http://new" {
		t.Fatalf("primary base_url = %#v", raw["base_url"])
	}
}

func TestUpdateWritesBackupFile(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup missing after update: %v", err)
	}
	// read-back/checksum 校验通过（writeSettings 内部已校验），backup 应包含新内容。
	backup, err := readSettingsPrimary(path + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if backup["base_url"] != "http://new" {
		t.Fatalf("backup base_url = %#v", backup["base_url"])
	}
}

func TestUpdateNonEmptyPatchOnPathlessStoreFails(t *testing.T) {
	store, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://x",
	}}, "admin")
	if err == nil {
		t.Fatal("pathless store must fail non-empty update")
	}
	if !strings.Contains(err.Error(), "config.json path") {
		t.Fatalf("error = %v", err)
	}
}

func TestPublicInjectsComputedDefaults(t *testing.T) {
	store, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	checks := map[string]any{
		"refresh_account_interval_minute": 5,
		"image_retention_days":            30,
		"log_retention_days":              30,
		"image_poll_timeout_secs":         120,
		"image_stream_timeout_secs":       300,
		"image_account_concurrency":       3,
		"firefly_poll_interval_sec":       3,
		"firefly_gen_timeout_sec":         180,
		"firefly_refresh_interval_hours":  15,
		"firefly_video_timeout_sec":       600,
		"vivify_poll_interval_sec":        2,
		"vivify_credits_ttl_minutes":      30,
		"gptimage2_credits_ttl_minutes":   30,
	}
	for key, want := range checks {
		if got := asInt(public[key], -1); got != want {
			t.Fatalf("%s = %d, want %d", key, got, want)
		}
	}
	for key, want := range map[string]any{
		"image_parallel_generation":              true,
		"image_remove_conversation_after_result": false,
		"firefly_enabled":                        false,
		"firefly_video_enabled":                  false,
		"vivify_enabled":                         false,
		"gptimage2_enabled":                      false,
	} {
		if got := asBool(public[key], !want.(bool)); got != want {
			t.Fatalf("%s = %v, want %v", key, got, want)
		}
	}
	for key, want := range map[string]string{
		"firefly_default_model":       "firefly-nano-banana-pro",
		"firefly_video_default_model": "firefly-sora2-4s-16x9",
		"vivify_default_model":        "vivify-gpt-image-2",
		"vivify_base_url":             "https://vivify.video",
		"gptimage2_base_url":          "https://gptimage2.ai",
		"image_upscale_engine":        "sharp_lanczos3",
	} {
		if got := asString(public[key]); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	backup := mapOf(public["backup"])
	if backup == nil || asString(backup["provider"]) != "cloudflare_r2" {
		t.Fatalf("backup defaults missing: %#v", public["backup"])
	}
	runtime := mapOf(public["proxy_runtime"])
	if runtime == nil {
		t.Fatalf("proxy_runtime defaults missing: %#v", public["proxy_runtime"])
	}
	clearance := mapOf(runtime["clearance"])
	if asString(clearance["mode"]) != "none" || asBool(clearance["enabled"], true) != false {
		t.Fatalf("proxy_runtime clearance defaults: %#v", clearance)
	}
	// image_error_messages 的 token_invalid 键值必须保留原文，不被 [REDACTED]。
	messages := mapOf(public["image_error_messages"])
	if asString(messages["token_invalid"]) == "[REDACTED]" || asString(messages["token_invalid"]) == "" {
		t.Fatalf("image_error_messages.token_invalid redacted/lost: %#v", messages)
	}
}

func TestPublicOverridesRawWithNormalizedScalars(t *testing.T) {
	store, err := LoadFromMap(map[string]any{
		"auth-key":                  "k",
		"image_retention_days":      "not-a-number",
		"image_parallel_generation": 0,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	if asInt(public["image_retention_days"], 0) != 30 {
		t.Fatalf("invalid retention must fall back to 30: %#v", public["image_retention_days"])
	}
	if asBool(public["image_parallel_generation"], true) != false {
		t.Fatalf("image_parallel_generation = %#v", public["image_parallel_generation"])
	}
}

func TestUpdateMigratesGptimage2FlatIntoNamespace(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","gptimage2_base_url":"https://flat.example","channels":{}}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_retention_days": 3,
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	gptimage2 := mapOf(mapOf(raw["channels"])["gptimage2"])
	if gptimage2 == nil {
		t.Fatalf("gptimage2 namespace missing: %#v", raw["channels"])
	}
	if asString(gptimage2["base_url"]) != "https://flat.example" {
		t.Fatalf("gptimage2.base_url = %#v", gptimage2["base_url"])
	}
	// flat 键保留。
	if asString(raw["gptimage2_base_url"]) != "https://flat.example" {
		t.Fatalf("flat gptimage2_base_url lost: %#v", raw["gptimage2_base_url"])
	}
}
