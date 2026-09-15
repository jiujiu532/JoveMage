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

// 本文件覆盖 Phase C3b Account Groups 域 HTTP 写 handler
// （internal/httpapi/admin_accountgroups.go）：owner gate（active+go + flag）、
// malformed/空 body 400（gate 前）、generation/idempotency 409、404、items
// admin 投影（access_token 可见 / refresh/cookie [REDACTED]）、非 JSON 后端 503。

func accountGroupsNoopEnv(string) (string, bool) { return "", false }

// accountGroupsWriteServer 构造带 Account Groups 写仓库的 handler；accounts 非空时
// 先写入 accounts.json。configBody 必须包含 auth-key。
func accountGroupsWriteServer(t *testing.T, mgr *control.Manager, configBody string, accountsList []map[string]any) (http.Handler, *config.Store, string) {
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
	repo := accounts.NewAccountGroupRepository(store, writer, accountsPath, registry, pool)
	h := NewWithOptions(Options{
		Config:        store,
		Logger:        observability.NewLogger(nil),
		Calls:         observability.NewCallRecorder(),
		Storage:       reader,
		Channels:      channels.Default(),
		Control:       mgr,
		AccountGroups: repo,
		Proxy:         registry,
		Accounts:      pool,
	})
	return h, store, dir
}

// activeAccountsManager 返回已切换 active+go 且 flag 开启的 accounts owner 管理器。
func activeAccountsManager(t *testing.T) *control.Manager {
	t.Helper()
	mgr := control.NewManager([]string{control.DomainAccounts}, controlFlags{control.DomainAccounts: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainAccounts, "snap-c3b", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainAccounts)
	return mgr
}

func TestAccountGroupsGetList(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t),
		`{"auth-key":"test-auth","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}],"proxy_groups":[{"id":"east","name":"East","strategy":"request_random","enabled":true,"nodes":[]}]}`,
		[]map[string]any{{"access_token": "tok-a", "source_type": "web", "group_id": "sales"}})

	rec := authUsersRequest(t, handler, http.MethodGet, "/api/account-groups", "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	groups, _ := payload["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	group := groups[0].(map[string]any)
	if group["id"] != "sales" || group["account_count"] != float64(1) {
		t.Fatalf("group = %#v", group)
	}
	proxyGroups, _ := payload["proxy_groups"].([]any)
	if len(proxyGroups) != 1 {
		t.Fatalf("proxy_groups = %#v", proxyGroups)
	}
}

func TestAccountGroupsRequireAdmin(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "", `{"id":"g","name":"G"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d", rec.Code)
	}
}

func TestAccountGroupsUpsertSuccess(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth",
		`{"id":"sales","name":"Sales","proxy":"http://alice:s3cret@10.0.0.9:8080","enabled":true,"notes":"main"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	group, _ := payload["group"].(map[string]any)
	if group == nil || group["id"] != "sales" {
		t.Fatalf("group = %#v", payload["group"])
	}
	if _, ok := payload["groups"].([]any); !ok {
		t.Fatalf("groups missing: %#v", payload)
	}
	if payload["generation"] != float64(1) || payload["current_generation"] != float64(1) {
		t.Fatalf("generation meta = %#v", payload)
	}
	if payload["idempotent"] != false || payload["degraded"] != false {
		t.Fatalf("meta = %#v", payload)
	}
}

func TestAccountGroupsUpsertMalformedJSON400BeforeGate(t *testing.T) {
	// malformed JSON 即使控制面未装配也返回 400。
	handler, _, _ := accountGroupsWriteServer(t, control.NewManager(nil, controlFlags{}), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", `{bad json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsUpsertEmptyBody400(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsUpsertValidation400(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	// id/name 都为空 → 400 validation_error。
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", `{"name":""}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsControlNil503(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, nil, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", `{"id":"g","name":"G"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsOwnerInactive503(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainAccounts}, controlFlags{})
	handler, _, _ := accountGroupsWriteServer(t, mgr, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", `{"id":"g","name":"G"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsOwnerActiveFlagOff503(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainAccounts}, controlFlags{})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainAccounts, "snap-c3b", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainAccounts)
	handler, _, _ := accountGroupsWriteServer(t, mgr, `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", `{"id":"g","name":"G"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsBackendUnsupported503(t *testing.T) {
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
	rec := authUsersRequest(t, h, http.MethodPost, "/api/account-groups", "test-auth", `{"id":"g","name":"G"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "storage_backend_unsupported" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsGenerationConflict409(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth",
		`{"id":"g","name":"G","expected_generation":99}`)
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

func TestAccountGroupsIdempotentReplay(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	body := `{"id":"g","name":"G","idempotency_key":"ag-1"}`
	first := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", body)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	second := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", body)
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

func TestAccountGroupsIdempotencyConflict409(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	body := `{"id":"g","name":"G","idempotency_key":"ag-1"}`
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("first status = %d", rec.Code)
	}
	rec = authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth",
		`{"id":"other","name":"Other","idempotency_key":"ag-1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "idempotency_conflict" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsBindSuccess(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t),
		`{"auth-key":"test-auth","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`,
		[]map[string]any{{"access_token": "tok-a", "source_type": "web"}})

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
		`{"access_tokens":["tok-a","tok-missing"],"group_id":"sales"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["updated"] != float64(1) {
		t.Fatalf("updated = %#v", payload["updated"])
	}
	errors, _ := payload["errors"].([]any)
	if len(errors) != 1 || !strings.HasPrefix(errors[0].(string), "token:") || strings.Contains(errors[0].(string), "tok-mi") {
		t.Fatalf("errors = %#v", errors)
	}
	if payload["group_id"] != "sales" {
		t.Fatalf("group_id = %#v", payload["group_id"])
	}
	groups, _ := payload["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	item := items[0].(map[string]any)
	if item["access_token"] != "tok-a" {
		t.Fatalf("bind items must expose access_token for admin: %#v", item)
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("generation = %#v", payload["generation"])
	}
}

func TestAccountGroupsBindUnbindSentinel(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t),
		`{"auth-key":"test-auth","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`,
		[]map[string]any{{"access_token": "tok-a", "source_type": "web", "group_id": "sales"}})

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
		`{"access_tokens":["tok-a"],"group_id":"__ungrouped__"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["group_id"] != "" {
		t.Fatalf("group_id = %#v", payload["group_id"])
	}
	item := payload["items"].([]any)[0].(map[string]any)
	if item["group_id"] != "" {
		t.Fatalf("unbound group_id = %#v", item["group_id"])
	}
}

func TestAccountGroupsBindRequiresTokens400(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth", `{"group_id":"sales"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsBindGroupNotFound404(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
		`{"access_tokens":["tok-a"],"group_id":"ghost"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "not_found" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsDeleteSuccess(t *testing.T) {
	handler, _, dir := accountGroupsWriteServer(t, activeAccountsManager(t),
		`{"auth-key":"test-auth","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""},{"id":"other","name":"Other","proxy":"","enabled":true,"notes":""}]}`,
		[]map[string]any{{"access_token": "tok-a", "source_type": "web", "group_id": "sales"}})

	rec := authUsersRequest(t, handler, http.MethodDelete, "/api/account-groups/sales", "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["deleted"] != "sales" {
		t.Fatalf("deleted = %#v", payload["deleted"])
	}
	groups, _ := payload["groups"].([]any)
	if len(groups) != 1 || groups[0].(map[string]any)["id"] != "other" {
		t.Fatalf("groups = %#v", groups)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %#v", items)
	}
	item := items[0].(map[string]any)
	if item["group_id"] != "" {
		t.Fatalf("unbound group_id = %#v", item["group_id"])
	}
	// 落盘校验：config.json 删除、accounts.json 解绑。
	cfgRaw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if strings.Contains(string(cfgRaw), `"id": "sales"`) {
		t.Fatalf("config.json still has sales: %s", cfgRaw)
	}
	accountsRaw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(accountsRaw), `"group_id": "sales"`) {
		t.Fatalf("accounts.json still bound: %s", accountsRaw)
	}
}

func TestAccountGroupsDeleteNotFound404(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	rec := authUsersRequest(t, handler, http.MethodDelete, "/api/account-groups/ghost", "test-auth", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "not_found" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountGroupsItemsRedactCredentials(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t),
		`{"auth-key":"test-auth","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`,
		[]map[string]any{{
			"access_token":  "tok-a",
			"refresh_token": "refresh-secret",
			"cookie":        "session-cookie",
			"source_type":   "web",
		}})

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
		`{"access_tokens":["tok-a"],"group_id":"sales"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "tok-a") {
		t.Fatalf("access_token must be exposed: %s", body)
	}
	if strings.Contains(body, "refresh-secret") || strings.Contains(body, "session-cookie") {
		t.Fatalf("credential leaked in bind response: %s", body)
	}
	if !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("redacted placeholder missing: %s", body)
	}
}

func TestAccountGroupsHeadNoBody(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	req := httptest.NewRequest(http.MethodHead, "/api/account-groups", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body: %q", rec.Body.String())
	}
}

// TestAccountGroupsStrictTypeValidation400：C3b 写字段必须按类型严格校验，非法类型
// 一律 400 invalid_request（不做 cleanString/bodyBool 静默强转）。
func TestAccountGroupsStrictTypeValidation400(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"upsert id non-string", http.MethodPost, "/api/account-groups", `{"id":123,"name":"G"}`},
		{"upsert name non-string", http.MethodPost, "/api/account-groups", `{"name":123}`},
		{"upsert proxy non-string", http.MethodPost, "/api/account-groups", `{"id":"g","proxy":123}`},
		{"upsert proxy_group_id non-string", http.MethodPost, "/api/account-groups", `{"id":"g","proxy_group_id":123}`},
		{"upsert enabled non-bool string", http.MethodPost, "/api/account-groups", `{"id":"g","enabled":"true"}`},
		{"upsert enabled non-bool int", http.MethodPost, "/api/account-groups", `{"id":"g","enabled":1}`},
		{"upsert notes non-string", http.MethodPost, "/api/account-groups", `{"id":"g","notes":123}`},
		{"upsert create_only non-bool", http.MethodPost, "/api/account-groups", `{"id":"g","create_only":1}`},
		{"upsert idempotency_key non-string", http.MethodPost, "/api/account-groups", `{"id":"g","name":"G","idempotency_key":123}`},
		{"bind access_tokens non-array", http.MethodPost, "/api/accounts/group", `{"access_tokens":"tok-a","group_id":"sales"}`},
		{"bind access_tokens element non-string", http.MethodPost, "/api/accounts/group", `{"access_tokens":[123],"group_id":"sales"}`},
		{"bind group_id non-string", http.MethodPost, "/api/accounts/group", `{"access_tokens":["tok-a"],"group_id":123}`},
		{"delete idempotency_key non-string", http.MethodDelete, "/api/account-groups/g", `{"idempotency_key":123}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := authUsersRequest(t, handler, tc.method, tc.path, "test-auth", tc.body)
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

func TestAccountGroupsMethodNotAllowed(t *testing.T) {
	handler, _, _ := accountGroupsWriteServer(t, activeAccountsManager(t), `{"auth-key":"test-auth"}`, nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/account-groups"},
		{http.MethodPatch, "/api/account-groups"},
		{http.MethodGet, "/api/account-groups/any"},
		{http.MethodPost, "/api/account-groups/any"},
	} {
		rec := authUsersRequest(t, handler, tc.method, tc.path, "test-auth", `{}`)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status = %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
