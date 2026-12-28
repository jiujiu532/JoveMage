package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type stubSetupController struct {
	needsSetup atomic.Bool
	completeFn func(ctx context.Context, req SetupSubmitRequest) error
	calls      atomic.Int32
}

func (s *stubSetupController) Status() SetupStatus {
	if !s.needsSetup.Load() {
		return SetupStatus{Installed: true, NeedsSetup: false}
	}
	return SetupStatus{
		Installed:  false,
		NeedsSetup: true,
		Database: &SetupDatabaseView{
			Backend:             storage.BackendSQLite,
			BackendManagedByEnv: false,
			DSNManagedByEnv:     false,
			SupportedBackends:   []string{storage.BackendSQLite, storage.BackendMySQL, storage.BackendPostgres},
		},
	}
}

func (s *stubSetupController) Complete(ctx context.Context, req SetupSubmitRequest) error {
	s.calls.Add(1)
	if s.completeFn != nil {
		return s.completeFn(ctx, req)
	}
	s.needsSetup.Store(false)
	return nil
}

type p2NotReadySQLReader struct {
	storage.Memory
}

func (p2NotReadySQLReader) Backend() storage.BackendInfo {
	return storage.BackendInfo{
		Type:   storage.BackendSQLite,
		OK:     true,
		Status: "healthy",
		Details: map[string]any{
			"schema_version":         1,
			"business_storage_ready": false,
			"unready_domains":        storage.P2UnreadyBusinessDomains,
		},
	}
}

func (p2NotReadySQLReader) BusinessStorageReady() bool { return false }
func (p2NotReadySQLReader) UnreadyDomains() []string   { return storage.P2UnreadyBusinessDomains }

func TestP2HTTP_SetupModeIsolationValidationAndHotActivation(t *testing.T) {
	t.Parallel()
	sb := testkit.NewSandbox(t)
	ctrl := &stubSetupController{}
	ctrl.needsSetup.Store(true)

	var srv *Server
	ctrl.completeFn = func(_ context.Context, req SetupSubmitRequest) error {
		store, err := config.LoadFromMap(map[string]any{
			"auth-key": req.AdminPassword,
		}, testkit.CleanEnv(nil))
		if err != nil {
			return err
		}
		ctrl.needsSetup.Store(false)
		srv.ActivateInstalledRuntime(store, p2NotReadySQLReader{}, nil, "")
		return nil
	}

	srv = NewServer(Options{
		Setup:   ctrl,
		Storage: storage.Unsupported{Kind: storage.BackendSQLite, Reason: "setup_required"},
		WebRoot: sb.WebRoot,
	})
	h := srv.Handler()

	// 1. 首装未完成前：/health 503，/auth/setup 可读，OPTIONS /auth/setup 405 无 CORS，SPA 可访问。
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if healthRec.Code != http.StatusServiceUnavailable || strings.TrimSpace(healthRec.Body.String()) != `{"status":"unavailable"}` {
		t.Fatalf("setup-mode /health = %d %s", healthRec.Code, healthRec.Body.String())
	}

	setupGetRec := httptest.NewRecorder()
	h.ServeHTTP(setupGetRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
	if setupGetRec.Code != http.StatusOK || !strings.Contains(setupGetRec.Body.String(), `"needs_setup":true`) {
		t.Fatalf("GET /auth/setup = %d %s", setupGetRec.Code, setupGetRec.Body.String())
	}
	if setupGetRec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("GET /auth/setup must not emit CORS header")
	}

	optRec := httptest.NewRecorder()
	h.ServeHTTP(optRec, httptest.NewRequest(http.MethodOptions, "/auth/setup", nil))
	if optRec.Code != http.StatusMethodNotAllowed || optRec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("OPTIONS /auth/setup = %d cors=%q", optRec.Code, optRec.Header().Get("Access-Control-Allow-Origin"))
	}

	spaRec := httptest.NewRecorder()
	h.ServeHTTP(spaRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if spaRec.Code != http.StatusOK || !testkit.IsSPAShellBody(spaRec.Header().Get("Content-Type"), spaRec.Body.String()) {
		t.Fatalf("setup-mode GET / failed: %d", spaRec.Code)
	}

	// 2. 首装未完成前：正常业务/管理/登录接口均返回 503 setup_required，已移除路径仍为 404 JSON。
	for _, tc := range []struct {
		method string
		path   string
		isV1   bool
	}{
		{http.MethodGet, "/v1/models", true},
		{http.MethodPost, "/v1/images/generations", true},
		{http.MethodGet, "/auth/status", false},
		{http.MethodPost, "/auth/login", false},
		{http.MethodGet, "/api/settings", false},
		{http.MethodGet, "/api/accounts", false},
		{http.MethodGet, "/images/2026/08/a.png", false},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "setup_required") {
			t.Fatalf("setup-mode %s %s = %d %s, want 503 setup_required", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if tc.isV1 && !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("v1 setup_required must use OpenAI error envelope: %s", rec.Body.String())
		}
	}

	for _, removed := range []string{"/v1/chat/completions", "/api/register", "/public/uptime", "/health/"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, removed, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("setup-mode removed route %s = %d, want 404", removed, rec.Code)
		}
	}

	// 3. 跨源提交被 403 拒绝；含 raw dsn / 未知字段被 400 拒绝；密码不匹配或过短被 400 拒绝。
	crossReq := httptest.NewRequest(http.MethodPost, "http://192.168.10.20:8000/auth/setup",
		strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234"}`))
	crossReq.Host = "192.168.10.20:8000"
	crossReq.Header.Set("Origin", "https://evil.example.test")
	crossRec := httptest.NewRecorder()
	h.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /auth/setup = %d %s, want 403", crossRec.Code, crossRec.Body.String())
	}

	rawDSNReq := httptest.NewRequest(http.MethodPost, "http://192.168.10.20:8000/auth/setup",
		strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"postgres","dsn":"postgres://u:p@h/db"}}`))
	rawDSNReq.Host = "192.168.10.20:8000"
	rawDSNReq.Header.Set("Origin", "http://192.168.10.20:8000")
	rawDSNRec := httptest.NewRecorder()
	h.ServeHTTP(rawDSNRec, rawDSNReq)
	if rawDSNRec.Code != http.StatusBadRequest {
		t.Fatalf("raw DSN field must be 400, got %d %s", rawDSNRec.Code, rawDSNRec.Body.String())
	}

	shortPWReq := httptest.NewRequest(http.MethodPost, "http://192.168.10.20:8000/auth/setup",
		strings.NewReader(`{"admin_password":"short","confirm_password":"short"}`))
	shortPWReq.Host = "192.168.10.20:8000"
	shortPWReq.Header.Set("Origin", "http://192.168.10.20:8000")
	shortPWRec := httptest.NewRecorder()
	h.ServeHTTP(shortPWRec, shortPWReq)
	if shortPWRec.Code != http.StatusBadRequest {
		t.Fatalf("short password must be 400, got %d %s", shortPWRec.Code, shortPWRec.Body.String())
	}
	if ctrl.calls.Load() != 0 {
		t.Fatalf("validation rejections must not invoke Complete, calls=%d", ctrl.calls.Load())
	}

	// 4. 非回环同源正常提交（无安装码）：成功原地热切换，安装接口关闭且无部署细节泄露。
	okReq := httptest.NewRequest(http.MethodPost, "http://192.168.10.20:8000/auth/setup",
		strings.NewReader(`{"admin_password":"admin-pass-1234","confirm_password":"admin-pass-1234","database":{"backend":"sqlite"}}`))
	okReq.Host = "192.168.10.20:8000"
	okReq.Header.Set("Origin", "http://192.168.10.20:8000")
	okReq.Header.Set("Content-Type", "application/json")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", okRec.Code, okRec.Body.String())
	}

	// 安装后 GET /auth/setup 只读且不暴露 database 字段；POST /auth/setup 返回 409 且不再触发 Complete。
	afterGet := httptest.NewRecorder()
	h.ServeHTTP(afterGet, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
	var afterBody map[string]any
	if err := json.Unmarshal(afterGet.Body.Bytes(), &afterBody); err != nil {
		t.Fatal(err)
	}
	if afterBody["installed"] != true || afterBody["needs_setup"] != false {
		t.Fatalf("after GET /auth/setup = %#v", afterBody)
	}
	if _, leaked := afterBody["database"]; leaked {
		t.Fatalf("installed /auth/setup must not expose deployment details: %#v", afterBody)
	}

	retryPost := httptest.NewRequest(http.MethodPost, "http://192.168.10.20:8000/auth/setup",
		strings.NewReader(`{"admin_password":"another-pass-999","confirm_password":"another-pass-999"}`))
	retryPost.Host = "192.168.10.20:8000"
	retryPost.Header.Set("Origin", "http://192.168.10.20:8000")
	retryRec := httptest.NewRecorder()
	h.ServeHTTP(retryRec, retryPost)
	if retryRec.Code != http.StatusConflict || ctrl.calls.Load() != 1 {
		t.Fatalf("second POST /auth/setup = %d calls=%d, want 409 and calls=1", retryRec.Code, ctrl.calls.Load())
	}

	// 5. 原地无需重启即可正常登录并访问 /api/storage/info；未接入的 P3 业务域返回明确 503。
	healthOK := httptest.NewRecorder()
	h.ServeHTTP(healthOK, httptest.NewRequest(http.MethodGet, "/health", nil))
	if healthOK.Code != http.StatusOK {
		t.Fatalf("post-setup /health = %d %s", healthOK.Code, healthOK.Body.String())
	}
	storageInfoRec := httptest.NewRecorder()
	h.ServeHTTP(storageInfoRec, newAdminAuthedRequest(t, h, "admin-pass-1234", http.MethodGet, "/api/storage/info", nil))
	if storageInfoRec.Code != http.StatusOK || !strings.Contains(storageInfoRec.Body.String(), `"business_storage_ready":false`) {
		t.Fatalf("GET /api/storage/info = %d %s", storageInfoRec.Code, storageInfoRec.Body.String())
	}

	for _, unreadyPath := range []string{
		"/api/accounts",
		"/api/accounts/ids",
		"/api/account-groups",
		"/api/keys",
		"/api/channel-usage",
		"/api/usage",
		"/api/logs",
		"/api/images",
		"/api/images/tags",
		"/api/images/storage",
		"/api/backups",
		"/api/diagnostics/pending-verifications",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newAdminAuthedRequest(t, h, "admin-pass-1234", http.MethodGet, unreadyPath, nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "business_storage_not_ready") {
			t.Fatalf("unready domain GET %s = %d %s, want 503 business_storage_not_ready", unreadyPath, rec.Code, rec.Body.String())
		}
	}

	v1Rec := httptest.NewRecorder()
	h.ServeHTTP(v1Rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if v1Rec.Code != http.StatusServiceUnavailable || !strings.Contains(v1Rec.Body.String(), "business_storage_not_ready") {
		t.Fatalf("unready GET /v1/models = %d %s", v1Rec.Code, v1Rec.Body.String())
	}
}

type interruptedStubSetupController struct{}

func (interruptedStubSetupController) Status() SetupStatus {
	return SetupStatus{Installed: false, NeedsSetup: false, Interrupted: true}
}

func (interruptedStubSetupController) Complete(context.Context, SetupSubmitRequest) error {
	return &SetupError{Status: http.StatusConflict, Code: "setup_interrupted", Message: "interrupted"}
}

// TestP2HTTP_SetupModeMethodSymmetryAndInterruptedStatus 验证 W5 与 C2 HTTP 层契约：
//   - 首装态下错方法请求（POST /v1/models、POST /images/a.png）与正确方法保持 503 setup_required 对称且无 CORS/Allow 泄露；
//   - 非法媒体路径（GET/OPTIONS/POST /images/、编码穿越）在首装态下全方法统一返无 CORS 头 JSON 404；
//   - 放行路由（/health、/auth/setup）错方法仍返回 405；
//   - interrupted 状态下 GET /auth/setup 返回 interrupted=true 且 POST /auth/setup 直接返回 409 setup_interrupted。
func TestP2HTTP_SetupModeMethodSymmetryAndInterruptedStatus(t *testing.T) {
	t.Parallel()
	sb := testkit.NewSandbox(t)
	ctrl := &stubSetupController{}
	ctrl.needsSetup.Store(true)

	srv := NewServer(Options{
		Setup:   ctrl,
		Storage: storage.Unsupported{Kind: storage.BackendSQLite, Reason: "setup_required"},
		WebRoot: sb.WebRoot,
	})
	h := srv.Handler()

	// 1. 错方法与预检对已注册业务/媒体路由均对称返回无 CORS/Allow 头的 503 setup_required。
	for _, tc := range []struct {
		method string
		path   string
		isV1   bool
	}{
		{http.MethodPost, "/v1/models", true},
		{http.MethodOptions, "/v1/models", true},
		{http.MethodGet, "/v1/images/generations", true},
		{http.MethodPost, "/auth/status", false},
		{http.MethodGet, "/auth/login", false},
		{http.MethodPost, "/images/2026/08/demo.png", false},
		{http.MethodOptions, "/images/2026/08/demo.png", false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Origin", "https://caller.example.test")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "setup_required") {
			t.Fatalf("setup-mode %s %s = %d %s, want 503 setup_required", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Allow") != "" {
			t.Fatalf("setup-mode %s %s leaked CORS/Allow headers: acao=%q allow=%q",
				tc.method, tc.path, rec.Header().Get("Access-Control-Allow-Origin"), rec.Header().Get("Allow"))
		}
		if tc.isV1 && !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("v1 %s %s must use OpenAI error envelope: %s", tc.method, tc.path, rec.Body.String())
		}
	}

	// 2. 非法媒体路径在首装态下全方法一致返 404 且无 CORS/Allow 头。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/images/"},
		{http.MethodOptions, "/images/"},
		{http.MethodPost, "/images/"},
		{http.MethodGet, "/images/notes.txt"},
		{http.MethodPost, "/images/..%2fsecret.png"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("setup-mode invalid media %s %s = %d %s, want 404", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Allow") != "" {
			t.Fatalf("invalid media %s %s leaked headers", tc.method, tc.path)
		}
	}

	// 3. 首装态允许访问的 /health 与 /auth/setup 遇到错方法仍返回 405。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/health"},
		{http.MethodDelete, "/auth/setup"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("allowed endpoint wrong method %s %s = %d, want 405", tc.method, tc.path, rec.Code)
		}
	}

	// 4. interrupted 状态下 NewServer 自动进入首装隔离态，GET /auth/setup 与 POST /auth/setup 严格按中断锁定语义响应。
	intSrv := NewServer(Options{
		Setup:   interruptedStubSetupController{},
		Storage: storage.Unsupported{Kind: storage.BackendSQLite, Reason: "setup_interrupted"},
		WebRoot: sb.WebRoot,
	})
	intH := intSrv.Handler()

	getRec := httptest.NewRecorder()
	intH.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"interrupted":true`) ||
		!strings.Contains(getRec.Body.String(), `"installed":false`) {
		t.Fatalf("interrupted GET /auth/setup = %d %s", getRec.Code, getRec.Body.String())
	}

	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup", strings.NewReader(`{}`))
	postReq.Host = "127.0.0.1"
	postReq.Header.Set("Origin", "http://127.0.0.1")
	postRec := httptest.NewRecorder()
	intH.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusConflict || !strings.Contains(postRec.Body.String(), "setup_interrupted") {
		t.Fatalf("interrupted POST /auth/setup = %d %s, want 409 setup_interrupted", postRec.Code, postRec.Body.String())
	}
}
