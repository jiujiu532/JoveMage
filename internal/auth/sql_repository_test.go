package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func openTestAuthSQLStore(t *testing.T, sqlitePath string, mode storage.OpenMode, instanceID string) *storage.SQLStore {
	t.Helper()
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: sqlitePath,
		Mode:       mode,
		InstanceID: instanceID,
		AppVersion: "test-p3",
	})
	if err != nil {
		t.Fatalf("OpenSQL(%v): %v", mode, err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store
}

func newFreshTestAuthSQLStore(t *testing.T) (*storage.SQLStore, string, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "auth-test.db")
	instanceID := "jm_test_auth_instance_01"
	store := openTestAuthSQLStore(t, dbPath, storage.OpenModeInitializeFresh, instanceID)
	return store, dbPath, instanceID
}

func TestSQLKeyRepository_CRUDAndNoSecretLeak(t *testing.T) {
	t.Parallel()
	store, _, _ := newFreshTestAuthSQLStore(t)

	var policyChanges int
	repo := NewSQLKeyRepository(SQLKeyRepositoryOptions{
		Store:    store,
		Registry: channels.Default(),
		IsAdminSecret: func(candidate string) bool {
			return candidate == "admin-super-secret"
		},
		OnPolicyChange: func() {
			policyChanges++
		},
	})
	// 构造时的初始 Reload 会触发一次回调，重置以便精确断言写操作触发次数。
	policyChanges = 0

	// 1. 创建密钥（含 allowed_channels、allowed_routes、未归一化 ip_allow / ip_deny）
	created, err := repo.Create(context.Background(), APIKeyCreate{
		Name:            "Render SQL Worker",
		AllowedChannels: []any{"Vivify", "igly", "vivify"},
		AllowedRoutes:   []string{"CODEX", "codex"},
		IPAllow:         []string{"::ffff:203.0.113.5", "203.0.113.5", "10.0.0.9/8"},
		IPDeny:          []string{"::ffff:198.51.100.7/120", "2001:0db8::0001"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(created.RawKey, "sk-") || len(created.RawKey) < 20 {
		t.Fatalf("unexpected raw key: %q", created.RawKey)
	}
	if created.Generation != 1 || created.PreviousGeneration != 0 || created.CurrentGeneration != 1 {
		t.Fatalf("unexpected generation fields: %+v", created)
	}
	if policyChanges != 1 {
		t.Fatalf("expected onPolicyChange count 1 after Create, got %d", policyChanges)
	}

	keyID, _ := created.Item["id"].(string)
	if keyID == "" {
		t.Fatalf("missing key id in item: %#v", created.Item)
	}
	for _, forbidden := range []string{"role", "key_hash", "key"} {
		if _, exists := created.Item[forbidden]; exists {
			t.Fatalf("public item leaked forbidden field %q: %#v", forbidden, created.Item)
		}
	}
	wantAllow := []string{"203.0.113.5", "10.0.0.0/8"}
	wantDeny := []string{"198.51.100.0/24", "2001:db8::1"}
	if !reflect.DeepEqual(created.Item["ip_allow"], wantAllow) {
		t.Fatalf("ip_allow = %#v, want %#v", created.Item["ip_allow"], wantAllow)
	}
	if !reflect.DeepEqual(created.Item["ip_deny"], wantDeny) {
		t.Fatalf("ip_deny = %#v, want %#v", created.Item["ip_deny"], wantDeny)
	}

	// 验证底层 SQL 行绝不包含明文 RawKey，仅含 key_hash 与掩码 key_prefix。
	var dbRow storage.AuthKeyRow
	if err := store.DB().Where("key_id = ?", keyID).First(&dbRow).Error; err != nil {
		t.Fatalf("query jm_auth_keys: %v", err)
	}
	if dbRow.KeyHash != HashKey(created.RawKey) {
		t.Fatalf("stored key_hash mismatch")
	}
	for _, text := range []string{dbRow.KeyPrefix, dbRow.Name, string(dbRow.ExtraJSON), string(dbRow.IPAllowJSON), string(dbRow.IPDenyJSON)} {
		if strings.Contains(text, created.RawKey) {
			t.Fatalf("raw key leaked into SQL row column: %q", text)
		}
	}

	// 2. O(1) 鉴权与查键（RequireAPIKey / LookupByRawKey / LookupByID / LoadAuthKeys）
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+created.RawKey)
	identity, authErr := RequireAPIKey(req, repo)
	if authErr != nil {
		t.Fatalf("RequireAPIKey failed: %v", authErr)
	}
	if identity.ID != keyID || identity.Name != "Render SQL Worker" {
		t.Fatalf("unexpected identity: %+v", identity)
	}
	if !reflect.DeepEqual(identity.AllowedChannels, []string{"vivify", "igly"}) {
		t.Fatalf("AllowedChannels = %#v", identity.AllowedChannels)
	}
	if !reflect.DeepEqual(identity.AllowedRoutes, []string{"codex"}) {
		t.Fatalf("AllowedRoutes = %#v", identity.AllowedRoutes)
	}

	byRaw, found, err := repo.LookupByRawKey(context.Background(), created.RawKey)
	if err != nil || !found || byRaw["id"] != keyID {
		t.Fatalf("LookupByRawKey = (%#v, %v, %v)", byRaw, found, err)
	}
	byID, found, err := repo.LookupByID(context.Background(), keyID)
	if err != nil || !found || byID["name"] != "Render SQL Worker" {
		t.Fatalf("LookupByID = (%#v, %v, %v)", byID, found, err)
	}
	if len(repo.LoadAuthKeys()) != 1 {
		t.Fatalf("LoadAuthKeys len = %d, want 1", len(repo.LoadAuthKeys()))
	}

	// 3. List 脱敏投影不包含明文 key / key_hash / role
	listed, listGen, err := repo.List(context.Background())
	if err != nil || listGen != 1 || len(listed) != 1 {
		t.Fatalf("List = (len=%d, gen=%d, err=%v)", len(listed), listGen, err)
	}
	for _, forbidden := range []string{"role", "key_hash", "key"} {
		if _, exists := listed[0][forbidden]; exists {
			t.Fatalf("List item leaked %q: %#v", forbidden, listed[0])
		}
	}

	// 4. Update：未传 ip_allow / ip_deny 时保持原规则；传非法规则返回 *KeyValidationError 且保留原状
	renamed, err := repo.Update(context.Background(), keyID, APIKeyPatch{
		Fields: map[string]bool{"name": true},
		Name:   strPtr("Renamed SQL Worker"),
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update rename: %v", err)
	}
	if !reflect.DeepEqual(renamed.Item["ip_allow"], wantAllow) || !reflect.DeepEqual(renamed.Item["ip_deny"], wantDeny) {
		t.Fatalf("omitted ip_allow/ip_deny mutated on rename: %#v", renamed.Item)
	}

	for _, badIP := range []string{"", " 10.0.0.1", "10.0.0.1 ", "not-an-ip", "10.0.0.1/33", "fe80::1%eth0"} {
		_, badErr := repo.Update(context.Background(), keyID, APIKeyPatch{
			Fields:  map[string]bool{"ip_allow": true},
			IPAllow: []string{badIP},
		}, DomainWriteMeta{}, Actor{ID: "admin"})
		var valErr *KeyValidationError
		if !errors.As(badErr, &valErr) {
			t.Fatalf("invalid ip_allow %q expected *KeyValidationError, got %T: %v", badIP, badErr, badErr)
		}
	}
	if repo.Generation() != 2 {
		t.Fatalf("failed invalid IP update mutated generation: got %d, want 2", repo.Generation())
	}

	// 5. Update：传空切片清空 ip_allow，保持 ip_deny；停用密钥后立即 401
	cleared, err := repo.Update(context.Background(), keyID, APIKeyPatch{
		Fields:  map[string]bool{"ip_allow": true, "enabled": true},
		IPAllow: []string{},
		Enabled: boolPtr(false),
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update clear ip_allow & disable: %v", err)
	}
	if !reflect.DeepEqual(cleared.Item["ip_allow"], []string{}) {
		t.Fatalf("cleared ip_allow = %#v, want []", cleared.Item["ip_allow"])
	}
	if !reflect.DeepEqual(cleared.Item["ip_deny"], wantDeny) {
		t.Fatalf("omitted ip_deny changed unexpectedly: %#v", cleared.Item["ip_deny"])
	}
	if _, authErr := RequireAPIKey(req, repo); authErr == nil || authErr.Status != http.StatusUnauthorized {
		t.Fatalf("disabled key must return 401, got %+v", authErr)
	}

	// 6. 拒绝已删渠道与未知渠道、重名、空 patch、不存在密钥
	for _, badCh := range []string{"firefly", "gptimage2", "elss", "tokshub", "unknown"} {
		_, chErr := repo.Create(context.Background(), APIKeyCreate{
			Name:            "Bad-" + badCh,
			AllowedChannels: []string{badCh},
		}, DomainWriteMeta{}, Actor{ID: "admin"})
		var valErr *ValidationError
		if !errors.As(chErr, &valErr) {
			t.Fatalf("channel %q expected *ValidationError, got %T: %v", badCh, chErr, chErr)
		}
	}
	_, emptyPatchErr := repo.Update(context.Background(), keyID, APIKeyPatch{Fields: map[string]bool{}}, DomainWriteMeta{}, Actor{ID: "admin"})
	var valErr *ValidationError
	if !errors.As(emptyPatchErr, &valErr) {
		t.Fatalf("empty patch expected *ValidationError, got %T: %v", emptyPatchErr, emptyPatchErr)
	}
	_, nfErr := repo.Delete(context.Background(), "nonexistent-key-id", DomainWriteMeta{}, Actor{ID: "admin"})
	var notFound *NotFoundError
	if !errors.As(nfErr, &notFound) {
		t.Fatalf("delete missing key expected *NotFoundError, got %T: %v", nfErr, nfErr)
	}

	// 7. Delete 后彻底不可查、不可鉴权
	deleted, err := repo.Delete(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if deleted.Deleted != keyID || len(deleted.Items) != 0 {
		t.Fatalf("unexpected Delete result: %+v", deleted)
	}
	if _, found, err := repo.LookupByRawKey(context.Background(), created.RawKey); err != nil || found {
		t.Fatalf("deleted key still found: found=%v err=%v", found, err)
	}
}

func TestSQLKeyRepository_GenerationCASAndIdempotency(t *testing.T) {
	t.Parallel()
	store, _, _ := newFreshTestAuthSQLStore(t)
	repo := NewSQLKeyRepository(SQLKeyRepositoryOptions{
		Store:    store,
		Registry: channels.Default(),
	})

	u64 := func(v uint64) *uint64 { return &v }

	// 1. expected_generation 不匹配 → *GenerationConflictError，库内零写入
	_, genErr := repo.Create(context.Background(), APIKeyCreate{Name: "BadGen"}, DomainWriteMeta{ExpectedGeneration: u64(5)}, Actor{ID: "admin"})
	var conflict *GenerationConflictError
	if !errors.As(genErr, &conflict) || conflict.Expected != 5 || conflict.Current != 0 {
		t.Fatalf("expected GenerationConflictError(5 vs 0), got %T: %v", genErr, genErr)
	}

	// 2. 匹配 expected_generation=0 + IdempotencyKey 创建成功
	created, err := repo.Create(context.Background(), APIKeyCreate{
		Name:    "Idem Key",
		IPAllow: []string{"192.0.2.10"},
	}, DomainWriteMeta{ExpectedGeneration: u64(0), IdempotencyKey: "create-1"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create with expected_generation=0: %v", err)
	}
	keyID := created.Item["id"].(string)

	// 同一 idempotency_key 相同参数重放（即使用旧 expected_generation=0）→ SecretReplayUnavailableError，绝不重放明文 key
	_, replayErr := repo.Create(context.Background(), APIKeyCreate{
		Name:    "Idem Key",
		IPAllow: []string{"::ffff:192.0.2.10"},
	}, DomainWriteMeta{ExpectedGeneration: u64(0), IdempotencyKey: "create-1"}, Actor{ID: "admin"})
	var secretReplay *SecretReplayUnavailableError
	if !errors.As(replayErr, &secretReplay) || secretReplay.CurrentGeneration != 1 {
		t.Fatalf("expected *SecretReplayUnavailableError(gen=1), got %T: %v", replayErr, replayErr)
	}

	// 同一 idempotency_key 修改参数（例如改 IPAllow 或 actor）→ IdempotencyConflictError
	_, idemConfErr := repo.Create(context.Background(), APIKeyCreate{
		Name:    "Idem Key",
		IPAllow: []string{"192.0.2.11"},
	}, DomainWriteMeta{IdempotencyKey: "create-1"}, Actor{ID: "admin"})
	var idemConflict *IdempotencyConflictError
	if !errors.As(idemConfErr, &idemConflict) {
		t.Fatalf("expected *IdempotencyConflictError, got %T: %v", idemConfErr, idemConfErr)
	}

	// 3. Update CAS 冲突与幂等重放
	_, updGenErr := repo.Update(context.Background(), keyID, APIKeyPatch{
		Fields: map[string]bool{"name": true},
		Name:   strPtr("Stale"),
	}, DomainWriteMeta{ExpectedGeneration: u64(0)}, Actor{ID: "admin"})
	if !errors.As(updGenErr, &conflict) || conflict.Current != 1 {
		t.Fatalf("update stale gen expected conflict(current=1), got %T: %v", updGenErr, updGenErr)
	}

	upd1, err := repo.Update(context.Background(), keyID, APIKeyPatch{
		Fields: map[string]bool{"name": true},
		Name:   strPtr("Updated Once"),
	}, DomainWriteMeta{ExpectedGeneration: u64(1), IdempotencyKey: "upd-1"}, Actor{ID: "admin"})
	if err != nil || upd1.Idempotent || upd1.Generation != 2 {
		t.Fatalf("first update = (%+v, %v)", upd1, err)
	}
	// 故意篡改返回的 Item map，验证不会污染内部幂等缓存。
	upd1.Item["usage_summary"] = map[string]any{"mutated": true}

	updReplay, err := repo.Update(context.Background(), keyID, APIKeyPatch{
		Fields: map[string]bool{"name": true},
		Name:   strPtr("Updated Once"),
	}, DomainWriteMeta{ExpectedGeneration: u64(1), IdempotencyKey: "upd-1"}, Actor{ID: "admin"})
	if err != nil || !updReplay.Idempotent || updReplay.Generation != 2 || repo.Generation() != 2 {
		t.Fatalf("replayed update = (%+v, %v), repoGen=%d", updReplay, err, repo.Generation())
	}
	if _, leaked := updReplay.Item["usage_summary"]; leaked {
		t.Fatalf("caller mutation polluted idempotency cache: %#v", updReplay.Item)
	}

	// 4. Rotate 幂等重放返回 SecretReplayUnavailableError
	_, err = repo.Rotate(context.Background(), keyID, DomainWriteMeta{ExpectedGeneration: u64(2), IdempotencyKey: "rot-1"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	_, rotReplayErr := repo.Rotate(context.Background(), keyID, DomainWriteMeta{ExpectedGeneration: u64(2), IdempotencyKey: "rot-1"}, Actor{ID: "admin"})
	if !errors.As(rotReplayErr, &secretReplay) {
		t.Fatalf("rotate replay expected *SecretReplayUnavailableError, got %T: %v", rotReplayErr, rotReplayErr)
	}

	// 5. Delete 幂等重放返回 Idempotent=true 且不推进 generation
	del1, err := repo.Delete(context.Background(), keyID, DomainWriteMeta{ExpectedGeneration: u64(3), IdempotencyKey: "del-1"}, Actor{ID: "admin"})
	if err != nil || del1.Idempotent || del1.Generation != 4 {
		t.Fatalf("first delete = (%+v, %v)", del1, err)
	}
	delReplay, err := repo.Delete(context.Background(), keyID, DomainWriteMeta{ExpectedGeneration: u64(3), IdempotencyKey: "del-1"}, Actor{ID: "admin"})
	if err != nil || !delReplay.Idempotent || delReplay.Deleted != keyID || repo.Generation() != 4 {
		t.Fatalf("replayed delete = (%+v, %v), repoGen=%d", delReplay, err, repo.Generation())
	}

	// 6. Reload 清空内存幂等缓存（备份覆盖恢复场景），相同 idempotency_key 不再命中旧记录
	if err := repo.Reload(context.Background()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	recreated, err := repo.Create(context.Background(), APIKeyCreate{Name: "After Reload"}, DomainWriteMeta{IdempotencyKey: "create-1"}, Actor{ID: "admin"})
	if err != nil || recreated.RawKey == "" {
		t.Fatalf("Create after Reload with reused idem key failed: %+v err=%v", recreated, err)
	}
}

func TestSQLKeyRepository_RotatePreservesIDAndIPPolicy(t *testing.T) {
	t.Parallel()
	store, _, _ := newFreshTestAuthSQLStore(t)
	repo := NewSQLKeyRepository(SQLKeyRepositoryOptions{
		Store:    store,
		Registry: channels.Default(),
	})

	created, err := repo.Create(context.Background(), APIKeyCreate{
		Name:            "Pinned Gateway Key",
		AllowedChannels: []string{"chatgpt", "vivify"},
		AllowedRoutes:   []string{"web"},
		IPAllow:         []string{"198.51.100.0/24", "2001:db8::1"},
		IPDeny:          []string{"198.51.100.99"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	keyID := created.Item["id"].(string)
	oldRawKey := created.RawKey

	rotated, err := repo.Rotate(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if rotated.RawKey == "" || rotated.RawKey == oldRawKey {
		t.Fatalf("Rotate did not generate distinct new secret")
	}
	if rotated.Item["id"] != keyID {
		t.Fatalf("Rotate altered key_id: got %v want %s", rotated.Item["id"], keyID)
	}
	if rotated.Item["name"] != "Pinned Gateway Key" || rotated.Item["enabled"] != true {
		t.Fatalf("Rotate altered name/enabled: %#v", rotated.Item)
	}
	if !reflect.DeepEqual(rotated.Item["allowed_channels"], []string{"chatgpt", "vivify"}) {
		t.Fatalf("Rotate altered allowed_channels: %#v", rotated.Item["allowed_channels"])
	}
	if !reflect.DeepEqual(rotated.Item["allowed_routes"], []string{"web"}) {
		t.Fatalf("Rotate altered allowed_routes: %#v", rotated.Item["allowed_routes"])
	}
	if !reflect.DeepEqual(rotated.Item["ip_allow"], []string{"198.51.100.0/24", "2001:db8::1"}) {
		t.Fatalf("Rotate altered ip_allow: %#v", rotated.Item["ip_allow"])
	}
	if !reflect.DeepEqual(rotated.Item["ip_deny"], []string{"198.51.100.99"}) {
		t.Fatalf("Rotate altered ip_deny: %#v", rotated.Item["ip_deny"])
	}
	if rotated.Item["rotated_at"] == nil || rotated.Item["rotated_at"] == "" {
		t.Fatalf("Rotate missing rotated_at: %#v", rotated.Item)
	}

	// 旧凭据立即失效，新凭据立即生效并保持原稳定 ID。
	oldReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	oldReq.Header.Set("Authorization", "Bearer "+oldRawKey)
	if _, authErr := RequireAPIKey(oldReq, repo); authErr == nil || authErr.Status != http.StatusUnauthorized {
		t.Fatalf("old key must be 401 after rotate, got %+v", authErr)
	}
	newReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	newReq.Header.Set("Authorization", "Bearer "+rotated.RawKey)
	id, authErr := RequireAPIKey(newReq, repo)
	if authErr != nil || id.ID != keyID || !reflect.DeepEqual(id.AllowedRoutes, []string{"web"}) {
		t.Fatalf("new key auth mismatch: id=%+v err=%v", id, authErr)
	}
}

func TestSQLKeyRepository_RestartPersistenceAndCorruptFailClosed(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "restart-auth.db")
	instanceID := "jm_restart_auth_01"

	// 第一次运行：创建、更新并轮换密钥
	store1, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: "test-p3",
	})
	if err != nil {
		t.Fatalf("OpenSQL #1: %v", err)
	}
	repo1 := NewSQLKeyRepository(SQLKeyRepositoryOptions{Store: store1, Registry: channels.Default()})
	c, err := repo1.Create(context.Background(), APIKeyCreate{
		Name:            "Durable Client",
		AllowedChannels: []string{"igly"},
		IPAllow:         []string{"192.0.2.0/24"},
		IPDeny:          []string{"192.0.2.50"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create #1: %v", err)
	}
	keyID := c.Item["id"].(string)
	rot, err := repo1.Rotate(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Rotate #1: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("Close #1: %v", err)
	}

	// 模拟进程重启：以 OpenModeOpenExisting 重新打开同一 SQLite 文件
	store2 := openTestAuthSQLStore(t, dbPath, storage.OpenModeOpenExisting, instanceID)
	repo2 := NewSQLKeyRepository(SQLKeyRepositoryOptions{Store: store2, Registry: channels.Default()})
	if repo2.Generation() != 2 {
		t.Fatalf("restarted generation = %d, want 2", repo2.Generation())
	}

	// 旧密钥仍 401，轮换后的新密钥直接 200 通过 RequireAPIKey
	oldReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	oldReq.Header.Set("Authorization", "Bearer "+c.RawKey)
	if _, authErr := RequireAPIKey(oldReq, repo2); authErr == nil || authErr.Status != http.StatusUnauthorized {
		t.Fatalf("old key worked after restart: %+v", authErr)
	}
	newReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	newReq.Header.Set("Authorization", "Bearer "+rot.RawKey)
	id, authErr := RequireAPIKey(newReq, repo2)
	if authErr != nil || id.ID != keyID || !reflect.DeepEqual(id.AllowedChannels, []string{"igly"}) {
		t.Fatalf("restarted RequireAPIKey mismatch: id=%+v err=%v", id, authErr)
	}
	items, gen, err := repo2.List(context.Background())
	if err != nil || gen != 2 || len(items) != 1 {
		t.Fatalf("restarted List = (len=%d, gen=%d, err=%v)", len(items), gen, err)
	}
	if !reflect.DeepEqual(items[0]["ip_allow"], []string{"192.0.2.0/24"}) || !reflect.DeepEqual(items[0]["ip_deny"], []string{"192.0.2.50"}) {
		t.Fatalf("restarted IP lists lost: %#v", items[0])
	}

	// 注入数据库损坏 JSON → Reload 失败且 RequireAPIKey fail-closed 返回 503（绝不静默当空或放行）
	if err := store2.DB().Exec("UPDATE jm_auth_keys SET ip_allow_json = ? WHERE key_id = ?", "{broken-json", keyID).Error; err != nil {
		t.Fatalf("inject corruption: %v", err)
	}
	if err := repo2.Reload(context.Background()); err == nil {
		t.Fatal("Reload expected error on corrupt ip_allow_json")
	}
	if _, authErr := RequireAPIKey(newReq, repo2); authErr == nil || authErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("corrupt SQL key store must fail closed with 503, got %+v", authErr)
	}
	if _, _, err := repo2.LookupByRawKey(context.Background(), rot.RawKey); err == nil {
		t.Fatal("LookupByRawKey must fail closed when DB JSON is corrupt")
	}
}

func TestSQLKeyRepository_ConcurrentAuthAndMutations(t *testing.T) {
	t.Parallel()
	store, _, _ := newFreshTestAuthSQLStore(t)
	repo := NewSQLKeyRepository(SQLKeyRepositoryOptions{Store: store, Registry: channels.Default()})

	seed, err := repo.Create(context.Background(), APIKeyCreate{
		Name:    "Seed Key",
		IPAllow: []string{"10.0.0.0/8"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("seed Create: %v", err)
	}

	var wg sync.WaitGroup
	// 并发创建 8 把密钥
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := repo.Create(context.Background(), APIKeyCreate{}, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
				t.Errorf("concurrent Create: %v", err)
			}
		}()
	}
	// 同时并发 16 路高频 O(1) 鉴权读取（验证无锁原子快照在 -race 下零竞争）
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				req.Header.Set("Authorization", "Bearer "+seed.RawKey)
				if id, authErr := RequireAPIKey(req, repo); authErr != nil || id == nil {
					t.Errorf("concurrent RequireAPIKey failed: id=%+v err=%v", id, authErr)
					return
				}
			}
		}()
	}
	wg.Wait()

	items, gen, err := repo.List(context.Background())
	if err != nil || len(items) != 9 || gen != 9 {
		t.Fatalf("after concurrent creates: len=%d gen=%d err=%v", len(items), gen, err)
	}
}

func TestJSONKeyRepository_IPAllowDenyBackwardCompat(t *testing.T) {
	t.Parallel()
	repo, _, _ := newTestKeyRepo(t, "admin-secret")

	// 无效 IP 规则在 Create 时返回 *KeyValidationError
	_, badErr := repo.Create(context.Background(), APIKeyCreate{
		Name:    "Bad JSON IP",
		IPAllow: []string{"fe80::1%eth0"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	var valErr *KeyValidationError
	if !errors.As(badErr, &valErr) {
		t.Fatalf("JSON Create bad IP expected *KeyValidationError, got %T: %v", badErr, badErr)
	}

	created, err := repo.Create(context.Background(), APIKeyCreate{
		Name:    "JSON Key With IP",
		IPAllow: []string{"::ffff:203.0.113.5", "10.0.0.5/8"},
		IPDeny:  []string{"203.0.113.99"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("JSON Create: %v", err)
	}
	keyID := created.Item["id"].(string)
	if !reflect.DeepEqual(created.Item["ip_allow"], []string{"203.0.113.5", "10.0.0.0/8"}) {
		t.Fatalf("JSON ip_allow = %#v", created.Item["ip_allow"])
	}

	// Update 省略 ip_allow 保持原值，清空 ip_deny
	updated, err := repo.Update(context.Background(), keyID, APIKeyPatch{
		Fields: map[string]bool{"ip_deny": true},
		IPDeny: []string{},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("JSON Update clear ip_deny: %v", err)
	}
	if !reflect.DeepEqual(updated.Item["ip_allow"], []string{"203.0.113.5", "10.0.0.0/8"}) {
		t.Fatalf("omitted ip_allow mutated: %#v", updated.Item["ip_allow"])
	}
	if !reflect.DeepEqual(updated.Item["ip_deny"], []string{}) {
		t.Fatalf("cleared ip_deny = %#v, want []", updated.Item["ip_deny"])
	}

	// Rotate 保留 ip_allow
	rotated, err := repo.Rotate(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("JSON Rotate: %v", err)
	}
	if !reflect.DeepEqual(rotated.Item["ip_allow"], []string{"203.0.113.5", "10.0.0.0/8"}) {
		t.Fatalf("JSON Rotate lost ip_allow: %#v", rotated.Item["ip_allow"])
	}
}

// TestSQLKeyRepository_CreateDisabledPersistsFalseAndRejectsAuth 回归验证 C1：
// 去除 AuthKeyRow.Enabled 的 default:true 后，Create(Enabled: false) 必须持久化 enabled=false
// 并在当前实例与重启后均被 RequireAPIKey 拒绝（401），同时省略 Enabled 时仍默认启用（true）。
func TestSQLKeyRepository_CreateDisabledPersistsFalseAndRejectsAuth(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "auth-c1-disabled.db")
	instanceID := "jm_auth_c1_disabled_01"

	store1, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: "test-p3",
	})
	if err != nil {
		t.Fatalf("OpenSQL #1: %v", err)
	}
	repo1 := NewSQLKeyRepository(SQLKeyRepositoryOptions{
		Store:    store1,
		Registry: channels.Default(),
	})

	disabled, err := repo1.Create(context.Background(), APIKeyCreate{
		Name:    "Created Disabled Key",
		Enabled: boolPtr(false),
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create disabled key: %v", err)
	}
	keyID := disabled.Item["id"].(string)
	if enabled, ok := disabled.Item["enabled"].(bool); !ok || enabled {
		t.Fatalf("created disabled key Item[enabled] = %#v, want false", disabled.Item["enabled"])
	}

	var dbRow storage.AuthKeyRow
	if err := store1.DB().Where("key_id = ?", keyID).First(&dbRow).Error; err != nil {
		t.Fatalf("query jm_auth_keys: %v", err)
	}
	if dbRow.Enabled {
		t.Fatal("jm_auth_keys.enabled persisted as true, want false")
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+disabled.RawKey)
	if _, authErr := RequireAPIKey(req, repo1); authErr == nil || authErr.Status != http.StatusUnauthorized {
		t.Fatalf("disabled key must be rejected with 401, got %+v", authErr)
	}

	// 省略 Enabled 时仍显式默认为 true 并正常通过鉴权。
	enabledDefault, err := repo1.Create(context.Background(), APIKeyCreate{
		Name: "Default Enabled Key",
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create default enabled key: %v", err)
	}
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqOK.Header.Set("Authorization", "Bearer "+enabledDefault.RawKey)
	if id, authErr := RequireAPIKey(reqOK, repo1); authErr != nil || id == nil {
		t.Fatalf("default enabled key failed auth: id=%+v err=%+v", id, authErr)
	}

	// 重启后重新打开数据库：disabled 密钥仍保持 enabled=false 并拒绝鉴权。
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}
	store2 := openTestAuthSQLStore(t, dbPath, storage.OpenModeOpenExisting, instanceID)
	repo2 := NewSQLKeyRepository(SQLKeyRepositoryOptions{
		Store:    store2,
		Registry: channels.Default(),
	})
	if _, authErr := RequireAPIKey(req, repo2); authErr == nil || authErr.Status != http.StatusUnauthorized {
		t.Fatalf("restarted disabled key must still be rejected with 401, got %+v", authErr)
	}
	if id, authErr := RequireAPIKey(reqOK, repo2); authErr != nil || id == nil {
		t.Fatalf("restarted enabled key failed auth: id=%+v err=%+v", id, authErr)
	}
}
