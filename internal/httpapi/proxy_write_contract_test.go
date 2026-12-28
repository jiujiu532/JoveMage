package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件补充 Proxy 域 HTTP 写合同的契约测试（internal/httpapi/admin_proxy.go）：
//   - 非法 JSON 请求体返回 400 invalid_request 且不触碰磁盘；
//   - POST/DELETE 写入口的 401/403 鉴权；
//   - 方法合同：item 路由只接受 DELETE，集合路由只接受 GET/HEAD/POST，runtime 纯只读（405）。

func TestProxyWriteMalformedBodyDoesNotTouchDisk(t *testing.T) {
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

	// 无 token → 401
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/groups", strings.NewReader(`{"id":"east"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d %s", rec.Code, rec.Body.String())
	}

	// 应用 API Key → 401
	userHandler := NewWithOptions(Options{
		Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
		Storage: storage.Memory{AuthKeys: userKeyStore()},
	})
	rec = proxyAdminRequest(t, userHandler, http.MethodPost, "/api/proxy/groups", "sk-user-live", `{"id":"east"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api key status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyDeleteRequiresAdmin(t *testing.T) {
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

	for _, path := range []string{"/api/proxy/profiles/office", "/api/proxy/groups/east"} {
		// 无 token → 401
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s no-auth status = %d %s", path, rec.Code, rec.Body.String())
		}

		// 应用 API Key → 401
		userHandler := NewWithOptions(Options{
			Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
			Storage: storage.Memory{AuthKeys: userKeyStore()},
		})
		rec = proxyAdminRequest(t, userHandler, http.MethodDelete, path, "sk-user-live", "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s api key status = %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyWriteRouteMethods(t *testing.T) {
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
