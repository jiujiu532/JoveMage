package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func adminHandler(t *testing.T, raw map[string]any, accounts []map[string]any) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{Accounts: accounts},
	})
}

func adminRoutes() []string {
	return []string{"/api/settings", "/api/model-catalog", "/api/storage/info", "/api/accounts", "/api/accounts/ids", "/api/account-groups", "/api/keys"}
}

func userKeyStore() []map[string]any {
	return []map[string]any{
		{"id": "user-1", "name": "Studio", "key_hash": auth.HashKey("sk-user-live"), "enabled": true, "allowed_channels": []any{"chatgpt"}},
	}
}

func TestAdminRoutesRequireAdminBearer(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, nil)

	for _, path := range adminRoutes() {
		t.Run(path+"_no_auth", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 envelope missing detail: %#v", payload)
			}
		})
	}

	for _, path := range adminRoutes() {
		t.Run(path+"_x_api_key_bypass", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("x-api-key", "test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("x-api-key must not authenticate admin route, status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}

	for _, path := range adminRoutes() {
		t.Run(path+"_admin_bearer_rejected", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("plain admin bearer must not authenticate admin route, status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}

	for _, path := range adminRoutes() {
		t.Run(path+"_api_key_unauthorized", func(t *testing.T) {
			store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := NewWithOptions(Options{Config: store, Storage: storage.Memory{AuthKeys: userKeyStore()}})
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer sk-user-live")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("api key should be 401 unauthorized on admin routes, status=%d body=%s", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 envelope missing detail: %#v", payload)
			}
		})
	}

	for _, path := range adminRoutes() {
		t.Run(path+"_admin_session_ok", func(t *testing.T) {
			req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("admin status = %d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAdminRoutesHEADAndMethodNotAllowed(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, nil)
	for _, path := range adminRoutes() {
		t.Run(path+"_head", func(t *testing.T) {
			req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("HEAD status = %d body=%s", rec.Code, rec.Body.String())
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
			}
			if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("HEAD content-type = %q", rec.Header().Get("Content-Type"))
			}
		})
		t.Run(path+"_post_405", func(t *testing.T) {
			if path == "/api/settings" || path == "/api/keys" || path == "/api/account-groups" || path == "/api/accounts" {
				t.Skip("POST is supported")
			}
			req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodPost, path, strings.NewReader("{}"))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("POST status = %d body=%s", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 envelope missing detail: %#v", payload)
			}
		})
	}
}

func TestAdminSettingsReturnsPublicConfig(t *testing.T) {
	handler := adminHandler(t, map[string]any{
		"auth-key":             "test-auth",
		"secret_field":         "do-not-leak",
		"base_url":             "https://img.example.com",
		"image_retention_days": 15,
		"turnstile":            map[string]any{"solver_urls": []string{"http://127.0.0.1:5072"}},
	}, nil)

	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/settings", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	configPayload, _ := payload["config"].(map[string]any)
	if configPayload == nil {
		t.Fatalf("config missing: %#v", payload)
	}
	if _, ok := configPayload["auth-key"]; ok {
		t.Fatalf("auth-key must not be exposed: %#v", configPayload)
	}
	if _, ok := configPayload["turnstile"]; ok {
		t.Fatalf("legacy turnstile block must not be exposed: %#v", configPayload)
	}
	if strings.Contains(rec.Body.String(), "do-not-leak") {
		t.Fatalf("secret_field leaked: %s", rec.Body.String())
	}
	if configPayload["base_url"] != "https://img.example.com" {
		t.Fatalf("base_url = %#v", configPayload["base_url"])
	}
}

func TestAdminModelCatalog(t *testing.T) {
	handler := adminHandler(t, map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
		},
	}, []map[string]any{
		{"source_type": "web", "status": "正常"},
		{"source_type": "vivify", "status": "正常"},
	})

	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/model-catalog", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "model_catalog" {
		t.Fatalf("object = %#v", payload["object"])
	}
	if _, hasChat := payload["chat_models"]; hasChat {
		t.Fatalf("chat_models must be removed from ModelCatalog: %#v", payload)
	}
	if _, hasVideo := payload["video_models"]; hasVideo {
		t.Fatalf("video_models must be removed from ModelCatalog: %#v", payload)
	}
	image := stringSlice(payload["image_models"])
	if len(image) == 0 || image[0] != "gpt-image-2.6" {
		t.Fatalf("image_models = %#v", image)
	}
	source, _ := payload["source"].(map[string]any)
	if source["image"] != "runtime" {
		t.Fatalf("source = %#v", source)
	}
	lines, _ := payload["lines"].([]any)
	if len(lines) != 4 {
		t.Fatalf("expected 4 channel lines, got %#v", payload["lines"])
	}
	if payload["openai_models_endpoint"] != "/v1/models" {
		t.Fatalf("openai_models_endpoint = %#v", payload["openai_models_endpoint"])
	}
	all := stringSlice(payload["all_models"])
	seen := map[string]bool{}
	for _, m := range all {
		if seen[m] {
			t.Fatalf("all_models has duplicate %q", m)
		}
		seen[m] = true
	}
}

func TestAdminStorageInfo(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, nil)
	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/storage/info", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	backend, _ := payload["backend"].(map[string]any)
	health, _ := payload["health"].(map[string]any)
	if backend == nil || health == nil {
		t.Fatalf("storage info shape = %#v", payload)
	}
	if backend["type"] != "memory" {
		t.Fatalf("backend.type = %#v", backend["type"])
	}
	if health["ok"] != true {
		t.Fatalf("health.ok = %#v", health["ok"])
	}
}

func TestAdminAccountsProjectionAndFiltering(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, []map[string]any{
		{"access_token": "sk-secret-a", "source_type": "web", "status": "正常", "email": "a@example.com", "group_id": "g1", "quota": 10, "proxy": "http://user:pass@127.0.0.1:8080"},
		{"access_token": "sk-secret-b", "source_type": "vivify", "status": "正常", "email": "b@example.com", "cookie": "cf_clearance=xyz", "group_id": "g1"},
		{"access_token": "sk-secret-c", "source_type": "web", "status": "限流", "email": "c@example.com", "group_id": "g2", "credits": map[string]any{"available": 5}},
		{"access_token": "sk-secret-d", "source_type": "web", "status": "异常", "email": "d@example.com"},
	})

	getAccounts := func(query string) map[string]any {
		t.Helper()
		req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/accounts"+query, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("accounts status = %d %s", rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}

	// 默认全部 + admin projection：按单管理员自托管规范，允许已登录管理员查看顶层四类凭据
	// （access_token/refresh_token/cookie/session_token），同时继续屏蔽代理密码与其他敏感字段。
	all := getAccounts("")
	if all["total"] != float64(4) || all["all_total"] != float64(4) {
		t.Fatalf("total = %#v", all)
	}
	items := all["items"].([]any)
	first := items[0].(map[string]any)
	if first["access_token"] != "sk-secret-a" {
		t.Fatalf("admin projection must restore top-level access_token: %#v", first)
	}
	if first["proxy"] != "http://[REDACTED]@127.0.0.1:8080" {
		t.Fatalf("proxy with credentials leaked: %#v", first)
	}
	firefly := items[1].(map[string]any)
	if firefly["cookie"] != "cf_clearance=xyz" {
		t.Fatalf("admin projection must expose top-level cookie for admin management: %#v", firefly)
	}
	if firefly["email"] != "b@example.com" {
		t.Fatalf("non-secret field lost: %#v", firefly)
	}
	credits := items[2].(map[string]any)
	if credits["credits"] == nil {
		t.Fatalf("non-secret nested map lost: %#v", credits)
	}

	// 状态筛选
	if got := getAccounts("?status=normal"); got["total"] != float64(2) {
		t.Fatalf("status=normal total = %#v", got)
	}
	if got := getAccounts("?status=limited"); got["total"] != float64(1) {
		t.Fatalf("status=limited total = %#v", got)
	}
	if got := getAccounts("?status=all"); got["total"] != float64(4) {
		t.Fatalf("status=all total = %#v", got)
	}

	// 渠道筛选：chatgpt 主体桶排除旁路 vivify
	if got := getAccounts("?source_type=chatgpt"); got["total"] != float64(3) {
		t.Fatalf("source_type=chatgpt total = %#v", got)
	}
	if got := getAccounts("?source_type=vivify"); got["total"] != float64(1) {
		t.Fatalf("source_type=vivify total = %#v", got)
	}

	// 分组筛选
	if got := getAccounts("?group_id=g1"); got["total"] != float64(2) {
		t.Fatalf("group_id=g1 total = %#v", got)
	}
	if got := getAccounts("?group_id=__ungrouped__"); got["total"] != float64(1) {
		t.Fatalf("group_id=__ungrouped__ total = %#v", got)
	}

	// 关键字筛选（覆盖非敏感字段）
	if got := getAccounts("?keyword=b@example.com"); got["total"] != float64(1) {
		t.Fatalf("keyword email total = %#v", got)
	}

	// 分页
	paged := getAccounts("?page=2&page_size=2")
	if paged["page"] != float64(2) || paged["page_size"] != float64(2) || paged["total"] != float64(4) {
		t.Fatalf("paged = %#v", paged)
	}
	if len(paged["items"].([]any)) != 2 {
		t.Fatalf("paged items len = %#v", paged["items"])
	}
}

func TestAdminAccountGroups(t *testing.T) {
	handler := adminHandler(t, map[string]any{
		"auth-key": "test-auth",
		"account_groups": []any{
			map[string]any{"id": "g1", "name": "Group One", "proxy": "group:pg1", "enabled": true, "notes": "note"},
			map[string]any{"id": "g2", "name": "Group Two", "proxy_group_id": "pg2", "enabled": false},
			map[string]any{"name": "Global Group", "proxy": "global"},
		},
		"proxy_groups": []any{
			map[string]any{"id": "pg1", "name": "PG1"},
			map[string]any{"id": "pg2", "name": "PG2"},
		},
	}, []map[string]any{
		{"group_id": "g1"},
		{"group_id": "g1"},
		{"group_id": "g2"},
	})

	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/account-groups", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	groups, _ := payload["groups"].([]any)
	// Python _account_group_payload 会跳过没有 id 的分组（仅 name/proxy 的不算）。
	if len(groups) != 2 {
		t.Fatalf("groups len = %#v", groups)
	}
	byID := map[string]map[string]any{}
	for _, item := range groups {
		row := item.(map[string]any)
		byID[row["id"].(string)] = row
	}
	if byID["g1"]["account_count"] != float64(2) || byID["g1"]["proxy_group_id"] != "pg1" {
		t.Fatalf("g1 = %#v", byID["g1"])
	}
	if byID["g2"]["account_count"] != float64(1) || byID["g2"]["proxy"] != "group:pg2" || byID["g2"]["enabled"] != false {
		t.Fatalf("g2 = %#v", byID["g2"])
	}
	if _, ok := byID["global-group"]; ok {
		t.Fatalf("group without id must be skipped: %#v", byID["global-group"])
	}
	proxyGroups, _ := payload["proxy_groups"].([]any)
	if len(proxyGroups) != 2 {
		t.Fatalf("proxy_groups len = %#v", proxyGroups)
	}
}

func TestAdminAccountIDs(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, []map[string]any{
		{"access_token": "sk-secret-a", "source_type": "web", "status": "正常", "group_id": "g1", "email": "a@example.com"},
		{"access_token": "sk-secret-b", "source_type": "vivify", "status": "正常", "group_id": "g1"},
		{"access_token": "sk-secret-c", "source_type": "web", "status": "限流", "group_id": "g2"},
		{"access_token": "sk-demo", "source_type": "web", "status": "正常", "is_demo": true},
		{"source_type": "web", "status": "正常", "email": "no-token@example.com"},
		{"access_token": "   ", "source_type": "web", "status": "正常"},
	})

	getTokens := func(query string) map[string]any {
		t.Helper()
		req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/accounts/ids"+query, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}

	// 默认返回全部非 demo 的原始 token（本端点允许 admin 读取明文）
	all := getTokens("")
	if all["total"] != float64(3) {
		t.Fatalf("total = %#v", all)
	}
	tokens := stringSlice(all["tokens"])
	if len(tokens) != 3 || tokens[0] != "sk-secret-a" || tokens[1] != "sk-secret-b" || tokens[2] != "sk-secret-c" {
		t.Fatalf("tokens = %#v", tokens)
	}
	if _, has := all["items"]; has {
		t.Fatalf("accounts/ids must not include items: %#v", all)
	}

	// 状态筛选 + demo 排除
	if got := getTokens("?status=normal"); got["total"] != float64(2) {
		t.Fatalf("status=normal total = %#v", got)
	}
	if got := getTokens("?status=limited"); got["total"] != float64(1) {
		t.Fatalf("status=limited total = %#v", got)
	}

	// 渠道筛选：chatgpt 主体桶排除旁路 vivify
	if got := getTokens("?source_type=chatgpt"); got["total"] != float64(2) {
		t.Fatalf("source_type=chatgpt total = %#v", got)
	}
	if got := getTokens("?source_type=vivify"); got["total"] != float64(1) {
		t.Fatalf("source_type=vivify total = %#v", got)
	}

	// 分组 / 关键字筛选
	if got := getTokens("?group_id=g1"); got["total"] != float64(2) {
		t.Fatalf("group_id=g1 total = %#v", got)
	}
	if got := getTokens("?keyword=b@example.com"); got["total"] != float64(0) {
		t.Fatalf("keyword b total = %#v", got)
	}
	if got := getTokens("?keyword=a@example.com"); got["total"] != float64(1) {
		t.Fatalf("keyword a total = %#v", got)
	}

	// 空 token 过滤：demo + 缺 token + 空白 token 都不进入列表
	allTokens := stringSlice(all["tokens"])
	if hasToken(allTokens, "sk-demo") || hasToken(allTokens, "   ") {
		t.Fatalf("demo/blank tokens must be excluded: %#v", allTokens)
	}
}

func TestAdminAccountIDsEmptyTokensIsArray(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, []map[string]any{
		{"access_token": "sk-demo", "is_demo": true},
	})
	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/accounts/ids", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if tokens, ok := payload["tokens"].([]any); !ok || len(tokens) != 0 {
		t.Fatalf("tokens must be empty array, got %#v", payload["tokens"])
	}
	if payload["total"] != float64(0) {
		t.Fatalf("total = %#v", payload["total"])
	}
}

func TestAdminKeysListProjectionAndRemovedAuthUsers404(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config: store,
		Storage: storage.Memory{
			AuthKeys: []map[string]any{
				{"id": "key-1", "name": "Studio", "key_hash": auth.HashKey("sk-user-live"), "key_prefix": "sk-...live", "enabled": true, "created_at": "2026-01-01T00:00:00+00:00", "last_used_at": "2026-02-01T00:00:00+00:00", "allowed_channels": []any{"chatgpt"}},
				{"id": "key-2", "key_hash": auth.HashKey("sk-user-2"), "enabled": false, "allowed_channels": []any{"ChatGPT", "chatgpt", "unknown-channel", "firefly"}},
				{"id": "key-3", "key_hash": auth.HashKey("sk-user-3")},
				{"id": "admin-1", "name": "Admin", "role": "admin", "key_hash": auth.HashKey("sk-admin")},
				{"id": "no-hash", "name": "Broken", "enabled": true},
				{"id": "key-raw", "name": "Raw", "key_hash": "leaked-hash-value", "key": "sk-raw-plaintext"},
			},
			Usage: []map[string]any{
				{"id": "u1", "api_key_id": "key-1", "result": "success"},
				{"id": "u2", "extra": map[string]any{"api_key_id": "key-1"}, "result": "failed"},
			},
		},
	})

	// 旧 /api/auth/users 必须返回 JSON 404。
	removedReq := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/auth/users", nil)
	removedRec := httptest.NewRecorder()
	handler.ServeHTTP(removedRec, removedReq)
	if removedRec.Code != http.StatusNotFound {
		t.Fatalf("/api/auth/users expected 404, got %d body=%s", removedRec.Code, removedRec.Body.String())
	}

	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/keys", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("items len = %d, body=%s", len(items), rec.Body.String())
	}
	byID := map[string]map[string]any{}
	for _, item := range items {
		row := item.(map[string]any)
		byID[row["id"].(string)] = row
	}

	key1 := byID["key-1"]
	if key1 == nil || key1["name"] != "Studio" || key1["enabled"] != true || key1["key_prefix"] != "sk-...live" {
		t.Fatalf("key-1 = %#v", key1)
	}
	summary1, _ := key1["usage_summary"].(map[string]any)
	if summary1["total_calls"] != float64(2) || summary1["success_calls"] != float64(1) || summary1["failed_calls"] != float64(1) {
		t.Fatalf("key-1 usage_summary = %#v", summary1)
	}
	if channels := stringSlice(key1["allowed_channels"]); len(channels) != 1 || channels[0] != "chatgpt" {
		t.Fatalf("key-1 allowed_channels = %#v", key1["allowed_channels"])
	}

	key2 := byID["key-2"]
	if key2["enabled"] != false {
		t.Fatalf("key-2 enabled = %#v", key2)
	}
	if channels := stringSlice(key2["allowed_channels"]); len(channels) != 1 || channels[0] != "chatgpt" {
		t.Fatalf("key-2 allowed_channels = %#v", key2["allowed_channels"])
	}

	key3 := byID["key-3"]
	if key3["name"] != "应用密钥" || key3["enabled"] != true || key3["last_used_at"] != nil {
		t.Fatalf("key-3 = %#v", key3)
	}

	for _, excluded := range []string{"admin-1", "no-hash"} {
		if _, ok := byID[excluded]; ok {
			t.Fatalf("%s must be excluded: %#v", excluded, byID)
		}
	}

	for id, row := range byID {
		for _, forbidden := range []string{"key_hash", "key", "role"} {
			if _, has := row[forbidden]; has {
				t.Fatalf("%s leaked in %s: %#v", forbidden, id, row)
			}
		}
		if strings.Contains(rec.Body.String(), "leaked-hash-value") || strings.Contains(rec.Body.String(), "sk-raw-plaintext") {
			t.Fatalf("credential material leaked in body: %s", rec.Body.String())
		}
	}
}

func TestAdminKeysEmptyItemsIsArray(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, nil)
	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/keys", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if items, ok := payload["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("items must be empty array, got %#v", payload["items"])
	}
}

func hasToken(tokens []string, target string) bool {
	for _, token := range tokens {
		if token == target {
			return true
		}
	}
	return false
}

func TestAdminRoutesReadOnlyWithJSONReader(t *testing.T) {
	dir := t.TempDir()
	accountsRaw := `[{"access_token":"sk-secret-a","source_type":"web","status":"正常","email":"a@example.com"}]`
	authKeysRaw := `{"items":[{"id":"user-1","name":"Studio","role":"user","key_hash":"` + auth.HashKey("sk-user-live") + `","enabled":true}]}`
	if err := os.WriteFile(dir+"/accounts.json", []byte(accountsRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/auth_keys.json", []byte(authKeysRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeAccounts, _ := os.ReadFile(dir + "/accounts.json")
	beforeAuthKeys, _ := os.ReadFile(dir + "/auth_keys.json")

	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	handler := NewWithOptions(Options{
		Config:  store,
		Storage: storage.NewJSONReader(storage.JSONOptions{DataDir: dir}),
	})

	for _, path := range adminRoutes() {
		req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d %s", path, rec.Code, rec.Body.String())
		}
	}

	afterAccounts, _ := os.ReadFile(dir + "/accounts.json")
	afterAuthKeys, _ := os.ReadFile(dir + "/auth_keys.json")
	if string(afterAccounts) != string(beforeAccounts) {
		t.Fatalf("accounts.json was modified; before=%s after=%s", beforeAccounts, afterAccounts)
	}
	if string(afterAuthKeys) != string(beforeAuthKeys) {
		t.Fatalf("auth_keys.json was modified; before=%s after=%s", beforeAuthKeys, afterAuthKeys)
	}
}

// TestAdminKeysUsageSummaryCountsAggregateCostCount 验证 Major-4：
// GET /api/keys 复用 usage.SummarizeByAPIKey，能够准确累计仅带 cost.count 的归档聚合行，不漏计 N-1 次。
func TestAdminKeysUsageSummaryCountsAggregateCostCount(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config: store,
		Storage: storage.Memory{
			AuthKeys: []map[string]any{
				{
					"id":         "key-cost-agg",
					"name":       "AggKey",
					"key_hash":   auth.HashKey("sk-agg-test"),
					"key_prefix": "sk-...test",
					"enabled":    true,
				},
			},
			Usage: []map[string]any{
				// 仅在 cost.count 携带聚合次数（无 extra.count）的归档行
				{
					"id":     "agg-cost-only",
					"note":   "daily_aggregate",
					"result": "success",
					"cost":   map[string]any{"aggregated": true, "count": 5, "quota": 5},
					"extra":  map[string]any{"api_key_id": "key-cost-agg"},
				},
				// 同时在 extra.count 携带聚合次数的归档行
				{
					"id":     "agg-extra-count",
					"note":   "daily_aggregate",
					"result": "failed",
					"cost":   map[string]any{"aggregated": true},
					"extra":  map[string]any{"api_key_id": "key-cost-agg", "count": 3},
				},
				// 单条普通明细行
				{
					"id":     "detail-1",
					"result": "success",
					"extra":  map[string]any{"api_key_id": "key-cost-agg"},
				},
			},
		},
	})

	req := newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/keys", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 key item, got %d", len(items))
	}
	row := items[0].(map[string]any)
	summary, _ := row["usage_summary"].(map[string]any)
	if summary["total_calls"] != float64(9) || summary["success_calls"] != float64(6) || summary["failed_calls"] != float64(3) {
		t.Fatalf("usage_summary mismatch (must honor cost.count=5 + extra.count=3 + detail=1): %#v", summary)
	}
}

func stringSlice(value any) []string {
	raw, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		text, _ := item.(string)
		out = append(out, text)
	}
	return out
}
