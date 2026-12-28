package config

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func envMap(values map[string]string) EnvLookup {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

func TestLoadFromMapRequiresAuthKey(t *testing.T) {
	t.Parallel()
	if _, err := LoadFromMap(map[string]any{"base_url": "http://x"}, nil); err == nil {
		t.Fatal("expected missing auth-key to fail")
	}
}

func TestEnvAuthKeyOverridesConfig(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{"auth-key": "file-key"}, envMap(map[string]string{
		AuthKeyEnv: " env-key ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := store.AuthKey(); got != "env-key" {
		t.Fatalf("auth key = %q, want env-key", got)
	}
}

func TestBlankEnvAuthKeyDoesNotFallBackToFile(t *testing.T) {
	t.Parallel()
	_, err := LoadFromMap(map[string]any{"auth-key": "file-key"}, envMap(map[string]string{
		AuthKeyEnv: "   ",
	}))
	if err == nil {
		t.Fatal("blank CHATGPT2API_AUTH_KEY must not fall back to file auth-key")
	}
}

func TestUnsetEnvAuthKeyUsesFile(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{"auth-key": "file-key"}, envMap(nil))
	if err != nil {
		t.Fatal(err)
	}
	if store.AuthKey() != "file-key" {
		t.Fatalf("auth key = %q", store.AuthKey())
	}
}

func TestPublicProjectionMasksSecretsAndKeepsUnknownFields(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{
		"auth-key":           "super-secret",
		"custom_future_flag": true,
		"channels": map[string]any{
			"vivify":  map[string]any{"enabled": true, "poll_interval_sec": 3},
			"igly":    map[string]any{"enabled": true},
			"firefly": map[string]any{"enabled": true},
		},
		"backup": map[string]any{
			"secret_access_key": "r2-secret",
			"passphrase":        "lock",
			"bucket":            "media",
			"include": map[string]any{
				"config":   true,
				"register": true,
				"cpa":      true,
				"sub2api":  true,
			},
		},
		"image_storage": map[string]any{
			"webdav_password": "dav-pass",
			"mode":            "webdav",
		},
		"ai_review": map[string]any{"api_key": "sk-review-key"},
		"proxy_runtime": map[string]any{
			"enabled": true,
			"clearance": map[string]any{
				"cf_cookies":   "cf=1",
				"cf_clearance": "clearance-token",
				"mode":         "manual",
			},
		},
		"public_display":   map[string]any{"enabled": true},
		"turnstile":        map[string]any{"solver_urls": "http://127.0.0.1:5072"},
		"domain_ban_rules": map[string]any{"global": []any{}},
		"go_migrate":       map[string]any{"settings": map[string]any{"enabled": true}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	for _, removedKey := range []string{"auth-key", "turnstile", "domain_ban_rules", "go_migrate", "public_display"} {
		if _, exists := public[removedKey]; exists {
			t.Fatalf("%s must not appear in public projection", removedKey)
		}
	}
	if public["custom_future_flag"] != true {
		t.Fatal("unknown fields must be preserved")
	}
	backup := public["backup"].(map[string]any)
	if backup["secret_access_key"] != "" || backup["passphrase"] != "" {
		t.Fatalf("backup secrets leaked: %#v", backup)
	}
	if backup["has_secret_access_key"] != true || backup["has_passphrase"] != true {
		t.Fatalf("backup has_* flags missing: %#v", backup)
	}
	include := backup["include"].(map[string]any)
	for _, removedInclude := range []string{"register", "cpa", "sub2api"} {
		if _, exists := include[removedInclude]; exists {
			t.Fatalf("backup.include must not contain %q: %#v", removedInclude, include)
		}
	}
	storage := public["image_storage"].(map[string]any)
	if storage["webdav_password"] != "" || storage["has_webdav_password"] != true {
		t.Fatalf("image storage secrets leaked: %#v", storage)
	}
	review := public["ai_review"].(map[string]any)
	if review["api_key"] != "" || review["has_api_key"] != true {
		t.Fatalf("ai_review secrets leaked: %#v", review)
	}
	runtime := public["proxy_runtime"].(map[string]any)
	clearance := runtime["clearance"].(map[string]any)
	if clearance["cf_cookies"] != "" || clearance["cf_clearance"] != "" {
		t.Fatalf("clearance leaked: %#v", clearance)
	}
	if clearance["has_cf_cookies"] != true || clearance["has_cf_clearance"] != true {
		t.Fatalf("clearance has_* flags missing: %#v", clearance)
	}
	channels := public["channels"].(map[string]any)
	if _, exists := channels["firefly"]; exists {
		t.Fatalf("deleted channel firefly must not appear in public channels: %#v", channels)
	}
	if !store.ChannelEnabled("vivify", false) || !store.ChannelEnabled("igly", false) {
		t.Fatal("retained channels vivify and igly should be readable")
	}
}

func TestLegacyFlatKeysAreReadableWithoutWriting(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{
		"auth-key":         "k",
		"basic":            map[string]any{"proxy": "socks5://x", "base_url": "https://example/"},
		"clearance_mode":   "flaresolverr",
		"flaresolverr_url": "http://flare:8191",
		"vivify_enabled":   true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if store.BaseURL() != "https://example" {
		t.Fatalf("base url = %q", store.BaseURL())
	}
	raw := store.Raw()
	if raw["proxy"] != "socks5://x" {
		t.Fatalf("legacy basic.proxy not promoted: %#v", raw["proxy"])
	}
	runtime := raw["proxy_runtime"].(map[string]any)
	clearance := runtime["clearance"].(map[string]any)
	if clearance["mode"] != "flaresolverr" {
		t.Fatalf("legacy clearance not promoted: %#v", clearance)
	}
	if _, exists := raw["clearance_mode"]; !exists {
		t.Fatal("legacy flat keys must remain readable")
	}
	if !store.ChannelEnabled("vivify", false) {
		t.Fatal("vivify_enabled should be readable")
	}
}

func TestChannelBoolReadsNestedThenFlat(t *testing.T) {
	t.Parallel()
	nested, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
		},
		"vivify_enabled": false,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !nested.ChannelBool("vivify", "enabled", false) {
		t.Fatal("nested channels.vivify.enabled should win")
	}

	flat, err := LoadFromMap(map[string]any{
		"auth-key":       "k",
		"vivify_enabled": true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !flat.ChannelBool("vivify", "enabled", false) {
		t.Fatal("flat vivify_enabled should be readable")
	}
	if flat.ChannelBool("vivify", "missing_flag", true) != true {
		t.Fatal("missing channel bool should use fallback")
	}
}

func TestChannelEnvOverridesRetainedChannels(t *testing.T) {
	t.Parallel()
	vivifyEnv := ChannelEnvKey("vivify", "enabled")
	iglyEnv := ChannelEnvKey("igly", "enabled")
	if vivifyEnv != "CHATGPT2API_VIVIFY_ENABLED" {
		t.Fatalf("vivify env key = %q", vivifyEnv)
	}
	if iglyEnv != "CHATGPT2API_IGLY_ENABLED" {
		t.Fatalf("igly env key = %q", iglyEnv)
	}

	nestedOff, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": false},
			"igly":   map[string]any{"enabled": false},
		},
	}, envMap(map[string]string{
		vivifyEnv: "true",
		iglyEnv:   "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !nestedOff.ChannelEnabled("vivify", false) {
		t.Fatal("CHATGPT2API_VIVIFY_ENABLED should override nested false")
	}
	if !nestedOff.ChannelEnabled("igly", false) {
		t.Fatal("CHATGPT2API_IGLY_ENABLED should override nested false")
	}

	blankEnv, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, envMap(map[string]string{
		vivifyEnv: "   ",
		iglyEnv:   "",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !blankEnv.ChannelEnabled("vivify", false) {
		t.Fatal("blank VIVIFY_ENABLED must fall back to nested true")
	}
	if !blankEnv.ChannelEnabled("igly", false) {
		t.Fatal("blank IGLY_ENABLED must fall back to nested true")
	}

	envOff, err := LoadFromMap(map[string]any{
		"auth-key":       "k",
		"vivify_enabled": true,
	}, envMap(map[string]string{
		vivifyEnv: "false",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if envOff.ChannelEnabled("vivify", true) {
		t.Fatal("env false should disable vivify even when flat key is true")
	}
}

func TestLoadMissingFileUsesEnvAuthKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	store, err := Load(LoadOptions{
		Path:    path,
		Version: "0.9.1",
		Env:     envMap(map[string]string{AuthKeyEnv: "from-env"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.AuthKey() != "from-env" {
		t.Fatalf("auth key = %q", store.AuthKey())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing config.json must not be created in Slice 0")
	}
}

func TestAsBoolAcceptsJSONNumbers(t *testing.T) {
	t.Parallel()
	if !asBool(float64(1), false) || asBool(float64(0), true) {
		t.Fatal("json numbers 1/0 should map to true/false")
	}
	if asBool(float64(2), false) {
		t.Fatal("other numbers should keep fallback")
	}
	store, err := LoadFromMap(map[string]any{
		"auth-key":       "k",
		"vivify_enabled": float64(1),
		"channels": map[string]any{
			"igly": map[string]any{"enabled": float64(0)},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !store.ChannelEnabled("vivify", false) {
		t.Fatal("vivify_enabled=1 should be true")
	}
	if store.ChannelEnabled("igly", true) {
		t.Fatal("channels.igly.enabled=0 should be false")
	}
}

func TestLoadRecoversFromBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", []byte(`{"auth-key":"backup-key","keep":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{
		Path:    path,
		Version: "test",
		Env:     envMap(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.AuthKey() != "backup-key" {
		t.Fatalf("auth key = %q", store.AuthKey())
	}
	if got := asInt(store.Raw()["keep"], 0); got != 1 {
		t.Fatalf("backup payload not loaded: %#v", store.Raw())
	}
}

func TestPublicMasksProxyCredentialsAndNestedSecrets(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{
		"auth-key":       "k",
		"proxy":          "http://user:pass@proxy.example:8080",
		"fallback_proxy": "socks5h://fb:secret@fallback:1080",
		"basic":          map[string]any{"proxy": "http://bob:secret@basic:9000"},
		"proxy_runtime": map[string]any{
			"enabled":            true,
			"proxy_url":          "http://alice:pw@run-proxy:3128",
			"resource_proxy_url": "http://res:pass@res-proxy:3128",
		},
		"channels": map[string]any{
			"chatgpt": map[string]any{"access_token": "tok-live", "enabled": true},
			"vivify":  map[string]any{"cookie": "vivify-cookie-secret", "enabled": false},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()

	if public["proxy"] != "http://[REDACTED]@proxy.example:8080" {
		t.Fatalf("top-level proxy not masked: %#v", public["proxy"])
	}
	if public["has_proxy"] != true {
		t.Fatalf("top-level has_proxy missing: %#v", public["has_proxy"])
	}
	if public["fallback_proxy"] != "socks5h://[REDACTED]@fallback:1080" {
		t.Fatalf("fallback proxy not masked: %#v", public["fallback_proxy"])
	}
	if public["has_fallback_proxy"] != true {
		t.Fatalf("has_fallback_proxy missing: %#v", public["has_fallback_proxy"])
	}

	basic := public["basic"].(map[string]any)
	// basic.proxy 按 Python 惯例取自顶层已提升的 proxy（顶层存在时 basic.proxy 不单独生效）。
	if basic["proxy"] != "http://[REDACTED]@proxy.example:8080" {
		t.Fatalf("basic proxy not masked: %#v", basic["proxy"])
	}
	if basic["has_proxy"] != true {
		t.Fatalf("basic has_proxy missing: %#v", basic["has_proxy"])
	}

	runtime := public["proxy_runtime"].(map[string]any)
	if runtime["proxy_url"] != "http://[REDACTED]@run-proxy:3128" {
		t.Fatalf("runtime proxy_url not masked: %#v", runtime["proxy_url"])
	}
	if runtime["has_proxy"] != true {
		t.Fatalf("runtime has_proxy missing: %#v", runtime["has_proxy"])
	}
	if runtime["resource_proxy_url"] != "http://[REDACTED]@res-proxy:3128" {
		t.Fatalf("runtime resource_proxy_url not masked: %#v", runtime["resource_proxy_url"])
	}
	if runtime["has_resource_proxy"] != true {
		t.Fatalf("runtime has_resource_proxy missing: %#v", runtime["has_resource_proxy"])
	}
	if runtime["enabled"] != true {
		t.Fatalf("runtime enabled lost: %#v", runtime["enabled"])
	}

	channels := public["channels"].(map[string]any)
	chatgpt := channels["chatgpt"].(map[string]any)
	if chatgpt["access_token"] != "[REDACTED]" || chatgpt["enabled"] != true {
		t.Fatalf("nested chatgpt secret leaked: %#v", chatgpt)
	}
	vivify := channels["vivify"].(map[string]any)
	if vivify["cookie"] != "[REDACTED]" || vivify["enabled"] != false {
		t.Fatalf("nested vivify secret leaked: %#v", vivify)
	}

	blob, err := json.Marshal(public)
	if err != nil {
		t.Fatal(err)
	}
	text := string(blob)
	for _, sentinel := range []string{
		"user:pass", "fb:secret", "bob:secret", "alice:pw", "res:pass",
		"tok-live", "vivify-cookie-secret",
	} {
		if strings.Contains(text, sentinel) {
			t.Fatalf("sentinel leaked in public settings JSON: %s in %s", sentinel, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in public settings: %s", text)
	}
}

func TestPublicKeepsUnmaskedProxyAndMissingSecrets(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{
		"auth-key":      "k",
		"proxy":         "http://proxy.example:8080",
		"channels":      map[string]any{"vivify": map[string]any{"enabled": true}},
		"model_catalog": map[string]any{"gpt-image-2": "chatgpt"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	if public["proxy"] != "http://proxy.example:8080" {
		t.Fatalf("credential-free proxy must stay unmasked: %#v", public["proxy"])
	}
	if public["has_proxy"] != true {
		t.Fatalf("has_proxy should reflect a configured proxy: %#v", public["has_proxy"])
	}
	if public["fallback_proxy"] != "" {
		t.Fatalf("fallback_proxy default should be empty string when unset: %#v", public["fallback_proxy"])
	}
	if public["has_fallback_proxy"] != false {
		t.Fatalf("has_fallback_proxy should be false when fallback_proxy unset: %#v", public["has_fallback_proxy"])
	}
	channels := public["channels"].(map[string]any)
	vivify := channels["vivify"].(map[string]any)
	if vivify["enabled"] != true {
		t.Fatalf("channel enabled flag lost: %#v", vivify)
	}
	catalog := public["model_catalog"].(map[string]any)
	if catalog["gpt-image-2"] != "chatgpt" {
		t.Fatalf("model catalog lost: %#v", catalog)
	}
}

func TestImageStorageModeNormalization(t *testing.T) {
	cases := []struct {
		name     string
		settings map[string]any
		want     string
	}{
		{"unset defaults to local", nil, "local"},
		{"disabled defaults to local", map[string]any{"enabled": false, "mode": "webdav"}, "local"},
		{"webdav kept", map[string]any{"enabled": true, "mode": "webdav"}, "webdav"},
		{"both kept", map[string]any{"enabled": true, "mode": "both"}, "both"},
		{"local kept", map[string]any{"enabled": true, "mode": "local"}, "local"},
		{"invalid mode falls back to local", map[string]any{"enabled": true, "mode": "s3"}, "local"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := map[string]any{"auth-key": "test-auth"}
			if tc.settings != nil {
				raw["image_storage"] = tc.settings
			}
			store, err := LoadFromMap(raw, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := store.ImageStorageMode(); got != tc.want {
				t.Fatalf("ImageStorageMode() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestImageStorageGetterKeepsSecretOffPublicProjection(t *testing.T) {
	store, err := LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "webdav",
			"webdav_password": "dav-pass",
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	settings := store.ImageStorage()
	if settings["webdav_password"] != "dav-pass" {
		t.Fatalf("raw getter should expose internal settings: %#v", settings)
	}
	public := store.Public()["image_storage"].(map[string]any)
	if public["webdav_password"] != "" || public["has_webdav_password"] != true {
		t.Fatalf("public projection must mask webdav_password: %#v", public)
	}
}

func TestSaveWritesRawWithoutRedactionAndKeepsUnknownLegacy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	body := `{
		"auth-key": "super-secret",
		"custom_future_flag": true,
		"vivify_enabled": true,
		"basic": {"proxy": "socks5://user:pass@host:1080", "base_url": "https://example/"},
		"channels": {"chatgpt": {"access_token": "tok-live", "enabled": true}}
	}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// 磁盘 raw 不脱敏：保留 token 与 proxy userinfo。
	for _, sentinel := range []string{"super-secret", "tok-live", "user:pass"} {
		if !strings.Contains(string(text), sentinel) {
			t.Fatalf("raw on disk must keep secret %q: %s", sentinel, text)
		}
	}
	if !strings.Contains(string(text), "custom_future_flag") {
		t.Fatalf("unknown field lost: %s", text)
	}
	if !strings.Contains(string(text), "vivify_enabled") {
		t.Fatalf("flat key lost: %s", text)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	// Save 后可重新 Load，round-trip 保持。
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Raw()["custom_future_flag"] != true {
		t.Fatal("unknown field not preserved after reload")
	}
	if reloaded.AuthKey() != "super-secret" {
		t.Fatalf("auth key after reload = %q", reloaded.AuthKey())
	}
	// Public() 仍然脱敏。
	public := reloaded.Public()
	if _, exists := public["auth-key"]; exists {
		t.Fatal("auth-key must stay out of Public()")
	}
	channels := public["channels"].(map[string]any)
	chatgpt := channels["chatgpt"].(map[string]any)
	if chatgpt["access_token"] != "[REDACTED]" {
		t.Fatalf("chatgpt token leaked in Public(): %#v", chatgpt)
	}
}

func TestSaveWithoutPathFails(t *testing.T) {
	store, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err == nil {
		t.Fatal("Save on a pathless store must fail")
	}
}

func TestSaveNilStoreFails(t *testing.T) {
	var store *Store
	if err := store.Save(); err == nil {
		t.Fatal("Save on nil store must fail")
	}
}

func TestSaveContextRespectsCancellationAndKeepsSaveCompatible(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","keep":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.SaveContext(ctx); err == nil {
		t.Fatal("SaveContext with cancelled ctx must fail")
	}
	if _, statErr := os.Stat(path + ".bak"); !os.IsNotExist(statErr) {
		t.Fatal("cancelled SaveContext must not create backup")
	}
	// Save() 无 ctx 版本仍兼容可用。
	if err := store.Save(); err != nil {
		t.Fatalf("Save() must remain compatible: %v", err)
	}
	if _, statErr := os.Stat(path + ".bak"); statErr != nil {
		t.Fatalf("Save() should write backup: %v", statErr)
	}
}

func TestLoadPreservesBigIntegerPrecision(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","custom_big":123456789012345678901234567890}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	num, ok := store.Raw()["custom_big"].(json.Number)
	if !ok || string(num) != "123456789012345678901234567890" {
		t.Fatalf("big int lost in config raw: %#v (%T)", store.Raw()["custom_big"], store.Raw()["custom_big"])
	}
}

func TestLoadRejectsLegacyMigrationAndRegistrationBlocks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		body     string
		wantKeys []string
	}{
		{
			name:     "rejects go_migrate migration block",
			body:     `{"auth-key":"k","go_migrate":{"settings":{"enabled":true}}}`,
			wantKeys: []string{"go_migrate"},
		},
		{
			name:     "rejects turnstile solver block",
			body:     `{"auth-key":"k","turnstile":{"solver_urls":["http://127.0.0.1:5072"]}}`,
			wantKeys: []string{"turnstile"},
		},
		{
			name:     "rejects domain_ban_rules registration block",
			body:     `{"auth-key":"k","domain_ban_rules":{"global":[]}}`,
			wantKeys: []string{"domain_ban_rules"},
		},
		{
			name:     "reports all legacy blocks deterministically",
			body:     `{"auth-key":"k","turnstile":{},"go_migrate":{},"domain_ban_rules":{}}`,
			wantKeys: []string{"domain_ban_rules", "go_migrate", "turnstile"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
			var legacyErr *LegacyConfigError
			if !errors.As(err, &legacyErr) {
				t.Fatalf("expected *LegacyConfigError, got %T: %v", err, err)
			}
			if !slices.Equal(legacyErr.Keys, tc.wantKeys) {
				t.Fatalf("legacy keys = %v, want %v", legacyErr.Keys, tc.wantKeys)
			}
		})
	}
}

func TestEnsureConfigFileFreshInstallAndNeverOverwritesExisting(t *testing.T) {
	t.Run("creates new config and backup when missing and defaultRaw provided", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "nested", "config.json")
		created, err := EnsureConfigFile(context.Background(), path, map[string]any{
			"auth-key": "fresh-admin-key",
			"channels": map[string]any{
				"chatgpt": map[string]any{"enabled": true},
				"vivify":  map[string]any{"enabled": true},
				"igly":    map[string]any{"enabled": false},
			},
		})
		if err != nil {
			t.Fatalf("EnsureConfigFile failed: %v", err)
		}
		if !created {
			t.Fatal("expected created=true for fresh config.json")
		}
		if _, err := os.Stat(path + ".bak"); err != nil {
			t.Fatalf("expected .bak file to be created: %v", err)
		}
		store, err := Load(LoadOptions{Path: path, Version: "2.0.0", Env: envMap(nil)})
		if err != nil {
			t.Fatalf("Load after EnsureConfigFile failed: %v", err)
		}
		if store.AuthKey() != "fresh-admin-key" {
			t.Fatalf("AuthKey() = %q", store.AuthKey())
		}

		// 文件已存在时再次调用绝不覆盖。
		beforeBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		createdAgain, err := EnsureConfigFile(context.Background(), path, map[string]any{
			"auth-key": "overwrite-attempt",
		})
		if err != nil {
			t.Fatalf("second EnsureConfigFile failed: %v", err)
		}
		if createdAgain {
			t.Fatal("expected created=false when config.json already exists")
		}
		afterBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(beforeBytes) != string(afterBytes) {
			t.Fatalf("existing config.json was modified:\nbefore=%s\nafter=%s", beforeBytes, afterBytes)
		}
	})

	t.Run("does not overwrite existing backup when primary missing", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		bakContent := `{"auth-key":"from-existing-bak"}`
		if err := os.WriteFile(path+".bak", []byte(bakContent), 0o600); err != nil {
			t.Fatal(err)
		}
		created, err := EnsureConfigFile(context.Background(), path, map[string]any{
			"auth-key": "should-not-overwrite-bak",
		})
		if err != nil {
			t.Fatalf("EnsureConfigFile failed: %v", err)
		}
		if created {
			t.Fatal("expected created=false when .bak recovery copy exists")
		}
		gotBak, _ := os.ReadFile(path + ".bak")
		if string(gotBak) != bakContent {
			t.Fatalf(".bak was overwritten: %s", gotBak)
		}
	})

	t.Run("initializes minimal config when env auth key is set without leaking secret to disk", func(t *testing.T) {
		t.Setenv(AuthKeyEnv, "env-only-secret-key")
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		created, err := EnsureConfigFile(context.Background(), path, nil)
		if err != nil {
			t.Fatalf("EnsureConfigFile with env auth key failed: %v", err)
		}
		if !created {
			t.Fatal("expected created=true when CHATGPT2API_AUTH_KEY is set")
		}
		diskBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(diskBytes), "env-only-secret-key") {
			t.Fatalf("env secret leaked to disk config.json: %s", diskBytes)
		}
		store, err := Load(LoadOptions{Path: path, Version: "2.0.0"})
		if err != nil {
			t.Fatalf("Load with env auth key failed: %v", err)
		}
		if store.AuthKey() != "env-only-secret-key" {
			t.Fatalf("AuthKey() = %q", store.AuthKey())
		}
	})

	t.Run("does not create file when no defaultRaw and no env auth key", func(t *testing.T) {
		t.Setenv(AuthKeyEnv, "")
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		created, err := EnsureConfigFile(context.Background(), path, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if created {
			t.Fatal("expected created=false when neither defaultRaw nor env auth key is provided")
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("file must not be created: %v", statErr)
		}
	})

	t.Run("rejects legacy go_migrate block in defaultRaw", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		created, err := EnsureConfigFile(context.Background(), path, map[string]any{
			"auth-key":   "k",
			"go_migrate": map[string]any{"settings": map[string]any{"enabled": true}},
		})
		var legacyErr *LegacyConfigError
		if !errors.As(err, &legacyErr) || created {
			t.Fatalf("expected *LegacyConfigError and created=false, got created=%v err=%v", created, err)
		}
	})
}

func TestOfflineManualEditAndRestartDoesNotLockStoreWithGenerationSidecar(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://initial"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{
		Patch: map[string]any{"base_url": "http://written-by-go"},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	// 纯 Go 单进程不再生成 <config>.generation.json sidecar。
	sidecarPath := path + ".generation.json"
	if _, err := os.Stat(sidecarPath); !os.IsNotExist(err) {
		t.Fatalf("unexpected .generation.json sidecar created: %v", err)
	}

	// 即使目录中遗留了旧版/损坏的 .generation.json，且运维离线手动编辑了合法 config.json，
	// 重启后也不得因 sidecar checksum 不匹配进入 503 永久锁死状态。
	if err := os.WriteFile(sidecarPath, []byte(`{"schema_version":1,"settings_generation":9,"checksum":"stale-or-broken"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://edited-by-operator","channels":{"vivify":{"enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	restarted, err := Load(LoadOptions{Path: path, Version: "2.0.0", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load after operator offline edit must succeed: %v", err)
	}
	if restarted.BaseURL() != "http://edited-by-operator" {
		t.Fatalf("BaseURL() = %q, want operator edit", restarted.BaseURL())
	}
	if !restarted.ChannelEnabled("vivify", false) {
		t.Fatal("channels.vivify.enabled from operator offline edit should be true")
	}

	// 重启后继续执行在线设置写入与保存均正常成功，不返回 503 ConfigUnavailableError。
	res, err := restarted.Update(context.Background(), SettingsUpdateRequest{
		Patch: map[string]any{"image_retention_days": 14},
	}, "admin")
	if err != nil {
		t.Fatalf("Update after operator offline edit + restart must succeed, got: %v", err)
	}
	if res.Generation != 1 {
		t.Fatalf("in-memory generation after restart write = %d, want 1", res.Generation)
	}
}
