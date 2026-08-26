package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件覆盖 Phase C3c Accounts 域 HTTP 写 handler
// （internal/httpapi/admin_accounts.go）：create/update/batch-update/delete、
// owner gate、as_task=true → 501 task_owner_python、严格 DTO 400、409/404、
// admin projection（access_token 可见 / cookie/refresh [REDACTED]）、错误不回显完整 token。

// accountsWriteServer 构造带 C3b+C3c 写仓库的 handler（共享唯一 AccountsDomain）。
func accountsWriteServer(t *testing.T, mgr *control.Manager, configBody string, accountsList []map[string]any) (http.Handler, *config.Store, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(configBody), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: filepath.Join(dir, "config.json"), Version: "0.9.1", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if len(accountsList) > 0 {
		if err := writer.SaveAccounts(context.Background(), accountsList); err != nil {
			t.Fatal(err)
		}
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	registry := proxy.LoadGroupRegistry(store.Raw())
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{Concurrency: 2})
	domain := accounts.NewAccountsDomain(store, writer, accountsPath, registry, pool)
	domain.SetChannelRegistry(channels.Default())
	groupRepo := accounts.FromAccountDomain(domain)
	accountsRepo := accounts.NewAccountsRepository(domain)
	h := NewWithOptions(Options{
		Config:        store,
		Logger:        observability.NewLogger(nil),
		Calls:         observability.NewCallRecorder(),
		Storage:       reader,
		Channels:      channels.Default(),
		Control:       mgr,
		AccountGroups: groupRepo,
		AccountsRepo:  accountsRepo,
		Proxy:         registry,
		Accounts:      pool,
	})
	return h, store, dir
}

func TestAccountsCreateSuccess(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"tokens":["tok-a","tok-a","tok-b"],"refresh":true,"return_items":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["added"] != float64(2) || payload["skipped"] != float64(0) {
		t.Fatalf("added/skipped = %#v", payload)
	}
	if payload["refreshed"] != float64(0) {
		t.Fatalf("refreshed = %#v", payload["refreshed"])
	}
	if payload["refresh_deferred"] != true {
		t.Fatalf("refresh_deferred = %#v", payload["refresh_deferred"])
	}
	if payload["generation"] != float64(1) || payload["current_generation"] != float64(1) || payload["previous_generation"] != float64(0) {
		t.Fatalf("generation meta = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	// admin projection：access_token 可见。
	first := items[0].(map[string]any)
	if first["access_token"] == "[REDACTED]" {
		t.Fatalf("create items must expose access_token: %#v", first)
	}
	errors, _ := payload["errors"].([]any)
	if len(errors) != 0 {
		t.Fatalf("errors = %#v", errors)
	}
}

func TestAccountsCreateFireflyCookieOnly400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"accounts":[{"source_type":"firefly","cookie":"cf_clearance=xyz"}],"refresh":false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
	if !strings.Contains(detail["error"].(string), "network_refresh_required") {
		t.Fatalf("error = %#v", detail["error"])
	}
}

func TestAccountsCreateMalformedAndStrictTypes(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	cases := []struct {
		name string
		body string
	}{
		{"malformed json", `{bad`},
		{"tokens non-array", `{"tokens":"tok-a"}`},
		{"tokens element non-string", `{"tokens":[123]}`},
		{"accounts non-array", `{"accounts":{"access_token":"tok-a"}}`},
		{"accounts element non-object", `{"accounts":["tok-a"]}`},
		{"refresh non-bool", `{"tokens":["tok-a"],"refresh":"true"}`},
		{"return_items non-bool", `{"tokens":["tok-a"],"return_items":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
			if detail["code"] != "invalid_request" {
				t.Fatalf("%s code = %#v", tc.name, detail)
			}
		})
	}
}

func TestAccountsUpdateMaskedRoundTrip(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常", "proxy": "http://alice:secret@host:8080", "cookie": "session=abc123", "refresh_token": "rt-secret"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","status":"禁用","proxy":"http://[REDACTED]@host:8080","cookie":"[REDACTED]"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tok-a") {
		t.Fatalf("item must expose access_token: %s", body)
	}
	if strings.Contains(body, "rt-secret") || strings.Contains(body, "session=abc123") || strings.Contains(body, "alice:secret") {
		t.Fatalf("credential leaked in update response: %s", body)
	}
	payload := decodeAuthResult(t, rec)
	if payload["generation"] != float64(1) {
		t.Fatalf("generation = %#v", payload)
	}
	item, _ := payload["item"].(map[string]any)
	if item == nil || item["status"] != "禁用" {
		t.Fatalf("item = %#v", payload["item"])
	}
}

func TestAccountsUpdateMaskedProxyPartialEdit400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常", "proxy": "http://alice:secret@host:8080"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","proxy":"http://[REDACTED]@otherhost:9090"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
	if !strings.Contains(detail["error"].(string), "masked_value_requires_full_replacement") {
		t.Fatalf("error = %#v", detail["error"])
	}
}

func TestAccountsUpdateNotFound404AndExplicitNoop200(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	// 404。
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"missing","status":"禁用"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("404 status = %d body=%s", rec.Code, rec.Body.String())
	}
	// 显式值未变化是成功 no-op，且 generation 不推进。
	rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","status":"正常"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("no-change status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["generation"] != float64(0) || payload["current_generation"] != float64(0) || payload["previous_generation"] != float64(0) {
		t.Fatalf("no-op generation = %#v", payload)
	}
	item, _ := payload["item"].(map[string]any)
	if item["status"] != "正常" {
		t.Fatalf("no-op item = %#v", item)
	}
}

func TestAccountsUpdateStrictType400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	cases := []struct {
		name string
		body string
	}{
		{"quota non-int", `{"access_token":"tok-a","quota":"10"}`},
		{"quota float", `{"access_token":"tok-a","quota":10.5}`},
		{"quota negative", `{"access_token":"tok-a","quota":-1}`},
		{"status non-string", `{"access_token":"tok-a","status":123}`},
		{"proxy non-string", `{"access_token":"tok-a","proxy":123}`},
		{"cookie non-string", `{"access_token":"tok-a","cookie":123}`},
		{"access_token non-string", `{"access_token":123,"status":"禁用"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAccountsBatchUpdateSuccess(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
		{"access_token": "tok-b", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
		`{"access_tokens":["tok-a","sk-secret-missing-token"],"status":"禁用"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "sk-secret-missing-token") || strings.Contains(body, "sk-sec") {
		t.Fatalf("batch error must not echo token or prefix: %s", body)
	}
	if !strings.Contains(body, "token:") || !strings.Contains(body, " not found") {
		t.Fatalf("batch error must use opaque identity: %s", body)
	}
	payload := decodeAuthResult(t, rec)
	if payload["updated"] != float64(1) {
		t.Fatalf("updated = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("generation = %#v", payload)
	}
}

func TestAccountsBatchUpdateActionLiteral400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
		`{"access_tokens":["tok-a"],"action":"ENABLE"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsBatchUpdateUnknownStatus400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
		`{"access_tokens":["tok-a"],"status":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("detail = %#v", detail)
	}
}

func TestAccountsBatchUpdateAsTask501(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
		`{"access_tokens":["tok-a"],"status":"禁用","as_task":true}`)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "task_owner_python" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsDeleteSuccess(t *testing.T) {
	handler, _, dir := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
		{"access_token": "tok-b", "source_type": "web"},
	})
	rec := authUsersRequest(t, handler, http.MethodDelete, "/api/accounts", "test-auth",
		`{"tokens":["tok-a","tok-missing"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["removed"] != float64(1) {
		t.Fatalf("removed = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 0 {
		t.Fatalf("delete items must be empty: %#v", items)
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("generation = %#v", payload)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "tok-a") {
		t.Fatalf("tok-a must be removed: %s", raw)
	}
}

func TestAccountsDeleteAsTask501(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodDelete, "/api/accounts", "test-auth",
		`{"tokens":["tok-a"],"as_task":true}`)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "task_owner_python" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsWriteGate503WhenControlNil(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, nil, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", `{"tokens":["tok-a"]}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsBackendUnsupported503(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	h := NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{},
		Control: activeAccountsManager(t),
	})
	rec := authUsersRequest(t, h, http.MethodPost, "/api/accounts", "test-auth", `{"tokens":["tok-a"]}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "storage_backend_unsupported" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsRequireAdmin401(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "", `{"tokens":["tok-a"]}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestAccountsGenerationConflict409(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"tokens":["tok-a"],"expected_generation":99}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "generation_conflict" {
		t.Fatalf("code = %#v", detail)
	}
	if detail["current_generation"] == nil {
		t.Fatal("conflict must carry current_generation")
	}
}

func TestAccountsIdempotentReplay(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	body := `{"tokens":["tok-a"],"idempotency_key":"acct-1"}`
	first := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", body)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	second := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", body)
	if second.Code != http.StatusOK {
		t.Fatalf("replay status = %d body=%s", second.Code, second.Body.String())
	}
	payload := decodeAuthResult(t, second)
	if payload["idempotent"] != true {
		t.Fatalf("replay must be idempotent: %#v", payload)
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("replay generation must not advance: %#v", payload)
	}
}

func TestAccountsIdempotencyConflict409(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	body := `{"tokens":["tok-a"],"idempotency_key":"acct-1"}`
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("first status = %d", rec.Code)
	}
	rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"tokens":["tok-b"],"idempotency_key":"acct-1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "idempotency_conflict" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsItemsRedactCredentials(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"accounts":[{"access_token":"tok-a","refresh_token":"refresh-secret","cookie":"session-cookie","source_type":"web"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tok-a") {
		t.Fatalf("access_token must be exposed: %s", body)
	}
	if strings.Contains(body, "refresh-secret") || strings.Contains(body, "session-cookie") {
		t.Fatalf("credential leaked in create response: %s", body)
	}
}

func TestAccountsMethodNotAllowed(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/accounts"},
		{http.MethodPatch, "/api/accounts"},
		{http.MethodPut, "/api/accounts/update"},
		{http.MethodDelete, "/api/accounts/update"},
		{http.MethodGet, "/api/accounts/batch-update"},
	} {
		rec := authUsersRequest(t, handler, tc.method, tc.path, "test-auth", `{}`)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status = %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestAccountsCreateEmptyTokens400：空 tokens/accounts 请求必须 400，不写盘。
func TestAccountsCreateEmptyTokens400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", `{"tokens":[]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsGetListStillWorks(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "cookie": "session-secret"},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tok-a") {
		t.Fatalf("GET /api/accounts must expose access_token: %s", body)
	}
	if strings.Contains(body, "session-secret") {
		t.Fatalf("GET /api/accounts must redact cookie: %s", body)
	}
}

// ---- PRD §C3c 校验：source/status/group/proxy 非法引用 → 400 validation_error ----

func TestAccountsUpdateInvalidSourceType400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","source_type":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsUpdateInvalidStatus400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","status":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsUpdateGroupNotFound400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","group_id":"no-such-group"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsUpdateDirectProxyScheme400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	for _, value := range []string{"ftp://host:21", "file:///etc/passwd", "user:pass@host:8080"} {
		rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			`{"access_token":"tok-a","proxy":"`+value+`"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("proxy %q status = %d body=%s", value, rec.Code, rec.Body.String())
		}
	}
}

func TestAccountsUpdateProxyProfileNotFound400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","proxy":"profile:missing"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsUpdateProxyGroupNotFound400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","proxy":"group:missing"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountsCreateInvalidSourceStatusGroupProxy400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	cases := []struct{ name, body string }{
		{"invalid source_type", `{"accounts":[{"access_token":"tok-a","source_type":"bogus"}]}`},
		{"invalid status", `{"accounts":[{"access_token":"tok-a","status":"bogus"}]}`},
		{"missing group", `{"accounts":[{"access_token":"tok-a","group_id":"no-such-group"}]}`},
		{"missing proxy profile", `{"accounts":[{"access_token":"tok-a","proxy":"profile:missing"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
			detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
			if detail["code"] != "validation_error" {
				t.Fatalf("%s code = %#v", tc.name, detail)
			}
		})
	}
}

func TestAccountsUpdateValidGroupAndProxyReferences(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, activeAccountsManager(t),
		`{"auth-key":"test-auth","account_groups":[{"id":"sales","name":"Sales","enabled":true}],"proxy_profiles":[{"id":"p1","name":"P1","proxy":"http://p1:8080","enabled":true}]}`,
		[]map[string]any{
			{"access_token": "tok-a", "source_type": "web", "status": "正常"},
		})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","group_id":"sales","proxy":"profile:p1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	item, _ := decodeAuthResult(t, rec)["item"].(map[string]any)
	if item == nil || item["group_id"] != "sales" || item["proxy"] != "profile:p1" {
		t.Fatalf("item = %#v", decodeAuthResult(t, rec)["item"])
	}
}
