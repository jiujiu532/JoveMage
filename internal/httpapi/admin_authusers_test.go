package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// authUsersWriteServer 构造带 Auth Users 写仓库的 handler；keys 非空时先写入
// auth_keys.json。
func authUsersWriteServer(t *testing.T, mgr *control.Manager, keys []map[string]any) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	if len(keys) > 0 {
		writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
		if err := writer.SaveAuthKeys(context.Background(), keys); err != nil {
			t.Fatal(err)
		}
	}
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	repo := auth.NewAuthUserRepository(writer, reader, authKeysPath, channels.Default(), store.AuthKey)
	h := NewWithOptions(Options{
		Config:    store,
		Logger:    observability.NewLogger(nil),
		Calls:     observability.NewCallRecorder(),
		Storage:   reader,
		Control:   mgr,
		AuthUsers: repo,
	})
	return h, dir
}

// activeAuthUsersManager 返回已切换 active+go 且 flag 开启的 auth_users owner 管理器。
func activeAuthUsersManager(t *testing.T) *control.Manager {
	t.Helper()
	mgr := control.NewManager([]string{control.DomainAuthUsers}, controlFlags{control.DomainAuthUsers: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainAuthUsers, "snap-c3a", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainAuthUsers)
	return mgr
}

func authUsersRequest(t *testing.T, handler http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeAuthResult(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return payload
}

func TestAuthUsersCreateSuccessAndSecretHandling(t *testing.T) {
	handler, dir := authUsersWriteServer(t, activeAuthUsersManager(t), nil)

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth",
		`{"name":"Studio","allowed_channels":["chatgpt"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	rawKey, _ := payload["key"].(string)
	if rawKey == "" {
		t.Fatal("create must return raw key")
	}
	if !strings.HasPrefix(rawKey, "sk-") {
		t.Fatalf("key prefix = %q", rawKey)
	}
	item, _ := payload["item"].(map[string]any)
	if item == nil {
		t.Fatalf("item missing: %#v", payload)
	}
	if _, ok := item["key_hash"]; ok {
		t.Fatal("public item must not contain key_hash")
	}
	if item["role"] != "user" {
		t.Fatalf("role = %#v", item["role"])
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	if payload["generation"] == nil || payload["current_generation"] == nil {
		t.Fatalf("additive generation fields missing: %#v", payload)
	}

	// raw key 不得落盘。
	raw, _ := os.ReadFile(filepath.Join(dir, "auth_keys.json"))
	if strings.Contains(string(raw), rawKey) {
		t.Fatal("raw key leaked to disk")
	}
	if !strings.Contains(string(raw), auth.HashKey(rawKey)) {
		t.Fatal("stored hash missing")
	}
}

func TestAuthUsersListSecretFree(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-live"), "enabled": true, "allowed_channels": []any{"chatgpt"}},
		{"id": "admin-1", "name": "Admin", "role": "admin", "key_hash": auth.HashKey("sk-admin"), "enabled": true},
	})
	rec := authUsersRequest(t, handler, http.MethodGet, "/api/auth/users", "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "key_hash") || strings.Contains(body, "sk-live") || strings.Contains(body, "sk-admin") {
		t.Fatalf("list leaked secret: %s", body)
	}
	payload := decodeAuthResult(t, rec)
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	item, _ := items[0].(map[string]any)
	if item["id"] != "user-1" {
		t.Fatalf("list item = %#v", item)
	}
}

func TestAuthUsersRequireAdmin(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true},
	})

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "", `{"name":"K"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d", rec.Code)
	}

	rec = authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "sk-user-live", `{"name":"K"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user-forbidden status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthUsersUpdateSuccess(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	created := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"Old"}`)
	item := decodeAuthResult(t, created)["item"].(map[string]any)
	id := item["id"].(string)

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users/"+id, "test-auth", `{"name":"New"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if _, ok := payload["key"]; ok {
		t.Fatal("update must not return key field")
	}
	updated, _ := payload["item"].(map[string]any)
	if updated["name"] != "New" {
		t.Fatalf("name = %#v", updated["name"])
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
}

func TestAuthUsersCreateNullBody400(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", "null")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["detail"].(map[string]any)["code"] != "invalid_request" {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestAuthUsersFieldTypeErrors400(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)

	// create：name 类型错误 → 400 invalid_request。
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":123}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create name-type status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["detail"].(map[string]any)["code"] != "invalid_request" {
		t.Fatalf("create name-type code = %#v", payload)
	}

	// update：enabled 类型错误 → 400 invalid_request；name 类型错误同样 400。
	created := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	id := decodeAuthResult(t, created)["item"].(map[string]any)["id"].(string)
	rec = authUsersRequest(t, handler, http.MethodPost, "/api/auth/users/"+id, "test-auth", `{"enabled":"yes"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update enabled-type status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload = decodeAuthResult(t, rec)
	if payload["detail"].(map[string]any)["code"] != "invalid_request" {
		t.Fatalf("update enabled-type code = %#v", payload)
	}
	rec = authUsersRequest(t, handler, http.MethodPost, "/api/auth/users/"+id, "test-auth", `{"name":["x"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update name-type status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthUsersUpdateEmptyPatch400(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-live"), "enabled": true},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users/user-1", "test-auth", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail["code"])
	}
	if !strings.Contains(strings.Join([]string{detail["error"].(string)}, " "), "还没有检测到改动") {
		t.Fatalf("error = %#v", detail["error"])
	}
}

func TestAuthUsersUpdateStoredAdmin404(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), []map[string]any{
		{"id": "admin-1", "name": "Admin", "role": "admin", "key_hash": auth.HashKey("sk-admin"), "enabled": true},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users/admin-1", "test-auth", `{"name":"X"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "not_found" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersDeleteSuccess(t *testing.T) {
	handler, dir := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	created := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	id := decodeAuthResult(t, created)["item"].(map[string]any)["id"].(string)

	rec := authUsersRequest(t, handler, http.MethodDelete, "/api/auth/users/"+id, "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	items, _ := payload["items"].([]any)
	if len(items) != 0 {
		t.Fatalf("items after delete = %d", len(items))
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "auth_keys.json"))
	if strings.Contains(string(raw), id) {
		t.Fatalf("deleted id still in storage: %s", raw)
	}
}

func TestAuthUsersDeleteMissing404(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	rec := authUsersRequest(t, handler, http.MethodDelete, "/api/auth/users/nope", "test-auth", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthUsersCreateUnknownChannel400(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth",
		`{"name":"K","allowed_channels":["unknown-chan"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersMalformedJSON400BeforeGate(t *testing.T) {
	// malformed JSON 即使 flag 关闭 / 控制面未装配也返回 400。
	handler, _ := authUsersWriteServer(t, control.NewManager(nil, controlFlags{}), nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{bad json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersControlNil503(t *testing.T) {
	// Control 未装配 → 503 write_not_enabled（即便 AuthUsers 已装配）。
	dir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := auth.NewAuthUserRepository(writer, reader, authKeysPath, channels.Default(), store.AuthKey)
	h := NewWithOptions(Options{
		Config:    store,
		Logger:    observability.NewLogger(nil),
		Calls:     observability.NewCallRecorder(),
		Storage:   reader,
		AuthUsers: repo,
	})
	rec := authUsersRequest(t, h, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersOwnerInactive503(t *testing.T) {
	// owner inactive（未切换）+ flag 关闭 → 503 write_not_enabled。
	mgr := control.NewManager([]string{control.DomainAuthUsers}, controlFlags{})
	handler, _ := authUsersWriteServer(t, mgr, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersOwnerActiveFlagOff503(t *testing.T) {
	// owner active+go 但 flag 关闭 → 503 write_not_enabled。
	mgr := control.NewManager([]string{control.DomainAuthUsers}, controlFlags{})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainAuthUsers, "snap-c3a", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainAuthUsers)
	handler, _ := authUsersWriteServer(t, mgr, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersBackendUnsupported503(t *testing.T) {
	// 非 JSON 后端且 AuthUsers 未装配 → 503 storage_backend_unsupported。
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{},
		Control: activeAuthUsersManager(t),
	})
	rec := authUsersRequest(t, h, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "storage_backend_unsupported" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersSecretReplay409(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	body := `{"name":"K","idempotency_key":"idem-create"}`
	first := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", body)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	second := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", body)
	if second.Code != http.StatusConflict {
		t.Fatalf("replay status = %d body=%s", second.Code, second.Body.String())
	}
	payload := decodeAuthResult(t, second)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "secret_replay_unavailable" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersGenerationConflict409(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth",
		`{"name":"K","expected_generation":99}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "generation_conflict" {
		t.Fatalf("code = %#v", detail["code"])
	}
	if detail["generation"] == nil {
		t.Fatal("generation conflict must carry current generation")
	}
	if detail["current_generation"] == nil {
		t.Fatal("generation conflict must carry current_generation")
	}
}

func TestAuthUsersIdempotencyConflict409(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth",
		`{"name":"K","idempotency_key":"same-key"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("first status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth",
		`{"name":"Other","idempotency_key":"same-key"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "idempotency_conflict" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersMethodNotAllowed(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/auth/users"},
		{http.MethodPatch, "/api/auth/users"},
		{http.MethodGet, "/api/auth/users/user-1"},
		{http.MethodPut, "/api/auth/users/user-1"},
	} {
		rec := authUsersRequest(t, handler, tc.method, tc.path, "test-auth", `{}`)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status = %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAuthUsersHeadNoBody(t *testing.T) {
	handler, _ := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	req := httptest.NewRequest(http.MethodHead, "/api/auth/users", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body: %q", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestAuthUsersControlMissingDomain503(t *testing.T) {
	// Control 已装配但不含 auth_users 域（部分域 manager）：写入按未启用 503，
	// 不能落成 unknown-domain 500。
	dir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	_, authKeysPath, _ := writer.Paths()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := auth.NewAuthUserRepository(writer, reader, authKeysPath, channels.Default(), store.AuthKey)
	partial := control.NewManager([]string{control.DomainSettings}, controlFlags{})
	h := NewWithOptions(Options{
		Config:    store,
		Logger:    observability.NewLogger(nil),
		Calls:     observability.NewCallRecorder(),
		Storage:   reader,
		Control:   partial,
		AuthUsers: repo,
	})
	rec := authUsersRequest(t, h, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"K"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail["code"])
	}
}

func TestAuthUsersListCorruptFileReadFailed(t *testing.T) {
	handler, dir := authUsersWriteServer(t, activeAuthUsersManager(t), []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-live"), "enabled": true},
	})
	// 主文件与 `.bak` 均损坏：读必须 fail-closed 返回 500 auth_users_read_failed，
	// 不能把损坏数据误报为空列表，也不能把 GET 读失败误报成「写入失败」。
	if err := os.WriteFile(filepath.Join(dir, "auth_keys.json"), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth_keys.json.bak"), []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := authUsersRequest(t, handler, http.MethodGet, "/api/auth/users", "test-auth", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "auth_users_read_failed" {
		t.Fatalf("code = %#v", detail["code"])
	}
}
