package config

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// ---- M1：writeMu 与公共读访问并发 ----

// TestConcurrentReadersDuringUpdate 在多个公共只读 getter 与 Settings Update 并发时
// 验证不 panic、不崩溃（s.raw 由 rawMu 保护；写路径整体替换不可变 map）。
func TestConcurrentReadersDuringUpdate(t *testing.T) {
	store, _ := newFileStore(t, `{
		"auth-key":"k",
		"base_url":"http://old",
		"channels":{"firefly":{"enabled":true}},
		"firefly_legacy_flat":"flat-value",
		"some_int":7,
		"some_bool":true,
		"turnstile":{"solver_urls":["http://s:5072"]},
		"go_migrate":{"settings":{"enabled":true}}
	}`)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = store.Raw()
				// 命中 channels 分节路径。
				_, _ = store.ChannelValue("firefly", "enabled")
				_ = store.ChannelBool("firefly", "enabled", false)
				// 命中 legacy flat 回退路径 s.raw[id+"_"+field]。
				if v, ok := store.ChannelValue("firefly", "legacy_flat"); !ok || v != "flat-value" {
					t.Errorf("legacy flat ChannelValue = %#v ok=%v", v, ok)
				}
				if v := store.Int("some_int", 0); v != 7 {
					t.Errorf("Int = %d", v)
				}
				if v := store.Bool("some_bool", false); !v {
					t.Errorf("Bool = %v", v)
				}
				_ = store.ConfiguredSolverURLs()
				_ = store.LogLevels()
				_ = store.GoWriteEnabled("settings")
				_ = store.AuthKey()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 20; j++ {
			if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
				"base_url": "http://new",
			}}, "admin"); err != nil {
				t.Errorf("update failed: %v", err)
				return
			}
		}
	}()
	wg.Wait()
	if store.BaseURL() != "http://new" {
		t.Fatalf("final base_url = %q", store.BaseURL())
	}
}

// PublicWithGeneration 必须在同一锁内返回 config 与 generation（原子读）。
func TestPublicWithGenerationAtomic(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	cfg, gen := store.PublicWithGeneration()
	if gen != 0 {
		t.Fatalf("initial generation = %d", gen)
	}
	if cfg["base_url"] != "http://old" {
		t.Fatalf("initial base_url = %#v", cfg["base_url"])
	}
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	cfg, gen = store.PublicWithGeneration()
	if gen != 1 {
		t.Fatalf("generation after update = %d", gen)
	}
	if cfg["base_url"] != "http://new" {
		t.Fatalf("base_url after update = %#v", cfg["base_url"])
	}
}

// ---- M2：Public/GET 外部 mtime 改盘要 reload ----

func TestPublicReloadsExternalChanges(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://external"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 强制判定文件已变（避免依赖文件系统 mtime 精度）。
	store.loadedMtimeNs = 0

	public := store.Public()
	if public["base_url"] != "http://external" {
		t.Fatalf("Public() must reload external change: %#v", public["base_url"])
	}
}

// ---- M3：写后 read-back/checksum 失败用写前快照恢复 ----

func TestRestoreSettingsFileRestoresPreviousContent(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	prev := store.loadRaw()
	if err := jsonio.WriteJSON(context.Background(), path, map[string]any{"auth-key": "k", "base_url": "http://evil"}, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}
	if err := store.restoreConfigFileLocked(path, prev); err != nil {
		t.Fatal(err)
	}
	raw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw["base_url"] != "http://old" {
		t.Fatalf("restored base_url = %#v", raw["base_url"])
	}
	// 内存 raw 仍为旧值（writeSettings 失败路径不提交 readback）。
	if store.BaseURL() != "http://old" {
		t.Fatalf("memory base_url after restore = %q", store.BaseURL())
	}
	// 恢复成功未 fail-closed：后续写可用。
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://after",
	}}, "admin"); err != nil {
		t.Fatalf("store must remain writable after successful restore: %v", err)
	}
}

// ---- M4：masked proxy/proxy_runtime/fallback_proxy 回写不污染 raw ----

func TestUpdatePreservesMaskedProxyValues(t *testing.T) {
	store, path := newFileStore(t, `{
		"auth-key":"k",
		"proxy":"http://user:pass@proxy.example:8080",
		"fallback_proxy":"socks5h://u:p@fallback:1080",
		"proxy_runtime":{
			"enabled":true,
			"proxy_url":"http://ru:rp@run-proxy:3128",
			"resource_proxy_url":"http://rr:pp@res-proxy:3128"
		}
	}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"proxy":          "http://[REDACTED]@proxy.example:8080",
		"fallback_proxy": "socks5h://[REDACTED]@fallback:1080",
		"proxy_runtime": map[string]any{
			"enabled":            true,
			"proxy_url":          "http://[REDACTED]@run-proxy:3128",
			"resource_proxy_url": "http://[REDACTED]@res-proxy:3128",
		},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	if raw["proxy"] != "http://user:pass@proxy.example:8080" {
		t.Fatalf("masked proxy must not pollute raw: %#v", raw["proxy"])
	}
	if raw["fallback_proxy"] != "socks5h://u:p@fallback:1080" {
		t.Fatalf("masked fallback_proxy must not pollute raw: %#v", raw["fallback_proxy"])
	}
	runtime := mapOf(raw["proxy_runtime"])
	if asString(runtime["proxy_url"]) != "http://ru:rp@run-proxy:3128" {
		t.Fatalf("masked proxy_runtime.proxy_url must not pollute raw: %#v", runtime["proxy_url"])
	}
	if asString(runtime["resource_proxy_url"]) != "http://rr:pp@res-proxy:3128" {
		t.Fatalf("masked proxy_runtime.resource_proxy_url must not pollute raw: %#v", runtime["resource_proxy_url"])
	}
}

func TestUpdateMaskedProxyWithoutPreviousBecomesEmpty(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"proxy": "http://[REDACTED]@new.example:8080",
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	if asString(raw["proxy"]) != "" {
		t.Fatalf("masked proxy with no previous must become empty: %#v", raw["proxy"])
	}
}

func TestUpdateWritesNewProxyWhenNotMasked(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy":"http://user:pass@old.example:8080"}`)
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"proxy": "http://new.example:8080",
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := readSettingsPrimary(path)
	if asString(raw["proxy"]) != "http://new.example:8080" {
		t.Fatalf("non-masked new proxy must be written: %#v", raw["proxy"])
	}
}

// ---- 小修：solver_urls 不去重（Python 语义） ----

func TestNormalizeSolverURLsKeepsDuplicates(t *testing.T) {
	urls := normalizeSolverURLs("http://a:5072, http://a:5072/, ,http://b:5073")
	if len(urls) != 3 {
		t.Fatalf("solver_urls = %#v, want 3 entries (duplicates preserved)", urls)
	}
	if urls[0] != "http://a:5072" || urls[1] != "http://a:5072" || urls[2] != "http://b:5073" {
		t.Fatalf("solver_urls = %#v", urls)
	}
}

// ---- 小修：legacyBasic 负值最低为 1 ----

func TestLegacyBasicNegativeClampsToOne(t *testing.T) {
	basic := legacyBasicFromSettings(map[string]any{"image_retention_days": -5})
	if asInt(basic["image_expire_hours"], 0) != 1 {
		t.Fatalf("image_expire_hours = %#v, want 1", basic["image_expire_hours"])
	}
	// 0 → 默认 30（Python `or 30`）。
	basic = legacyBasicFromSettings(map[string]any{"image_retention_days": 0})
	if asInt(basic["image_expire_hours"], 0) != 30 {
		t.Fatalf("image_expire_hours = %#v, want 30", basic["image_expire_hours"])
	}
}

// ---- 小修：legacy clearance_refresh_interval 提升进 proxy_runtime ----

func TestPromoteLegacyProxyRuntimeCarriesRefreshInterval(t *testing.T) {
	next := promoteLegacySettings(map[string]any{
		"clearance_mode":             "flaresolverr",
		"flaresolverr_url":           "http://fl:8191",
		"clearance_refresh_interval": 120,
	})
	runtime := mapOf(next["proxy_runtime"])
	if runtime == nil {
		t.Fatalf("proxy_runtime not promoted: %#v", next)
	}
	clearance := mapOf(runtime["clearance"])
	if asInt(clearance["refresh_interval"], 0) != 120 {
		t.Fatalf("refresh_interval = %#v, want 120", clearance["refresh_interval"])
	}
	// 小于 60 的旧值按 Python max(60, n) 钳到 60。
	next = promoteLegacySettings(map[string]any{
		"clearance_mode":             "manual",
		"clearance_refresh_interval": 30,
	})
	clearance = mapOf(mapOf(next["proxy_runtime"])["clearance"])
	if asInt(clearance["refresh_interval"], 0) != 60 {
		t.Fatalf("refresh_interval = %#v, want 60", clearance["refresh_interval"])
	}
}
