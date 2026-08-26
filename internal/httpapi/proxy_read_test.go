package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func proxyReadHandler(t *testing.T, registry *proxy.GroupRegistry, keys []map[string]any) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{AuthKeys: keys},
		Proxy:   registry,
	})
}

// proxyReadHandlerRaw 用给定 raw config（可含 proxy_profiles / proxy_groups 等
// 键）构造 handler，供 C2 admin 编辑读取（raw URL 回显）合同测试。registry 为 nil
// 时组合根会从 raw config 自动装载注册表，保证 /api/proxy 聚合仍脱敏。
func proxyReadHandlerRaw(t *testing.T, raw map[string]any, registry *proxy.GroupRegistry, keys []map[string]any) http.Handler {
	t.Helper()
	cfg := map[string]any{"auth-key": "test-auth"}
	for key, value := range raw {
		cfg[key] = value
	}
	store, err := config.LoadFromMap(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{AuthKeys: keys},
		Proxy:   registry,
	})
}

func populatedProxyRegistry(t *testing.T) *proxy.GroupRegistry {
	t.Helper()
	reg := proxy.NewGroupRegistry()
	if _, err := reg.UpsertGroup(proxy.Group{
		ID: "east",
		Nodes: []proxy.Node{{
			ID:  "n1",
			URL: "http://alice:s3cret@10.0.0.8:8080",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UpsertNamedProfile(proxy.NamedProfile{
		ID:    "office",
		Proxy: "socks5://bob:hunter2@127.0.0.1:1080",
	}); err != nil {
		t.Fatal(err)
	}
	reg.SetAccountGroup(proxy.AccountGroup{ID: "sales", Proxy: "http://carol:pw@1.1.1.1:9"})
	reg.SetDefaultReference("http://dave:token@2.2.2.2:9")
	reg.SetRuntime(proxy.RuntimeSettings{
		Enabled:          true,
		EgressMode:       proxy.EgressModeSingleProxy,
		ProxyURL:         "http://eve:pass@runtime:7000",
		ResourceProxyURL: "http://frank:pass@resource:7001",
		Clearance: proxy.ClearanceSettings{
			Enabled:         true,
			Mode:            proxy.ClearanceModeFlareSolverr,
			CFCookies:       "cf_clearance=secret-cookie",
			CFClearance:     "clearance-token",
			UserAgent:       "Mozilla/5.0 secret-ua",
			FlareSolverrURL: "http://solver:8191",
		},
	})
	return reg
}

func TestAPIProxyRequiresAdminBearer(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)

	// 未认证 → 401 FastAPI detail envelope
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
	var fastapi map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
		t.Fatal(err)
	}
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 envelope = %#v", fastapi)
	}

	// x-api-key 不能替代 Bearer（只读管理接口仅接受 Bearer）
	req = httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate, status=%d %s", rec.Code, rec.Body.String())
	}

	// 普通 user 密钥 → 403 admin-only
	keys := []map[string]any{{
		"id":       "user-1",
		"name":     "Studio",
		"role":     "user",
		"key_hash": auth.HashKey("sk-user-live"),
		"enabled":  true,
	}}
	handler = proxyReadHandler(t, populatedProxyRegistry(t), keys)
	req = httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d %s", rec.Code, rec.Body.String())
	}

	// 管理员 Bearer → 200
	req = httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIProxyHEADHasNoBody(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)
	req := httptest.NewRequest(http.MethodHead, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("head status = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("head content-type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestAPIProxyMethodNotAllowed(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)
	req := httptest.NewRequest(http.MethodPost, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIProxyReturnsPublicProjectionAndRedactsSecrets(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)

	// 脱敏：不得出现任何明文密码/token/cookie/clearance/userinfo/solver url
	for _, secret := range []string{
		"s3cret", "hunter2", "carol:pw", "dave:token", "eve:pass", "frank:pass",
		"secret-cookie", "clearance-token", "secret-ua", "http://solver:8191",
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("proxy projection leaked %q: %s", secret, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("expected masked urls, got %s", text)
	}

	// 五个顶层投影字段齐全
	var snapshot map[string]any
	if err := json.Unmarshal(body, &snapshot); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"groups", "named_profiles", "account_groups", "default_ref", "runtime"} {
		if _, ok := snapshot[key]; !ok {
			t.Fatalf("missing projection key %q: %#v", key, snapshot)
		}
	}
	groups, _ := snapshot["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("groups = %#v", snapshot["groups"])
	}
	group := groups[0].(map[string]any)
	nodes, _ := group["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("nodes = %#v", group["nodes"])
	}
	node := nodes[0].(map[string]any)
	if node["has_url"] != true || node["masked_url"] == "" || strings.Contains(node["masked_url"].(string), "s3cret") {
		t.Fatalf("node projection = %#v", node)
	}

	profiles, _ := snapshot["named_profiles"].([]any)
	if len(profiles) != 1 {
		t.Fatalf("named_profiles = %#v", snapshot["named_profiles"])
	}
	profile := profiles[0].(map[string]any)
	if profile["has_proxy"] != true || strings.Contains(profile["masked_url"].(string), "hunter2") {
		t.Fatalf("profile projection = %#v", profile)
	}

	accountGroups, _ := snapshot["account_groups"].([]any)
	if len(accountGroups) != 1 {
		t.Fatalf("account_groups = %#v", snapshot["account_groups"])
	}
	accountGroup := accountGroups[0].(map[string]any)
	if accountGroup["has_proxy"] != true || strings.Contains(accountGroup["masked_proxy"].(string), "carol:pw") {
		t.Fatalf("account_group projection = %#v", accountGroup)
	}

	runtime, _ := snapshot["runtime"].(map[string]any)
	if runtime["enabled"] != true || runtime["egress_mode"] != "single_proxy" {
		t.Fatalf("runtime projection = %#v", runtime)
	}
	clearance, _ := runtime["clearance"].(map[string]any)
	if clearance["mode"] != "flaresolverr" || clearance["has_cf_cookies"] != true || clearance["has_cf_clearance"] != true || clearance["has_flaresolverr_url"] != true {
		t.Fatalf("clearance projection = %#v", clearance)
	}
	if runtime["masked_proxy_url"] == "" || strings.Contains(runtime["masked_proxy_url"].(string), "eve:pass") {
		t.Fatalf("runtime proxy mask = %#v", runtime["masked_proxy_url"])
	}
	if runtime["masked_resource_proxy_url"] == "" || strings.Contains(runtime["masked_resource_proxy_url"].(string), "frank:pass") {
		t.Fatalf("runtime resource proxy mask = %#v", runtime["masked_resource_proxy_url"])
	}
}

func TestAPIProxyEmptyRegistryUsesEmptyArrays(t *testing.T) {
	handler := proxyReadHandler(t, proxy.NewGroupRegistry(), nil)
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var snapshot map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"groups", "named_profiles", "account_groups"} {
		if raw, ok := snapshot[key].([]any); !ok || len(raw) != 0 {
			t.Fatalf("%s should be an empty array, got %#v", key, snapshot[key])
		}
	}
	if snapshot["default_ref"] != "" {
		t.Fatalf("default_ref = %#v", snapshot["default_ref"])
	}
}

func TestAPIProxyWithoutWiredRegistryStillServesEmpty(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{Config: store, Storage: storage.Memory{}})
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var snapshot map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if raw, ok := snapshot["groups"].([]any); !ok || len(raw) != 0 {
		t.Fatalf("groups should be empty, got %#v", snapshot["groups"])
	}
}

// proxySubEndpointPaths 是 /api/proxy 聚合端点派生的三个只读子端点。
var proxySubEndpointPaths = []string{"/api/proxy/profiles", "/api/proxy/groups", "/api/proxy/runtime"}

// proxyReadSecrets 是 populatedProxyRegistry 注入的敏感值，任何代理投影响应都不允许出现明文。
var proxyReadSecrets = []string{
	"s3cret", "hunter2", "carol:pw", "dave:token", "eve:pass", "frank:pass",
	"secret-cookie", "clearance-token", "secret-ua", "http://solver:8191",
}

func TestAPIProxySubEndpointsRequireAdmin(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)
	for _, path := range proxySubEndpointPaths {
		// 未认证 → 401 FastAPI detail envelope
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth status = %d %s", path, rec.Code, rec.Body.String())
		}
		var fastapi map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
			t.Fatal(err)
		}
		if _, ok := fastapi["detail"]; !ok {
			t.Fatalf("%s non-v1 envelope = %#v", path, fastapi)
		}

		// x-api-key 不能替代 Bearer（只读管理接口仅接受 Bearer）
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("x-api-key", "test-auth")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s x-api-key must not authenticate, status=%d %s", path, rec.Code, rec.Body.String())
		}

		// 普通 user 密钥 → 403 admin-only
		keys := []map[string]any{{
			"id":       "user-1",
			"name":     "Studio",
			"role":     "user",
			"key_hash": auth.HashKey("sk-user-live"),
			"enabled":  true,
		}}
		userHandler := proxyReadHandler(t, populatedProxyRegistry(t), keys)
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer sk-user-live")
		rec = httptest.NewRecorder()
		userHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s user key status = %d %s", path, rec.Code, rec.Body.String())
		}

		// 管理员 Bearer → 200
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s admin status = %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestAPIProxySubEndpointsHEADNoBody(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)
	for _, path := range proxySubEndpointPaths {
		req := httptest.NewRequest(http.MethodHead, path, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s head status = %d %s", path, rec.Code, rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("%s HEAD must not write body, got %q", path, rec.Body.String())
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s head content-type = %q", path, rec.Header().Get("Content-Type"))
		}
	}
}

func TestAPIProxySubEndpointsRouteMethods(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)

	// runtime 是纯只读端点：POST 仍 405。
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/runtime", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("runtime post status = %d %s", rec.Code, rec.Body.String())
	}

	// profiles/groups 集合：POST 已升级为 owner-gated 写入口，不再 405；
	// 其余未注册方法（PUT/PATCH/DELETE）仍 405。
	for _, path := range []string{"/api/proxy/profiles", "/api/proxy/groups"} {
		for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("Authorization", "Bearer test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d %s", method, path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestAPIProxyAggregateCoexistsWithSubEndpoints(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)

	// 聚合端点仍返回五个顶层投影字段
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("aggregate status = %d %s", rec.Code, rec.Body.String())
	}
	var aggregate map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &aggregate); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"groups", "named_profiles", "account_groups", "default_ref", "runtime"} {
		if _, ok := aggregate[key]; !ok {
			t.Fatalf("aggregate missing %q: %#v", key, aggregate)
		}
	}

	// 子端点只返回各自专属 key，不与聚合端点混淆
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("profiles status = %d %s", rec.Code, rec.Body.String())
	}
	var profiles map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &profiles); err != nil {
		t.Fatal(err)
	}
	if _, ok := profiles["profiles"]; !ok {
		t.Fatalf("profiles missing profiles key: %#v", profiles)
	}
	if _, ok := profiles["groups"]; ok {
		t.Fatalf("profiles must not include groups: %#v", profiles)
	}
}

// rawProxyProfileFixture 是 C2 admin 编辑读取用的 raw config proxy_profiles fixture，
// 其中 proxy URL 含 userinfo，用于验证「编辑读取允许回显 raw URL」合同。
func rawProxyProfileFixture() []any {
	return []any{
		map[string]any{
			"id":       "office",
			"name":     "Office",
			"proxy":    "socks5://bob:hunter2@127.0.0.1:1080",
			"no_proxy": "127.0.0.1,localhost",
			"enabled":  true,
			"notes":    "main",
		},
	}
}

func TestAPIProxyProfilesRawEditRead(t *testing.T) {
	handler := proxyReadHandlerRaw(t, map[string]any{"proxy_profiles": rawProxyProfileFixture()}, nil, nil)

	// admin → 200，返回 raw config 的 proxy URL（含 userinfo，供 Vue 回显/编辑）。
	req := httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Profiles) != 1 {
		t.Fatalf("profiles = %#v", payload.Profiles)
	}
	profile := payload.Profiles[0]
	if profile["id"] != "office" || profile["name"] != "Office" {
		t.Fatalf("profile edit-read = %#v", profile)
	}
	// 编辑读取必须回传原始 proxy 字段（含 userinfo），否则 Vue 无法回显。
	if proxyURL := profile["proxy"]; proxyURL != "socks5://bob:hunter2@127.0.0.1:1080" {
		t.Fatalf("profile raw proxy = %#v", profile["proxy"])
	}
	if profile["no_proxy"] != "127.0.0.1,localhost" || profile["enabled"] != true || profile["notes"] != "main" {
		t.Fatalf("profile edit-read fields = %#v", profile)
	}
	// 编辑读取不是 public 投影：不应出现 masked_url 占位。
	if _, ok := profile["masked_url"]; ok {
		t.Fatalf("profile edit-read must not contain masked_url: %#v", profile)
	}
}

func TestAPIProxyGroupsRawEditRead(t *testing.T) {
	handler := proxyReadHandlerRaw(t, map[string]any{
		"proxy_groups": []any{
			map[string]any{
				"id":                        "east",
				"name":                      "East",
				"strategy":                  "round_robin",
				"rotation_interval_minutes": float64(10),
				"enabled":                   true,
				"nodes": []any{
					map[string]any{
						"id":                      "n1",
						"name":                    "n1",
						"url":                     "http://alice:s3cret@10.0.0.8:8080",
						"enabled":                 true,
						"image_concurrency_limit": float64(3),
					},
				},
			},
		},
	}, nil, nil)

	// admin → 200，返回 raw config 的 node url（含 userinfo）。
	req := httptest.NewRequest(http.MethodGet, "/api/proxy/groups", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Groups []map[string]any `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Groups) != 1 {
		t.Fatalf("groups = %#v", payload.Groups)
	}
	group := payload.Groups[0]
	if group["id"] != "east" || group["strategy"] != "round_robin" || group["enabled"] != true {
		t.Fatalf("group edit-read = %#v", group)
	}
	nodes, _ := group["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("nodes = %#v", group["nodes"])
	}
	node := nodes[0].(map[string]any)
	// 编辑读取必须回传原始 node url（含 userinfo）。
	if url := node["url"]; url != "http://alice:s3cret@10.0.0.8:8080" {
		t.Fatalf("node raw url = %#v", node["url"])
	}
	if node["id"] != "n1" || node["image_concurrency_limit"] != float64(3) {
		t.Fatalf("node edit-read fields = %#v", node)
	}
	if _, ok := node["masked_url"]; ok {
		t.Fatalf("node edit-read must not contain masked_url: %#v", node)
	}
}

func TestAPIProxyRawEditReadRequiresAdmin(t *testing.T) {
	raw := map[string]any{"proxy_profiles": rawProxyProfileFixture()}

	// 未认证 → 401 FastAPI detail envelope
	handler := proxyReadHandlerRaw(t, raw, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
	var fastapi map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
		t.Fatal(err)
	}
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 envelope = %#v", fastapi)
	}

	// x-api-key 不能替代 Bearer
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate, status=%d %s", rec.Code, rec.Body.String())
	}

	// 普通 user 密钥 → 403 admin-only
	keys := []map[string]any{{
		"id":       "user-1",
		"name":     "Studio",
		"role":     "user",
		"key_hash": auth.HashKey("sk-user-live"),
		"enabled":  true,
	}}
	handler = proxyReadHandlerRaw(t, raw, nil, keys)
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIProxyRawEditReadHEADNoBody(t *testing.T) {
	handler := proxyReadHandlerRaw(t, map[string]any{
		"proxy_profiles": rawProxyProfileFixture(),
		"proxy_groups": []any{
			map[string]any{
				"id":   "east",
				"name": "East",
				"nodes": []any{
					map[string]any{"id": "n1", "name": "n1", "url": "http://alice:s3cret@10.0.0.8:8080", "enabled": true},
				},
			},
		},
	}, nil, nil)
	for _, path := range []string{"/api/proxy/profiles", "/api/proxy/groups"} {
		req := httptest.NewRequest(http.MethodHead, path, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s head status = %d %s", path, rec.Code, rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("%s HEAD must not write body, got %q", path, rec.Body.String())
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s head content-type = %q", path, rec.Header().Get("Content-Type"))
		}
	}
}

func TestAPIProxyAggregateRedactsWhileEditReadExposesRaw(t *testing.T) {
	handler := proxyReadHandlerRaw(t, map[string]any{
		"proxy_profiles": rawProxyProfileFixture(),
		"proxy_groups": []any{
			map[string]any{
				"id":   "east",
				"name": "East",
				"nodes": []any{
					map[string]any{"id": "n1", "name": "n1", "url": "http://alice:s3cret@10.0.0.8:8080", "enabled": true},
				},
			},
		},
	}, nil, nil)

	// 聚合 /api/proxy 仍必须脱敏：不得泄漏 userinfo 明文。
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("aggregate status = %d %s", rec.Code, rec.Body.String())
	}
	text := rec.Body.String()
	for _, secret := range []string{"hunter2", "s3cret", "bob:", "alice:"} {
		if strings.Contains(text, secret) {
			t.Fatalf("aggregate leaked %q while edit-read exposes raw: %s", secret, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("aggregate expected masked urls, got %s", text)
	}

	// 编辑读取 profiles 仍允许回显原始 proxy URL（含 userinfo）。
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("profiles status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("profiles edit-read must expose raw proxy url: %s", rec.Body.String())
	}

	// runtime 仍脱敏：不得回传 raw proxy_url / cookie / solver url 明文。
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/runtime", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("runtime status = %d %s", rec.Code, rec.Body.String())
	}
	runtimeText := rec.Body.String()
	for _, secret := range []string{"hunter2", "s3cret"} {
		if strings.Contains(runtimeText, secret) {
			t.Fatalf("runtime leaked %q: %s", secret, runtimeText)
		}
	}
}

func TestAPIProxyRuntimeReturnsPublicProjectionAndRedacts(t *testing.T) {
	handler := proxyReadHandler(t, populatedProxyRegistry(t), nil)
	req := httptest.NewRequest(http.MethodGet, "/api/proxy/runtime", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()
	text := string(body)
	for _, secret := range proxyReadSecrets {
		if strings.Contains(text, secret) {
			t.Fatalf("runtime leaked %q: %s", secret, text)
		}
	}
	var payload struct {
		Runtime map[string]any `json:"runtime"`
		Status  map[string]any `json:"status"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Runtime == nil || payload.Status == nil {
		t.Fatalf("runtime/status missing: %s", text)
	}

	runtime := payload.Runtime
	if runtime["enabled"] != true || runtime["egress_mode"] != "single_proxy" {
		t.Fatalf("runtime projection = %#v", runtime)
	}
	if runtime["has_proxy"] != true {
		t.Fatalf("runtime has_proxy = %#v", runtime["has_proxy"])
	}
	maskedProxy, _ := runtime["masked_proxy_url"].(string)
	if maskedProxy == "" || strings.Contains(maskedProxy, "eve:pass") {
		t.Fatalf("runtime masked_proxy_url = %q", maskedProxy)
	}
	maskedResource, _ := runtime["masked_resource_proxy_url"].(string)
	if maskedResource == "" || strings.Contains(maskedResource, "frank:pass") {
		t.Fatalf("runtime masked_resource_proxy_url = %q", maskedResource)
	}
	// 不得回传原始 proxy_url / resource_proxy_url / cookie / clearance / solver url 明文
	for _, forbidden := range []string{"proxy_url", "resource_proxy_url", "cf_cookies", "cf_clearance", "user_agent", "flaresolverr_url"} {
		if _, ok := runtime[forbidden]; ok {
			t.Fatalf("runtime must not expose raw %q field: %#v", forbidden, runtime)
		}
	}
	clearance, _ := runtime["clearance"].(map[string]any)
	if clearance["mode"] != "flaresolverr" || clearance["has_cf_cookies"] != true || clearance["has_cf_clearance"] != true || clearance["has_flaresolverr_url"] != true {
		t.Fatalf("runtime clearance projection = %#v", clearance)
	}

	status := payload.Status
	if status["enabled"] != true || status["egress_mode"] != "single_proxy" {
		t.Fatalf("status projection = %#v", status)
	}
	// 默认 reference 优先于 runtime proxy：populated registry 设置了 default_ref=dave:token
	if status["proxy_source"] != "default" {
		t.Fatalf("status proxy_source = %#v", status["proxy_source"])
	}
	if status["has_proxy"] != true {
		t.Fatalf("status has_proxy = %#v", status["has_proxy"])
	}
	if status["clearance_enabled"] != true || status["clearance_mode"] != "flaresolverr" {
		t.Fatalf("status clearance = %#v", status)
	}
	if status["has_clearance_bundle"] != false {
		t.Fatalf("status has_clearance_bundle = %#v", status["has_clearance_bundle"])
	}
	hosts, _ := status["cached_clearance_hosts"].([]any)
	if len(hosts) != 0 {
		t.Fatalf("status cached_clearance_hosts = %#v", status["cached_clearance_hosts"])
	}
}

func TestAPIProxySubEndpointsEmptyRegistry(t *testing.T) {
	handler := proxyReadHandler(t, proxy.NewGroupRegistry(), nil)

	// profiles → 空数组
	req := httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("profiles status = %d %s", rec.Code, rec.Body.String())
	}
	var profiles map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &profiles); err != nil {
		t.Fatal(err)
	}
	if raw, ok := profiles["profiles"].([]any); !ok || len(raw) != 0 {
		t.Fatalf("profiles should be an empty array, got %#v", profiles["profiles"])
	}

	// groups → 空数组
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/groups", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("groups status = %d %s", rec.Code, rec.Body.String())
	}
	var groups map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &groups); err != nil {
		t.Fatal(err)
	}
	if raw, ok := groups["groups"].([]any); !ok || len(raw) != 0 {
		t.Fatalf("groups should be an empty array, got %#v", groups["groups"])
	}

	// runtime → 默认直连运行状态（enabled=false）
	req = httptest.NewRequest(http.MethodGet, "/api/proxy/runtime", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("runtime status = %d %s", rec.Code, rec.Body.String())
	}
	var runtime struct {
		Runtime map[string]any `json:"runtime"`
		Status  map[string]any `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &runtime); err != nil {
		t.Fatal(err)
	}
	if runtime.Runtime["enabled"] != false || runtime.Runtime["egress_mode"] != "direct" {
		t.Fatalf("empty runtime = %#v", runtime.Runtime)
	}
	if runtime.Status["enabled"] != false || runtime.Status["egress_mode"] != "direct" || runtime.Status["proxy_source"] != "direct" {
		t.Fatalf("empty status = %#v", runtime.Status)
	}
	if runtime.Status["has_proxy"] != false {
		t.Fatalf("empty status has_proxy = %#v", runtime.Status["has_proxy"])
	}
}
