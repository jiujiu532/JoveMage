package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func strPtr(value string) *string { return &value }

func boolPtr(value bool) *bool { return &value }

// newAuthRepo 构造一个写向 TempDir 的 AuthUserRepository；initial 非空时先写入
// auth_keys.json（{"items":[...]} 形状）。
func newAuthRepo(t *testing.T, adminKey string, initial ...map[string]any) (*AuthUserRepository, *storage.JSONReader, string) {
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
	repo := NewAuthUserRepository(writer, reader, authKeysPath, channels.Default(), func() string { return adminKey })
	return repo, reader, authKeysPath
}

func TestRepositoryCreateReturnsRawKeyOnce(t *testing.T) {
	t.Parallel()
	repo, reader, path := newAuthRepo(t, "admin-secret")

	result, err := repo.Create(context.Background(), AuthUserCreate{Name: "Studio"}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.RawKey == "" {
		t.Fatal("raw key must be returned on first create")
	}
	if !strings.HasPrefix(result.RawKey, "sk-") {
		t.Fatalf("raw key prefix = %q", result.RawKey)
	}
	if result.Item["role"] != RoleUser {
		t.Fatalf("role = %#v", result.Item["role"])
	}
	if result.Item["id"] == "" {
		t.Fatal("id missing")
	}
	if result.Generation != 1 || result.CurrentGeneration != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %+v", result)
	}

	// hash-only 存储：文件不含明文 key，但含 SHA-256 hash。
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), result.RawKey) {
		t.Fatal("raw key leaked to disk")
	}
	if !strings.Contains(string(raw), HashKey(result.RawKey)) {
		t.Fatal("stored hash missing")
	}

	// public item 不含 key_hash。
	if _, ok := result.Item["key_hash"]; ok {
		t.Fatal("public item must not contain key_hash")
	}
	if len(result.Items) != 1 {
		t.Fatalf("items = %d", len(result.Items))
	}

	// reader 重读可见且保存 hash。
	loaded := reader.LoadAuthKeys()
	if len(loaded) != 1 || loaded[0]["key_hash"] != HashKey(result.RawKey) {
		t.Fatalf("loaded = %#v", loaded)
	}
}

func TestRepositoryCreateDefaultNameAndFixedRole(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	r1, err := repo.Create(context.Background(), AuthUserCreate{Name: ""}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Item["name"] != "普通用户" {
		t.Fatalf("default name = %#v", r1.Item["name"])
	}
	if r1.Item["role"] != "user" {
		t.Fatalf("role = %#v", r1.Item["role"])
	}
	r2, err := repo.Create(context.Background(), AuthUserCreate{Name: ""}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if r2.Item["name"] != "普通用户 2" {
		t.Fatalf("second default name = %#v", r2.Item["name"])
	}
}

func TestRepositoryCreateNameConflictRejected(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "Studio"}, DomainWriteMeta{}, Actor{ID: "op"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "Studio"}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected name conflict error")
	} else if _, ok := err.(*ValidationError); !ok {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}
}

func TestRepositoryScopeThreeState(t *testing.T) {
	t.Parallel()

	// nil → nil（全部渠道，JSON null）。
	r1, _, _ := newAuthRepo(t, "admin-secret")
	res, err := r1.Create(context.Background(), AuthUserCreate{Name: "a"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	serialized, _ := json.Marshal(res.Item)
	if !strings.Contains(string(serialized), `"allowed_channels":null`) {
		t.Fatalf("nil scope must serialize to null: %s", serialized)
	}

	// [] → nil（全部渠道，JSON null）。
	r2, _, _ := newAuthRepo(t, "admin-secret")
	res, err = r2.Create(context.Background(), AuthUserCreate{Name: "b", AllowedChannels: []any{}}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	serialized, _ = json.Marshal(res.Item)
	if !strings.Contains(string(serialized), `"allowed_channels":null`) {
		t.Fatalf("empty scope must serialize to null: %s", serialized)
	}

	// 非空 list 小写去重并保留。
	r3, _, _ := newAuthRepo(t, "admin-secret")
	res, err = r3.Create(context.Background(), AuthUserCreate{Name: "c", AllowedChannels: []any{"ChatGPT", "chatgpt"}}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	scope, _ := res.Item["allowed_channels"].([]string)
	if len(scope) != 1 || scope[0] != "chatgpt" {
		t.Fatalf("scope = %#v", res.Item["allowed_channels"])
	}

	// 未知渠道整体拒绝。
	r4, _, _ := newAuthRepo(t, "admin-secret")
	if _, err := r4.Create(context.Background(), AuthUserCreate{Name: "d", AllowedChannels: []any{"unknown-chan"}}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected unknown channel rejection")
	} else if _, ok := err.(*ValidationError); !ok {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}

	// 空白渠道名拒绝。
	r5, _, _ := newAuthRepo(t, "admin-secret")
	if _, err := r5.Create(context.Background(), AuthUserCreate{Name: "e", AllowedChannels: []any{"", "chatgpt"}}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected blank channel rejection")
	}

	// 非 list 拒绝。
	r6, _, _ := newAuthRepo(t, "admin-secret")
	if _, err := r6.Create(context.Background(), AuthUserCreate{Name: "f", AllowedChannels: "chatgpt"}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected non-list scope rejection")
	}
}

func TestRepositoryUpdateRenameAndConflict(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "Old"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)

	updated, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"name": true}, Name: strPtr("New")}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Item["name"] != "New" {
		t.Fatalf("name = %#v", updated.Item["name"])
	}

	// 与另一个 user 重名拒绝。
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "Taken"}, DomainWriteMeta{}, Actor{ID: "op"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"name": true}, Name: strPtr("Taken")}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected rename conflict")
	} else if _, ok := err.(*ValidationError); !ok {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}
}

func TestRepositoryUpdateEnabled(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)

	disabled, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"enabled": true}, Enabled: boolPtr(false)}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Item["enabled"] != false {
		t.Fatalf("enabled = %#v", disabled.Item["enabled"])
	}
}

func TestRepositoryRotateKey(t *testing.T) {
	t.Parallel()
	repo, _, path := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)
	oldKey := created.RawKey

	updated, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"key": true}, Key: strPtr("sk-new-live")}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.RawKey != "" {
		t.Fatalf("rotate must not echo key, got %q", updated.RawKey)
	}
	if _, ok := updated.Item["key_hash"]; ok {
		t.Fatal("public item must not contain key_hash")
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "sk-new-live") {
		t.Fatal("rotate raw key leaked to disk")
	}
	if !strings.Contains(string(raw), HashKey("sk-new-live")) {
		t.Fatal("new hash missing")
	}
	if strings.Contains(string(raw), HashKey(oldKey)) {
		t.Fatal("old hash must be gone after rotate")
	}
}

func TestRepositoryRotateKeyConflicts(t *testing.T) {
	t.Parallel()

	// 与 legacy config auth-key 冲突。
	repo, _, _ := newAuthRepo(t, "admin-secret")
	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "A"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)
	if _, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"key": true}, Key: strPtr("admin-secret")}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected admin key conflict")
	} else if _, ok := err.(*ValidationError); !ok {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}

	// 与其它存储 key 的 hash 冲突。
	repo2, _, _ := newAuthRepo(t, "admin-secret")
	first, err := repo2.Create(context.Background(), AuthUserCreate{Name: "B"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo2.Create(context.Background(), AuthUserCreate{Name: "C"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo2.Update(context.Background(), second.Item["id"].(string), AuthUserPatch{Fields: map[string]bool{"key": true}, Key: strPtr(first.RawKey)}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected duplicate key hash conflict")
	}
}

func TestRepositoryUpdateScopeResetToAll(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K", AllowedChannels: []any{"chatgpt"}}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)

	// 显式 null → 全部渠道。
	nullScope, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"allowed_channels": true}, Scope: nil}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	serialized, _ := json.Marshal(nullScope.Item)
	if !strings.Contains(string(serialized), `"allowed_channels":null`) {
		t.Fatalf("null scope must serialize to null: %s", serialized)
	}

	// 显式 [] → 全部渠道。
	emptyScope, err := repo.Update(context.Background(), id, AuthUserPatch{Fields: map[string]bool{"allowed_channels": true}, Scope: []any{}}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	serialized, _ = json.Marshal(emptyScope.Item)
	if !strings.Contains(string(serialized), `"allowed_channels":null`) {
		t.Fatalf("empty scope must serialize to null: %s", serialized)
	}
}

func TestRepositoryUpdatePreservesUnknownFields(t *testing.T) {
	t.Parallel()
	seeded := map[string]any{
		"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"),
		"enabled": true, "custom_flag": "keep-me", "nested": map[string]any{"region": "cn"},
		"allowed_channels": []any{"chatgpt"},
	}
	repo, _, path := newAuthRepo(t, "admin-secret", seeded)

	updated, err := repo.Update(context.Background(), "user-x", AuthUserPatch{Fields: map[string]bool{"name": true}, Name: strPtr("NewName")}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Item["name"] != "NewName" {
		t.Fatalf("name = %#v", updated.Item["name"])
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "keep-me") {
		t.Fatal("custom_flag lost after update")
	}
	if !strings.Contains(string(raw), "\"region\"") {
		t.Fatal("nested unknown field lost after update")
	}
}

func TestRepositoryStoredAdminNotFound(t *testing.T) {
	t.Parallel()
	seeded := map[string]any{
		"id": "admin-1", "name": "Admin", "role": "admin", "key_hash": HashKey("sk-admin"), "enabled": true,
	}
	repo, _, _ := newAuthRepo(t, "admin-secret", seeded)

	if _, err := repo.Update(context.Background(), "admin-1", AuthUserPatch{Fields: map[string]bool{"name": true}, Name: strPtr("x")}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected stored admin update 404")
	} else if _, ok := err.(*NotFoundError); !ok {
		t.Fatalf("expected NotFoundError, got %T: %v", err, err)
	}
	if _, err := repo.Delete(context.Background(), "admin-1", DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected stored admin delete 404")
	} else if _, ok := err.(*NotFoundError); !ok {
		t.Fatalf("expected NotFoundError, got %T: %v", err, err)
	}
}

func TestRepositoryDeleteUserKey(t *testing.T) {
	t.Parallel()
	repo, reader, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)

	deleted, err := repo.Delete(context.Background(), id, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if deleted.Deleted != id {
		t.Fatalf("deleted = %q", deleted.Deleted)
	}
	if len(deleted.Items) != 0 {
		t.Fatalf("items after delete = %d", len(deleted.Items))
	}
	if loaded := reader.LoadAuthKeys(); len(loaded) != 0 {
		t.Fatalf("storage still has keys: %#v", loaded)
	}
}

func TestRepositoryDeleteNotFound(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")
	if _, err := repo.Delete(context.Background(), "nope", DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected 404")
	} else if _, ok := err.(*NotFoundError); !ok {
		t.Fatalf("expected NotFoundError, got %T: %v", err, err)
	}
}

func TestRepositoryLastAdminInvariant(t *testing.T) {
	t.Parallel()

	// 移除 admin 后剩余列表零启用 admin：拒绝。
	if err := checkLastAdminOnRemove([]map[string]any{}); err == nil {
		t.Fatal("expected last-admin error when no admin remains")
	}

	// 剩余一个启用 admin：通过。
	items := []map[string]any{{"id": "a1", "role": "admin", "enabled": true}}
	if err := checkLastAdminOnRemove(items); err != nil {
		t.Fatalf("one enabled admin should pass: %v", err)
	}

	// 剩余多个启用 admin：通过。
	items = append(items, map[string]any{"id": "a2", "role": "admin", "enabled": true})
	if err := checkLastAdminOnRemove(items); err != nil {
		t.Fatalf("two admins should pass: %v", err)
	}

	// 禁用 admin 不计入。
	items = []map[string]any{{"id": "a1", "role": "admin", "enabled": false}}
	if err := checkLastAdminOnRemove(items); err == nil {
		t.Fatal("disabled admin should not count")
	}

	// 只剩 user 不计入。
	items = []map[string]any{{"id": "u1", "role": "user", "enabled": true}}
	if err := checkLastAdminOnRemove(items); err == nil {
		t.Fatal("user keys should not satisfy last-admin invariant")
	}

	// isEnabledAdmin 判别 helper。
	if !isEnabledAdmin(map[string]any{"id": "a1", "role": "admin", "enabled": true}) {
		t.Fatal("enabled admin should be true")
	}
	if isEnabledAdmin(map[string]any{"id": "a1", "role": "admin", "enabled": false}) {
		t.Fatal("disabled admin should be false")
	}
	if isEnabledAdmin(map[string]any{"id": "u1", "role": "user", "enabled": true}) {
		t.Fatal("user should not be admin")
	}
}

func TestRepositoryGenerationAndExpectedGeneration(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	r1, err := repo.Create(context.Background(), AuthUserCreate{Name: "A"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Generation != 1 || r1.CurrentGeneration != 1 {
		t.Fatalf("generation = %+v", r1)
	}

	// stale expected generation → 409。
	stale := uint64(0)
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "B"}, DomainWriteMeta{ExpectedGeneration: &stale}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected generation conflict")
	} else if _, ok := err.(*GenerationConflictError); !ok {
		t.Fatalf("expected GenerationConflictError, got %T: %v", err, err)
	}

	// 当前 generation 通过。
	current := r1.Generation
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "C"}, DomainWriteMeta{ExpectedGeneration: &current}, Actor{ID: "op"}); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryIdempotentUpdateReplay(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)
	meta := DomainWriteMeta{IdempotencyKey: "idem-update-1"}
	patch := AuthUserPatch{Fields: map[string]bool{"name": true}, Name: strPtr("Renamed")}

	r1, err := repo.Update(context.Background(), id, patch, meta, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Idempotent {
		t.Fatal("first commit must not be idempotent replay")
	}
	// create 已推进到 gen 1，本次 update 提交在 gen 2。
	if r1.Generation != 2 {
		t.Fatalf("update commit generation = %d", r1.Generation)
	}

	// 后续另一笔提交推进 generation 到 3。
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "extra"}, DomainWriteMeta{}, Actor{ID: "op"}); err != nil {
		t.Fatal(err)
	}

	r2, err := repo.Update(context.Background(), id, patch, meta, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Idempotent {
		t.Fatal("replay must be marked idempotent")
	}
	if r2.Generation != 2 {
		t.Fatalf("replay generation should be original commit gen, got %d", r2.Generation)
	}
	if r2.CurrentGeneration != 3 {
		t.Fatalf("replay current_generation should be live gen, got %d", r2.CurrentGeneration)
	}
	if r2.Item["name"] != "Renamed" {
		t.Fatalf("replay item name = %#v", r2.Item["name"])
	}
}

func TestRepositoryIdempotentDeleteReplay(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Item["id"].(string)
	meta := DomainWriteMeta{IdempotencyKey: "idem-delete-1"}

	d1, err := repo.Delete(context.Background(), id, meta, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if d1.Deleted != id {
		t.Fatalf("deleted = %q", d1.Deleted)
	}
	d2, err := repo.Delete(context.Background(), id, meta, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if !d2.Idempotent || d2.Deleted != id {
		t.Fatalf("delete replay = %+v", d2)
	}
}

func TestRepositoryCreateReplaySecretUnavailable(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")
	meta := DomainWriteMeta{IdempotencyKey: "idem-create-1"}

	r1, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, meta, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if r1.RawKey == "" {
		t.Fatal("first create must return raw key")
	}

	// 同 key 同 payload replay → secret_replay_unavailable，不回显明文。
	_, err = repo.Create(context.Background(), AuthUserCreate{Name: "K"}, meta, Actor{ID: "op"})
	if err == nil {
		t.Fatal("expected secret replay error")
	} else if _, ok := err.(*SecretReplayUnavailableError); !ok {
		t.Fatalf("expected SecretReplayUnavailableError, got %T: %v", err, err)
	}

	// 同 key 不同 payload → idempotency conflict。
	_, err = repo.Create(context.Background(), AuthUserCreate{Name: "Other"}, meta, Actor{ID: "op"})
	if err == nil {
		t.Fatal("expected idempotency conflict")
	} else if _, ok := err.(*IdempotencyConflictError); !ok {
		t.Fatalf("expected IdempotencyConflictError, got %T: %v", err, err)
	}
}

func TestRepositoryBackupErrorDegraded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	repo := NewAuthUserRepository(writer, reader, authKeysPath, channels.Default(), func() string { return "admin-secret" })

	// 先建立一个有效主文件，让写前快照可用；再把 `.bak` 占成目录，令
	// 新恢复副本写入失败（主文件替换仍成功）。
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		{"id": "existing", "name": "Existing", "role": "user", "key_hash": HashKey("sk-existing"), "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(authKeysPath + ".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(authKeysPath+".bak", 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Degraded {
		t.Fatal("expected degraded flag on backup failure")
	}
	if _, err := os.Stat(authKeysPath); err != nil {
		t.Fatalf("primary missing after degraded commit: %v", err)
	}
}

func TestRepositoryContextCancelled(t *testing.T) {
	t.Parallel()
	repo, _, path := newAuthRepo(t, "admin-secret")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := repo.Create(ctx, AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("cancelled write must not create the file")
	}
}

func TestRepositoryUpdatePreservesLargeInt(t *testing.T) {
	t.Parallel()
	seeded := map[string]any{
		"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"), "enabled": true,
		"big": json.Number("123456789012345678901234567890"),
	}
	repo, _, path := newAuthRepo(t, "admin-secret", seeded)

	if _, err := repo.Update(context.Background(), "user-x", AuthUserPatch{Fields: map[string]bool{"name": true}, Name: strPtr("New")}, DomainWriteMeta{}, Actor{ID: "op"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "123456789012345678901234567890") {
		t.Fatal("large int precision lost through update")
	}
}

func TestRepositoryUpdateEmptyPatchRejected(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")

	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(context.Background(), created.Item["id"].(string), AuthUserPatch{Fields: map[string]bool{}}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("expected empty patch validation error")
	} else if _, ok := err.(*ValidationError); !ok {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}
}

func TestRepositoryListReturnsPublicOnly(t *testing.T) {
	t.Parallel()
	seeded := []map[string]any{
		{"id": "u1", "name": "U", "role": "user", "key_hash": HashKey("sk-u"), "enabled": true},
		{"id": "a1", "name": "A", "role": "admin", "key_hash": HashKey("sk-a"), "enabled": true},
	}
	repo, _, _ := newAuthRepo(t, "admin-secret", seeded...)

	items, gen, err := repo.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gen != 0 {
		t.Fatalf("gen = %d", gen)
	}
	if len(items) != 1 || items[0]["id"] != "u1" {
		t.Fatalf("list = %#v", items)
	}
	if _, ok := items[0]["key_hash"]; ok {
		t.Fatal("list must not contain key_hash")
	}
}

func TestRepositoryReloadCorruptPrimaryUsesValidBackup(t *testing.T) {
	t.Parallel()
	repo, _, path := newAuthRepo(t, "admin-secret", map[string]any{
		"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"), "enabled": true,
	})
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", valid, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := repo.Create(context.Background(), AuthUserCreate{Name: "Recovered"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("items = %#v", result.Items)
	}
}

func TestRepositoryReloadShapeInvalidPrimaryUsesValidBackup(t *testing.T) {
	t.Parallel()
	repo, _, path := newAuthRepo(t, "admin-secret", map[string]any{
		"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"), "enabled": true,
	})
	// 主文件 JSON 可解码但域形状非法（对象缺 items 数组），`.bak` 有效：
	// 必须按恢复契约从 `.bak` 读取，而不是 fail-closed。
	if err := os.WriteFile(path, []byte(`{"items":"not-an-array"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := repo.Create(context.Background(), AuthUserCreate{Name: "Recovered"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 2 {
		t.Fatalf("items = %#v", result.Items)
	}
	// 写成功后主文件已自愈为合法形状。
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "not-an-array") {
		t.Fatal("primary was not healed after recovery write")
	}
}

func TestRepositoryReloadCorruptPrimaryAndBackupFailsClosed(t *testing.T) {
	t.Parallel()
	repo, _, path := newAuthRepo(t, "admin-secret", map[string]any{
		"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"), "enabled": true,
	})
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "MustFail"}, DomainWriteMeta{}, Actor{ID: "op"}); err == nil {
		t.Fatal("corrupt primary and backup must reject mutation")
	}
	if _, _, err := repo.List(context.Background()); err == nil {
		t.Fatal("corrupt primary and backup must reject reads")
	}
}

// 用于触发 commitLocked 的 read-back 失败 → 写前快照恢复。
type corruptingWriter struct {
	storage.Writer
	path string
}

func (c corruptingWriter) SaveAuthKeys(ctx context.Context, keys []map[string]any) error {
	if err := c.Writer.SaveAuthKeys(ctx, keys); err != nil {
		return err
	}
	return os.WriteFile(c.path, []byte("{ not valid json"), 0o644)
}

func TestRepositoryReadBackFailureRestoresSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		{"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"), "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(authKeysPath)
	repo := NewAuthUserRepository(corruptingWriter{Writer: writer, path: authKeysPath}, reader, authKeysPath, channels.Default(), func() string { return "admin-secret" })

	_, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err == nil {
		t.Fatal("expected read-back failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	// 写前快照被恢复：主文件回到初始内容，generation 不推进。
	after, _ := os.ReadFile(authKeysPath)
	if string(after) != string(before) {
		t.Fatalf("restored file differs:\nbefore=%s\nafter=%s", before, after)
	}
	if repo.Generation() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", repo.Generation())
	}
	if loaded := reader.LoadAuthKeys(); len(loaded) != 1 || loaded[0]["id"] != "user-x" {
		t.Fatalf("loaded = %#v", loaded)
	}
}

// tamperingWriter 包装 storage.Writer：写入时改写 name，使 primary read-back 的
// checksum 与 candidate 不匹配，触发 commitLocked 的 checksum mismatch → 恢复。
type tamperingWriter struct {
	storage.Writer
}

func (t tamperingWriter) SaveAuthKeys(ctx context.Context, keys []map[string]any) error {
	tampered := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		clone := make(map[string]any, len(key))
		for k, v := range key {
			clone[k] = v
		}
		clone["name"] = "TAMPERED"
		tampered = append(tampered, clone)
	}
	return t.Writer.SaveAuthKeys(ctx, tampered)
}

func TestRepositoryChecksumMismatchRestoresSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		{"id": "user-x", "name": "X", "role": "user", "key_hash": HashKey("sk-x"), "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(authKeysPath)
	repo := NewAuthUserRepository(tamperingWriter{Writer: writer}, reader, authKeysPath, channels.Default(), func() string { return "admin-secret" })

	_, err := repo.Create(context.Background(), AuthUserCreate{Name: "K"}, DomainWriteMeta{}, Actor{ID: "op"})
	if err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("error = %v", err)
	}
	after, _ := os.ReadFile(authKeysPath)
	if string(after) != string(before) {
		t.Fatalf("restored file differs:\nbefore=%s\nafter=%s", before, after)
	}
	if repo.Generation() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", repo.Generation())
	}
}

func TestRepositoryConcurrentCreatesSerializedGeneration(t *testing.T) {
	t.Parallel()
	repo, _, _ := newAuthRepo(t, "admin-secret")
	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := repo.Create(context.Background(), AuthUserCreate{Name: fmt.Sprintf("用户 %d", i)}, DomainWriteMeta{}, Actor{ID: "op"})
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	items, gen, err := repo.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gen != writers {
		t.Fatalf("gen = %d, want %d", gen, writers)
	}
	if len(items) != writers {
		t.Fatalf("items = %d, want %d", len(items), writers)
	}
}
