package auth

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func strPtr(value string) *string { return &value }
func boolPtr(value bool) *bool    { return &value }

func newTestKeyRepo(t *testing.T, adminSecret string, initial ...map[string]any) (*APIKeyRepository, *storage.JSONReader, string) {
	t.Helper()
	dir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	if len(initial) > 0 {
		if err := writer.SaveAuthKeys(context.Background(), initial); err != nil {
			t.Fatal(err)
		}
	}
	isAdmin := func(candidate string) bool {
		return adminSecret != "" && candidate == adminSecret
	}
	repo := NewKeyRepository(writer, reader, authKeysPath, channels.Default(), isAdmin)
	return repo, reader, authKeysPath
}

func TestKeyRepositoryCreateRolelessAndNoSecretLeak(t *testing.T) {
	t.Parallel()
	repo, reader, path := newTestKeyRepo(t, "admin-secret")

	res, err := repo.Create(context.Background(), APIKeyCreate{
		Name:            "Render Worker",
		AllowedChannels: []any{"Vivify", "igly", "vivify"},
	}, DomainWriteMeta{IdempotencyKey: "idem-create-1"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(res.RawKey, "sk-") || len(res.RawKey) < 20 {
		t.Fatalf("unexpected raw key: %q", res.RawKey)
	}
	for _, forbiddenField := range []string{"role", "key_hash", "key"} {
		if _, exists := res.Item[forbiddenField]; exists {
			t.Fatalf("public item must not contain %q: %#v", forbiddenField, res.Item)
		}
	}
	prefix, _ := res.Item["key_prefix"].(string)
	if !strings.HasPrefix(prefix, "sk-...") || strings.Contains(prefix, res.RawKey) {
		t.Fatalf("invalid key_prefix %q", prefix)
	}
	scope, _ := res.Item["allowed_channels"].([]string)
	if len(scope) != 2 || scope[0] != "vivify" || scope[1] != "igly" {
		t.Fatalf("scope = %#v", res.Item["allowed_channels"])
	}

	// 磁盘只写 hash 与掩码前缀，绝不写明文 key 或 role。
	diskBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	diskText := string(diskBytes)
	if strings.Contains(diskText, res.RawKey) {
		t.Fatal("raw key leaked to auth_keys.json")
	}
	if strings.Contains(diskText, `"role"`) {
		t.Fatalf("role field must not be written to auth_keys.json: %s", diskText)
	}
	if !strings.Contains(diskText, HashKey(res.RawKey)) {
		t.Fatal("key_hash missing from auth_keys.json")
	}

	// 同一 idempotency_key 重放 create 返回 SecretReplayUnavailableError（绝不重放明文 key）。
	_, replayErr := repo.Create(context.Background(), APIKeyCreate{
		Name:            "Render Worker",
		AllowedChannels: []any{"vivify", "igly"},
	}, DomainWriteMeta{IdempotencyKey: "idem-create-1"}, Actor{ID: "admin"})
	var secretReplay *SecretReplayUnavailableError
	if !errors.As(replayErr, &secretReplay) {
		t.Fatalf("expected *SecretReplayUnavailableError, got %T: %v", replayErr, replayErr)
	}

	// 同一 idempotency_key 改参数返回 IdempotencyConflictError。
	_, conflictErr := repo.Create(context.Background(), APIKeyCreate{
		Name: "Different Name",
	}, DomainWriteMeta{IdempotencyKey: "idem-create-1"}, Actor{ID: "admin"})
	var idemConflict *IdempotencyConflictError
	if !errors.As(conflictErr, &idemConflict) {
		t.Fatalf("expected *IdempotencyConflictError, got %T: %v", conflictErr, conflictErr)
	}

	if len(reader.LoadAuthKeys()) != 1 {
		t.Fatalf("expected 1 stored key, got %d", len(reader.LoadAuthKeys()))
	}
}

func TestKeyRepositoryRejectsDeletedAndUnknownChannels(t *testing.T) {
	t.Parallel()
	repo, _, _ := newTestKeyRepo(t, "admin-secret")

	for _, badChannel := range []string{"firefly", "gptimage2", "elss", "tokshub", "unknown-channel", ""} {
		_, err := repo.Create(context.Background(), APIKeyCreate{
			Name:            "Bad-" + badChannel,
			AllowedChannels: []any{badChannel},
		}, DomainWriteMeta{}, Actor{ID: "admin"})
		var valErr *ValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("channel %q must fail with *ValidationError, got %T: %v", badChannel, err, err)
		}
	}

	// nil 与空数组均合法，表示全部保留渠道（JSON 序列化为 null）。
	rNil, err := repo.Create(context.Background(), APIKeyCreate{Name: "All-Nil", AllowedChannels: nil}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(rNil.Item)
	if !strings.Contains(string(b), `"allowed_channels":null`) {
		t.Fatalf("expected allowed_channels:null, got %s", b)
	}

	rEmpty, err := repo.Create(context.Background(), APIKeyCreate{Name: "All-Empty", AllowedChannels: []any{}}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(rEmpty.Item)
	if !strings.Contains(string(b2), `"allowed_channels":null`) {
		t.Fatalf("expected allowed_channels:null for empty slice, got %s", b2)
	}
}

func TestKeyRepositoryRotatePreservesIDAndInvalidatesOldSecret(t *testing.T) {
	t.Parallel()
	repo, _, _ := newTestKeyRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), APIKeyCreate{
		Name:            "Mobile App",
		AllowedChannels: []string{"chatgpt", "vivify"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	keyID := created.Item["id"].(string)
	oldKey := created.RawKey

	rotated, err := repo.Rotate(context.Background(), keyID, DomainWriteMeta{IdempotencyKey: "rot-1"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	newKey := rotated.RawKey
	if newKey == "" || newKey == oldKey {
		t.Fatalf("rotated key invalid: old=%q new=%q", oldKey, newKey)
	}
	if rotated.Item["id"] != keyID {
		t.Fatalf("Rotate changed stable key ID: got %v, want %s", rotated.Item["id"], keyID)
	}
	if rotated.Item["name"] != "Mobile App" {
		t.Fatalf("Rotate changed name: %v", rotated.Item["name"])
	}
	if rotated.Item["rotated_at"] == nil || rotated.Item["rotated_at"] == "" {
		t.Fatalf("Rotate did not set rotated_at: %#v", rotated.Item)
	}

	// 旧凭据立即失效，新凭据立即生效。
	if matchStoredAPIKey(repo, oldKey) != nil {
		t.Fatal("old key must be immediately invalidated after Rotate")
	}
	matched := matchStoredAPIKey(repo, newKey)
	if matched == nil || matched.ID != keyID {
		t.Fatalf("new key failed to authenticate with stable ID: %+v", matched)
	}

	// 轮换幂等重放同样返回 SecretReplayUnavailableError。
	_, replayErr := repo.Rotate(context.Background(), keyID, DomainWriteMeta{IdempotencyKey: "rot-1"}, Actor{ID: "admin"})
	var secretReplay *SecretReplayUnavailableError
	if !errors.As(replayErr, &secretReplay) {
		t.Fatalf("expected *SecretReplayUnavailableError on rotate replay, got %T: %v", replayErr, replayErr)
	}
}

func TestKeyRepositoryUpdateToggleDeleteAndConcurrency(t *testing.T) {
	t.Parallel()
	repo, _, _ := newTestKeyRepo(t, "admin-secret")

	k1, err := repo.Create(context.Background(), APIKeyCreate{Name: "App A"}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	k2, err := repo.Create(context.Background(), APIKeyCreate{Name: "App B"}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	id1 := k1.Item["id"].(string)
	id2 := k2.Item["id"].(string)

	// 停用 k1 后 k1 立即失效，不影响 k2。
	_, err = repo.Update(context.Background(), id1, APIKeyPatch{
		Fields:  map[string]bool{"enabled": true, "allowed_channels": true},
		Enabled: boolPtr(false),
		Scope:   []any{"igly"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update disable: %v", err)
	}
	if matchStoredAPIKey(repo, k1.RawKey) != nil {
		t.Fatal("disabled k1 must not authenticate")
	}
	if matchStoredAPIKey(repo, k2.RawKey) == nil {
		t.Fatal("k2 must remain active when k1 is disabled")
	}

	// 删除 k1、k2（无 last-admin 限制）。
	if _, err := repo.Delete(context.Background(), id1, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Delete k1: %v", err)
	}
	if _, err := repo.Delete(context.Background(), id2, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Delete k2: %v", err)
	}
	items, _, err := repo.List(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("expected empty list after deleting all keys, got len=%d err=%v", len(items), err)
	}

	// 并发创建 8 把默认名称密钥无丢写。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := repo.Create(context.Background(), APIKeyCreate{}, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
				t.Errorf("concurrent create: %v", err)
			}
		}()
	}
	wg.Wait()
	items, _, err = repo.List(context.Background())
	if err != nil || len(items) != 8 {
		t.Fatalf("concurrent create expected 8 keys, got %d (err=%v)", len(items), err)
	}
}

func TestLegacyDeletedChannelScopeProjectsEmptyArrayAndNeverEscalatesOnRename(t *testing.T) {
	t.Parallel()

	legacySecret := "sk-legacy-firefly-only-11111111"
	allSecret := "sk-unrestricted-all-22222222"
	repo, _, _ := newTestKeyRepo(t, "admin-secret",
		map[string]any{
			"id":               "k-legacy-firefly",
			"name":             "Legacy Firefly App",
			"key_hash":         HashKey(legacySecret),
			"key_prefix":       MaskKeyPrefix(legacySecret),
			"enabled":          true,
			"allowed_channels": []any{"firefly", "gptimage2"},
			"created_at":       "2026-01-01T00:00:00Z",
		},
		map[string]any{
			"id":               "k-all",
			"name":             "All Retained App",
			"key_hash":         HashKey(allSecret),
			"key_prefix":       MaskKeyPrefix(allSecret),
			"enabled":          true,
			"allowed_channels": nil,
			"created_at":       "2026-01-01T00:00:00Z",
		},
	)

	items, _, err := repo.List(context.Background())
	if err != nil || len(items) != 2 {
		t.Fatalf("List: len=%d err=%v", len(items), err)
	}

	// k-legacy-firefly 必须序列化为 "allowed_channels":[]（0 可用渠道），绝不能是 null（全渠道）！
	legacyBytes, _ := json.Marshal(items[0])
	if !strings.Contains(string(legacyBytes), `"allowed_channels":[]`) {
		t.Fatalf("expected legacy deleted-only scope to project as [], got %s", legacyBytes)
	}
	allBytes, _ := json.Marshal(items[1])
	if !strings.Contains(string(allBytes), `"allowed_channels":null`) {
		t.Fatalf("expected unrestricted scope to project as null, got %s", allBytes)
	}

	// 鉴权层对 k-legacy-firefly 拒绝全部保留渠道。
	legacyIdentity := matchStoredAPIKey(repo, legacySecret)
	if legacyIdentity == nil {
		t.Fatal("expected legacy enabled key to match identity")
	}
	for _, cid := range []string{"chatgpt", "vivify", "igly"} {
		if accessErr := RequireChannelAccess(legacyIdentity, cid, cid); accessErr == nil || accessErr.Status != 403 {
			t.Fatalf("legacy firefly key must be 403 on %s, got %+v", cid, accessErr)
		}
	}

	// 仅修改 name（不传 allowed_channels）绝不扩大权限。
	renamed, err := repo.Update(context.Background(), "k-legacy-firefly", APIKeyPatch{
		Fields: map[string]bool{"name": true},
		Name:   strPtr("Renamed Legacy App"),
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("rename legacy key: %v", err)
	}
	renamedBytes, _ := json.Marshal(renamed.Item)
	if !strings.Contains(string(renamedBytes), `"allowed_channels":[]`) {
		t.Fatalf("rename silently changed projection away from []: %s", renamedBytes)
	}
	afterRenameIdentity := matchStoredAPIKey(repo, legacySecret)
	for _, cid := range []string{"chatgpt", "vivify", "igly"} {
		if accessErr := RequireChannelAccess(afterRenameIdentity, cid, cid); accessErr == nil || accessErr.Status != 403 {
			t.Fatalf("after rename, legacy key escalated to %s: %+v", cid, accessErr)
		}
	}

	// 若管理台表单将展示态 "allowed_channels":[] 原样回写，也必须返回 400 ValidationError 拒绝静默提权。
	_, echoErr := repo.Update(context.Background(), "k-legacy-firefly", APIKeyPatch{
		Fields: map[string]bool{"name": true, "allowed_channels": true},
		Name:   strPtr("Echo Form Edit"),
		Scope:  []any{},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	var valErr *ValidationError
	if !errors.As(echoErr, &valErr) {
		t.Fatalf("expected *ValidationError when echoing [] back onto zero-effective restricted key, got %T: %v", echoErr, echoErr)
	}

	// 管理员显式传 null（明确放开全部保留渠道）或指定合法保留渠道时正常生效。
	explicitVivify, err := repo.Update(context.Background(), "k-legacy-firefly", APIKeyPatch{
		Fields: map[string]bool{"allowed_channels": true},
		Scope:  []any{"vivify"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("explicit vivify grant failed: %v", err)
	}
	explicitBytes, _ := json.Marshal(explicitVivify.Item)
	if !strings.Contains(string(explicitBytes), `"allowed_channels":["vivify"]`) {
		t.Fatalf("expected allowed_channels:[\"vivify\"], got %s", explicitBytes)
	}
}

func TestNormalizeAllowedRoutesValidationAndNormalization(t *testing.T) {
	t.Parallel()

	// nil 与空切片统一返回 nil, nil
	for _, empty := range []any{nil, []any{}, []string{}} {
		got, err := NormalizeAllowedRoutes(empty)
		if err != nil || got != nil {
			t.Fatalf("NormalizeAllowedRoutes(%#v) = (%#v, %v), want (nil, nil)", empty, got, err)
		}
	}

	// 大小写去重
	got, err := NormalizeAllowedRoutes([]any{" Web ", "CODEX", "web"})
	if err != nil || len(got) != 2 || got[0] != "web" || got[1] != "codex" {
		t.Fatalf("NormalizeAllowedRoutes dedupe = (%#v, %v)", got, err)
	}

	gotStr, err := NormalizeAllowedRoutes([]string{"Codex"})
	if err != nil || len(gotStr) != 1 || gotStr[0] != "codex" {
		t.Fatalf("NormalizeAllowedRoutes []string = (%#v, %v)", gotStr, err)
	}

	// 非法类型、空白或不支持线路名均返回中文 ValidationError
	for _, invalid := range []any{
		"web",
		123,
		[]any{123},
		[]any{""},
		[]any{"   "},
		[]any{"auto"},
		[]any{"vivify"},
		[]any{"web", "invalid-route"},
	} {
		var valErr *ValidationError
		if _, err := NormalizeAllowedRoutes(invalid); !errors.As(err, &valErr) {
			t.Fatalf("NormalizeAllowedRoutes(%#v) expected *ValidationError, got %T: %v", invalid, err, err)
		}
	}
}

func TestKeyRepositoryAllowedRoutesLifecycleAndBackwardCompat(t *testing.T) {
	t.Parallel()
	legacyKey := "sk-legacy-without-routes-9999"
	repo, _, _ := newTestKeyRepo(t, "admin-secret", map[string]any{
		"id":               "k-legacy",
		"name":             "Legacy Key",
		"key_hash":         HashKey(legacyKey),
		"key_prefix":       MaskKeyPrefix(legacyKey),
		"enabled":          true,
		"allowed_channels": nil,
		"created_at":       "2026-01-01T00:00:00Z",
	})

	// 1. 读取旧密钥：PublicAPIKey 与 Identity 中 allowed_routes 均为 nil
	items, _, err := repo.List(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("List legacy: len=%d err=%v", len(items), err)
	}
	if routes, _ := items[0]["allowed_routes"].([]string); routes != nil {
		t.Fatalf("legacy public allowed_routes = %#v, want nil", items[0]["allowed_routes"])
	}
	if id := matchStoredAPIKey(repo, legacyKey); id == nil || id.AllowedRoutes != nil {
		t.Fatalf("legacy identity allowed_routes = %+v", id)
	}

	// 2. 创建带 allowed_routes 的密钥，并在 Rotate 后保持不变
	created, err := repo.Create(context.Background(), CreateAPIKeyRequest{
		Name:          "Codex Worker",
		AllowedRoutes: []any{"CODEX", "codex"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create with allowed_routes: %v", err)
	}
	keyID := created.Item["id"].(string)
	if routes, _ := created.Item["allowed_routes"].([]string); len(routes) != 1 || routes[0] != "codex" {
		t.Fatalf("created allowed_routes = %#v", created.Item["allowed_routes"])
	}
	if id := matchStoredAPIKey(repo, created.RawKey); id == nil || len(id.AllowedRoutes) != 1 || id.AllowedRoutes[0] != "codex" {
		t.Fatalf("created identity = %+v", id)
	}

	rotated, err := repo.Rotate(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if routes, _ := rotated.Item["allowed_routes"].([]string); len(routes) != 1 || routes[0] != "codex" {
		t.Fatalf("rotated lost allowed_routes: %#v", rotated.Item["allowed_routes"])
	}

	// 3. 更新为仅 web，再更新为空切片恢复不限线路（nil）
	updatedWeb, err := repo.Update(context.Background(), keyID, UpdateAPIKeyPatch{
		Fields:        map[string]bool{"allowed_routes": true},
		AllowedRoutes: []string{"web"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update allowed_routes to web: %v", err)
	}
	if routes, _ := updatedWeb.Item["allowed_routes"].([]string); len(routes) != 1 || routes[0] != "web" {
		t.Fatalf("updated web allowed_routes = %#v", updatedWeb.Item["allowed_routes"])
	}

	cleared, err := repo.Update(context.Background(), keyID, UpdateAPIKeyPatch{
		Fields:        map[string]bool{"allowed_routes": true},
		AllowedRoutes: []any{},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update allowed_routes clear: %v", err)
	}
	if routes, _ := cleared.Item["allowed_routes"].([]string); routes != nil {
		t.Fatalf("cleared allowed_routes = %#v, want nil", cleared.Item["allowed_routes"])
	}
	if id := matchStoredAPIKey(repo, rotated.RawKey); id == nil || id.AllowedRoutes != nil {
		t.Fatalf("cleared identity allowed_routes = %+v", id)
	}

	// 4. 创建/更新传入非法 allowed_routes 必须返回 ValidationError
	var valErr *ValidationError
	if _, err := repo.Create(context.Background(), CreateAPIKeyRequest{
		Name:          "Bad Route",
		AllowedRoutes: []any{"auto"},
	}, DomainWriteMeta{}, Actor{ID: "admin"}); !errors.As(err, &valErr) {
		t.Fatalf("expected *ValidationError on invalid create route, got %v", err)
	}
	if _, err := repo.Update(context.Background(), keyID, UpdateAPIKeyPatch{
		Fields:        map[string]bool{"allowed_routes": true},
		AllowedRoutes: []any{"invalid"},
	}, DomainWriteMeta{}, Actor{ID: "admin"}); !errors.As(err, &valErr) {
		t.Fatalf("expected *ValidationError on invalid update route, got %v", err)
	}
}
