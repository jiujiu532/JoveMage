package config

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectBootstrapFreshCorruptLegacyAndCredentialPrecedence(t *testing.T) {
	t.Parallel()
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("fresh_missing_config_without_env", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.json")
		insp, err := InspectBootstrap(cfgPath, noEnv)
		if err != nil {
			t.Fatalf("InspectBootstrap fresh = %v", err)
		}
		if insp.Exists || insp.HasAdminHash || insp.HasEnvAdmin || insp.InstallState != "" {
			t.Fatalf("unexpected fresh inspection: %+v", insp)
		}
		hash, hasCred, err := ResolveBootstrapAdminHash(insp, noEnv)
		if err != nil || hasCred || hash != "" {
			t.Fatalf("ResolveBootstrapAdminHash fresh = %q %v %v", hash, hasCred, err)
		}
	})

	t.Run("corrupt_config_fails_closed_instead_of_reopening_setup", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{corrupt`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectBootstrap(cfgPath, noEnv); !errors.Is(err, ErrCorruptConfig) {
			t.Fatalf("expected ErrCorruptConfig, got %v", err)
		}
	})

	t.Run("null_or_non_object_config_falls_back_to_bak_or_fails_closed", func(t *testing.T) {
		for _, bad := range []string{`null`, `[]`, `"text"`, `123`} {
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(cfgPath, []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectBootstrap(cfgPath, noEnv); !errors.Is(err, ErrCorruptConfig) {
				t.Fatalf("body %s without bak: got %v, want ErrCorruptConfig", bad, err)
			}
		}

		// 若主文件为 null 但 .bak 有效，自动回退读取 .bak 而不误判为空白或崩溃。
		savedHash, err := HashAdminPasswordWithIterations("bak-fallback-pass-123", 1000)
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(cfgPath, []byte(`null`), 0o600); err != nil {
			t.Fatal(err)
		}
		bakBody := `{"instance_id":"jm_bak_ok","install_state":"installed","admin_password_hash":"` + savedHash + `"}`
		if err := os.WriteFile(cfgPath+".bak", []byte(bakBody), 0o600); err != nil {
			t.Fatal(err)
		}
		insp, err := InspectBootstrap(cfgPath, noEnv)
		if err != nil {
			t.Fatalf("null primary with valid .bak failed: %v", err)
		}
		if !insp.UsedBak || insp.InstanceID != "jm_bak_ok" || insp.InstallState != InstallStateInstalled {
			t.Fatalf("unexpected backup recovery inspection: %+v", insp)
		}
	})

	t.Run("corrupt_admin_password_hash_fails_closed", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"instance_id":"jm_1","install_state":"installed","admin_password_hash":"pbkdf2$sha256$bad"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectBootstrap(cfgPath, noEnv); !errors.Is(err, ErrInvalidBootstrapCredential) {
			t.Fatalf("expected ErrInvalidBootstrapCredential, got %v", err)
		}
	})

	t.Run("legacy_keys_and_deleted_channels_rejected_without_mutation", func(t *testing.T) {
		for _, body := range []string{
			`{"go_migrate":{"enabled":true}}`,
			`{"turnstile":{"enabled":true}}`,
			`{"channels":{"firefly":{"enabled":true}}}`,
		} {
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var legacyErr *LegacyConfigError
			if _, err := InspectBootstrap(cfgPath, noEnv); !errors.As(err, &legacyErr) {
				t.Fatalf("body %s: expected LegacyConfigError, got %v", body, err)
			}
			after, err := os.ReadFile(cfgPath)
			if err != nil || string(after) != body {
				t.Fatalf("legacy config was mutated")
			}
		}
	})

	t.Run("persisted_hash_overrides_env_bootstrap_password", func(t *testing.T) {
		savedHash, err := HashAdminPasswordWithIterations("saved-real-pass-123", 1000)
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(t.TempDir(), "config.json")
		raw := map[string]any{
			InstanceIDKey:        "jm_test_001",
			InstallStateKey:      InstallStateInstalled,
			AdminPasswordHashKey: savedHash,
		}
		if err := WriteBootstrapConfig(context.Background(), cfgPath, raw); err != nil {
			t.Fatal(err)
		}
		env := func(key string) (string, bool) {
			if key == AdminPasswordEnv {
				return "different-env-pass", true
			}
			return "", false
		}
		insp, err := InspectBootstrap(cfgPath, env)
		if err != nil {
			t.Fatalf("InspectBootstrap: %v", err)
		}
		resolvedHash, hasCred, err := ResolveBootstrapAdminHash(insp, env)
		if err != nil || !hasCred || resolvedHash != savedHash {
			t.Fatalf("persisted hash must not be overwritten by env: got=%q want=%q err=%v", resolvedHash, savedHash, err)
		}
	})
}

func TestPublicProjectionRedactsStorageDSNAndInstallMetadata(t *testing.T) {
	t.Parallel()
	dsnSecret := "postgres://admin:super_secret_db_pw_99@db.internal:5432/jovemage?sslmode=require"
	store, err := LoadFromMap(map[string]any{
		"auth-key":      "admin-pw-secret-1234",
		InstanceIDKey:   "jm_internal_id",
		InstallStateKey: InstallStateInstalled,
		StorageConfigKey: map[string]any{
			"backend":        "postgres",
			"dsn":            dsnSecret,
			"password":       "super_secret_db_pw_99",
			"max_open_conns": 64,
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pub := store.Public()
	encoded, err := json.Marshal(pub)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for _, secret := range []string{"super_secret_db_pw_99", "db.internal", dsnSecret, "admin-pw-secret-1234", "jm_internal_id"} {
		if strings.Contains(text, secret) {
			t.Fatalf("Public() leaked sensitive value %q: %s", secret, text)
		}
	}
	storagePub, ok := pub["storage"].(map[string]any)
	if !ok {
		t.Fatalf("Public() missing sanitized storage section: %#v", pub)
	}
	if storagePub["backend"] != "postgres" || storagePub["has_dsn"] != true {
		t.Fatalf("unexpected sanitized storage projection: %#v", storagePub)
	}
	if _, leaked := storagePub["dsn"]; leaked {
		t.Fatalf("storage.dsn must not exist in Public(): %#v", storagePub)
	}
}
