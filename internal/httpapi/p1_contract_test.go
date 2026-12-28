package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func p1StrictContract() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("JOVEMAGE_CONTRACT_STRICT")))
	return v == "1" || v == "true" || v == "yes"
}

func recordHTTPContractGap(t *testing.T, phase, code, detail string) {
	t.Helper()
	if p1StrictContract() {
		t.Errorf("[%s][%s] %s", phase, code, detail)
		return
	}
	t.Logf("[P1-BASELINE-GAP][%s][%s] %s", phase, code, detail)
}

type p1StorageReader struct {
	storage.Memory
	info storage.BackendInfo
}

func (r p1StorageReader) Backend() storage.BackendInfo {
	return r.info
}

type p1TestEnv struct {
	sandbox         *testkit.Sandbox
	upstream        *testkit.MockUpstream
	handler         http.Handler
	adminSecret     string
	vivifyOnlyKey   string
	legacyScopedKey string
	chatgptKey      string
	disabledKey     string
}

// newP1TestEnv 使用隔离沙箱与真实临时 WebRoot（含 index.html）构造 HTTP 服务，
// 以便真实暴露 SPA 兜底吞 404、健康检查泄露字段、身份混用与未挂载路由等基线问题。
func newP1TestEnv(t *testing.T, healthyStorage bool) *p1TestEnv {
	t.Helper()
	sb := testkit.NewSandbox(t)
	upstream := testkit.NewMockUpstream(t)

	adminSecret := "admin-password-p1-secret-9911"
	vivifyKey := "sk-app-vivify-only-secret-1122"
	legacyScopedKey := "sk-legacy-role-vivify-secret-7788"
	chatgptKey := "sk-app-chatgpt-only-secret-3344"
	disabledKey := "sk-app-disabled-secret-5566"

	store, err := config.LoadFromMap(map[string]any{
		"auth-key": adminSecret,
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("load isolated config: %v", err)
	}
	store.SetVersion("2.0.0-p1-test")

	statusLabel := "healthy"
	if !healthyStorage {
		statusLabel = "unhealthy"
	}
	memStorage := p1StorageReader{
		Memory: storage.Memory{
			Accounts: []map[string]any{
				{
					"id":           "acc-chatgpt-1",
					"source_type":  "web",
					"status":       "正常",
					"enabled":      true,
					"access_token": "chatgpt-upstream-token-secret-aaaa",
				},
				{
					"id":            "acc-vivify-1",
					"source_type":   "vivify",
					"status":        "正常",
					"enabled":       true,
					"access_token":  "vivify-upstream-token-secret-bbbb",
					"session_token": "vivify-session-secret-cccc",
				},
			},
			AuthKeys: []map[string]any{
				// 新契约：API Key 无 role 字段，仅代表独立应用调用凭据。
				testkit.SyntheticAPIKeyRecord("key-vivify", "Vivify App", vivifyKey, []string{"vivify"}, true),
				testkit.SyntheticAPIKeyRecord("key-chatgpt", "ChatGPT App", chatgptKey, []string{"chatgpt"}, true),
				testkit.SyntheticAPIKeyRecord("key-disabled", "Disabled App", disabledKey, []string{"chatgpt", "vivify"}, false),
				// 对照探针：即使存储记录带有历史 role=user 字段，也绝不允许登录后台、读管理 API 或跨渠道看模型。
				{
					"id":               "key-legacy-scoped",
					"name":             "Legacy Scoped App",
					"role":             "user",
					"key_hash":         testkit.SHA256Hex(legacyScopedKey),
					"allowed_channels": []string{"vivify"},
					"enabled":          true,
				},
			},
		},
		info: storage.BackendInfo{
			Type:    "json",
			OK:      healthyStorage,
			Status:  statusLabel,
			Details: map[string]any{"path": sb.DataDir},
		},
	}

	handler := NewWithOptions(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Calls:    observability.NewCallRecorder(),
		Storage:  memStorage,
		Channels: channels.Default(),
		WebRoot:  sb.WebRoot,
	})

	return &p1TestEnv{
		sandbox:         sb,
		upstream:        upstream,
		handler:         handler,
		adminSecret:     adminSecret,
		vivifyOnlyKey:   vivifyKey,
		legacyScopedKey: legacyScopedKey,
		chatgptKey:      chatgptKey,
		disabledKey:     disabledKey,
	}
}

func TestP1Contract_ThreeV1BusinessRoutesAndOpenAIErrorEnvelope(t *testing.T) {
	env := newP1TestEnv(t, true)

	for _, route := range channels.TargetV1Routes {
		var body []byte
		if route.Method == http.MethodPost {
			body = []byte(`{"model":"gpt-image-2","prompt":"a red cube"}`)
		}
		req := httptest.NewRequest(route.Method, route.Path, bytes.NewReader(body))
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)

		rawBody := rec.Body.String()
		if testkit.IsSPAShellBody(rec.Header().Get("Content-Type"), rawBody) {
			recordHTTPContractGap(t, "P2/P5", "R2_V1_ROUTE_FELL_BACK_TO_SPA",
				route.Method+" "+route.Path+" fell back to SPA index.html instead of API handler")
			continue
		}
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			recordHTTPContractGap(t, "P5", "R2_V1_ROUTE_NOT_MOUNTED",
				route.Method+" "+route.Path+" returned status "+http.StatusText(rec.Code)+" (route not mounted yet)")
			continue
		}
		// 无凭据访问任意已挂载 /v1 业务接口必须返回 401 OpenAI error 对象（R2 / R9 / AC3）。
		if rec.Code != http.StatusUnauthorized {
			recordHTTPContractGap(t, "P3/P5", "R9_UNAUTH_STATUS",
				route.Method+" "+route.Path+" without key returned non-401")
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s returned invalid JSON on 401: %v", route.Method, route.Path, err)
		}
		errObj, ok := payload["error"].(map[string]any)
		if !ok || errObj["type"] != "authentication_error" {
			recordHTTPContractGap(t, "P3/P5", "R2_OPENAI_ERROR_ENVELOPE",
				route.Method+" "+route.Path+" 401 response missing OpenAI authentication_error envelope")
		}
	}

	// GET /v1/models 使用 POST 访问时应返回 405，不得回落 SPA。
	badMethodReq := httptest.NewRequest(http.MethodPost, "/v1/models", bytes.NewReader([]byte(`{}`)))
	badMethodRec := httptest.NewRecorder()
	env.handler.ServeHTTP(badMethodRec, badMethodReq)
	if badMethodRec.Code != http.StatusMethodNotAllowed {
		recordHTTPContractGap(t, "P2/P5", "R2_METHOD_NOT_ALLOWED",
			"POST /v1/models did not return 405 Method Not Allowed")
	}
}

func TestP1Contract_RemovedRoutesReturnJSON404AndNeverSPA(t *testing.T) {
	env := newP1TestEnv(t, true)

	for _, probe := range channels.TargetRemovedRouteProbes {
		var body []byte
		if probe.Method == http.MethodPost {
			body = []byte(`{"model":"gpt-image-2","prompt":"test","messages":[{"role":"user","content":"hi"}]}`)
		}
		req := httptest.NewRequest(probe.Method, probe.Path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+env.adminSecret)
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)

		rawBody := rec.Body.String()
		testkit.AssertNoSecrets(t, probe.Method+" "+probe.Path, rawBody,
			env.adminSecret, env.vivifyOnlyKey, env.chatgptKey)

		if testkit.IsSPAShellBody(rec.Header().Get("Content-Type"), rawBody) {
			recordHTTPContractGap(t, "P2/P8", "SPA_FALLBACK_SWALLOWED_REMOVED_API",
				probe.Method+" "+probe.Path+" ["+probe.Category+"] returned HTML SPA index.html instead of JSON 404")
			continue
		}
		if rec.Code != http.StatusNotFound {
			recordHTTPContractGap(t, "P2/P3/P5/P8", "REMOVED_ROUTE_STILL_ACTIVE",
				probe.Method+" "+probe.Path+" ["+probe.Category+"] returned HTTP "+
					strings.TrimSpace(rec.Result().Status)+" instead of 404 Not Found")
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			recordHTTPContractGap(t, "P2", "REMOVED_ROUTE_NON_JSON_404",
				probe.Method+" "+probe.Path+" returned 404 without valid JSON body")
		}
	}

	if env.upstream.Count() != 0 {
		t.Fatalf("removed route negative probes must never trigger upstream traffic, got %d requests", env.upstream.Count())
	}
}

func TestP1Contract_MinimalHealthAndStaticFallbackBoundaries(t *testing.T) {
	// 1. 就绪状态：无论有无 ?format=json 或 Accept: text/html，均只能返回 200 {"status":"ok"}（R10 / AC10）。
	healthyEnv := newP1TestEnv(t, true)
	for _, target := range []struct {
		method string
		path   string
		accept string
	}{
		{method: http.MethodGet, path: "/health", accept: "text/html"},
		{method: http.MethodGet, path: "/health?format=json", accept: "application/json"},
		{method: http.MethodGet, path: "/health?detail=1&verbose=true", accept: "*/*"},
		{method: http.MethodHead, path: "/health", accept: "*/*"},
	} {
		req := httptest.NewRequest(target.method, target.path, nil)
		req.Header.Set("Accept", target.accept)
		rec := httptest.NewRecorder()
		healthyEnv.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			recordHTTPContractGap(t, "P2", "R10_HEALTH_READY_STATUS",
				target.method+" "+target.path+" returned non-200 when ready")
			continue
		}
		if target.method == http.MethodHead {
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD /health must return empty body, got %d bytes", rec.Body.Len())
			}
			continue
		}
		if testkit.IsSPAShellBody(rec.Header().Get("Content-Type"), rec.Body.String()) {
			recordHTTPContractGap(t, "P2", "R10_HEALTH_RETURNS_HTML",
				target.method+" "+target.path+" returned HTML instead of minimal JSON")
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			recordHTTPContractGap(t, "P2", "R10_HEALTH_INVALID_JSON",
				target.method+" "+target.path+" did not return JSON")
			continue
		}
		if len(payload) != 1 || payload["status"] != "ok" {
			recordHTTPContractGap(t, "P2", "R10_HEALTH_LEAKS_INTERNAL_FIELDS",
				target.path+" returned extra diagnostic fields beyond {\"status\":\"ok\"}")
		}
	}

	// 2. 存储不可用状态：必须返回 503 {"status":"unavailable"} 且不暴露路径或错误详情（R10 / AC10）。
	unhealthyEnv := newP1TestEnv(t, false)
	unhealthyReq := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	unhealthyRec := httptest.NewRecorder()
	unhealthyEnv.handler.ServeHTTP(unhealthyRec, unhealthyReq)
	testkit.AssertNoSecrets(t, "GET /health (unhealthy)", unhealthyRec.Body.String(), unhealthyEnv.sandbox.DataDir)
	if unhealthyRec.Code != http.StatusServiceUnavailable {
		recordHTTPContractGap(t, "P2", "R10_HEALTH_UNAVAILABLE_STATUS",
			"unhealthy /health returned "+unhealthyRec.Result().Status+" instead of 503 Service Unavailable")
	} else {
		var payload map[string]any
		if err := json.Unmarshal(unhealthyRec.Body.Bytes(), &payload); err != nil || len(payload) != 1 || payload["status"] != "unavailable" {
			recordHTTPContractGap(t, "P2", "R10_HEALTH_UNAVAILABLE_BODY",
				"unhealthy /health body must be exactly {\"status\":\"unavailable\"}")
		}
	}

	// 3. 缺失静态资源不得回落 index.html，合法前端入口与已存在静态资源正常返回。
	missingAssetReq := httptest.NewRequest(http.MethodGet, "/assets/missing-chunk.js", nil)
	missingAssetRec := httptest.NewRecorder()
	healthyEnv.handler.ServeHTTP(missingAssetRec, missingAssetReq)
	if missingAssetRec.Code != http.StatusNotFound || testkit.IsSPAShellBody(missingAssetRec.Header().Get("Content-Type"), missingAssetRec.Body.String()) {
		recordHTTPContractGap(t, "P2", "SPA_FALLBACK_SWALLOWED_MISSING_ASSET",
			"GET /assets/missing-chunk.js fell back to SPA index.html instead of 404")
	}

	existingAssetReq := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	existingAssetRec := httptest.NewRecorder()
	healthyEnv.handler.ServeHTTP(existingAssetRec, existingAssetReq)
	if existingAssetRec.Code != http.StatusOK || !strings.Contains(existingAssetRec.Body.String(), "jovemage") {
		t.Fatalf("existing static asset /assets/app.js failed: status=%d", existingAssetRec.Code)
	}

	spaRootReq := httptest.NewRequest(http.MethodGet, "/", nil)
	spaRootRec := httptest.NewRecorder()
	healthyEnv.handler.ServeHTTP(spaRootRec, spaRootReq)
	if spaRootRec.Code != http.StatusOK || !testkit.IsSPAShellBody(spaRootRec.Header().Get("Content-Type"), spaRootRec.Body.String()) {
		t.Fatalf("root SPA shell failed: status=%d", spaRootRec.Code)
	}
}

func TestP1Contract_CredentialSeparationAdminSessionVsAPIKeys(t *testing.T) {
	env := newP1TestEnv(t, true)

	// 1. 管理员密码 Bearer 不得用于调用 /v1/models（R8 / R9 / AC9）。
	adminOnV1Req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	adminOnV1Req.Header.Set("Authorization", "Bearer "+env.adminSecret)
	adminOnV1Rec := httptest.NewRecorder()
	env.handler.ServeHTTP(adminOnV1Rec, adminOnV1Req)
	if adminOnV1Rec.Code != http.StatusUnauthorized {
		recordHTTPContractGap(t, "P3", "R9_ADMIN_SECRET_ACCEPTED_ON_V1",
			"admin credential was accepted on GET /v1/models (must require independent application API Key)")
	}

	// 2. 无 role 字段的启用应用 API Key 应能调用 GET /v1/models，且只看到授权渠道（vivify）模型（R9 / AC9）。
	appModelsReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	appModelsReq.Header.Set("Authorization", "Bearer "+env.vivifyOnlyKey)
	appModelsRec := httptest.NewRecorder()
	env.handler.ServeHTTP(appModelsRec, appModelsReq)
	testkit.AssertNoSecrets(t, "GET /v1/models", appModelsRec.Body.String(),
		env.vivifyOnlyKey, env.adminSecret, "chatgpt-upstream-token-secret-aaaa", "vivify-upstream-token-secret-bbbb")
	if appModelsRec.Code != http.StatusOK {
		recordHTTPContractGap(t, "P3/P5", "R9_ROLELESS_API_KEY_REJECTED",
			"roleless application API key was rejected on GET /v1/models with "+appModelsRec.Result().Status)
	} else {
		var listPayload map[string]any
		if err := json.Unmarshal(appModelsRec.Body.Bytes(), &listPayload); err == nil {
			if items, ok := listPayload["data"].([]any); ok {
				for _, raw := range items {
					m, _ := raw.(map[string]any)
					id, _ := m["id"].(string)
					if id != "" && !strings.HasPrefix(strings.ToLower(id), "vivify-") {
						recordHTTPContractGap(t, "P5", "R9_V1_MODELS_IGNORES_CHANNEL_SCOPE",
							"vivify-only API key saw unauthorized model "+id+" in GET /v1/models")
						break
					}
				}
			}
		}
	}

	// 3. 已停用的 API Key 必须被 401 拒绝（R9 / AC9）。
	disabledReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	disabledReq.Header.Set("Authorization", "Bearer "+env.disabledKey)
	disabledRec := httptest.NewRecorder()
	env.handler.ServeHTTP(disabledRec, disabledReq)
	if disabledRec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled API key must return 401, got %d", disabledRec.Code)
	}

	// 4. 应用 API Key（含带历史 role=user 字段的调用密钥）绝不能登录后台、不能调用 /api/* 管理接口，且 /v1/models 必须遵守渠道授权范围（R8 / R9 / AC8 / AC9）。
	for _, callerKey := range []string{env.vivifyOnlyKey, env.legacyScopedKey} {
		appLoginReq := httptest.NewRequest(http.MethodPost, "/auth/login",
			bytes.NewReader([]byte(`{"password":"`+callerKey+`"}`)))
		appLoginReq.Header.Set("Content-Type", "application/json")
		appLoginReq.Header.Set("Authorization", "Bearer "+callerKey)
		appLoginRec := httptest.NewRecorder()
		env.handler.ServeHTTP(appLoginRec, appLoginReq)
		if appLoginRec.Code == http.StatusOK {
			recordHTTPContractGap(t, "P3", "R8_API_KEY_ALLOWED_TO_LOGIN",
				"application API key was allowed to succeed on POST /auth/login")
			break
		}
	}

	for _, callerKey := range []string{env.vivifyOnlyKey, env.legacyScopedKey} {
		appAdminReq := httptest.NewRequest(http.MethodGet, "/api/channels", nil)
		appAdminReq.Header.Set("Authorization", "Bearer "+callerKey)
		appAdminRec := httptest.NewRecorder()
		env.handler.ServeHTTP(appAdminRec, appAdminReq)
		if appAdminRec.Code == http.StatusOK {
			recordHTTPContractGap(t, "P3", "R8_API_KEY_ALLOWED_ON_ADMIN_API",
				"application API key was allowed to read GET /api/channels")
			break
		}
	}

	scopedModelsReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	scopedModelsReq.Header.Set("Authorization", "Bearer "+env.legacyScopedKey)
	scopedModelsRec := httptest.NewRecorder()
	env.handler.ServeHTTP(scopedModelsRec, scopedModelsReq)
	if scopedModelsRec.Code == http.StatusOK {
		var listPayload map[string]any
		if err := json.Unmarshal(scopedModelsRec.Body.Bytes(), &listPayload); err == nil {
			if items, ok := listPayload["data"].([]any); ok {
				for _, raw := range items {
					m, _ := raw.(map[string]any)
					id, _ := m["id"].(string)
					if id != "" && !strings.HasPrefix(strings.ToLower(id), "vivify-") {
						recordHTTPContractGap(t, "P5", "R9_V1_MODELS_IGNORES_CHANNEL_SCOPE",
							"vivify-only API key saw unauthorized model "+id+" in GET /v1/models")
						break
					}
				}
			}
		}
	}

	// 5. POST /auth/login 使用管理员密码提交 JSON 时应签发 HttpOnly 会话 Cookie，且存在 POST /auth/logout 与 /api/keys（R8 / R9）。
	adminLoginReq := httptest.NewRequest(http.MethodPost, "/auth/login",
		bytes.NewReader([]byte(`{"password":"`+env.adminSecret+`"}`)))
	adminLoginReq.Header.Set("Content-Type", "application/json")
	adminLoginRec := httptest.NewRecorder()
	env.handler.ServeHTTP(adminLoginRec, adminLoginReq)
	testkit.AssertNoSecrets(t, "POST /auth/login", adminLoginRec.Body.String(), env.adminSecret)
	cookies := adminLoginRec.Result().Cookies()
	hasHttpOnlySession := false
	for _, c := range cookies {
		if c.HttpOnly && strings.TrimSpace(c.Value) != "" {
			hasHttpOnlySession = true
			break
		}
	}
	if adminLoginRec.Code != http.StatusOK || !hasHttpOnlySession {
		recordHTTPContractGap(t, "P3", "R8_COOKIE_SESSION_LOGIN_MISSING",
			"POST /auth/login with JSON password did not establish an HttpOnly admin session cookie")
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	logoutRec := httptest.NewRecorder()
	env.handler.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code == http.StatusNotFound || testkit.IsSPAShellBody(logoutRec.Header().Get("Content-Type"), logoutRec.Body.String()) {
		recordHTTPContractGap(t, "P3", "R8_LOGOUT_ROUTE_MISSING",
			"POST /auth/logout is not mounted yet")
	}

	keysReq := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	keysRec := httptest.NewRecorder()
	env.handler.ServeHTTP(keysRec, keysReq)
	if keysRec.Code == http.StatusNotFound || testkit.IsSPAShellBody(keysRec.Header().Get("Content-Type"), keysRec.Body.String()) {
		recordHTTPContractGap(t, "P3", "R9_API_KEYS_ROUTE_MISSING",
			"GET /api/keys management endpoint is not mounted yet")
	}
}
