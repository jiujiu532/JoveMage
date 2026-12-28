package config

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPBKDF2HMACSHA256StandardVectorAndVerification(t *testing.T) {
	t.Parallel()

	// RFC 7914 / 标准 PBKDF2-HMAC-SHA256 测试向量：password="password", salt="salt", iter=1, dkLen=32
	got1 := hex.EncodeToString(pbkdf2HMACSHA256([]byte("password"), []byte("salt"), 1, 32))
	want1 := "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b"
	if got1 != want1 {
		t.Fatalf("PBKDF2 vector (c=1) = %s, want %s", got1, want1)
	}

	// iter=2
	got2 := hex.EncodeToString(pbkdf2HMACSHA256([]byte("password"), []byte("salt"), 2, 32))
	want2 := "ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43"
	if got2 != want2 {
		t.Fatalf("PBKDF2 vector (c=2) = %s, want %s", got2, want2)
	}

	hash, err := HashAdminPassword("S3cur3-Admin-P@ss!")
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "pbkdf2$sha256$120000$") {
		t.Fatalf("unexpected hash prefix: %s", hash)
	}
	if !IsAdminPasswordHash(hash) {
		t.Fatalf("IsAdminPasswordHash returned false for %s", hash)
	}
	if !VerifyAdminPasswordHash(hash, "S3cur3-Admin-P@ss!") {
		t.Fatal("VerifyAdminPasswordHash rejected correct password")
	}
	if VerifyAdminPasswordHash(hash, "wrong-password") {
		t.Fatal("VerifyAdminPasswordHash accepted wrong password")
	}
	if VerifyAdminPasswordHash(hash, "") {
		t.Fatal("VerifyAdminPasswordHash accepted empty password")
	}
	if VerifyAdminPasswordHash("pbkdf2$sha256$10$aaaa$bbbb", "S3cur3-Admin-P@ss!") {
		t.Fatal("VerifyAdminPasswordHash accepted malformed/weak hash")
	}
}

func TestStoreAdminPasswordHashEnvAndResetRemovesPlainAuthKey(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"initial-plain-admin","base_url":"https://console.example.test"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := Load(LoadOptions{Path: cfgPath, Version: "2.0.0", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !store.HasAdminCredential() {
		t.Fatal("expected HasAdminCredential() == true")
	}
	if !store.VerifyAdminPassword("initial-plain-admin") {
		t.Fatal("VerifyAdminPassword rejected initial auth-key")
	}
	if store.VerifyAdminPassword("wrong") {
		t.Fatal("VerifyAdminPassword accepted wrong password")
	}

	// 错误的当前密码不得重置。
	err = store.ResetAdminPassword(context.Background(), "wrong-old", "new-strong-pass-8899")
	var authErr *AdminPasswordAuthError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected *AdminPasswordAuthError, got %T: %v", err, err)
	}

	// 空白新密码不得重置。
	err = store.ResetAdminPassword(context.Background(), "initial-plain-admin", "   ")
	var valErr *SettingsValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *SettingsValidationError, got %T: %v", err, err)
	}

	// 正常重置密码：必须只写 admin_password_hash 并从磁盘彻底删除明文 auth-key。
	if err := store.ResetAdminPassword(context.Background(), "initial-plain-admin", "new-strong-pass-8899"); err != nil {
		t.Fatalf("ResetAdminPassword: %v", err)
	}
	if store.VerifyAdminPassword("initial-plain-admin") {
		t.Fatal("old password still accepted after ResetAdminPassword")
	}
	if !store.VerifyAdminPassword("new-strong-pass-8899") {
		t.Fatal("new password rejected after ResetAdminPassword")
	}

	diskBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	diskText := string(diskBytes)
	if strings.Contains(diskText, "initial-plain-admin") || strings.Contains(diskText, "auth-key") {
		t.Fatalf("plain auth-key remained on disk after reset: %s", diskText)
	}
	if strings.Contains(diskText, "new-strong-pass-8899") {
		t.Fatalf("new plain password leaked to disk: %s", diskText)
	}
	if !strings.Contains(diskText, "admin_password_hash") || !strings.Contains(diskText, "pbkdf2$sha256$") {
		t.Fatalf("admin_password_hash missing on disk: %s", diskText)
	}

	// Public() 绝不泄露 admin_password_hash。
	pub := store.Public()
	if _, exists := pub[AdminPasswordHashKey]; exists {
		t.Fatalf("Public() leaked %s: %#v", AdminPasswordHashKey, pub)
	}

	// 重启重新 Load 仅含 admin_password_hash 的配置文件。
	reloaded, err := Load(LoadOptions{Path: cfgPath, Version: "2.0.0", Env: envMap(nil)})
	if err != nil {
		t.Fatalf("reload with admin_password_hash only failed: %v", err)
	}
	if !reloaded.VerifyAdminPassword("new-strong-pass-8899") {
		t.Fatal("reloaded store rejected new admin password")
	}
}

func TestStoreAdminPasswordEnvPriorityAndCorruptHashRejection(t *testing.T) {
	t.Parallel()

	// JOVEMAGE_ADMIN_PASSWORD 优先于 CHATGPT2API_ADMIN_PASSWORD 与文件配置。
	store, err := LoadFromMap(map[string]any{"auth-key": "file-pass"}, envMap(map[string]string{
		AdminPasswordEnv:       "jovemage-env-pass",
		CompatAdminPasswordEnv: "compat-env-pass",
		AuthKeyEnv:             "legacy-env-pass",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !store.VerifyAdminPassword("jovemage-env-pass") || store.VerifyAdminPassword("compat-env-pass") || store.VerifyAdminPassword("file-pass") {
		t.Fatal("JOVEMAGE_ADMIN_PASSWORD priority failed")
	}

	// 损坏的 admin_password_hash 必须拒绝加载。
	if _, err := LoadFromMap(map[string]any{AdminPasswordHashKey: "not-a-valid-pbkdf2-hash"}, nil); err == nil {
		t.Fatal("corrupt admin_password_hash must fail LoadFromMap")
	}

	// 未初始化的空 Store 保持管理凭据关闭。
	emptyStore := &Store{}
	if emptyStore.HasAdminCredential() || emptyStore.VerifyAdminPassword("") || emptyStore.VerifyAdminPassword("any") {
		t.Fatal("unconfigured Store must keep admin credential closed")
	}
}

func TestStoreEnvBootstrapPasswordResetSurvivesRestartWithSameEnv(t *testing.T) {
	t.Parallel()

	for _, envKey := range []string{AuthKeyEnv, CompatAdminPasswordEnv, AdminPasswordEnv} {
		envKey := envKey
		t.Run(envKey, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			bootEnv := envMap(map[string]string{envKey: "boot-pw"})

			if _, err := EnsureConfigFile(context.Background(), cfgPath, map[string]any{"log_levels": []string{"info"}}); err != nil {
				t.Fatalf("EnsureConfigFile: %v", err)
			}

			first, err := Load(LoadOptions{Path: cfgPath, Version: "2.0.0", Env: bootEnv})
			if err != nil {
				t.Fatalf("initial Load: %v", err)
			}
			if !first.VerifyAdminPassword("boot-pw") {
				t.Fatal("expected bootstrap password to work before reset")
			}

			if err := first.ResetAdminPassword(context.Background(), "boot-pw", "new-pw-2026"); err != nil {
				t.Fatalf("ResetAdminPassword: %v", err)
			}
			if first.VerifyAdminPassword("boot-pw") || !first.VerifyAdminPassword("new-pw-2026") {
				t.Fatal("in-process verification after reset mismatch")
			}

			// 模拟带着同一个启动环境变量重启进程重新 Load config.json：
			// 已落盘的 admin_password_hash 必须优先于引导环境变量生效，旧 boot-pw 必须失效！
			restarted, err := Load(LoadOptions{Path: cfgPath, Version: "2.0.0", Env: bootEnv})
			if err != nil {
				t.Fatalf("restarted Load: %v", err)
			}
			if !restarted.HasAdminCredential() {
				t.Fatal("restarted HasAdminCredential() == false")
			}
			if restarted.VerifyAdminPassword("boot-pw") {
				t.Fatalf("CRITICAL regression: bootstrap env %s=%q resurrected after restart despite persisted admin_password_hash", envKey, "boot-pw")
			}
			if !restarted.VerifyAdminPassword("new-pw-2026") {
				t.Fatal("restarted Store rejected persisted new password")
			}
			if got := restarted.AuthKey(); got != "" {
				t.Fatalf("restarted AuthKey() = %q, want empty when admin_password_hash is persisted", got)
			}
		})
	}
}
