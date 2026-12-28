package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// accountsWriteServer 构造带写仓库的 handler（共享唯一 AccountsDomain）。
func accountsWriteServer(t *testing.T, configBody string, accountsList []map[string]any) (http.Handler, *config.Store, string) {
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
		AccountGroups: groupRepo,
		AccountsRepo:  accountsRepo,
		Proxy:         registry,
		Accounts:      pool,
	})
	return h, store, dir
}

func TestAccountsCreateSuccess(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"accounts":[{"source_type":"firefly","cookie":"cf_clearance=xyz"}],"refresh":false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
	errMsg := detail["error"].(string)
	if !strings.Contains(errMsg, "firefly") && !strings.Contains(errMsg, "network_refresh_required") {
		t.Fatalf("error = %#v", detail["error"])
	}
}

func TestAccountsCreateMalformedAndStrictTypes(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常", "proxy": "http://alice:secret@host:8080", "cookie": "session=abc123", "refresh_token": "rt-secret"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"access_token":"tok-a","status":"禁用","proxy":"http://[REDACTED]@host:8080","cookie":"[REDACTED]"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tok-a") || !strings.Contains(body, "rt-secret") || !strings.Contains(body, "session=abc123") {
		t.Fatalf("admin item must expose four-class credentials: %s", body)
	}
	if strings.Contains(body, "alice:secret") {
		t.Fatalf("proxy password leaked in update response: %s", body)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, dir := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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

func TestAccountsWriteNilRepoJSONBackend503(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.NewJSONReader(storage.JSONOptions{DataDir: t.TempDir()}),
	})
	rec := authUsersRequest(t, h, http.MethodPost, "/api/accounts", "test-auth", `{"tokens":["tok-a"]}`)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "", `{"tokens":["tok-a"]}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestAccountsGenerationConflict409(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"accounts":[{"access_token":"tok-a","refresh_token":"refresh-secret","cookie":"session-cookie","session_token":"sess-secret","proxy":"http://u:proxy-pass@127.0.0.1:8080","source_type":"web"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"tok-a", "refresh-secret", "session-cookie", "sess-secret"} {
		if !strings.Contains(body, want) {
			t.Fatalf("logged-in admin response must expose %q: %s", want, body)
		}
	}
	if strings.Contains(body, "proxy-pass") {
		t.Fatalf("proxy password leaked in create response: %s", body)
	}
}

func TestAccountsMethodNotAllowed(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "cookie": "session-secret", "proxy": "http://u:proxy-secret@127.0.0.1:8080"},
	})
	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/accounts", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tok-a") || !strings.Contains(body, "session-secret") {
		t.Fatalf("GET /api/accounts must expose access_token and cookie to logged-in admin: %s", body)
	}
	if strings.Contains(body, "proxy-secret") {
		t.Fatalf("GET /api/accounts must still redact proxy password: %s", body)
	}
}

// ---- PRD §C3c 校验：source/status/group/proxy 非法引用 → 400 validation_error ----

func TestAccountsUpdateInvalidSourceType400(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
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
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, _, _ := accountsWriteServer(t,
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

func TestAccountsUpdateInPlaceSessionTokenByOpaqueID(t *testing.T) {
	handler, _, dataDir := accountsWriteServer(t,
		`{"auth-key":"test-auth"}`,
		[]map[string]any{
			{"session_token": "viv-old-sess-secret", "source_type": "vivify", "status": "正常"},
		})

	listRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts?source_type=vivify", "test-auth", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	items, _ := decodeAuthResult(t, listRec)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items len = %d, want 1", len(items))
	}
	opaqueID, _ := items[0].(map[string]any)["id"].(string)
	if !strings.HasPrefix(opaqueID, "token:") {
		t.Fatalf("opaque id = %q", opaqueID)
	}

	updRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"id":"`+opaqueID+`","session_token":"viv-new-sess-secret","status":"正常"}`)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", updRec.Code, updRec.Body.String())
	}
	if !strings.Contains(updRec.Body.String(), "viv-new-sess-secret") || strings.Contains(updRec.Body.String(), "viv-old-sess-secret") {
		t.Fatalf("admin update response should reflect updated session_token without stale secret: %s", updRec.Body.String())
	}
	rawDisk, err := os.ReadFile(filepath.Join(dataDir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawDisk), "viv-new-sess-secret") || strings.Contains(string(rawDisk), "viv-old-sess-secret") {
		t.Fatalf("expected in-place session_token replacement without leaving stale duplicate: %s", rawDisk)
	}
}

// TestAdminAccountsFourCredentialsAccessControlAndGenericRedaction 验证任务 7 完整契约：
//  1. 已登录管理员可查看/复制全部四类上游账号凭据原文（access_token / refresh_token / cookie / session_token）与稳定不透明 id；
//  2. POST /api/accounts/update 支持完整更新全部四类凭据并落盘；
//  3. 未登录匿名访问者与外部应用 API Key 访问 /api/accounts 全部被 401/403 拒绝且 0 凭据泄露；
//  4. 通用投影 storage.ProjectRecords 依然严格将四类凭据全部脱敏为 [REDACTED]。
func TestAdminAccountsFourCredentialsAccessControlAndGenericRedaction(t *testing.T) {
	initial := []map[string]any{
		{
			"access_token":  "at-raw-001",
			"refresh_token": "rt-raw-002",
			"cookie":        "sid=cookie-raw-003",
			"session_token": "st-raw-004",
			"proxy":         "http://admin:proxy-secret-005@127.0.0.1:8080",
			"source_type":   "web",
			"status":        "正常",
		},
	}
	handler, _, dataDir := accountsWriteServer(t, `{"auth-key":"test-auth"}`, initial)

	// 1. 已登录管理员可查看四类凭据原文与稳定 id，代理密码仍脱敏。
	adminReq := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/accounts", nil)
	adminRec := httptest.NewRecorder()
	handler.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/accounts status = %d body=%s", adminRec.Code, adminRec.Body.String())
	}
	payload := decodeAuthResult(t, adminRec)
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items len = %d, want 1", len(items))
	}
	item := items[0].(map[string]any)
	stableID, _ := item["id"].(string)
	if !strings.HasPrefix(stableID, "token:") {
		t.Fatalf("expected stable opaque id, got %#v", item["id"])
	}
	if item["access_token"] != "at-raw-001" ||
		item["refresh_token"] != "rt-raw-002" ||
		item["cookie"] != "sid=cookie-raw-003" ||
		item["session_token"] != "st-raw-004" {
		t.Fatalf("admin list missing four-class raw credentials: %#v", item)
	}
	if strings.Contains(adminRec.Body.String(), "proxy-secret-005") {
		t.Fatalf("proxy password must stay redacted: %s", adminRec.Body.String())
	}

	// 2. 通过稳定 id 完整更新四类凭据（access_token / refresh_token / cookie / session_token）。
	updRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"id":"`+stableID+`","access_token":"at-upd-101","refresh_token":"rt-upd-102","cookie":"sid=cookie-upd-103","session_token":"st-upd-104"}`)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update all four credentials status = %d body=%s", updRec.Code, updRec.Body.String())
	}
	updItem := decodeAuthResult(t, updRec)["item"].(map[string]any)
	if updItem["id"] != stableID ||
		updItem["access_token"] != "at-upd-101" ||
		updItem["refresh_token"] != "rt-upd-102" ||
		updItem["cookie"] != "sid=cookie-upd-103" ||
		updItem["session_token"] != "st-upd-104" {
		t.Fatalf("updated item mismatch: %#v", updItem)
	}
	diskRaw, err := os.ReadFile(filepath.Join(dataDir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"at-upd-101", "rt-upd-102", "sid=cookie-upd-103", "st-upd-104"} {
		if !strings.Contains(string(diskRaw), want) {
			t.Fatalf("accounts.json missing updated credential %q: %s", want, diskRaw)
		}
	}

	// 3. 匿名访问与外部 API Key 访问 /api/accounts 全部被 401/403 拒绝且 0 凭据泄露。
	anonReq := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	anonRec := httptest.NewRecorder()
	handler.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized && anonRec.Code != http.StatusForbidden {
		t.Fatalf("anonymous GET /api/accounts = %d, want 401/403", anonRec.Code)
	}
	for _, secret := range []string{"at-upd-101", "rt-upd-102", "cookie-upd-103", "st-upd-104"} {
		if strings.Contains(anonRec.Body.String(), secret) {
			t.Fatalf("anonymous response leaked %q: %s", secret, anonRec.Body.String())
		}
	}

	apiKeyReq := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	apiKeyReq.Header.Set("Authorization", "Bearer sk-external-app-key")
	apiKeyRec := httptest.NewRecorder()
	handler.ServeHTTP(apiKeyRec, apiKeyReq)
	if apiKeyRec.Code != http.StatusUnauthorized && apiKeyRec.Code != http.StatusForbidden {
		t.Fatalf("external API key GET /api/accounts = %d, want 401/403", apiKeyRec.Code)
	}
	for _, secret := range []string{"at-upd-101", "rt-upd-102", "cookie-upd-103", "st-upd-104"} {
		if strings.Contains(apiKeyRec.Body.String(), secret) {
			t.Fatalf("API key response leaked %q: %s", secret, apiKeyRec.Body.String())
		}
	}

	// 4. 通用存储投影 storage.ProjectRecords 依然严格将四类凭据脱敏为 [REDACTED]。
	generic := storage.ProjectRecords(initial)
	for _, key := range []string{"access_token", "refresh_token", "cookie", "session_token"} {
		if generic[0][key] != "[REDACTED]" {
			t.Fatalf("storage.ProjectRecords must strictly redact %s, got %#v", key, generic[0][key])
		}
	}
}

// TestAccountsClearCooldownResetsLimitedStatusReturnsItemAndPropagatesWriteError 验证 Major 3：
//  1. POST /api/accounts/{id}/clear-cooldown 清除内存冷却/验证暂停、持久化将历史“限流”恢复为“正常”，
//     并在 200 响应体中返回最新管理员投影 item（不含明文代理密码、运行态冷却字段均已清除）；
//  2. 当持久化写盘失败时，绝不吞错返回伪 200。
func TestAccountsClearCooldownResetsLimitedStatusReturnsItemAndPropagatesWriteError(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}
	initial := []map[string]any{
		{
			"access_token": "tok-limited-clear-1",
			"source_type":  "web",
			"status":       accounts.StatusLimited,
			"quota":        5,
			"proxy":        "http://proxyuser:SuperSecretProxyPwd99@127.0.0.1:8080",
		},
		{
			"access_token": "tok-limited-clear-fail",
			"source_type":  "web",
			"status":       accounts.StatusLimited,
			"quota":        5,
		},
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), initial); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool := accounts.NewPoolFromRaw(reader.LoadAccounts(), accounts.PoolConfig{Concurrency: 2})
	domain := accounts.NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool)
	domain.SetChannelRegistry(channels.Default())
	accountsRepo := accounts.NewAccountsRepository(domain)
	cooldown := policy.NewCooldownTracker(policy.CooldownConfig{})

	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      reader,
		Channels:     channels.Default(),
		AccountsRepo: accountsRepo,
		Accounts:     pool,
		Cooldown:     cooldown,
	})

	snap1, ok := pool.GetAccount("tok-limited-clear-1")
	if !ok {
		t.Fatal("missing tok-limited-clear-1 in pool")
	}
	id1 := snap1.Identity()
	pool.RecordImageCooldown(id1, 15*time.Minute, "img 429")
	pool.RecordUploadCooldown(id1, 15*time.Minute, "up 429")
	pool.RecordVerificationRequired(id1, "challenge")
	cooldown.Record(policy.UpstreamFeedback{
		Kind:       policy.FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  id1,
		Scope:      "image",
		RetryAfter: 15 * time.Minute,
		Reason:     "img 429",
	})

	// 1. 正常解除冷却：历史“限流”持久化恢复为“正常”，响应返回 item 且不含代理密码、无残留冷却标记
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/"+id1+"/clear-cooldown", "test-auth", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear-cooldown status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SuperSecretProxyPwd99") {
		t.Fatalf("clear-cooldown response leaked proxy password: %s", rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["cleared"] != true {
		t.Fatalf("expected cleared=true, got %#v", payload)
	}
	item, ok := payload["item"].(map[string]any)
	if !ok || item == nil {
		t.Fatalf("expected item projection in clear-cooldown response: %#v", payload)
	}
	if item["id"] != id1 || item["status"] != accounts.StatusNormal {
		t.Fatalf("item id/status mismatch: %#v", item)
	}
	for _, clearedKey := range []string{"image_cooldown_until", "upload_cooldown_until", "verification_required", "verification_reason"} {
		if _, exists := item[clearedKey]; exists {
			t.Fatalf("item must not retain %q after clear-cooldown: %#v", clearedKey, item)
		}
	}
	// 核验磁盘 accounts.json 已持久化恢复为正常
	diskItems := reader.LoadAccounts()
	foundOnDisk := false
	for _, raw := range diskItems {
		if raw["access_token"] == "tok-limited-clear-1" {
			foundOnDisk = true
			if raw["status"] != accounts.StatusNormal {
				t.Fatalf("disk status = %#v, want %q", raw["status"], accounts.StatusNormal)
			}
		}
	}
	if !foundOnDisk {
		t.Fatal("tok-limited-clear-1 missing on disk")
	}

	// 2. 模拟写盘失败（将 accounts.json 替换为同名目录阻断原子写与重读），绝不能吞错返回伪 200
	snap2, ok := pool.GetAccount("tok-limited-clear-fail")
	if !ok {
		t.Fatal("missing tok-limited-clear-fail in pool")
	}
	id2 := snap2.Identity()
	pool.RecordImageCooldown(id2, 10*time.Minute, "img 429 fail test")
	if err := os.Remove(accountsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(accountsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	failRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/"+id2+"/clear-cooldown", "test-auth", `{}`)
	if failRec.Code == http.StatusOK {
		t.Fatalf("clear-cooldown must not swallow persistence error and return 200: %s", failRec.Body.String())
	}
	// 写盘失败时内存池状态与冷却应未被错误清零
	afterFailSnap, _ := pool.GetAccount(id2)
	if !accounts.IsLimitedStatus(afterFailSnap.Status) || !afterFailSnap.InImageCooldown(time.Now().UTC()) {
		t.Fatalf("failed clear-cooldown must not mutate in-memory status/cooldown: %+v", afterFailSnap)
	}
}

// TestAdminAccountsCPASessionJSONAccountIDConsistentAndClearCooldown200 验证 Blocker B1：
// 导入带非凭据 account_id（无顶层 id）的 ChatGPT Session/CPA JSON 账号 ->
// GET /api/accounts 返回的 id 与号池 Identity() 一致 ->
// 拿该 id 调用 POST /api/accounts/{id}/clear-cooldown 返回 200（不再 404），同时兼容派生 token:<10hex> 兜底命中。
func TestAdminAccountsCPASessionJSONAccountIDConsistentAndClearCooldown200(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{Concurrency: 2})
	domain := accounts.NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool)
	domain.SetChannelRegistry(channels.Default())
	accountsRepo := accounts.NewAccountsRepository(domain)
	cooldown := policy.NewCooldownTracker(policy.CooldownConfig{})

	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      reader,
		Channels:     channels.Default(),
		AccountsRepo: accountsRepo,
		Accounts:     pool,
		Cooldown:     cooldown,
	})

	// 1. 模拟 CPA / Session JSON 导入：无顶层 id，仅带 account_id 与 access_token
	createRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth",
		`{"accounts":[{"account_id":"acct-cpa-json-9981","access_token":"tok-cpa-json-secret","source_type":"web","status":"正常","quota":5}],"refresh":false,"return_items":true}`)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create CPA account status = %d body=%s", createRec.Code, createRec.Body.String())
	}

	// 2. GET /api/accounts 返回的 id 必须与号池 Identity() 一致
	listRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	listItems, _ := decodeAuthResult(t, listRec)["items"].([]any)
	if len(listItems) != 1 {
		t.Fatalf("expected 1 account, got %#v", listItems)
	}
	listedID, _ := listItems[0].(map[string]any)["id"].(string)
	poolSnap, ok := pool.GetAccount("tok-cpa-json-secret")
	if !ok {
		t.Fatal("account missing in pool")
	}
	if listedID != "acct-cpa-json-9981" || listedID != poolSnap.Identity() {
		t.Fatalf("listed id=%q must equal pool identity=%q", listedID, poolSnap.Identity())
	}

	// 3. 给该账号挂上生图冷却后，拿 GET /api/accounts 返回的 id 调 clear-cooldown 必须 200（不再 404）
	pool.RecordImageCooldown(listedID, 20*time.Minute, "cpa img 429")
	clearRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/"+listedID+"/clear-cooldown", "test-auth", `{}`)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts/%s/clear-cooldown status = %d body=%s", listedID, clearRec.Code, clearRec.Body.String())
	}
	clearPayload := decodeAuthResult(t, clearRec)
	if clearPayload["cleared"] != true || clearPayload["account_id"] != listedID {
		t.Fatalf("clear-cooldown payload mismatch: %#v", clearPayload)
	}
	item, _ := clearPayload["item"].(map[string]any)
	if item == nil || item["id"] != listedID {
		t.Fatalf("clear-cooldown item id mismatch: %#v", item)
	}
}

// TestAdminAccountsRuntimeSyncAndClearCooldownEdgeCases 验证 Major #2、Major #4 与 Minor #3：
//  1. 号池运行期发生 401 异常 / 额度归零后，GET /api/accounts 与 POST /api/accounts/update 写响应均同步号池实时 status/quota/image_quota_unknown；
//  2. 对完全健康的无冷却账号调用 clear-cooldown 返回 200 且 cleared=false；
//  3. 对 verification_required 账号在坏盘写失败时调用 clear-cooldown 明确报错不返 200，且不误清内存验证暂停；
//  4. 新鲜已知零余额账号经 clear-cooldown 解除后立即可被 RejectKnownZero 选中。
func TestAdminAccountsRuntimeSyncAndClearCooldownEdgeCases(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	initial := []map[string]any{
		{
			"id":                     "acc-runtime-1",
			"access_token":           "tok-runtime-1",
			"source_type":            "web",
			"status":                 accounts.StatusNormal,
			"quota":                  10,
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-healthy-2",
			"access_token":           "tok-healthy-2",
			"source_type":            "web",
			"status":                 accounts.StatusNormal,
			"quota":                  8,
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), initial); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool := accounts.NewPoolFromRaw(reader.LoadAccounts(), accounts.PoolConfig{Concurrency: 2})
	domain := accounts.NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool)
	domain.SetChannelRegistry(channels.Default())
	accountsRepo := accounts.NewAccountsRepository(domain)
	cooldown := policy.NewCooldownTracker(policy.CooldownConfig{})

	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      reader,
		Channels:     channels.Default(),
		AccountsRepo: accountsRepo,
		Accounts:     pool,
		Cooldown:     cooldown,
	})

	// 1. 仅在号池内存中模拟运行期额度耗尽（Quota=0, StatusLimited, ImageQuotaUnknown=false）
	zero := 0
	pool.RecordQuotaObservation("acc-runtime-1", &zero, false)

	// GET /api/accounts 必须真实反映号池实时 status=限流, quota=0, image_quota_unknown=false
	listRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	listItems, _ := decodeAuthResult(t, listRec)["items"].([]any)
	checkedRuntime := false
	for _, raw := range listItems {
		m := raw.(map[string]any)
		if m["id"] == "acc-runtime-1" {
			checkedRuntime = true
			if m["status"] != accounts.StatusLimited || m["quota"] != float64(0) || m["image_quota_unknown"] != false {
				t.Fatalf("GET /api/accounts did not overlay pool runtime state: %#v", m)
			}
		}
	}
	if !checkedRuntime {
		t.Fatal("acc-runtime-1 not found in GET /api/accounts")
	}

	// Update 另一账号 acc-healthy-2，响应中的 items 同样叠加了 acc-runtime-1 的号池运行态
	updRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"id":"acc-healthy-2","quota":9}`)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update acc-healthy-2 status = %d body=%s", updRec.Code, updRec.Body.String())
	}
	updItems, _ := decodeAuthResult(t, updRec)["items"].([]any)
	for _, raw := range updItems {
		m := raw.(map[string]any)
		if m["id"] == "acc-runtime-1" && (m["status"] != accounts.StatusLimited || m["quota"] != float64(0)) {
			t.Fatalf("Update response items did not enrich pool runtime state: %#v", m)
		}
	}

	// 2. 对健康无冷却账号 acc-healthy-2 调 clear-cooldown 必须返回 200 且 cleared=false
	healthyRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/acc-healthy-2/clear-cooldown", "test-auth", `{}`)
	if healthyRec.Code != http.StatusOK {
		t.Fatalf("healthy clear-cooldown status = %d body=%s", healthyRec.Code, healthyRec.Body.String())
	}
	if decodeAuthResult(t, healthyRec)["cleared"] != false {
		t.Fatalf("healthy account clear-cooldown must return cleared=false, got %s", healthyRec.Body.String())
	}

	// 3. 对新鲜已知零余额账号 acc-runtime-1 调 clear-cooldown，返回 cleared=true，且 RejectKnownZero 选号立刻恢复可选
	clearZeroRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/acc-runtime-1/clear-cooldown", "test-auth", `{}`)
	if clearZeroRec.Code != http.StatusOK || decodeAuthResult(t, clearZeroRec)["cleared"] != true {
		t.Fatalf("clear known-zero status=%d body=%s", clearZeroRec.Code, clearZeroRec.Body.String())
	}
	sel, err := pool.Select(context.Background(), accounts.SelectOptions{
		Filter:          accounts.Filter{ChannelID: "chatgpt", ExcludeIDs: []string{"acc-healthy-2"}},
		RejectKnownZero: true,
	})
	if err != nil || sel.AccountID != "acc-runtime-1" {
		t.Fatalf("acc-runtime-1 must be selectable immediately after clear-cooldown, got res=%+v err=%v", sel, err)
	}
	pool.Release(sel)

	// 4. 对 verification_required 账号在写盘不可用时调用 clear-cooldown 明确报错绝不返 200
	pool.RecordVerificationRequired("acc-healthy-2", "turnstile challenge")
	if err := os.Remove(accountsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(accountsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	verFailRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/acc-healthy-2/clear-cooldown", "test-auth", `{}`)
	if verFailRec.Code == http.StatusOK {
		t.Fatalf("clear-cooldown on verification_required with unreadable/unwritable disk must not return 200: %s", verFailRec.Body.String())
	}
	afterVerFail, _ := pool.GetAccount("acc-healthy-2")
	if !afterVerFail.VerificationRequired {
		t.Fatalf("failed clear-cooldown must preserve VerificationRequired in pool: %+v", afterVerFail)
	}
}
