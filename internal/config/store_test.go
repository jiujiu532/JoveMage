package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
			"firefly": map[string]any{"enabled": true, "poll_interval_sec": 3},
		},
		"backup": map[string]any{
			"secret_access_key": "r2-secret",
			"passphrase":        "lock",
			"bucket":            "media",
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
		"turnstile": map[string]any{
			"solver_urls":   "http://127.0.0.1:5072, http://127.0.0.1:5073/",
			"capsolver_key": "cap-secret",
		},
		"go_migrate": map[string]any{
			"transport": map[string]any{
				"curl_cffi": map[string]any{
					"endpoint": "http://127.0.0.1:5073/v1/transport",
					"token":    "bridge-secret",
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	if _, exists := public["auth-key"]; exists {
		t.Fatal("auth-key must not appear in public projection")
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
	turnstile := public["turnstile"].(map[string]any)
	urls, _ := turnstile["solver_urls"].([]string)
	if len(urls) != 2 || urls[0] != "http://127.0.0.1:5072" || urls[1] != "http://127.0.0.1:5073" {
		t.Fatalf("solver urls = %#v", urls)
	}
	if _, exists := turnstile["capsolver_key"]; exists {
		t.Fatal("legacy turnstile secrets must not be projected")
	}
	migration := public["go_migrate"].(map[string]any)
	transportSection := migration["transport"].(map[string]any)
	bridge := transportSection["curl_cffi"].(map[string]any)
	if bridge["token"] != "" || bridge["has_token"] != true {
		t.Fatalf("curl bridge secret leaked: %#v", bridge)
	}
	if bridge["endpoint"] != "http://127.0.0.1:5073/v1/transport" {
		t.Fatalf("curl bridge endpoint lost: %#v", bridge)
	}
	if !store.ChannelEnabled("firefly", false) {
		t.Fatal("channels.firefly.enabled should be readable")
	}
}

func TestPublicSolverURLsStayEmptyWhenUnconfigured(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	public := store.Public()
	turnstile := public["turnstile"].(map[string]any)
	urls, _ := turnstile["solver_urls"].([]string)
	if len(urls) != 0 {
		t.Fatalf("public solver_urls should stay empty, got %#v", urls)
	}
	runtime := store.SolverURLs()
	if len(runtime) != 1 || runtime[0] != DefaultSolverURL {
		t.Fatalf("runtime fallback = %#v", runtime)
	}
}

func TestLegacyFlatKeysAreReadableWithoutWriting(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{
		"auth-key":         "k",
		"basic":            map[string]any{"proxy": "socks5://x", "base_url": "https://example/"},
		"clearance_mode":   "flaresolverr",
		"flaresolverr_url": "http://flare:8191",
		"firefly_enabled":  true,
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
	if !store.ChannelEnabled("firefly", false) {
		t.Fatal("legacy firefly_enabled should be readable")
	}
}

func TestChannelBoolReadsNestedThenLegacyFlat(t *testing.T) {
	t.Parallel()
	nested, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": true, "video_enabled": true},
		},
		"firefly_video_enabled": false,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !nested.ChannelBool("firefly", "video_enabled", false) {
		t.Fatal("nested channels.firefly.video_enabled should win")
	}

	flat, err := LoadFromMap(map[string]any{
		"auth-key":              "k",
		"firefly_video_enabled": true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !flat.ChannelBool("firefly", "video_enabled", false) {
		t.Fatal("legacy firefly_video_enabled should be readable")
	}
	if flat.ChannelBool("firefly", "video_enabled_missing", true) != true {
		t.Fatal("missing channel bool should use fallback")
	}
}

func TestChannelEnvOverridesFireflyEnabledAndVideo(t *testing.T) {
	t.Parallel()
	if ChannelEnvKey("firefly", "enabled") != FireflyEnabledEnv {
		t.Fatalf("enabled env key = %q", ChannelEnvKey("firefly", "enabled"))
	}
	if ChannelEnvKey("firefly", "video_enabled") != FireflyVideoEnabledEnv {
		t.Fatalf("video env key = %q", ChannelEnvKey("firefly", "video_enabled"))
	}

	nestedOff, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": false, "video_enabled": false},
		},
	}, envMap(map[string]string{
		FireflyEnabledEnv:      "true",
		FireflyVideoEnabledEnv: "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !nestedOff.ChannelEnabled("firefly", false) {
		t.Fatal("CHATGPT2API_FIREFLY_ENABLED should override nested false")
	}
	if !nestedOff.ChannelBool("firefly", "video_enabled", false) {
		t.Fatal("CHATGPT2API_FIREFLY_VIDEO_ENABLED should override nested false")
	}

	blankEnv, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": true, "video_enabled": true},
		},
	}, envMap(map[string]string{
		FireflyEnabledEnv:      "   ",
		FireflyVideoEnabledEnv: "",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !blankEnv.ChannelEnabled("firefly", false) {
		t.Fatal("blank FIREFLY_ENABLED must fall back to nested true")
	}
	if !blankEnv.ChannelBool("firefly", "video_enabled", false) {
		t.Fatal("blank FIREFLY_VIDEO_ENABLED must fall back to nested true")
	}

	envOff, err := LoadFromMap(map[string]any{
		"auth-key":              "k",
		"firefly_enabled":       true,
		"firefly_video_enabled": true,
	}, envMap(map[string]string{
		FireflyEnabledEnv:      "false",
		FireflyVideoEnabledEnv: "off",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if envOff.ChannelEnabled("firefly", true) {
		t.Fatal("env false should disable firefly even when flat keys are true")
	}
	if envOff.ChannelBool("firefly", "video_enabled", true) {
		t.Fatal("env off should disable firefly video even when flat keys are true")
	}
}

func TestGoMigrateFlagsDefaultOffAndEnvOverride(t *testing.T) {
	t.Parallel()
	off, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if off.GoChatCompletionsEnabled() || off.GoMessagesEnabled() {
		t.Fatal("shadow flags must default off")
	}

	on, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "messages": false},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !on.GoChatCompletionsEnabled() || on.GoMessagesEnabled() {
		t.Fatal("nested go_migrate flags not applied")
	}

	envOn, err := LoadFromMap(map[string]any{"auth-key": "k"}, envMap(map[string]string{
		GoMessagesEnv: "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !envOn.GoMessagesEnabled() || envOn.GoChatCompletionsEnabled() {
		t.Fatal("env flag should enable only messages")
	}
}

func TestGoWriteEnabledDefaultsOffAndConfigEnvOverride(t *testing.T) {
	t.Parallel()
	off, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"settings", "proxy", "accounts", "auth_users", "gallery", "logs", "usage"} {
		if off.GoWriteEnabled(domain) {
			t.Fatalf("domain %q flag must default off", domain)
		}
	}

	on, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"go_migrate": map[string]any{
			"settings":   map[string]any{"enabled": true},
			"proxy":      map[string]any{"enabled": false},
			"auth_users": map[string]any{"enabled": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !on.GoWriteEnabled("settings") || !on.GoWriteEnabled("auth_users") {
		t.Fatal("nested go_migrate.<domain>.enabled not applied")
	}
	if on.GoWriteEnabled("proxy") || on.GoWriteEnabled("usage") {
		t.Fatal("disabled/missing domain flags must stay off")
	}

	envOn, err := LoadFromMap(map[string]any{"auth-key": "k"}, envMap(map[string]string{
		GoWriteEnvPrefix + "SETTINGS": "true",
		GoWriteEnvPrefix + "USAGE":    "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !envOn.GoWriteEnabled("settings") || !envOn.GoWriteEnabled("usage") {
		t.Fatal("env override must enable domains")
	}
	if envOn.GoWriteEnabled("proxy") {
		t.Fatal("unset env domain must stay off")
	}
}

func TestCurlBridgeConfigAndEnvOverride(t *testing.T) {
	t.Parallel()
	store, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"go_migrate": map[string]any{
			"transport": map[string]any{
				"curl_cffi": map[string]any{
					"endpoint": " http://127.0.0.1:5073/v1/transport ",
					"token":    "file-secret",
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if store.CurlBridgeEndpoint() != "http://127.0.0.1:5073/v1/transport" || store.CurlBridgeToken() != "file-secret" {
		t.Fatalf("bridge config = %q token=%q", store.CurlBridgeEndpoint(), store.CurlBridgeToken())
	}

	disabled, err := LoadFromMap(map[string]any{
		"auth-key": "k",
		"go_migrate": map[string]any{
			"transport": map[string]any{
				"curl_cffi": map[string]any{"endpoint": "http://file", "token": "file-secret"},
			},
		},
	}, envMap(map[string]string{
		CurlBridgeEndpointEnv: "",
		CurlBridgeTokenEnv:    "env-secret",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if disabled.CurlBridgeEndpoint() != "" || disabled.CurlBridgeToken() != "env-secret" {
		t.Fatalf("env override = %q token=%q", disabled.CurlBridgeEndpoint(), disabled.CurlBridgeToken())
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
		"auth-key":        "k",
		"firefly_enabled": float64(1),
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": float64(0)},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !store.ChannelEnabled("firefly", false) {
		t.Fatal("firefly_enabled=1 should be true")
	}
	if store.ChannelEnabled("vivify", true) {
		t.Fatal("channels.vivify.enabled=0 should be false")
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
			"firefly": map[string]any{"cookie": "cf-cookie-secret", "enabled": false},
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
	firefly := channels["firefly"].(map[string]any)
	if firefly["cookie"] != "[REDACTED]" || firefly["enabled"] != false {
		t.Fatalf("nested firefly secret leaked: %#v", firefly)
	}

	blob, err := json.Marshal(public)
	if err != nil {
		t.Fatal(err)
	}
	text := string(blob)
	for _, sentinel := range []string{
		"user:pass", "fb:secret", "bob:secret", "alice:pw", "res:pass",
		"tok-live", "cf-cookie-secret",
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
		"channels":      map[string]any{"firefly": map[string]any{"enabled": true}},
		"model_catalog": map[string]any{"gpt-4o": "chatgpt"},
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
	firefly := channels["firefly"].(map[string]any)
	if firefly["enabled"] != true {
		t.Fatalf("channel enabled flag lost: %#v", firefly)
	}
	catalog := public["model_catalog"].(map[string]any)
	if catalog["gpt-4o"] != "chatgpt" {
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
		"firefly_enabled": true,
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
	if !strings.Contains(string(text), "firefly_enabled") {
		t.Fatalf("legacy flat key lost: %s", text)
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
