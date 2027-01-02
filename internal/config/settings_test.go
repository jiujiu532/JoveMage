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
		"base_url":          "http://x",
		"unknown_key":       1,
		"vivify_enabled":    true,
		"turnstile":         map[string]any{},
		"domain_ban_rules":  map[string]any{},
		"public_display":    map[string]any{},
		"firefly_enabled":   true,
		"gptimage2_enabled": true,
	})
	if len(filtered) != 2 {
		t.Fatalf("filtered len = %d: %#v", len(filtered), filtered)
	}
	for _, dropped := range []string{"unknown_key", "turnstile", "domain_ban_rules", "public_display", "firefly_enabled", "gptimage2_enabled"} {
		if _, ok := filtered[dropped]; ok {
			t.Fatalf("removed/unknown key %q must be dropped from whitelist: %#v", dropped, filtered)
		}
	}
	if _, ok := filtered["base_url"]; !ok {
		t.Fatalf("base_url must be kept: %#v", filtered)
	}
	if _, ok := filtered["vivify_enabled"]; !ok {
		t.Fatalf("vivify_enabled must be kept: %#v", filtered)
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
	store, path := newFileStore(t, `{"auth-key":"k","channels":{"vivify":{"enabled":true,"poll_interval_sec":3},"chatgpt":{"enabled":true}}}`)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": false},
			"igly":   map[string]any{"enabled": true},
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	channels := mapOf(result.Config["channels"])
	if channels == nil {
		t.Fatalf("channels missing: %#v", result.Config)
	}
	vivify := mapOf(channels["vivify"])
	if vivify == nil {
		t.Fatalf("vivify channel missing: %#v", channels)
	}
	if asBool(vivify["enabled"], true) != false {
		t.Fatalf("vivify.enabled = %#v", vivify["enabled"])
	}
	if asInt(vivify["poll_interval_sec"], 0) != 3 {
		t.Fatalf("vivify.poll_interval_sec lost: %#v", vivify)
	}
	if igly := mapOf(channels["igly"]); igly == nil || asBool(igly["enabled"], false) != true {
		t.Fatalf("igly channel not merged: %#v", channels["igly"])
	}
	if _, ok := channels["chatgpt"]; !ok {
		t.Fatalf("chatgpt channel lost: %#v", channels)
	}
	// 磁盘读回同样保留
	raw, _ := readSettingsPrimary(path)
	rawVivify := mapOf(mapOf(raw["channels"])["vivify"])
	if asBool(rawVivify["enabled"], true) != false {
		t.Fatalf("disk vivify.enabled = %#v", rawVivify)
	}
	if asInt(rawVivify["poll_interval_sec"], 0) != 3 {
		t.Fatalf("disk vivify.poll_interval_sec lost: %#v", rawVivify)
	}
}

func TestUpdateRejectsDeletedAndUnknownChannelConfigs(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","channels":{"chatgpt":{"enabled":true}}}`)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	deletedChannels := []string{"firefly", "gptimage2", "elss", "tokshub"}
	for _, cid := range deletedChannels {
		_, err := store.Update(context.Background(), SettingsUpdateRequest{
			Patch: map[string]any{
				"channels": map[string]any{
					cid: map[string]any{"enabled": true},
				},
			},
		}, "admin")
		var validation *SettingsValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("writing channels.%s must return *SettingsValidationError, got %T: %v", cid, err, err)
		}
	}

	// 未知渠道同样显式拒绝，不静默保存。
	_, err = store.Update(context.Background(), SettingsUpdateRequest{
		Patch: map[string]any{
			"channels": map[string]any{
				"unknown_channel": map[string]any{"enabled": true},
			},
		},
	}, "admin")
	var validation *SettingsValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("writing unknown channel must return *SettingsValidationError, got %T: %v", err, err)
	}

	// 顶层平铺旧渠道键同样显式拒绝（400），不得当作空 patch 静默返回 200。
	for _, flatKey := range []string{
		"firefly_enabled",
		"firefly_video_enabled",
		"firefly_default_model",
		"gptimage2_enabled",
		"gptimage2_base_url",
		"elss_enabled",
		"tokshub_enabled",
	} {
		_, err := store.Update(context.Background(), SettingsUpdateRequest{
			Patch: map[string]any{flatKey: true},
		}, "admin")
		if !errors.As(err, &validation) {
			t.Fatalf("writing flat key %q must return *SettingsValidationError, got %T: %v", flatKey, err, err)
		}
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("rejected channel updates must not touch disk:\nbefore=%s\nafter=%s", before, after)
	}
	if store.SettingsGeneration() != 0 {
		t.Fatalf("rejected channel updates must not advance generation, got %d", store.SettingsGeneration())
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

	// 显式新值覆盖旧值（即使附带 has_*=true 也不得吞掉显式新密钥）。
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"backup": map[string]any{
			"access_key_id":         "ak-v2",
			"has_access_key_id":     true,
			"secret_access_key":     "new-secret",
			"has_secret_access_key": true,
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = readSettingsPrimary(path)
	if asString(mapOf(raw["backup"])["secret_access_key"]) != "new-secret" {
		t.Fatalf("explicit new secret must replace: %#v", mapOf(raw["backup"]))
	}
	if asString(mapOf(raw["backup"])["access_key_id"]) != "ak-v2" {
		t.Fatalf("explicit new access_key_id must replace: %#v", mapOf(raw["backup"]))
	}

	// 显式传 "" 且 has_*=false 时支持清空旧密钥，并同时移除 has_* 投影键。
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"backup": map[string]any{
			"access_key_id":         "",
			"has_access_key_id":     false,
			"secret_access_key":     "",
			"has_secret_access_key": false,
			"passphrase":            "",
			"has_passphrase":        false,
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = readSettingsPrimary(path)
	cleared := mapOf(raw["backup"])
	if asString(cleared["access_key_id"]) != "" || asString(cleared["secret_access_key"]) != "" || asString(cleared["passphrase"]) != "" {
		t.Fatalf("explicit empty with has_*=false must clear secrets: %#v", cleared)
	}

	// 首次写入（prev == nil）时亦须净化哨兵与 [REDACTED] 占位符，绝不允许落盘。
	freshStore, freshPath := newFileStore(t, `{"auth-key":"k"}`)
	_, err = freshStore.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"backup": map[string]any{
			"access_key_id":         "[REDACTED]",
			"has_access_key_id":     true,
			"secret_access_key":     SecretSentinel,
			"has_secret_access_key": true,
			"passphrase":            "[REDACTED]",
			"has_passphrase":        true,
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	freshRaw, _ := readSettingsPrimary(freshPath)
	freshBackup := mapOf(freshRaw["backup"])
	if asString(freshBackup["access_key_id"]) != "" || asString(freshBackup["secret_access_key"]) != "" || asString(freshBackup["passphrase"]) != "" {
		t.Fatalf("first write must strip masked sentinels instead of persisting them: %#v", freshBackup)
	}
	if _, ok := freshBackup["has_access_key_id"]; ok {
		t.Fatalf("first write must strip has_access_key_id: %#v", freshBackup)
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
	store, path := newFileStore(t, `{"auth-key":"k","channels":{"vivify":{"enabled":false,"poll_interval_sec":2}}}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"vivify_enabled": true,
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	vivify := mapOf(mapOf(raw["channels"])["vivify"])
	if asBool(vivify["enabled"], false) != true {
		t.Fatalf("nested vivify.enabled must be synced: %#v", vivify)
	}
	if asBool(raw["vivify_enabled"], false) != true {
		t.Fatalf("flat vivify_enabled must be preserved: %#v", raw["vivify_enabled"])
	}
	if asInt(vivify["poll_interval_sec"], 0) != 2 {
		t.Fatalf("unrelated nested field lost: %#v", vivify)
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

func TestPublicInjectsComputedDefaultsAndExcludesRemovedItems(t *testing.T) {
	store, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	checks := map[string]any{
		"refresh_account_interval_minute": 5,
		"image_retention_days":            30,
		"log_retention_days":              30,
		"image_poll_timeout_secs":         300,
		"image_poll_interval_secs":        5,
		"image_poll_initial_wait_secs":    10,
		"image_stream_timeout_secs":       300,
		"image_account_concurrency":       3,
		"vivify_poll_interval_sec":        2,
		"vivify_credits_ttl_minutes":      30,
	}
	for key, want := range checks {
		if got := asInt(public[key], -1); got != want {
			t.Fatalf("%s = %d, want %d", key, got, want)
		}
	}
	for key, want := range map[string]any{
		"image_parallel_generation":              true,
		"image_remove_conversation_after_result": false,
		"vivify_enabled":                         false,
	} {
		if got := asBool(public[key], !want.(bool)); got != want {
			t.Fatalf("%s = %v, want %v", key, got, want)
		}
	}
	for key, want := range map[string]string{
		"vivify_default_model": "vivify-gpt-image-2",
		"vivify_base_url":      "https://vivify.video",
		"image_upscale_engine": "sharp_lanczos3",
	} {
		if got := asString(public[key]); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	// 已删除项绝不出现在 Public() 投影中。
	for _, forbiddenKey := range []string{
		"turnstile",
		"domain_ban_rules",
		"public_display",
		"go_migrate",
		"firefly_enabled",
		"firefly_poll_interval_sec",
		"firefly_gen_timeout_sec",
		"firefly_retry_max_attempts",
		"firefly_refresh_interval_hours",
		"firefly_default_model",
		"firefly_video_enabled",
		"firefly_video_poll_interval_sec",
		"firefly_video_timeout_sec",
		"firefly_video_default_model",
		"gptimage2_enabled",
		"gptimage2_poll_interval_sec",
		"gptimage2_gen_timeout_sec",
		"gptimage2_retry_max_attempts",
		"gptimage2_base_url",
		"gptimage2_credits_ttl_minutes",
	} {
		if _, exists := public[forbiddenKey]; exists {
			t.Fatalf("removed setting %q must not appear in Public()", forbiddenKey)
		}
	}
	// Public() 的 channels 投影不得自动补出 4 个已删渠道默认块。
	if channels := mapOf(public["channels"]); channels != nil {
		for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub"} {
			if _, exists := channels[deleted]; exists {
				t.Fatalf("Public().channels must not populate deleted channel %q: %#v", deleted, channels)
			}
		}
	}
	backup := mapOf(public["backup"])
	if backup == nil || asString(backup["provider"]) != "cloudflare_r2" {
		t.Fatalf("backup defaults missing: %#v", public["backup"])
	}
	include := mapOf(backup["include"])
	for _, removedBackupItem := range []string{"register", "cpa", "sub2api"} {
		if _, exists := include[removedBackupItem]; exists {
			t.Fatalf("backup.include must not contain registration item %q: %#v", removedBackupItem, include)
		}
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

func TestUpdateMigratesVivifyFlatIntoNamespaceAndDropsRegisterBackupItems(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","vivify_base_url":"https://vivify-flat.example","channels":{}}`)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_retention_days": 3,
		"backup": map[string]any{
			"enabled": false,
			"include": map[string]any{
				"config":   true,
				"register": true,
				"cpa":      true,
				"sub2api":  true,
			},
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	vivify := mapOf(mapOf(raw["channels"])["vivify"])
	if vivify == nil {
		t.Fatalf("vivify namespace missing: %#v", raw["channels"])
	}
	if asString(vivify["base_url"]) != "https://vivify-flat.example" {
		t.Fatalf("vivify.base_url = %#v", vivify["base_url"])
	}
	if asString(raw["vivify_base_url"]) != "https://vivify-flat.example" {
		t.Fatalf("flat vivify_base_url lost: %#v", raw["vivify_base_url"])
	}
	// 磁盘与响应的 channels 中均不得补出 4 个已删渠道空块。
	for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub"} {
		if _, exists := mapOf(raw["channels"])[deleted]; exists {
			t.Fatalf("disk channels must not contain %q: %#v", deleted, raw["channels"])
		}
	}
	diskInclude := mapOf(mapOf(raw["backup"])["include"])
	pubInclude := mapOf(mapOf(result.Config["backup"])["include"])
	for _, removedItem := range []string{"register", "cpa", "sub2api"} {
		if _, exists := diskInclude[removedItem]; exists {
			t.Fatalf("disk backup.include must not persist %q: %#v", removedItem, diskInclude)
		}
		if _, exists := pubInclude[removedItem]; exists {
			t.Fatalf("public backup.include must not expose %q: %#v", removedItem, pubInclude)
		}
	}
}

func TestChatGPTImageHotSettingsDefaultsAndGetters(t *testing.T) {
	t.Parallel()

	// nil Store 也应安全返回默认值。
	var nilStore *Store
	if got := nilStore.ChatGPTImageModelName(); got != "gpt-image-2.6" {
		t.Fatalf("nil ChatGPTImageModelName() = %q", got)
	}
	if got := nilStore.ChatGPTWebUpstreamModel(); got != "auto" {
		t.Fatalf("nil ChatGPTWebUpstreamModel() = %q", got)
	}
	if got := nilStore.ChatGPTCodexModel(); got != "gpt-6-luna" {
		t.Fatalf("nil ChatGPTCodexModel() = %q", got)
	}
	if got := nilStore.ChatGPTCodexImageModel(); got != "gpt-image-2.6" {
		t.Fatalf("nil ChatGPTCodexImageModel() = %q", got)
	}
	if got := nilStore.ChatGPTCodexTimeoutSeconds(); got != 1200 {
		t.Fatalf("nil ChatGPTCodexTimeoutSeconds() = %d", got)
	}
	if got := nilStore.ChatGPTAccountDailyLimit(); got != 0 {
		t.Fatalf("nil ChatGPTAccountDailyLimit() = %d", got)
	}
	initWait, interval, timeout := nilStore.ImagePollSettings()
	if initWait != 10 || interval != 5 || timeout != 300 {
		t.Fatalf("nil ImagePollSettings() = (%d, %d, %d), want (10, 5, 300)", initWait, interval, timeout)
	}

	store, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if store.ChatGPTImageModelName() != "gpt-image-2.6" ||
		store.ChatGPTWebUpstreamModel() != "auto" ||
		store.ChatGPTCodexModel() != "gpt-6-luna" ||
		store.ChatGPTCodexImageModel() != "gpt-image-2.6" ||
		store.ChatGPTCodexTimeoutSeconds() != 1200 ||
		store.ChatGPTAccountDailyLimit() != 0 {
		t.Fatalf("unexpected defaults: model=%q web=%q codex=%q codexImg=%q timeout=%d daily=%d",
			store.ChatGPTImageModelName(), store.ChatGPTWebUpstreamModel(), store.ChatGPTCodexModel(),
			store.ChatGPTCodexImageModel(), store.ChatGPTCodexTimeoutSeconds(), store.ChatGPTAccountDailyLimit())
	}
	initWait, interval, timeout = store.ImagePollSettings()
	if initWait != 10 || interval != 5 || timeout != 300 {
		t.Fatalf("default ImagePollSettings() = (%d, %d, %d), want (10, 5, 300)", initWait, interval, timeout)
	}

	public := store.Public()
	if public["image_model_name"] != "gpt-image-2.6" ||
		public["default_upstream_model_name"] != "auto" ||
		public["image_codex_model"] != "gpt-6-luna" ||
		public["image_codex_image_model"] != "gpt-image-2.6" ||
		asInt(public["image_codex_timeout_secs"], 0) != 1200 ||
		asInt(public["image_account_daily_limit"], -1) != 0 {
		t.Fatalf("Public() missing ChatGPT image defaults: %#v", public)
	}

	// 自定义轮询参数（含 0 初始等待与浮点 JSON 值兼容）
	customPollStore, err := LoadFromMap(map[string]any{
		"auth-key":                     "k",
		"image_poll_initial_wait_secs": 0,
		"image_poll_interval_secs":     3.0,
		"image_poll_timeout_secs":      450,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	initWait, interval, timeout = customPollStore.ImagePollSettings()
	if initWait != 0 || interval != 3 || timeout != 450 {
		t.Fatalf("custom ImagePollSettings() = (%d, %d, %d), want (0, 3, 450)", initWait, interval, timeout)
	}
}

func TestUpdateChatGPTImageSettingsBidirectionalSyncAndValidation(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","channels":{"chatgpt":{"enabled":true,"access_token":"tok-secret"}}}`)

	// 1. 顶层写入 → 双向同步到 channels.chatgpt.* 且属于热配置 ApplyModeHot
	res, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_model_name":            "gpt-image-3",
		"default_upstream_model_name": "gpt-5-image",
		"image_codex_model":           "gpt-6-codex-pro",
		"image_codex_image_model":     "gpt-image-3",
		"image_codex_timeout_secs":    900,
		"image_account_daily_limit":   25,
	}}, "admin")
	if err != nil {
		t.Fatalf("top-level update failed: %v", err)
	}
	if res.ApplyMode != ApplyModeHot {
		t.Fatalf("apply_mode = %q, want hot", res.ApplyMode)
	}
	if store.ChatGPTImageModelName() != "gpt-image-3" ||
		store.ChatGPTWebUpstreamModel() != "gpt-5-image" ||
		store.ChatGPTCodexModel() != "gpt-6-codex-pro" ||
		store.ChatGPTCodexImageModel() != "gpt-image-3" ||
		store.ChatGPTCodexTimeoutSeconds() != 900 ||
		store.ChatGPTAccountDailyLimit() != 25 {
		t.Fatalf("getters after top-level update mismatch")
	}

	raw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	ns := mapOf(mapOf(raw["channels"])["chatgpt"])
	if asString(ns["image_model_name"]) != "gpt-image-3" ||
		asString(ns["default_upstream_model_name"]) != "gpt-5-image" ||
		asString(ns["codex_model"]) != "gpt-6-codex-pro" ||
		asString(ns["codex_image_model"]) != "gpt-image-3" ||
		asInt(ns["codex_timeout_secs"], 0) != 900 ||
		asInt(ns["account_daily_limit"], -1) != 25 {
		t.Fatalf("channels.chatgpt not synced from flat patch: %#v", ns)
	}
	// Public() 仍对嵌套 access_token 脱敏
	pubChatGPT := mapOf(mapOf(res.Config["channels"])["chatgpt"])
	if pubChatGPT["access_token"] != "[REDACTED]" {
		t.Fatalf("channels.chatgpt.access_token leaked in Public(): %#v", pubChatGPT)
	}

	// 2. 通过 channels.chatgpt.* 命名空间写入 → 双向同步回顶层，并执行范围钳位与空白回落
	res2, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"image_model_name":            "   ",
				"default_upstream_model_name": "",
				"codex_model":                 "gpt-6-custom",
				"codex_image_model":           "",
				"codex_timeout_secs":          9999,
				"account_daily_limit":         -10,
			},
		},
	}}, "admin")
	if err != nil {
		t.Fatalf("namespace update failed: %v", err)
	}
	if store.ChatGPTImageModelName() != "gpt-image-2.6" ||
		store.ChatGPTWebUpstreamModel() != "auto" ||
		store.ChatGPTCodexModel() != "gpt-6-custom" ||
		store.ChatGPTCodexImageModel() != "gpt-image-2.6" ||
		store.ChatGPTCodexTimeoutSeconds() != 3600 ||
		store.ChatGPTAccountDailyLimit() != 0 {
		t.Fatalf("getters after namespace update mismatch: model=%q web=%q codex=%q codexImg=%q timeout=%d daily=%d",
			store.ChatGPTImageModelName(), store.ChatGPTWebUpstreamModel(), store.ChatGPTCodexModel(),
			store.ChatGPTCodexImageModel(), store.ChatGPTCodexTimeoutSeconds(), store.ChatGPTAccountDailyLimit())
	}
	if res2.Config["image_model_name"] != "gpt-image-2.6" ||
		asInt(res2.Config["image_codex_timeout_secs"], 0) != 3600 ||
		asInt(res2.Config["image_account_daily_limit"], -1) != 0 {
		t.Fatalf("Public() not synced after namespace update: %#v", res2.Config)
	}
	raw, _ = readSettingsPrimary(path)
	if asString(raw["image_model_name"]) != "gpt-image-2.6" ||
		asString(raw["image_codex_model"]) != "gpt-6-custom" ||
		asInt(raw["image_codex_timeout_secs"], 0) != 3600 ||
		asInt(raw["image_account_daily_limit"], -1) != 0 {
		t.Fatalf("flat keys not synced from namespace patch: %#v", raw)
	}

	// 低于下限 30 钳位为 30
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_codex_timeout_secs": 5,
	}}, "admin"); err != nil {
		t.Fatalf("timeout lower clamp update failed: %v", err)
	}
	if store.ChatGPTCodexTimeoutSeconds() != 30 {
		t.Fatalf("timeout lower clamp = %d, want 30", store.ChatGPTCodexTimeoutSeconds())
	}

	// 3. 校验拒绝跨渠道前缀、已删四渠道前缀、含空白与控制字符的 image_model_name（顶层与命名空间均拒绝）
	beforeGen := store.SettingsGeneration()
	invalidModels := []string{
		"firefly-gpt-image-2",
		"FIREFLY-custom",
		"gptimage2-pro",
		"elss-image",
		"tokshub-image",
		"vivify-gpt-image-2",
		"igly-pro",
		"gpt image 2.6",
		"gpt-image\t2.6",
		"gpt-image\n2.6",
		"gpt-image\x002.6",
	}
	for _, bad := range invalidModels {
		var valErr *SettingsValidationError
		if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
			"image_model_name": bad,
		}}, "admin"); !errors.As(err, &valErr) {
			t.Fatalf("top-level invalid image_model_name %q must return *SettingsValidationError, got %v", bad, err)
		}
		if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
			"channels": map[string]any{
				"chatgpt": map[string]any{"image_model_name": bad},
			},
		}}, "admin"); !errors.As(err, &valErr) {
			t.Fatalf("namespace invalid image_model_name %q must return *SettingsValidationError, got %v", bad, err)
		}
	}
	if store.SettingsGeneration() != beforeGen {
		t.Fatalf("invalid image_model_name updates must not advance generation: got %d want %d", store.SettingsGeneration(), beforeGen)
	}

	// 4. channels 键大小写不敏感校验：{"channels":{"ChatGPT":{"image_model_name":"vivify-bad"}}} 同样必须 400 拒绝
	for _, channelKey := range []string{"ChatGPT", "CHATGPT", " chatgpt "} {
		var valErr *SettingsValidationError
		if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
			"channels": map[string]any{
				channelKey: map[string]any{"image_model_name": "vivify-bad"},
			},
		}}, "admin"); !errors.As(err, &valErr) {
			t.Fatalf("channels[%q].image_model_name invalid value must return *SettingsValidationError, got %v", channelKey, err)
		}
	}
	if store.SettingsGeneration() != beforeGen {
		t.Fatalf("case-insensitive invalid channel updates must not advance generation: got %d want %d", store.SettingsGeneration(), beforeGen)
	}

	// 5. 轮询间隔统一按正整数秒（最小 1）归一化，消除小数截断漂移，且磁盘/Public/ImagePollSettings 一致
	resPoll, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"image_poll_interval_secs":     0.5,
		"image_poll_timeout_secs":      0,
		"image_poll_initial_wait_secs": -3,
	}}, "admin")
	if err != nil {
		t.Fatalf("poll settings update failed: %v", err)
	}
	initWait, interval, timeout := store.ImagePollSettings()
	if initWait != 0 || interval != 1 || timeout != 1 {
		t.Fatalf("ImagePollSettings after clamp = (%d, %d, %d), want (0, 1, 1)", initWait, interval, timeout)
	}
	if got := resPoll.Config["image_poll_interval_secs"]; got != 1 {
		t.Fatalf("Public image_poll_interval_secs = %#v (%T), want int 1", got, got)
	}
	if got := resPoll.Config["image_poll_timeout_secs"]; got != 1 {
		t.Fatalf("Public image_poll_timeout_secs = %#v (%T), want int 1", got, got)
	}
	if got := resPoll.Config["image_poll_initial_wait_secs"]; got != 0 {
		t.Fatalf("Public image_poll_initial_wait_secs = %#v (%T), want int 0", got, got)
	}
	raw, err = readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if asInt(raw["image_poll_interval_secs"], -1) != 1 || asInt(raw["image_poll_timeout_secs"], -1) != 1 || asInt(raw["image_poll_initial_wait_secs"], -1) != 0 {
		t.Fatalf("disk poll settings not normalized to integers: %#v", raw)
	}
}
