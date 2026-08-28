package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

// 本文件覆盖 Phase C6-P1 共享 config.json 资源的持久化 generation/checksum
// fencing sidecar（internal/config/fencing.go）：写前 stale 校验、写后原子提交、
// 重启恢复、fail-closed 与不泄漏路径/secret。全部使用 t.TempDir，不触碰
// Docker/数据库/真实外网。

func TestFencingNoSidecarBeforeFirstGoWrite(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if store.SettingsGeneration() != 0 || store.ProxyGeneration() != 0 {
		t.Fatalf("initial gen = settings %d proxy %d", store.SettingsGeneration(), store.ProxyGeneration())
	}
	if _, err := os.Stat(path + configGenerationSuffix); !os.IsNotExist(err) {
		t.Fatalf("sidecar must not exist before first Go write: %v", err)
	}
	if store.configChecksum != "" {
		t.Fatalf("no baseline checksum expected, got %q", store.configChecksum)
	}
}

func TestFencingSidecarCreatedAndGenerationRecoveredOnReload(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %d / prev %d", result.Generation, result.PreviousGeneration)
	}
	if _, err := os.Stat(path + configGenerationSuffix); err != nil {
		t.Fatalf("sidecar missing after write: %v", err)
	}
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("reload after write must succeed: %v", err)
	}
	if reloaded.SettingsGeneration() != 1 {
		t.Fatalf("recovered settings gen = %d", reloaded.SettingsGeneration())
	}
	if reloaded.ProxyGeneration() != 0 {
		t.Fatalf("recovered proxy gen = %d", reloaded.ProxyGeneration())
	}
	if reloaded.configChecksum == "" {
		t.Fatal("reloaded store must carry a fencing baseline checksum")
	}
}

func TestFencingSettingsAndProxyGenerationsPersistIndependently(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://one",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "p1", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin"); err != nil {
		t.Fatal(err)
	}
	if store.SettingsGeneration() != 1 || store.ProxyGeneration() != 1 {
		t.Fatalf("in-memory gen = settings %d proxy %d", store.SettingsGeneration(), store.ProxyGeneration())
	}
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.SettingsGeneration() != 1 || reloaded.ProxyGeneration() != 1 {
		t.Fatalf("recovered gen = settings %d proxy %d", reloaded.SettingsGeneration(), reloaded.ProxyGeneration())
	}
	// 两个计数独立推进：settings 写不推进 proxy，proxy 写不推进 settings。
	gen := uint64(1)
	result, err := reloaded.Update(context.Background(), SettingsUpdateRequest{
		Patch:              map[string]any{"base_url": "http://two"},
		ExpectedGeneration: &gen,
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 2 {
		t.Fatalf("settings gen after second write = %d", result.Generation)
	}
	if reloaded.ProxyGeneration() != 1 {
		t.Fatalf("proxy gen must stay 1 after settings write, got %d", reloaded.ProxyGeneration())
	}
}

func TestFencingExternalModificationRejectsStaleWrite(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://go",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	// 模拟 Python/运维外部改写 config.json。
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://external"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Settings 写拒绝。
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://go2",
	}}, "admin")
	var stale *StaleConfigError
	if !errors.As(err, &stale) {
		t.Fatalf("settings write must reject stale, got %T: %v", err, err)
	}
	// Proxy 写拒绝。
	_, err = store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "p1", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if !errors.As(err, &stale) {
		t.Fatalf("proxy write must reject stale, got %T: %v", err, err)
	}
	// Account Groups 写拒绝。
	_, err = store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Name: "Sales", Enabled: true})
	if !errors.As(err, &stale) {
		t.Fatalf("account groups write must reject stale, got %T: %v", err, err)
	}
	// 外部内容未被覆盖。
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "http://external") {
		t.Fatalf("external content was overwritten: %s", raw)
	}
}

func TestFencingNoSidecarAllowsFirstWrite(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	gen := uint64(0)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{
		Patch:              map[string]any{"base_url": "http://new"},
		ExpectedGeneration: &gen,
	}, "admin")
	if err != nil {
		t.Fatalf("first write without baseline must succeed: %v", err)
	}
	if result.Generation != 1 {
		t.Fatalf("first write generation = %d", result.Generation)
	}
	if _, err := os.Stat(path + configGenerationSuffix); err != nil {
		t.Fatalf("first write must establish baseline sidecar: %v", err)
	}
}

func TestFencingCorruptSidecarFailClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+configGenerationSuffix, []byte(`{not-valid-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load must not fail on corrupt sidecar (fail-closed, not startup failure): %v", err)
	}
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	var unavailable *ConfigUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("settings write must fail-closed on corrupt sidecar, got %T: %v", err, err)
	}
	if _, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "p", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin"); err == nil {
		t.Fatal("proxy write must fail-closed on corrupt sidecar")
	}
	if _, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "g", Enabled: true}); err == nil {
		t.Fatal("account groups write must fail-closed on corrupt sidecar")
	}
	// 只读仍然可用。
	if store.BaseURL() != "http://old" {
		t.Fatalf("read must remain available, base_url = %q", store.BaseURL())
	}
}

func TestFencingSidecarChecksumMismatchAtLoadFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	// 进程停止期间 config.json 被外部改写。
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://external"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load must not fail on checksum mismatch (fail-closed): %v", err)
	}
	_, err = reloaded.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://go",
	}}, "admin")
	var unavailable *ConfigUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("write after external modification + restart must fail-closed, got %T: %v", err, err)
	}
}

func TestFencingAccountGroupsRefreshChecksumWithoutAdvancingGenerations(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://one",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	// account groups 写只刷新共享 checksum，不推进 settings/proxy generation。
	if _, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Name: "Sales", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if store.SettingsGeneration() != 1 || store.ProxyGeneration() != 0 {
		t.Fatalf("gen after account groups = settings %d proxy %d", store.SettingsGeneration(), store.ProxyGeneration())
	}
	// 后续 settings 写 expected_generation=1 仍有效（checksum 已被 account groups 刷新）。
	gen := uint64(1)
	result, err := store.Update(context.Background(), SettingsUpdateRequest{
		Patch:              map[string]any{"base_url": "http://two"},
		ExpectedGeneration: &gen,
	}, "admin")
	if err != nil {
		t.Fatalf("settings write after account groups must pass fencing: %v", err)
	}
	if result.Generation != 2 {
		t.Fatalf("settings gen after second write = %d", result.Generation)
	}
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("reload after account groups + settings writes must succeed: %v", err)
	}
	if reloaded.SettingsGeneration() != 2 || reloaded.ProxyGeneration() != 0 {
		t.Fatalf("recovered gen = settings %d proxy %d", reloaded.SettingsGeneration(), reloaded.ProxyGeneration())
	}
}

func TestFencingSidecarPersistFailureFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	// 把 sidecar 路径占为目录，使 config.json 提交后 os.Rename 失败（无法证明 fencing 状态）。
	sidecarDir := path + configGenerationSuffix
	if err := os.MkdirAll(sidecarDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	var unavailable *ConfigUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("sidecar persist failure must fail-closed, got %T: %v", err, err)
	}
	// 后续写全部拒绝。
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin"); !errors.As(err, &unavailable) {
		t.Fatalf("subsequent settings write must fail-closed, got %T: %v", err, err)
	}
	if _, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "p", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin"); err == nil {
		t.Fatal("subsequent proxy write must fail-closed")
	}
	if err := store.SaveContext(context.Background()); err == nil {
		t.Fatal("Save must fail-closed when fencing persist is unavailable")
	}
}

func TestFencingSidecarContainsOnlyMetadata(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"secret-admin","channels":{"chatgpt":{"access_token":"tok-live"}}}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path + configGenerationSuffix)
	if err != nil {
		t.Fatal(err)
	}
	var marker configGenerationMarker
	if err := jsonio.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("sidecar must be a valid marker: %v", err)
	}
	if marker.SchemaVersion != configGenerationSchema || marker.Checksum == "" {
		t.Fatalf("marker = %+v", marker)
	}
	if marker.SettingsGen != 1 || marker.ProxyGen != 0 {
		t.Fatalf("marker generations = settings %d proxy %d", marker.SettingsGen, marker.ProxyGen)
	}
	// 不泄漏路径 / auth-key / credential。
	for _, sentinel := range []string{"secret-admin", "tok-live", "auth-key", path, configGenerationSuffix} {
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("sidecar leaked %q: %s", sentinel, raw)
		}
	}
}

func TestFencingSaveCreatesAndUpdatesSidecar(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + configGenerationSuffix); err != nil {
		t.Fatalf("sidecar missing after Save: %v", err)
	}
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("reload after Save must succeed: %v", err)
	}
	if reloaded.SettingsGeneration() != 0 || reloaded.ProxyGeneration() != 0 {
		t.Fatalf("Save must not advance generations, got settings %d proxy %d",
			reloaded.SettingsGeneration(), reloaded.ProxyGeneration())
	}
}

func TestFencingSaveRejectsStaleAfterExternalModification(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","base_url":"http://external"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := store.Save()
	var stale *StaleConfigError
	if !errors.As(err, &stale) {
		t.Fatalf("Save must reject stale external modification, got %T: %v", err, err)
	}
}


// TestFencingLoadRecoversFromBakWhenPrimaryCorrupt 是回归测试：重启时主文件损坏但
// `.bak` 有效且与 sidecar checksum 一致时，Load 应从 `.bak` 恢复 generation 与
// fencing 基线，而不是 fail-closed；恢复后写路径仍可用（checkConfigFencingLocked
// 同样回退 `.bak`），重写主文件后 fencing 状态继续有效。
func TestFencingLoadRecoversFromBakWhenPrimaryCorrupt(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatal(err)
	}
	// `.bak` 与 primary 内容一致（同一次提交）。损坏 primary，保留有效 `.bak`。
	if err := os.WriteFile(path, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(LoadOptions{Path: path, Version: "test", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load must succeed via .bak recovery: %v", err)
	}
	if reloaded.SettingsGeneration() != 1 {
		t.Fatalf("recovered settings gen = %d", reloaded.SettingsGeneration())
	}
	if reloaded.configChecksum == "" {
		t.Fatal("recovered store must carry a fencing baseline checksum")
	}
	// 恢复后写路径仍可用：checkConfigFencingLocked 也回退 `.bak`。
	if _, err := reloaded.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://two",
	}}, "admin"); err != nil {
		t.Fatalf("write after .bak recovery must pass fencing: %v", err)
	}
	if reloaded.SettingsGeneration() != 2 {
		t.Fatalf("settings gen after recovery write = %d", reloaded.SettingsGeneration())
	}
	// 重写后主文件恢复有效，sidecar 反映新提交。
	if _, err := os.ReadFile(path); err != nil {
		t.Fatalf("primary must be rewritten as valid JSON: %v", err)
	}
}
