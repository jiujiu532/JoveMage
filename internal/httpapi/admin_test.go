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
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// persistOwnerAfterSwitch 在 Switch 后显式持久化 owner（owner/data 原子切换：
// Switch 只推进内存 active+go，必须先 Save，CanWrite/HTTP 写入口才允许数据写入）。
// 测试模拟运维在 activate 后的 Save 步骤；已有 dir 的管理器复用其目录。
func persistOwnerAfterSwitch(t *testing.T, mgr *control.Manager, domain string) {
	t.Helper()
	if mgr.Dir() == "" {
		mgr.SetDir(t.TempDir())
	}
	if err := mgr.Save(domain); err != nil {
		t.Fatal(err)
	}
}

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
	return []string{"/api/settings", "/api/model-catalog", "/api/storage/info", "/api/accounts", "/api/accounts/ids", "/api/account-groups", "/api/auth/users"}
}

func userKeyStore() []map[string]any {
	return []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true, "allowed_channels": []any{"chatgpt"}},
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
		t.Run(path+"_user_forbidden", func(t *testing.T) {
			store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := NewWithOptions(Options{Config: store, Storage: storage.Memory{AuthKeys: userKeyStore()}})
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer sk-user-live")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("user key should be forbidden, status=%d body=%s", rec.Code, rec.Body.String())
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
		t.Run(path+"_admin_ok", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer test-auth")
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
			req := httptest.NewRequest(http.MethodHead, path, nil)
			req.Header.Set("Authorization", "Bearer test-auth")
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
			// /api/settings 已支持 POST（C1 Settings 写），/api/auth/users 已支持
			// POST（C3a Auth Users create），/api/account-groups 已支持 POST（C3b
			// Account Groups upsert），/api/accounts 已支持 POST（C3c create）；
			// 其余只读路由应 405。
			if path == "/api/settings" || path == "/api/auth/users" || path == "/api/account-groups" || path == "/api/accounts" {
				t.Skip("POST is supported")
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer test-auth")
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
		"auth-key":     "test-auth",
		"secret_field": "do-not-leak",
		"turnstile":    map[string]any{"solver_urls": []string{"http://127.0.0.1:5072"}},
	}, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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
	turnstile, _ := configPayload["turnstile"].(map[string]any)
	if turnstile == nil {
		t.Fatalf("turnstile missing: %#v", configPayload)
	}
	if _, ok := turnstile["solver_urls"]; !ok {
		t.Fatalf("turnstile solver_urls missing: %#v", turnstile)
	}
}

func TestAdminModelCatalog(t *testing.T) {
	handler := adminHandler(t, map[string]any{
		"auth-key": "test-auth",
		"model_catalog": map[string]any{
			"chat_models": []any{"gpt-5-custom", "auto"},
		},
		"image_generation": map[string]any{
			"model_options": []any{"gpt-image-2"},
		},
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": true, "video_enabled": false},
		},
	}, []map[string]any{
		{"source_type": "web", "status": "正常"},
		{"source_type": "firefly", "status": "正常"},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/model-catalog", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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
	chat := stringSlice(payload["chat_models"])
	image := stringSlice(payload["image_models"])
	if len(chat) != 2 || chat[0] != "gpt-5-custom" || chat[1] != "auto" {
		t.Fatalf("chat_models = %#v", chat)
	}
	if len(image) == 0 || image[0] != "gpt-image-2" {
		t.Fatalf("image_models = %#v", image)
	}
	source, _ := payload["source"].(map[string]any)
	if source["chat"] != "config" || source["image"] != "config" || source["video"] != "empty" {
		t.Fatalf("source = %#v", source)
	}
	caps, _ := payload["capabilities"].(map[string]any)
	if _, ok := caps["image_upscale"]; !ok {
		t.Fatalf("capabilities.image_upscale missing: %#v", caps)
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
	req := httptest.NewRequest(http.MethodGet, "/api/storage/info", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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
		{"access_token": "sk-secret-b", "source_type": "firefly", "status": "正常", "email": "b@example.com", "cookie": "cf_clearance=xyz", "group_id": "g1"},
		{"access_token": "sk-secret-c", "source_type": "web", "status": "限流", "email": "c@example.com", "group_id": "g2", "credits": map[string]any{"available": 5}},
		{"access_token": "sk-secret-d", "source_type": "web", "status": "异常", "email": "d@example.com"},
	})

	getAccounts := func(query string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/accounts"+query, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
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

	// 默认全部 + admin projection：只恢复顶层 access_token，其余 credential 递归脱敏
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
	if firefly["cookie"] != "[REDACTED]" {
		t.Fatalf("cookie leaked: %#v", firefly)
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

	// 渠道筛选：chatgpt 主体桶排除旁路 firefly
	if got := getAccounts("?source_type=chatgpt"); got["total"] != float64(3) {
		t.Fatalf("source_type=chatgpt total = %#v", got)
	}
	if got := getAccounts("?source_type=firefly"); got["total"] != float64(1) {
		t.Fatalf("source_type=firefly total = %#v", got)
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

	req := httptest.NewRequest(http.MethodGet, "/api/account-groups", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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
		{"access_token": "sk-secret-b", "source_type": "firefly", "status": "正常", "group_id": "g1"},
		{"access_token": "sk-secret-c", "source_type": "web", "status": "限流", "group_id": "g2"},
		{"access_token": "sk-demo", "source_type": "web", "status": "正常", "is_demo": true},
		{"source_type": "web", "status": "正常", "email": "no-token@example.com"},
		{"access_token": "   ", "source_type": "web", "status": "正常"},
	})

	getTokens := func(query string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/accounts/ids"+query, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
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

	// 渠道筛选：chatgpt 主体桶排除旁路 firefly
	if got := getTokens("?source_type=chatgpt"); got["total"] != float64(2) {
		t.Fatalf("source_type=chatgpt total = %#v", got)
	}
	if got := getTokens("?source_type=firefly"); got["total"] != float64(1) {
		t.Fatalf("source_type=firefly total = %#v", got)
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
	req := httptest.NewRequest(http.MethodGet, "/api/accounts/ids", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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

func TestAdminAuthUsers(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, nil)
	// 通过 storage 直接注入 auth_keys
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler = NewWithOptions(Options{
		Config: store,
		Storage: storage.Memory{AuthKeys: []map[string]any{
			{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true, "created_at": "2026-01-01T00:00:00+00:00", "last_used_at": "2026-02-01T00:00:00+00:00", "allowed_channels": []any{"chatgpt"}},
			{"id": "user-2", "role": "user", "key_hash": auth.HashKey("sk-user-2"), "enabled": false, "allowed_channels": []any{"ChatGPT", "chatgpt", "unknown-channel"}},
			{"id": "user-3", "role": "user", "key_hash": auth.HashKey("sk-user-3")}, // 缺省 enabled → true，缺省 id/name → 派生
			{"id": "admin-1", "name": "Admin", "role": "admin", "key_hash": auth.HashKey("sk-admin")},
			{"id": "no-hash", "name": "Broken", "role": "user", "enabled": true}, // 无 key_hash → 跳过
			{"id": "other-role", "name": "Other", "role": "editor", "key_hash": "abc"},
			{"id": "user-raw", "name": "Raw", "role": "user", "key_hash": "leaked-hash-value", "key": "sk-raw-plaintext"},
		}},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/auth/users", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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

	user1 := byID["user-1"]
	if user1 == nil {
		t.Fatalf("user-1 missing: %#v", byID)
	}
	if user1["name"] != "Studio" || user1["role"] != "user" || user1["enabled"] != true {
		t.Fatalf("user-1 = %#v", user1)
	}
	if user1["created_at"] != "2026-01-01T00:00:00+00:00" || user1["last_used_at"] != "2026-02-01T00:00:00+00:00" {
		t.Fatalf("user-1 timestamps = %#v", user1)
	}
	channels := stringSlice(user1["allowed_channels"])
	if len(channels) != 1 || channels[0] != "chatgpt" {
		t.Fatalf("user-1 allowed_channels = %#v", user1["allowed_channels"])
	}

	// user-2：大小写去重 + 非法渠道过滤 + enabled=false
	user2 := byID["user-2"]
	if user2["enabled"] != false {
		t.Fatalf("user-2 enabled = %#v", user2)
	}
	if channels := stringSlice(user2["allowed_channels"]); len(channels) != 1 || channels[0] != "chatgpt" {
		t.Fatalf("user-2 allowed_channels = %#v", user2["allowed_channels"])
	}

	// user-3：缺省 name/enabled/id 派生；缺省 last_used_at → null
	user3 := byID["user-3"]
	if user3["name"] != "普通用户" || user3["enabled"] != true || user3["id"] == "" {
		t.Fatalf("user-3 = %#v", user3)
	}
	if user3["last_used_at"] != nil {
		t.Fatalf("user-3 last_used_at must be null, got %#v", user3["last_used_at"])
	}

	// admin / 无 key_hash / 非法 role 必须被排除
	for _, excluded := range []string{"admin-1", "no-hash", "other-role"} {
		if _, ok := byID[excluded]; ok {
			t.Fatalf("%s must be excluded: %#v", excluded, byID)
		}
	}

	// 绝不返回 key_hash 或明文 key
	for id, row := range byID {
		if _, has := row["key_hash"]; has {
			t.Fatalf("key_hash leaked in %s: %#v", id, row)
		}
		if _, has := row["key"]; has {
			t.Fatalf("plaintext key leaked in %s: %#v", id, row)
		}
		if strings.Contains(rec.Body.String(), "leaked-hash-value") || strings.Contains(rec.Body.String(), "sk-raw-plaintext") {
			t.Fatalf("credential material leaked in body: %s", rec.Body.String())
		}
	}
}

func TestAdminAuthUsersEmptyItemsIsArray(t *testing.T) {
	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, nil)
	// adminHandler 不注入 auth_keys，应返回空数组而非 null
	req := httptest.NewRequest(http.MethodGet, "/api/auth/users", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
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
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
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
