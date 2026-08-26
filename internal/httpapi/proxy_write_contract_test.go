package httpapi

// 本文件补充 Phase C2 Proxy 域 HTTP 写合同的契约测试（internal/httpapi/admin_proxy.go）：
//   - owner 未激活 / 控制面未装配时，POST /api/proxy/profiles|groups 与
//     DELETE /api/proxy/profiles/{id}|groups/{id} 一律 503 write_not_enabled，且不触碰磁盘；
//   - 请求体解析先于 owner gate：非法 JSON 在 owner 未激活时仍返回 400 invalid_request；
//   - POST/DELETE 写入口的 401/403 鉴权（groups 与 DELETE 补齐 admin_proxy_test.go 未覆盖路径）；
//   - 方法合同：item 路由只接受 DELETE，集合路由只接受 GET/HEAD/POST，runtime 纯只读（405）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func inactiveProxyManager() *control.Manager {
	return control.NewManager([]string{control.DomainProxy}, controlFlags{control.DomainProxy: true})
}

// proxyWriteRouteCases 覆盖 C2 全部写入口：profile/group 的 POST 与 DELETE。
func proxyWriteRouteCases() []struct {
	method string
	path   string
	body   string
} {
	return []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/proxy/profiles", `{"id":"office","proxy":"http://x:8080"}`},
		{http.MethodPost, "/api/proxy/groups", `{"id":"east","nodes":[{"id":"n1","url":"http://n:8080"}]}`},
		{http.MethodDelete, "/api/proxy/profiles/office", ""},
		{http.MethodDelete, "/api/proxy/groups/east", ""},
	}
}

func TestProxyWriteOwnerDisabledAllRoutes(t *testing.T) {
	mgr := inactiveProxyManager()
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	for _, tc := range proxyWriteRouteCases() {
		rec := proxyAdminRequest(t, handler, tc.method, tc.path, "test-auth", tc.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s body not JSON: %s", tc.method, tc.path, rec.Body.String())
		}
		detail, _ := payload["detail"].(map[string]any)
		if detail["code"] != "write_not_enabled" {
			t.Fatalf("%s %s detail = %#v", tc.method, tc.path, detail)
		}
		if _, ok := detail["error"]; !ok {
			t.Fatalf("%s %s detail missing error message: %#v", tc.method, tc.path, detail)
		}
	}

	// owner 未激活时任何写都不触碰磁盘：proxy_profiles/proxy_groups 均不应出现。
	raw := readRaw(t, path)
	if raw["proxy_profiles"] != nil || raw["proxy_groups"] != nil {
		t.Fatalf("file must be unchanged: %#v", raw)
	}
}

func TestProxyWriteControlNilAllRoutes(t *testing.T) {
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil, nil)
	for _, tc := range proxyWriteRouteCases() {
		rec := proxyAdminRequest(t, handler, tc.method, tc.path, "test-auth", tc.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s body not JSON: %s", tc.method, tc.path, rec.Body.String())
		}
		detail, _ := payload["detail"].(map[string]any)
		if detail["code"] != "write_not_enabled" {
			t.Fatalf("%s %s detail = %#v", tc.method, tc.path, detail)
		}
	}
}

func TestProxyWriteMalformedBodyBeforeOwnerGate(t *testing.T) {
	// 请求体解析先于 owner gate：owner 未激活时非法 body 仍返回 400 invalid_request，
	// 而不是 503 write_not_enabled。
	mgr := inactiveProxyManager()
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	for _, body := range []string{"not-json", ""} {
		rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%q status = %d %s", body, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("body=%q not JSON: %s", body, rec.Body.String())
		}
		detail, _ := payload["detail"].(map[string]any)
		if detail["code"] != "invalid_request" {
			t.Fatalf("body=%q detail = %#v", body, detail)
		}
	}
	if raw := readRaw(t, path); raw["proxy_profiles"] != nil {
		t.Fatalf("file must be unchanged: %#v", raw["proxy_profiles"])
	}
}

func TestProxyGroupUpsertRequiresAdmin(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	// 无 token → 401
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/groups", strings.NewReader(`{"id":"east"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d %s", rec.Code, rec.Body.String())
	}

	// user key → 403 admin-only
	userHandler := NewWithOptions(Options{
		Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
		Storage: storage.Memory{AuthKeys: userKeyStore()},
		Control: mgr,
	})
	rec = proxyAdminRequest(t, userHandler, http.MethodPost, "/api/proxy/groups", "sk-user-live", `{"id":"east"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyDeleteRequiresAdmin(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	for _, path := range []string{"/api/proxy/profiles/office", "/api/proxy/groups/east"} {
		// 无 token → 401
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s no-auth status = %d %s", path, rec.Code, rec.Body.String())
		}

		// user key → 403 admin-only
		userHandler := NewWithOptions(Options{
			Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
			Storage: storage.Memory{AuthKeys: userKeyStore()},
			Control: mgr,
		})
		rec = proxyAdminRequest(t, userHandler, http.MethodDelete, path, "sk-user-live", "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s user status = %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyWriteRouteMethods(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	cases := []struct {
		method string
		path   string
	}{
		// item 路由只接受 DELETE：GET/POST/PUT 均 405。
		{http.MethodGet, "/api/proxy/profiles/office"},
		{http.MethodPost, "/api/proxy/profiles/office"},
		{http.MethodPut, "/api/proxy/profiles/office"},
		{http.MethodGet, "/api/proxy/groups/east"},
		{http.MethodPost, "/api/proxy/groups/east"},
		{http.MethodPut, "/api/proxy/groups/east"},
		// 集合路由只接受 GET/HEAD/POST：DELETE/PUT 均 405。
		{http.MethodDelete, "/api/proxy/profiles"},
		{http.MethodPut, "/api/proxy/profiles"},
		{http.MethodDelete, "/api/proxy/groups"},
		{http.MethodPut, "/api/proxy/groups"},
		// runtime 纯只读：POST/DELETE 均 405。
		{http.MethodPost, "/api/proxy/runtime"},
		{http.MethodDelete, "/api/proxy/runtime"},
	}
	for _, tc := range cases {
		rec := proxyAdminRequest(t, handler, tc.method, tc.path, "test-auth", "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status = %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyWriteHeadOnCollection(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)
	for _, path := range []string{"/api/proxy/profiles", "/api/proxy/groups"} {
		rec := proxyAdminRequest(t, handler, http.MethodHead, path, "test-auth", "")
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
