package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
)

type cachedAdminSession struct {
	cookie    *http.Cookie
	csrfToken string
}

var testAdminSessionCache sync.Map

func sessionCacheKey(t testing.TB, password string) string {
	return fmt.Sprintf("%p:%s", t, password)
}

func isSessionValidOnHandler(handler http.Handler, cookie *http.Cookie) bool {
	if handler == nil || cookie == nil {
		return false
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return false
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		return false
	}
	authed, _ := payload["authenticated"].(bool)
	return authed
}

// loginAdminTestSession 通过真实 POST /auth/login 获取管理员会话 Cookie 与 X-CSRF-Token。
func loginAdminTestSession(t testing.TB, handler http.Handler, password string) (*http.Cookie, string) {
	t.Helper()
	cookie, csrf, ok := tryLoginAdminTestSession(t, handler, password)
	if !ok {
		t.Fatalf("loginAdminTestSession failed for password (len=%d)", len(password))
	}
	return cookie, csrf
}

func tryLoginAdminTestSession(t testing.TB, handler http.Handler, password string) (*http.Cookie, string, bool) {
	t.Helper()
	if handler == nil || strings.TrimSpace(password) == "" {
		return nil, "", false
	}
	cacheKey := sessionCacheKey(t, password)
	if cached, ok := testAdminSessionCache.Load(cacheKey); ok {
		for _, entry := range cached.([]cachedAdminSession) {
			if isSessionValidOnHandler(handler, entry.cookie) {
				return entry.cookie, entry.csrfToken, true
			}
		}
	}

	bodyBytes, err := json.Marshal(map[string]any{"password": password})
	if err != nil {
		return nil, "", false
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(bodyBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	// 使用独立测试来源 IP 避免干扰测试自身的登录失败限流用例。
	loginReq.RemoteAddr = "127.254.254.1:50000"
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		return nil, "", false
	}

	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.HttpOnly && strings.TrimSpace(c.Value) != "" {
			sessionCookie = c
			break
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(loginRec.Body.Bytes(), &payload); err != nil {
		return nil, "", false
	}
	csrfToken, _ := payload["csrf_token"].(string)
	if sessionCookie == nil || strings.TrimSpace(csrfToken) == "" {
		return nil, "", false
	}

	entry := cachedAdminSession{cookie: sessionCookie, csrfToken: csrfToken}
	var entries []cachedAdminSession
	if prev, ok := testAdminSessionCache.Load(cacheKey); ok {
		entries = append(entries, prev.([]cachedAdminSession)...)
	}
	entries = append(entries, entry)
	testAdminSessionCache.Store(cacheKey, entries)
	t.Cleanup(func() {
		testAdminSessionCache.Delete(cacheKey)
	})
	return sessionCookie, csrfToken, true
}

// attachAdminSession 为已构造的请求登录并附加有效管理员会话 Cookie（写请求自动附加 X-CSRF-Token）。
func attachAdminSession(t testing.TB, handler http.Handler, req *http.Request, adminPassword string) {
	t.Helper()
	cookie, csrfToken := loginAdminTestSession(t, handler, adminPassword)
	req.AddCookie(cookie)
	if auth.IsMutatingMethod(req.Method) {
		req.Header.Set(auth.CSRFHeaderName, csrfToken)
	}
}

// attachCredentialForAdminRouteTest 供管理接口测试复用：
//   - credential 为空：不附加凭据；
//   - credential 以 "sk-" 开头或无法登录管理员会话：作为 Authorization: Bearer 附加（用于验证 API Key / 错误凭据被管理接口 401 拒绝）；
//   - credential 可成功登录 POST /auth/login：附加真实管理员会话 Cookie 与（写请求）X-CSRF-Token。
func attachCredentialForAdminRouteTest(t testing.TB, handler http.Handler, req *http.Request, credential string) {
	t.Helper()
	if credential == "" {
		return
	}
	if !strings.HasPrefix(credential, "sk-") {
		if cookie, csrfToken, ok := tryLoginAdminTestSession(t, handler, credential); ok {
			req.AddCookie(cookie)
			if auth.IsMutatingMethod(req.Method) {
				req.Header.Set(auth.CSRFHeaderName, csrfToken)
			}
			return
		}
	}
	req.Header.Set("Authorization", "Bearer "+credential)
}

// newAdminAuthedRequest 创建携带真实管理员会话 Cookie（及写方法 X-CSRF-Token）的测试请求。
func newAdminAuthedRequest(t testing.TB, handler http.Handler, adminPassword, method, target string, body io.Reader) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, target, body)
	attachCredentialForAdminRouteTest(t, handler, req, adminPassword)
	return req
}

// authUsersRequest 兼容既有管理写测试辅助函数签名，底层通过 POST /auth/login 会话 Cookie + CSRF 发送请求。
func authUsersRequest(t *testing.T, handler http.Handler, method, target, credential, body string) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req := newAdminAuthedRequest(t, handler, credential, method, target, bodyReader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeAuthResult(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON (status=%d body=%q): %v", rec.Code, rec.Body.String(), err)
	}
	return payload
}
