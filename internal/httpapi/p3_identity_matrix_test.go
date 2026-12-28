package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type p3MatrixEnv struct {
	sandbox   *testkit.Sandbox
	clock     *testkit.ManualClock
	store     *config.Store
	sessions  *auth.SessionManager
	keysRepo  *auth.APIKeyRepository
	reader    *storage.JSONReader
	writer    *storage.JSONWriter
	handler   http.Handler
	adminPass string
}

func newP3MatrixEnv(t *testing.T) *p3MatrixEnv {
	t.Helper()
	sb := testkit.NewSandbox(t)
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC))
	adminPass := "p3-initial-admin-pass-9001"

	cfgRaw := map[string]any{
		"auth-key": adminPass,
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}
	cfgBytes, err := json.MarshalIndent(cfgRaw, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sb.ConfigPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := config.Load(config.LoadOptions{
		Path:    sb.ConfigPath,
		Version: "2.0.0-p3",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatal(err)
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: sb.DataDir})
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"id": "acc-chatgpt", "source_type": "web", "status": "正常", "enabled": true, "access_token": "tok-chatgpt-secret"},
		{"id": "acc-vivify", "source_type": "vivify", "status": "正常", "enabled": true, "session_token": "tok-vivify-secret"},
	}); err != nil {
		t.Fatal(err)
	}

	_, authKeysPath, _ := writer.Paths()
	reg := channels.Default()
	sessions := auth.NewSessionManager(auth.SessionOptions{
		Now:              clock.Now,
		TTL:              2 * time.Hour,
		MaxLoginFailures: 5,
		LockoutWindow:    15 * time.Minute,
	})
	keysRepo := auth.NewKeyRepository(writer, reader, authKeysPath, reg, store.VerifyAdminPassword)

	handler := NewWithOptions(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Calls:    observability.NewCallRecorder(),
		Storage:  reader,
		Channels: reg,
		Sessions: sessions,
		Keys:     keysRepo,
		WebRoot:  sb.WebRoot,
	})

	return &p3MatrixEnv{
		sandbox:   sb,
		clock:     clock,
		store:     store,
		sessions:  sessions,
		keysRepo:  keysRepo,
		reader:    reader,
		writer:    writer,
		handler:   handler,
		adminPass: adminPass,
	}
}

func doP3Login(t *testing.T, handler http.Handler, password, remoteAddr string) (*httptest.ResponseRecorder, *http.Cookie, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"password": password})
	req := httptest.NewRequest(http.MethodPost, "http://console.test/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	csrf, _ := payload["csrf_token"].(string)
	return rec, sessionCookie, csrf
}

// TestP3IdentityMatrix_AdminSessionExpiryLogoutPasswordResetAndCSRF 完整验证 R8 / AC8：
// 单管理员登录、未登录不泄露版本、会话过期、退出、密码重置清空全部既有会话并落盘 PBKDF2 哈希删除明文 auth-key、CSRF 与同源校验。
func TestP3IdentityMatrix_AdminSessionExpiryLogoutPasswordResetAndCSRF(t *testing.T) {
	env := newP3MatrixEnv(t)

	// 1. 未登录 GET /auth/status：返回 200 {"ok":false,"authenticated":false}，绝不返回 version。
	statusRec := httptest.NewRecorder()
	env.handler.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "http://console.test/auth/status", nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /auth/status = %d", statusRec.Code)
	}
	statusMap := decodeAuthResult(t, statusRec)
	if statusMap["ok"] != false || statusMap["authenticated"] != false {
		t.Fatalf("unauthed status = %#v", statusMap)
	}
	if _, hasVer := statusMap["version"]; hasVer {
		t.Fatalf("unauthed /auth/status leaked version: %#v", statusMap)
	}

	// 2. POST /auth/login 拒绝仅携带 Authorization: Bearer 头登录。
	bearerOnlyLogin := httptest.NewRequest(http.MethodPost, "http://console.test/auth/login", nil)
	bearerOnlyLogin.Header.Set("Authorization", "Bearer "+env.adminPass)
	bearerLoginRec := httptest.NewRecorder()
	env.handler.ServeHTTP(bearerLoginRec, bearerOnlyLogin)
	if bearerLoginRec.Code == http.StatusOK {
		t.Fatalf("POST /auth/login accepted Authorization: Bearer without JSON password")
	}

	// 3. 正常登录两个独立浏览器会话 Session 1 与 Session 2。
	rec1, cookie1, csrf1 := doP3Login(t, env.handler, env.adminPass, "10.10.0.1:12345")
	if rec1.Code != http.StatusOK || cookie1 == nil || !cookie1.HttpOnly || csrf1 == "" {
		t.Fatalf("Session 1 login failed: code=%d cookie=%+v csrf=%q", rec1.Code, cookie1, csrf1)
	}
	testkit.AssertNoSecrets(t, "POST /auth/login", rec1.Body.String(), env.adminPass)

	rec2, cookie2, csrf2 := doP3Login(t, env.handler, env.adminPass, "10.10.0.2:12345")
	if rec2.Code != http.StatusOK || cookie2 == nil || csrf2 == "" {
		t.Fatalf("Session 2 login failed: code=%d", rec2.Code)
	}

	// 4. CSRF 与同源校验矩阵（针对 /api/settings 与 /auth/logout 写操作）：
	// 4a. 缺失 X-CSRF-Token → 403
	noCSRFReq := httptest.NewRequest(http.MethodPost, "http://console.test/api/settings", strings.NewReader(`{"image_retention_days":10}`))
	noCSRFReq.Host = "console.test"
	noCSRFReq.AddCookie(cookie1)
	noCSRFRec := httptest.NewRecorder()
	env.handler.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF expected 403, got %d body=%s", noCSRFRec.Code, noCSRFRec.Body.String())
	}

	// 4b. 错误 X-CSRF-Token（尝试用 Session 2 的 CSRF 配 Session 1 的 Cookie）→ 403
	mismatchCSRFReq := httptest.NewRequest(http.MethodPost, "http://console.test/api/settings", strings.NewReader(`{"image_retention_days":10}`))
	mismatchCSRFReq.Host = "console.test"
	mismatchCSRFReq.AddCookie(cookie1)
	mismatchCSRFReq.Header.Set(auth.CSRFHeaderName, csrf2)
	mismatchCSRFRec := httptest.NewRecorder()
	env.handler.ServeHTTP(mismatchCSRFRec, mismatchCSRFReq)
	if mismatchCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("mismatched session CSRF expected 403, got %d", mismatchCSRFRec.Code)
	}

	// 4c. 跨域 Origin → 403
	crossOriginReq := httptest.NewRequest(http.MethodPost, "http://console.test/api/settings", strings.NewReader(`{"image_retention_days":10}`))
	crossOriginReq.Host = "console.test"
	crossOriginReq.AddCookie(cookie1)
	crossOriginReq.Header.Set(auth.CSRFHeaderName, csrf1)
	crossOriginReq.Header.Set("Origin", "https://evil.attacker.example")
	crossOriginRec := httptest.NewRecorder()
	env.handler.ServeHTTP(crossOriginRec, crossOriginReq)
	if crossOriginRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin write expected 403, got %d", crossOriginRec.Code)
	}

	// 4d. 跨域 Referer → 403
	crossRefReq := httptest.NewRequest(http.MethodPost, "http://console.test/auth/logout", nil)
	crossRefReq.Host = "console.test"
	crossRefReq.AddCookie(cookie1)
	crossRefReq.Header.Set(auth.CSRFHeaderName, csrf1)
	crossRefReq.Header.Set("Referer", "http://evil.attacker.example/phish")
	crossRefRec := httptest.NewRecorder()
	env.handler.ServeHTTP(crossRefRec, crossRefReq)
	if crossRefRec.Code != http.StatusForbidden {
		t.Fatalf("cross-referer logout expected 403, got %d", crossRefRec.Code)
	}

	// 5. Session 1 正常退出登录：下发 MaxAge=-1 清除 Cookie，原 Cookie1 立即失效，Session 2 仍有效。
	logoutReq := httptest.NewRequest(http.MethodPost, "http://console.test/auth/logout", nil)
	logoutReq.Host = "console.test"
	logoutReq.AddCookie(cookie1)
	logoutReq.Header.Set(auth.CSRFHeaderName, csrf1)
	logoutReq.Header.Set("Origin", "http://console.test")
	logoutRec := httptest.NewRecorder()
	env.handler.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/logout = %d body=%s", logoutRec.Code, logoutRec.Body.String())
	}
	clearedCookie := false
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName && c.MaxAge < 0 {
			clearedCookie = true
		}
	}
	if !clearedCookie {
		t.Fatal("POST /auth/logout did not issue MaxAge=-1 clearing cookie")
	}

	afterLogoutAPI := httptest.NewRequest(http.MethodGet, "http://console.test/api/settings", nil)
	afterLogoutAPI.AddCookie(cookie1)
	afterLogoutRec := httptest.NewRecorder()
	env.handler.ServeHTTP(afterLogoutRec, afterLogoutAPI)
	if afterLogoutRec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie1 on /api/settings expected 401, got %d", afterLogoutRec.Code)
	}

	// 6. 会话 TTL 过期验证：再建 Session 3，推进时钟超过 2h TTL，Session 2 与 Session 3 全部过期 401。
	_, cookie3, _ := doP3Login(t, env.handler, env.adminPass, "10.10.0.3:12345")
	env.clock.Advance(2*time.Hour + time.Second)
	for idx, c := range []*http.Cookie{cookie2, cookie3} {
		expReq := httptest.NewRequest(http.MethodGet, "http://console.test/api/channels", nil)
		expReq.AddCookie(c)
		expRec := httptest.NewRecorder()
		env.handler.ServeHTTP(expRec, expReq)
		if expRec.Code != http.StatusUnauthorized {
			t.Fatalf("expired cookie[%d] expected 401, got %d", idx, expRec.Code)
		}
	}

	// 7. 管理员重置密码 POST /api/auth/password：成功后全部既有管理员会话（Session A & Session B）立即失效，
	// 磁盘 config.json 只保存 PBKDF2 admin_password_hash 且彻底移除明文 auth-key。
	_, sessACookie, sessACSRF := doP3Login(t, env.handler, env.adminPass, "10.10.0.10:1111")
	_, sessBCookie, _ := doP3Login(t, env.handler, env.adminPass, "10.10.0.11:2222")

	newPass := "p3-rotated-admin-pass-7788!"
	resetBody, _ := json.Marshal(map[string]any{
		"current_password": env.adminPass,
		"new_password":     newPass,
	})
	resetReq := httptest.NewRequest(http.MethodPost, "http://console.test/api/auth/password", bytes.NewReader(resetBody))
	resetReq.Host = "console.test"
	resetReq.AddCookie(sessACookie)
	resetReq.Header.Set(auth.CSRFHeaderName, sessACSRF)
	resetReq.Header.Set("Origin", "http://console.test")
	resetRec := httptest.NewRecorder()
	env.handler.ServeHTTP(resetRec, resetReq)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/password = %d body=%s", resetRec.Code, resetRec.Body.String())
	}

	// Session A 与并发的 Session B 均必须立即失效！
	for idx, oldC := range []*http.Cookie{sessACookie, sessBCookie} {
		checkReq := httptest.NewRequest(http.MethodGet, "http://console.test/api/keys", nil)
		checkReq.AddCookie(oldC)
		checkRec := httptest.NewRecorder()
		env.handler.ServeHTTP(checkRec, checkReq)
		if checkRec.Code != http.StatusUnauthorized {
			t.Fatalf("old session[%d] still valid after password reset: status=%d", idx, checkRec.Code)
		}
	}

	// 旧密码登录失败 401，新密码登录成功 200，且磁盘无明文密码与 auth-key。
	oldLoginRec, _, _ := doP3Login(t, env.handler, env.adminPass, "10.10.0.20:3333")
	if oldLoginRec.Code != http.StatusUnauthorized {
		t.Fatalf("old password still accepted after reset: %d", oldLoginRec.Code)
	}
	newLoginRec, _, _ := doP3Login(t, env.handler, newPass, "10.10.0.21:4444")
	if newLoginRec.Code != http.StatusOK {
		t.Fatalf("new password login failed: %d body=%s", newLoginRec.Code, newLoginRec.Body.String())
	}

	diskCfg, err := os.ReadFile(env.sandbox.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	testkit.AssertNoSecrets(t, "config.json after password reset", string(diskCfg), env.adminPass, newPass)
	if strings.Contains(string(diskCfg), "auth-key") || !strings.Contains(string(diskCfg), "admin_password_hash") {
		t.Fatalf("unexpected disk config after password reset: %s", diskCfg)
	}
}

// TestP3IdentityMatrix_LoginBruteForceRateLimiting 验证登录连续失败限流与可控时钟冷却恢复。
func TestP3IdentityMatrix_LoginBruteForceRateLimiting(t *testing.T) {
	env := newP3MatrixEnv(t)
	attackerAddr := "203.0.113.77:43210"
	normalAddr := "203.0.113.88:43210"

	// 连续 5 次错误密码均返回 401。
	for i := 1; i <= 5; i++ {
		rec, _, _ := doP3Login(t, env.handler, "wrong-attempt", attackerAddr)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d body=%s", i, rec.Code, rec.Body.String())
		}
	}

	// 第 6 次尝试（即使提交正确密码！）在 15 分钟冷却期内返回 429 rate_limited。
	lockedRec, _, _ := doP3Login(t, env.handler, env.adminPass, attackerAddr)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 rate_limited during lockout, got %d body=%s", lockedRec.Code, lockedRec.Body.String())
	}
	detail, _ := decodeAuthResult(t, lockedRec)["detail"].(map[string]any)
	if detail["code"] != "rate_limited" {
		t.Fatalf("expected code=rate_limited, got %#v", detail)
	}
	if lockedRec.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After header on 429")
	}

	// 另一客户端 IP 不受锁定影响。
	otherRec, _, _ := doP3Login(t, env.handler, env.adminPass, normalAddr)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("unrelated client IP blocked: %d", otherRec.Code)
	}

	// 推进时钟过 15 分钟冷却期后恢复可登录。
	env.clock.Advance(15*time.Minute + time.Second)
	recoveredRec, _, _ := doP3Login(t, env.handler, env.adminPass, attackerAddr)
	if recoveredRec.Code != http.StatusOK {
		t.Fatalf("login did not recover after lockout window: %d body=%s", recoveredRec.Code, recoveredRec.Body.String())
	}
}

// TestP3IdentityMatrix_APIKeysLifecycleScopeIsolationAndNonComplementaryCredentials 验证 R2, R8, R9 / AC8, AC9：
// /api/keys 全生命周期（创建一次性返回密钥、重放 409、已删渠道 400、用量摘要、独立停用、轮换保留稳定 ID 并使旧密钥立即失效）
// 以及完整凭据边界矩阵（Cookie 与 Bearer 互不补足）。
func TestP3IdentityMatrix_APIKeysLifecycleScopeIsolationAndNonComplementaryCredentials(t *testing.T) {
	env := newP3MatrixEnv(t)
	_, adminCookie, adminCSRF := doP3Login(t, env.handler, env.adminPass, "10.20.0.1:9000")

	adminReq := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *strings.Reader
		if body == "" {
			reader = strings.NewReader("")
		} else {
			reader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, "http://console.test"+path, reader)
		req.Host = "console.test"
		req.AddCookie(adminCookie)
		if auth.IsMutatingMethod(method) {
			req.Header.Set(auth.CSRFHeaderName, adminCSRF)
			req.Header.Set("Origin", "http://console.test")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. 传入已删除渠道或 role 字段创建密钥一律返回 400。
	for _, badBody := range []string{
		`{"name":"Bad1","allowed_channels":["firefly"]}`,
		`{"name":"Bad2","allowed_channels":["gptimage2"]}`,
		`{"name":"Bad3","allowed_channels":["elss"]}`,
		`{"name":"Bad4","allowed_channels":["tokshub"]}`,
		`{"name":"Bad5","allowed_channels":["unknown"]}`,
		`{"name":"BadRole","role":"admin"}`,
	} {
		badRec := adminReq(http.MethodPost, "/api/keys", badBody)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/keys with %s expected 400, got %d body=%s", badBody, badRec.Code, badRec.Body.String())
		}
	}

	// 2. 创建两把不同渠道范围的独立应用密钥 Key A (vivify) 与 Key B (chatgpt)。
	createARec := adminReq(http.MethodPost, "/api/keys", `{"name":"Vivify Service","allowed_channels":["vivify"],"idempotency_key":"k-a-1"}`)
	if createARec.Code != http.StatusOK {
		t.Fatalf("create Key A = %d body=%s", createARec.Code, createARec.Body.String())
	}
	createAPayload := decodeAuthResult(t, createARec)
	rawKeyA, _ := createAPayload["key"].(string)
	keyAItem, _ := createAPayload["item"].(map[string]any)
	keyAID, _ := keyAItem["id"].(string)
	if !strings.HasPrefix(rawKeyA, "sk-") || keyAID == "" {
		t.Fatalf("invalid created Key A: id=%q keyLen=%d", keyAID, len(rawKeyA))
	}

	// 同 idempotency_key 重放创建 → 409 secret_replay_unavailable，且绝不回显明文密钥。
	replayARec := adminReq(http.MethodPost, "/api/keys", `{"name":"Vivify Service","allowed_channels":["vivify"],"idempotency_key":"k-a-1"}`)
	if replayARec.Code != http.StatusConflict {
		t.Fatalf("replay create Key A expected 409, got %d body=%s", replayARec.Code, replayARec.Body.String())
	}
	testkit.AssertNoSecrets(t, "POST /api/keys replay", replayARec.Body.String(), rawKeyA)
	if detail, _ := decodeAuthResult(t, replayARec)["detail"].(map[string]any); detail["code"] != "secret_replay_unavailable" {
		t.Fatalf("expected secret_replay_unavailable, got %#v", detail)
	}

	createBRec := adminReq(http.MethodPost, "/api/keys", `{"name":"ChatGPT Service","allowed_channels":["chatgpt"]}`)
	if createBRec.Code != http.StatusOK {
		t.Fatalf("create Key B = %d body=%s", createBRec.Code, createBRec.Body.String())
	}
	createBPayload := decodeAuthResult(t, createBRec)
	rawKeyB, _ := createBPayload["key"].(string)
	keyBID, _ := createBPayload["item"].(map[string]any)["id"].(string)

	// 写入按 api_key_id 区分的独立用量记录，验证 GET /api/keys 的 usage_summary 隔离统计。
	if err := env.writer.SaveChannelUsage(context.Background(), []map[string]any{
		{"id": "u1", "api_key_id": keyAID, "channel": "vivify", "action": "image", "result": "success"},
		{"id": "u2", "api_key_id": keyAID, "channel": "vivify", "action": "image", "result": "success"},
		{"id": "u3", "extra": map[string]any{"api_key_id": keyAID}, "channel": "vivify", "action": "image", "result": "failed"},
		{"id": "u4", "api_key_id": keyBID, "channel": "chatgpt", "action": "image", "result": "success"},
	}); err != nil {
		t.Fatal(err)
	}

	listRec := adminReq(http.MethodGet, "/api/keys", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/keys = %d body=%s", listRec.Code, listRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "GET /api/keys", listRec.Body.String(), rawKeyA, rawKeyB, auth.HashKey(rawKeyA), auth.HashKey(rawKeyB))
	listItems, _ := decodeAuthResult(t, listRec)["items"].([]any)
	if len(listItems) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(listItems))
	}
	for _, rawItem := range listItems {
		m := rawItem.(map[string]any)
		for _, forbidden := range []string{"key", "key_hash", "role"} {
			if _, has := m[forbidden]; has {
				t.Fatalf("GET /api/keys leaked field %q: %#v", forbidden, m)
			}
		}
		summary := m["usage_summary"].(map[string]any)
		if m["id"] == keyAID {
			if summary["total_calls"] != float64(3) || summary["success_calls"] != float64(2) || summary["failed_calls"] != float64(1) {
				t.Fatalf("Key A usage_summary mismatch: %#v", summary)
			}
		} else if m["id"] == keyBID {
			if summary["total_calls"] != float64(1) || summary["success_calls"] != float64(1) || summary["failed_calls"] != float64(0) {
				t.Fatalf("Key B usage_summary mismatch: %#v", summary)
			}
		}
	}

	// 3. 验证 /v1/models 渠道范围隔离（Key A 只见 vivify，Key B 只见 chatgpt）。
	checkV1Models := func(bearer string) (*httptest.ResponseRecorder, []string) {
		req := httptest.NewRequest(http.MethodGet, "http://console.test/v1/models", nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		var ids []string
		if rec.Code == http.StatusOK {
			payload := decodeAuthResult(t, rec)
			for _, item := range payload["data"].([]any) {
				ids = append(ids, item.(map[string]any)["id"].(string))
			}
		}
		return rec, ids
	}

	recModelsA, modelsA := checkV1Models(rawKeyA)
	if recModelsA.Code != http.StatusOK || len(modelsA) == 0 {
		t.Fatalf("Key A /v1/models failed: code=%d models=%v", recModelsA.Code, modelsA)
	}
	for _, id := range modelsA {
		if !strings.HasPrefix(id, "vivify-") {
			t.Fatalf("Key A (vivify-only) saw unauthorized model %q", id)
		}
	}

	recModelsB, modelsB := checkV1Models(rawKeyB)
	if recModelsB.Code != http.StatusOK || len(modelsB) == 0 {
		t.Fatalf("Key B /v1/models failed: code=%d models=%v", recModelsB.Code, modelsB)
	}
	for _, id := range modelsB {
		if strings.HasPrefix(id, "vivify-") || strings.HasPrefix(id, "igly-") {
			t.Fatalf("Key B (chatgpt-only) saw unauthorized model %q", id)
		}
	}

	// 4. 凭据绝不互补矩阵核验：
	// 4a. 同时携带有效管理员会话 Cookie + 缺失 Bearer（或管理员密码 Bearer）访问 /v1/models → 必须 401 OpenAI authentication_error！
	for _, badBearer := range []string{"", env.adminPass, "sk-invalid"} {
		req := httptest.NewRequest(http.MethodGet, "http://console.test/v1/models", nil)
		req.AddCookie(adminCookie)
		if badBearer != "" {
			req.Header.Set("Authorization", "Bearer "+badBearer)
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("admin cookie + bearer(%d) on /v1/models must be 401, got %d body=%s", len(badBearer), rec.Code, rec.Body.String())
		}
		errObj, _ := decodeAuthResult(t, rec)["error"].(map[string]any)
		if errObj == nil || errObj["type"] != "authentication_error" {
			t.Fatalf("expected OpenAI authentication_error envelope, got %s", rec.Body.String())
		}
	}

	// 4b. 同时携带无效/过期管理 Cookie + 有效应用 Key A 访问管理接口 /api/keys → 必须 401！
	mixedAdminReq := httptest.NewRequest(http.MethodGet, "http://console.test/api/keys", nil)
	mixedAdminReq.AddCookie(&http.Cookie{Name: auth.DefaultSessionCookieName, Value: "expired-or-invalid-session"})
	mixedAdminReq.Header.Set("Authorization", "Bearer "+rawKeyA)
	mixedAdminRec := httptest.NewRecorder()
	env.handler.ServeHTTP(mixedAdminRec, mixedAdminReq)
	if mixedAdminRec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid cookie + valid API Key on /api/keys must return 401, got %d", mixedAdminRec.Code)
	}

	// 5. PATCH /api/keys/{id} 独立停用 Key A：Key A 立即 401，Key B 与管理员会话不受影响。
	disableRec := adminReq(http.MethodPatch, "/api/keys/"+keyAID, `{"enabled":false}`)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("PATCH disable Key A = %d body=%s", disableRec.Code, disableRec.Body.String())
	}
	if rec, _ := checkV1Models(rawKeyA); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled Key A expected 401, got %d", rec.Code)
	}
	if rec, _ := checkV1Models(rawKeyB); rec.Code != http.StatusOK {
		t.Fatalf("Key B affected by Key A disable: %d", rec.Code)
	}
	if statusCheck := adminReq(http.MethodGet, "/auth/status", ""); decodeAuthResult(t, statusCheck)["authenticated"] != true {
		t.Fatal("admin session affected by Key A disable")
	}

	// 重新启用 Key A，并执行轮换 POST /api/keys/{id}/rotate：
	// 稳定 ID 与历史 usage_summary 保持不变，旧凭据 rawKeyA 立即 401 失效，新凭据 rotatedKeyA 立即 200 可用。
	enableRec := adminReq(http.MethodPost, "/api/keys/"+keyAID, `{"enabled":true}`)
	if enableRec.Code != http.StatusOK {
		t.Fatalf("POST re-enable Key A = %d", enableRec.Code)
	}

	rotateRec := adminReq(http.MethodPost, "/api/keys/"+keyAID+"/rotate", `{}`)
	if rotateRec.Code != http.StatusOK {
		t.Fatalf("POST rotate Key A = %d body=%s", rotateRec.Code, rotateRec.Body.String())
	}
	rotatePayload := decodeAuthResult(t, rotateRec)
	rotatedKeyA, _ := rotatePayload["key"].(string)
	rotatedItem, _ := rotatePayload["item"].(map[string]any)
	if rotatedKeyA == "" || rotatedKeyA == rawKeyA {
		t.Fatal("rotate did not issue a distinct new secret")
	}
	if rotatedItem["id"] != keyAID {
		t.Fatalf("rotate changed stable key ID: got %v want %s", rotatedItem["id"], keyAID)
	}
	rotSummary, _ := rotatedItem["usage_summary"].(map[string]any)
	if rotSummary["total_calls"] != float64(3) {
		t.Fatalf("rotate lost historical usage_summary attribution: %#v", rotSummary)
	}
	if rec, _ := checkV1Models(rawKeyA); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old Key A secret still worked after rotate: %d", rec.Code)
	}
	if rec, _ := checkV1Models(rotatedKeyA); rec.Code != http.StatusOK {
		t.Fatalf("new rotated Key A secret failed: %d", rec.Code)
	}

	// 6. DELETE /api/keys/{id} 删除后新密钥立即 401 失效。
	delRec := adminReq(http.MethodDelete, "/api/keys/"+keyAID, "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE Key A = %d body=%s", delRec.Code, delRec.Body.String())
	}
	if rec, _ := checkV1Models(rotatedKeyA); rec.Code != http.StatusUnauthorized {
		t.Fatalf("deleted Key A still worked: %d", rec.Code)
	}
}

// TestP3IdentityMatrix_LegacyDeletedChannelKeyNeverProjectsNullOrEscalates 验证历史仅绑定已删渠道的密钥：
// GET /api/keys 投影为 "allowed_channels":[]（而非 null）、/v1/models 返回空列表、改名或表单回写 [] 绝不静默提权。
func TestP3IdentityMatrix_LegacyDeletedChannelKeyNeverEscalates(t *testing.T) {
	env := newP3MatrixEnv(t)
	legacyRawKey := "sk-legacy-firefly-scoped-99887766"
	if err := env.writer.SaveAuthKeys(context.Background(), []map[string]any{
		{
			"id":               "k-legacy-ff",
			"name":             "Firefly Only Client",
			"key_hash":         auth.HashKey(legacyRawKey),
			"key_prefix":       auth.MaskKeyPrefix(legacyRawKey),
			"enabled":          true,
			"allowed_channels": []any{"firefly"},
			"created_at":       "2026-01-01T00:00:00Z",
		},
	}); err != nil {
		t.Fatal(err)
	}

	_, adminCookie, adminCSRF := doP3Login(t, env.handler, env.adminPass, "10.30.0.1:9000")
	adminCall := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://console.test"+path, strings.NewReader(body))
		req.Host = "console.test"
		req.AddCookie(adminCookie)
		if auth.IsMutatingMethod(method) {
			req.Header.Set(auth.CSRFHeaderName, adminCSRF)
			req.Header.Set("Origin", "https://console.test")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /api/keys 必须输出 "allowed_channels":[]，绝不能是 null。
	listRec := adminCall(http.MethodGet, "/api/keys", "")
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"allowed_channels":[]`) {
		t.Fatalf("GET /api/keys expected allowed_channels:[], got %d body=%s", listRec.Code, listRec.Body.String())
	}

	// 2. HTTPS 下携带跨协议 Origin: http://console.test 的管理写请求必须被 403 拒绝。
	crossSchemeReq := httptest.NewRequest(http.MethodPatch, "https://console.test/api/keys/k-legacy-ff", strings.NewReader(`{"name":"CrossScheme"}`))
	crossSchemeReq.Host = "console.test"
	crossSchemeReq.AddCookie(adminCookie)
	crossSchemeReq.Header.Set(auth.CSRFHeaderName, adminCSRF)
	crossSchemeReq.Header.Set("Origin", "http://console.test")
	crossSchemeReq.Header.Set("Content-Type", "application/json")
	crossSchemeRec := httptest.NewRecorder()
	env.handler.ServeHTTP(crossSchemeRec, crossSchemeReq)
	if crossSchemeRec.Code != http.StatusForbidden {
		t.Fatalf("http Origin against https endpoint expected 403, got %d body=%s", crossSchemeRec.Code, crossSchemeRec.Body.String())
	}

	// 3. PATCH 仅改名不改变受限 0 渠道语义，/v1/models 仍返回 0 个模型。
	patchRec := adminCall(http.MethodPatch, "/api/keys/k-legacy-ff", `{"name":"Firefly Renamed"}`)
	if patchRec.Code != http.StatusOK || !strings.Contains(patchRec.Body.String(), `"allowed_channels":[]`) {
		t.Fatalf("PATCH rename = %d body=%s", patchRec.Code, patchRec.Body.String())
	}

	v1Req := httptest.NewRequest(http.MethodGet, "https://console.test/v1/models", nil)
	v1Req.Header.Set("Authorization", "Bearer "+legacyRawKey)
	v1Rec := httptest.NewRecorder()
	env.handler.ServeHTTP(v1Rec, v1Req)
	if v1Rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models = %d body=%s", v1Rec.Code, v1Rec.Body.String())
	}
	if models, _ := decodeAuthResult(t, v1Rec)["data"].([]any); len(models) != 0 {
		t.Fatalf("legacy deleted-only key leaked models after rename: %#v", models)
	}

	// 4. 表单若把 "allowed_channels":[] 原样回写，返回 400 拒绝静默扩大为全渠道。
	echoRec := adminCall(http.MethodPatch, "/api/keys/k-legacy-ff", `{"name":"Firefly Echo","allowed_channels":[]}`)
	if echoRec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH echoing [] onto zero-effective restricted key expected 400, got %d body=%s", echoRec.Code, echoRec.Body.String())
	}
}
