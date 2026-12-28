package config

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStoreExportAndApplyBusinessSettingsPreservesInstanceIdentity(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminHash, err := HashAdminPassword("target-admin-secret-123")
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}

	initial := map[string]any{
		InstanceIDKey:        "inst_target_keep",
		InstallStateKey:      InstallStateInstalled,
		AdminPasswordHashKey: adminHash,
		StorageConfigKey: map[string]any{
			"backend": "postgres",
			"dsn":     "postgres://target:secret@127.0.0.1:5432/targetdb",
		},
		"listen":           "127.0.0.1:9000",
		"image_model_name": "gpt-image-tuesday",
		"base_url":         "https://tuesday.example.com",
		"proxy_profiles": []any{
			map[string]any{"id": "p_tue", "name": "Tuesday", "url": "http://u:p@127.0.0.1:8080"},
		},
		"log_levels": []string{"info", "error"},
	}
	if err := WriteBootstrapConfig(context.Background(), cfgPath, initial); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}

	store, err := Load(LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// 1. ExportBusinessSettings 严禁泄露实例标识、管理员哈希、数据库 DSN 或监听地址。
	exported := store.ExportBusinessSettings()
	for _, forbidden := range []string{InstanceIDKey, InstallStateKey, AdminPasswordHashKey, StorageConfigKey, "listen", "auth-key"} {
		if _, exists := exported[forbidden]; exists {
			t.Fatalf("ExportBusinessSettings must not contain deployment key %q", forbidden)
		}
	}
	if exported["image_model_name"] != "gpt-image-tuesday" {
		t.Fatalf("expected exported image_model_name, got %#v", exported["image_model_name"])
	}

	// 2. ApplyBusinessSettingsPatch 尝试注入恶意部署键时必须被忽略，且 Q5 完整回退至备份时间点（移除周二多余业务键）。
	mondayBackup := map[string]any{
		InstanceIDKey:        "inst_attacker_override",
		InstallStateKey:      InstallStateInstalling,
		AdminPasswordHashKey: "pbkdf2_sha256$1$aaaa$bbbb",
		StorageConfigKey: map[string]any{
			"backend": "mysql",
			"dsn":     "attacker:pw@tcp(1.2.3.4:3306)/evil",
		},
		"listen":           "0.0.0.0:1",
		"image_model_name": "gpt-image-monday",
		"proxy_profiles": []any{
			map[string]any{"id": "p_mon", "name": "Monday", "url": "http://m:sec@127.0.0.1:7890"},
		},
	}
	if err := store.ApplyBusinessSettingsPatch(context.Background(), mondayBackup); err != nil {
		t.Fatalf("ApplyBusinessSettingsPatch: %v", err)
	}

	raw := store.Raw()
	if raw[InstanceIDKey] != "inst_target_keep" {
		t.Fatalf("instance_id mutated: %v", raw[InstanceIDKey])
	}
	if raw[InstallStateKey] != InstallStateInstalled {
		t.Fatalf("install_state mutated: %v", raw[InstallStateKey])
	}
	if raw[AdminPasswordHashKey] != adminHash {
		t.Fatal("admin_password_hash mutated")
	}
	storageMap, _ := raw[StorageConfigKey].(map[string]any)
	if storageMap["backend"] != "postgres" {
		t.Fatalf("storage config mutated: %#v", storageMap)
	}
	if raw["listen"] != "127.0.0.1:9000" {
		t.Fatalf("listen mutated: %v", raw["listen"])
	}
	if raw["image_model_name"] != "gpt-image-monday" {
		t.Fatalf("expected restored image_model_name=gpt-image-monday, got %v", raw["image_model_name"])
	}
	if _, stillHasTuesdayBaseURL := raw["base_url"]; stillHasTuesdayBaseURL {
		t.Fatalf("expected post-backup base_url to be cleared by Q5 rollback, got %v", raw["base_url"])
	}
	profiles := store.ProxyProfiles()
	if len(profiles) != 1 || profiles[0]["id"] != "p_mon" {
		t.Fatalf("expected restored Monday proxy_profiles, got %#v", profiles)
	}

	// 3. 拒绝旧版禁止键与已删除渠道。
	if err := store.ApplyBusinessSettingsPatch(context.Background(), map[string]any{
		"go_migrate": map[string]any{"enabled": true},
	}); err == nil {
		t.Fatal("expected legacy key rejection")
	}
	if err := store.ApplyBusinessSettingsPatch(context.Background(), map[string]any{
		"channels": map[string]any{"firefly": map[string]any{"enabled": true}},
	}); err == nil {
		t.Fatal("expected deleted channel rejection")
	}
}
