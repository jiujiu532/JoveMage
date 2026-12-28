package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func testHandler(t *testing.T) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return New(store, observability.NewLogger(nil), observability.NewCallRecorder(), "")
}

func TestMinimalHealthContractAndVersionRemoved(t *testing.T) {
	handler := testHandler(t)

	// 无论何种 query 或 Accept 头，就绪时一律只返回 200 {"status":"ok"}。
	for _, target := range []struct {
		path   string
		accept string
	}{
		{"/health", "text/html"},
		{"/health", "application/json"},
		{"/health?format=json", "application/json"},
		{"/health?format=JSON", "text/html"},
		{"/health?detail=1&verbose=true", "*/*"},
	} {
		req := httptest.NewRequest(http.MethodGet, target.path, nil)
		req.Header.Set("Accept", target.accept)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d body=%s", target.path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get(observability.RequestIDHeader) == "" || rec.Header().Get(observability.TraceIDHeader) == "" {
			t.Fatalf("missing request/trace headers: %v", rec.Header())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Fatalf("GET %s content-type = %q", target.path, ct)
		}
		if rec.Body.String() != `{"status":"ok"}` {
			t.Fatalf("GET %s exact body = %q, want {\"status\":\"ok\"}", target.path, rec.Body.String())
		}
	}

	// HEAD /health 返回 200 且无响应体。
	headReq := httptest.NewRequest(http.MethodHead, "/health?format=json", nil)
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /health status=%d body=%q", headRec.Code, headRec.Body.String())
	}
	if ct := headRec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("HEAD /health content-type = %q", ct)
	}

	// POST /health 返回 405。
	postReq := httptest.NewRequest(http.MethodPost, "/health", nil)
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /health status = %d body=%s", postRec.Code, postRec.Body.String())
	}

	// /version 已移除，匿名与带鉴权均返回 JSON 404，绝不暴露版本号。
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		verReq := httptest.NewRequest(method, "/version", nil)
		verReq.Header.Set("Authorization", "Bearer test-auth")
		verRec := httptest.NewRecorder()
		handler.ServeHTTP(verRec, verReq)
		if verRec.Code != http.StatusNotFound {
			t.Fatalf("%s /version status = %d body=%s", method, verRec.Code, verRec.Body.String())
		}
		if strings.Contains(verRec.Body.String(), "0.9.1") {
			t.Fatalf("%s /version leaked version: %s", method, verRec.Body.String())
		}
		var errPayload map[string]any
		if err := json.Unmarshal(verRec.Body.Bytes(), &errPayload); err != nil {
			t.Fatalf("%s /version non-JSON 404: %s", method, verRec.Body.String())
		}
	}
}

func TestHealthUnavailableReturnsMinimal503WithoutLeakingDetails(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	reader, info := storage.Open(storage.OpenOptions{Kind: "postgres"})
	if info.OK {
		t.Fatalf("expected unsupported storage to be not OK: %#v", info)
	}
	handler := NewWithOptions(Options{Config: store, Storage: reader})

	req := httptest.NewRequest(http.MethodGet, "/health?format=json&detail=1", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy /health status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"status":"unavailable"}` {
		t.Fatalf("unhealthy /health exact body = %q", rec.Body.String())
	}
	for _, forbidden := range []string{"0.9.1", "postgres", "unsupported", "storage", "accounts"} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatalf("unhealthy /health leaked %q: %s", forbidden, rec.Body.String())
		}
	}

	// HEAD 在不可用时同样返回 503 且无响应体。
	headReq := httptest.NewRequest(http.MethodHead, "/health", nil)
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusServiceUnavailable || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD unhealthy /health status=%d body=%q", headRec.Code, headRec.Body.String())
	}

	// Config 为 nil 时同样判定未就绪 503。
	nilCfgHandler := NewWithOptions(Options{Storage: storage.Memory{}})
	nilRec := httptest.NewRecorder()
	nilCfgHandler.ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if nilRec.Code != http.StatusServiceUnavailable || nilRec.Body.String() != `{"status":"unavailable"}` {
		t.Fatalf("nil config /health status=%d body=%q", nilRec.Code, nilRec.Body.String())
	}
}

func TestRootFallbackAndStrictSPABoundaries(t *testing.T) {
	webRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(webRoot, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webRoot, "index.html"), []byte("<!doctype html><html><body>SPA SHELL</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webRoot, "assets", "app.js"), []byte("console.log('jovemage');"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	withSPA := NewWithOptions(Options{Config: store, WebRoot: webRoot})
	withoutSPA := NewWithOptions(Options{Config: store, WebRoot: ""})

	// 1. 保留后端命名空间在有/无 WebRoot 下、任意 HTTP 方法下一律返回 JSON 404，绝不返回 HTML 或 405。
	reservedProbes := []string{
		"/v1",
		"/v1/chat/completions",
		"/v1/messages",
		"/v1/search",
		"/v1/videos/generations",
		"/api",
		"/api/solver/health",
		"/api/solver/test-solve",
		"/api/admin/control/status",
		"/api/register/start",
		"/auth",
		"/auth/unknown",
		"/public",
		"/public/uptime",
		"/public/logs",
		"/version",
		"/version/detail",
	}
	for _, h := range []http.Handler{withSPA, withoutSPA} {
		for _, p := range reservedProbes {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				req := httptest.NewRequest(method, p, strings.NewReader(`{}`))
				req.Header.Set("Authorization", "Bearer test-auth")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotFound {
					t.Fatalf("%s %s status = %d body=%s", method, p, rec.Code, rec.Body.String())
				}
				if strings.Contains(rec.Body.String(), "SPA SHELL") || strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
					t.Fatalf("%s %s fell back to SPA HTML: %s", method, p, rec.Body.String())
				}
				var payload map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
					t.Fatalf("%s %s returned non-JSON 404: %q", method, p, rec.Body.String())
				}
				if p == "/v1" || strings.HasPrefix(p, "/v1/") {
					if _, ok := payload["error"].(map[string]any); !ok {
						t.Fatalf("%s %s must return OpenAI error envelope, got %#v", method, p, payload)
					}
				}
			}
		}
	}

	// 2. 缺失静态资源（/assets/*、/vendor/* 或带扩展名文件）直接返回 JSON 404，绝不回退 index.html。
	for _, missingAsset := range []string{
		"/assets/missing.js",
		"/assets/no-ext-chunk",
		"/vendor/lib.js",
		"/favicon.ico",
		"/manifest.json",
		"/bundle.js.map",
		"/logo.svg",
	} {
		req := httptest.NewRequest(http.MethodGet, missingAsset, nil)
		rec := httptest.NewRecorder()
		withSPA.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d body=%s", missingAsset, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "SPA SHELL") {
			t.Fatalf("GET %s swallowed by SPA index.html", missingAsset)
		}
	}

	// 3. 已存在静态资源正常返回内容。
	assetReq := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	assetRec := httptest.NewRecorder()
	withSPA.ServeHTTP(assetRec, assetReq)
	if assetRec.Code != http.StatusOK || !strings.Contains(assetRec.Body.String(), "jovemage") {
		t.Fatalf("GET /assets/app.js status=%d body=%q", assetRec.Code, assetRec.Body.String())
	}

	// 4. 合法 SPA 前端页面路由返回 index.html 且设置 Cache-Control: no-cache。
	for _, spaRoute := range []string{"/", "/login", "/dashboard", "/settings/backups"} {
		req := httptest.NewRequest(http.MethodGet, spaRoute, nil)
		rec := httptest.NewRecorder()
		withSPA.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SPA SHELL") {
			t.Fatalf("SPA route %s status=%d body=%q", spaRoute, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("SPA route %s Cache-Control = %q, want no-cache", spaRoute, cc)
		}
	}

	// 5. 非 GET/HEAD 访问非保留路径在有 WebRoot 时返回 405，无 WebRoot 时返回 JSON 404。
	postSPAReq := httptest.NewRequest(http.MethodPost, "/dashboard", strings.NewReader(`{}`))
	postSPARec := httptest.NewRecorder()
	withSPA.ServeHTTP(postSPARec, postSPAReq)
	if postSPARec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /dashboard with WebRoot status = %d", postSPARec.Code)
	}

	noSPAReq := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	noSPARec := httptest.NewRecorder()
	withoutSPA.ServeHTTP(noSPARec, noSPAReq)
	if noSPARec.Code != http.StatusNotFound {
		t.Fatalf("GET /dashboard without WebRoot status = %d", noSPARec.Code)
	}
}

func TestMiddlewareSanitizesRequestAndTraceIDs(t *testing.T) {
	handler := testHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	req.Header.Set(observability.RequestIDHeader, "Bearer sk-injected-secret")
	req.Header.Set(observability.TraceIDHeader, "eyJhbGciOiJIUzI1NiJ9.aaa.bbb\r\nX-Injected: 1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	gotRequestID := rec.Header().Get(observability.RequestIDHeader)
	gotTraceID := rec.Header().Get(observability.TraceIDHeader)
	if gotRequestID == "" || strings.Contains(gotRequestID, "sk-injected-secret") || strings.Contains(gotRequestID, " ") {
		t.Fatalf("request id was not sanitized: %q", gotRequestID)
	}
	if gotTraceID == "" || strings.Contains(gotTraceID, "eyJ") || strings.ContainsAny(gotTraceID, "\r\n") {
		t.Fatalf("trace id was not sanitized: %q", gotTraceID)
	}
	if gotTraceID != gotRequestID {
		t.Fatalf("invalid trace id must fall back to request id: %q != %q", gotTraceID, gotRequestID)
	}

	// 合法 opaque 值应原样保留。
	req = httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	req.Header.Set(observability.RequestIDHeader, "req-abc-123")
	req.Header.Set(observability.TraceIDHeader, "trace_456")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if got := rec.Header().Get(observability.RequestIDHeader); got != "req-abc-123" {
		t.Fatalf("valid request id not preserved: %q", got)
	}
	if got := rec.Header().Get(observability.TraceIDHeader); got != "trace_456" {
		t.Fatalf("valid trace id not preserved: %q", got)
	}
}

func TestAuthStatusUnauthenticatedIsHTTP200WithoutVersion(t *testing.T) {
	handler := testHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ok"] != false || payload["authenticated"] != false {
		t.Fatalf("payload = %#v", payload)
	}
	if _, hasVersion := payload["version"]; hasVersion {
		t.Fatalf("unauthenticated /auth/status must not expose version: %#v", payload)
	}
}

func TestAuthStatusAndLoginWithAdminSessionCookie(t *testing.T) {
	handler := testHandler(t)

	// Authorization: Bearer 不得使 /auth/status 认证成功。
	bearerReq := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	bearerReq.Header.Set("Authorization", "Bearer test-auth")
	bearerRec := httptest.NewRecorder()
	handler.ServeHTTP(bearerRec, bearerReq)
	var unauthPayload map[string]any
	if err := json.Unmarshal(bearerRec.Body.Bytes(), &unauthPayload); err != nil {
		t.Fatal(err)
	}
	if unauthPayload["authenticated"] != false || unauthPayload["ok"] != false {
		t.Fatalf("Bearer must not authenticate /auth/status: %#v", unauthPayload)
	}

	// JSON 密码登录签发 HttpOnly Cookie 与 csrf_token（不含 role/password）。
	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"test-auth"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var loginPayload map[string]any
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginPayload); err != nil {
		t.Fatal(err)
	}
	if loginPayload["authenticated"] != true || loginPayload["ok"] != true || loginPayload["version"] != "0.9.1" {
		t.Fatalf("login payload = %#v", loginPayload)
	}
	if _, hasRole := loginPayload["role"]; hasRole {
		t.Fatalf("login payload must not include role: %#v", loginPayload)
	}
	csrf, _ := loginPayload["csrf_token"].(string)
	if csrf == "" {
		t.Fatalf("login payload missing csrf_token: %#v", loginPayload)
	}

	// 携带 Cookie 访问 /auth/status 返回已认证。
	statusReq := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	for _, c := range loginRec.Result().Cookies() {
		statusReq.AddCookie(c)
	}
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	var statusPayload map[string]any
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if statusPayload["authenticated"] != true || statusPayload["csrf_token"] != csrf || statusPayload["version"] != "0.9.1" {
		t.Fatalf("status payload = %#v", statusPayload)
	}

	// 错误密码登录返回 401。
	wrongReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"wrong-password"}`))
	wrongRec := httptest.NewRecorder()
	handler.ServeHTTP(wrongRec, wrongReq)
	if wrongRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password login status = %d", wrongRec.Code)
	}
}

func TestProtocolErrorHelperMatchesContracts(t *testing.T) {
	t.Parallel()
	for _, v1Path := range []string{"/v1/images/generations", "/v1/messages"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, v1Path, nil)
		protocol.WriteError(rec, req, http.StatusUnauthorized, "密钥无效或已失效，请重新登录")
		var openai map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
			t.Fatal(err)
		}
		if _, ok := openai["error"].(map[string]any); !ok {
			t.Fatalf("%s openai envelope missing: %#v", v1Path, openai)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	protocol.WriteError(rec, req, http.StatusUnauthorized, "密钥无效或已失效，请重新登录")
	var fastapi map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
		t.Fatal(err)
	}
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("fastapi detail envelope missing: %#v", fastapi)
	}
}

func slice1Handler(t *testing.T, extra map[string]any, accounts []map[string]any) http.Handler {
	t.Helper()
	raw := map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
		},
	}
	for key, value := range extra {
		raw[key] = value
	}
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config: store,
		Logger: observability.NewLogger(nil),
		Calls:  observability.NewCallRecorder(),
		Storage: storage.Memory{
			Accounts: accounts,
			AuthKeys: []map[string]any{
				{"id": "app-all", "name": "All Channels App", "key_hash": auth.HashKey("sk-app-all-live"), "enabled": true},
			},
		},
	})
}

func TestV1ModelsRequiresIndependentAPIKeyAndKeepsLegacyFields(t *testing.T) {
	handler := slice1Handler(t, nil, []map[string]any{
		{"source_type": "vivify", "status": "正常"},
		{"source_type": "web", "status": "正常"},
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth models status = %d %s", rec.Code, rec.Body.String())
	}
	var openai map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	errObj, _ := openai["error"].(map[string]any)
	if errObj == nil || errObj["type"] != "authentication_error" || errObj["code"] != "invalid_api_key" {
		t.Fatalf("openai envelope = %#v", openai)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "sk-app-all-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /v1/models, status=%d %s", rec.Code, rec.Body.String())
	}

	// 管理员密码不得调用 /v1/models。
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("admin secret must not authenticate /v1/models, status=%d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-app-all-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("models status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "list" {
		t.Fatalf("object = %#v", payload["object"])
	}
	data, _ := payload["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("empty models: %#v", payload)
	}
	seen := map[string]int{}
	for _, item := range data {
		row, _ := item.(map[string]any)
		id, _ := row["id"].(string)
		seen[id]++
		if row["object"] != "model" || row["root"] != id || row["parent"] != nil {
			t.Fatalf("legacy fields = %#v", row)
		}
		if _, ok := row["permission"].([]any); !ok {
			t.Fatalf("permission missing: %#v", row)
		}
	}
	if seen["gpt-image-2.6"] != 1 || seen["vivify-gpt-image-2"] != 1 {
		t.Fatalf("expected models missing/dup = %#v", seen)
	}
}

func TestAPIChannelsRequiresBearerAndReturnsRegistry(t *testing.T) {
	handler := slice1Handler(t, nil, []map[string]any{
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "2026-08-01T12:00:00Z"},
		{"source_type": "vivify", "status": "正常", "credits": map[string]any{"available": 12}},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth channels status = %d %s", rec.Code, rec.Body.String())
	}
	var fastapi map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
		t.Fatal(err)
	}
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 envelope = %#v", fastapi)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /api/channels, status=%d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("plain Bearer must not authenticate /api/channels, status=%d %s", rec.Code, rec.Body.String())
	}

	req = newAdminAuthedRequest(t, handler, "test-auth", http.MethodGet, "/api/channels", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("channels status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	listed, _ := payload["channels"].([]any)
	if len(listed) == 0 {
		t.Fatalf("channels = %#v", payload)
	}
	byID := map[string]map[string]any{}
	for _, item := range listed {
		row, _ := item.(map[string]any)
		byID[row["id"].(string)] = row
	}
	if byID["chatgpt"]["is_default"] != true || byID["chatgpt"]["config_ns"] != "" {
		t.Fatalf("chatgpt descriptor = %#v", byID["chatgpt"])
	}
	if byID["vivify"]["enabled"] != true || byID["vivify"]["config_ns"] != "channels.vivify" {
		t.Fatalf("vivify descriptor = %#v", byID["vivify"])
	}
	if byID["vivify"]["account_count"] != float64(1) || byID["chatgpt"]["account_count"] != float64(1) {
		t.Fatalf("account counts = %#v %#v", byID["chatgpt"], byID["vivify"])
	}
}

func TestUserKeyAuthenticatesV1ModelsWithoutWritingAuthKeys(t *testing.T) {
	dir := t.TempDir()
	authPath := dir + "/auth_keys.json"
	raw := `{
		"items": [
			{"id":"user-1","name":"Studio","role":"user","key_hash":"` + auth.HashKey("sk-user-live") + `","enabled":true,"allowed_channels":["chatgpt"],"last_used_at":"2026-01-01T00:00:00Z"}
		]
	}`
	if err := os.WriteFile(authPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:  store,
		Storage: storage.NewJSONReader(storage.JSONOptions{AuthKeysPath: authPath, DataDir: dir}),
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("user key models = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "sk-user-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /v1/models, status=%d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-wrong")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad key should 401, status=%d %s", rec.Code, rec.Body.String())
	}

	after, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("auth_keys.json must not be written; before=%s after=%s", before, after)
	}
}
