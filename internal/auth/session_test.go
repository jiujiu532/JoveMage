package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSessionManagerLifecycleExpiryAndRevokeAll(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	mgr := NewSessionManager(SessionOptions{
		Now: func() time.Time { return now },
		TTL: 30 * time.Minute,
	})

	sess1, err := mgr.CreateSession()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if len(sess1.ID) != 64 || len(sess1.CSRFToken) != 64 || sess1.ID == sess1.CSRFToken {
		t.Fatalf("unexpected session tokens: id=%d csrf=%d", len(sess1.ID), len(sess1.CSRFToken))
	}

	// 种下 Cookie 并校验属性：HttpOnly=true, Path=/, SameSite=Lax, HTTP 下 Secure=false, HTTPS 下 Secure=true。
	recHTTP := httptest.NewRecorder()
	reqHTTP := httptest.NewRequest(http.MethodPost, "http://console.local/auth/login", nil)
	mgr.SetSessionCookie(recHTTP, reqHTTP, sess1)
	cookiesHTTP := recHTTP.Result().Cookies()
	if len(cookiesHTTP) != 1 {
		t.Fatalf("cookies len = %d", len(cookiesHTTP))
	}
	c := cookiesHTTP[0]
	if c.Name != DefaultSessionCookieName || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Secure {
		t.Fatalf("HTTP cookie attributes mismatch: %+v", c)
	}

	recHTTPS := httptest.NewRecorder()
	reqHTTPS := httptest.NewRequest(http.MethodPost, "http://console.local/auth/login", nil)
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	mgr.SetSessionCookie(recHTTPS, reqHTTPS, sess1)
	if !recHTTPS.Result().Cookies()[0].Secure {
		t.Fatal("expected Secure=true when X-Forwarded-Proto is https")
	}

	recTLS := httptest.NewRecorder()
	reqTLS := httptest.NewRequest(http.MethodPost, "https://console.local/auth/login", nil)
	reqTLS.TLS = &tls.ConnectionState{}
	mgr.SetSessionCookie(recTLS, reqTLS, sess1)
	if !recTLS.Result().Cookies()[0].Secure {
		t.Fatal("expected Secure=true when r.TLS != nil")
	}

	// 有效期内 GET 请求通过，POST 请求需匹配 CSRF 与同源。
	authedGET := httptest.NewRequest(http.MethodGet, "http://console.local/api/settings", nil)
	authedGET.AddCookie(c)
	if _, identity, authErr := RequireAdminSession(mgr, authedGET); authErr != nil || identity.ID != "admin" {
		t.Fatalf("valid GET session rejected: err=%v identity=%+v", authErr, identity)
	}

	// 写请求缺失 X-CSRF-Token → 403。
	noCSRFPost := httptest.NewRequest(http.MethodPost, "http://console.local/api/settings", nil)
	noCSRFPost.Host = "console.local"
	noCSRFPost.AddCookie(c)
	if _, _, authErr := RequireAdminSession(mgr, noCSRFPost); authErr == nil || authErr.Status != http.StatusForbidden {
		t.Fatalf("missing CSRF must return 403, got %+v", authErr)
	}

	// 写请求跨域 Origin → 403（即使携带正确 CSRF）。
	crossOriginPost := httptest.NewRequest(http.MethodPost, "http://console.local/api/settings", nil)
	crossOriginPost.Host = "console.local"
	crossOriginPost.AddCookie(c)
	crossOriginPost.Header.Set(CSRFHeaderName, sess1.CSRFToken)
	crossOriginPost.Header.Set("Origin", "https://evil.attacker.test")
	if _, _, authErr := RequireAdminSession(mgr, crossOriginPost); authErr == nil || authErr.Status != http.StatusForbidden {
		t.Fatalf("cross-origin write must return 403, got %+v", authErr)
	}

	// 写请求跨域 Referer → 403。
	crossRefererPost := httptest.NewRequest(http.MethodPost, "http://console.local/api/settings", nil)
	crossRefererPost.Host = "console.local"
	crossRefererPost.AddCookie(c)
	crossRefererPost.Header.Set(CSRFHeaderName, sess1.CSRFToken)
	crossRefererPost.Header.Set("Referer", "http://console.local:9999/attack")
	if _, _, authErr := RequireAdminSession(mgr, crossRefererPost); authErr == nil || authErr.Status != http.StatusForbidden {
		t.Fatalf("cross-port referer write must return 403, got %+v", authErr)
	}

	// 同源 Origin + 正确 X-CSRF-Token → 通过。
	validPost := httptest.NewRequest(http.MethodPost, "http://console.local/api/settings", nil)
	validPost.Host = "console.local"
	validPost.AddCookie(c)
	validPost.Header.Set(CSRFHeaderName, sess1.CSRFToken)
	validPost.Header.Set("Origin", "http://console.local")
	if _, _, authErr := RequireAdminSession(mgr, validPost); authErr != nil {
		t.Fatalf("same-origin write with valid CSRF failed: %+v", authErr)
	}

	// 推进时钟至 TTL 到期 → 原 Cookie 立即 401。
	now = now.Add(30 * time.Minute)
	if _, _, authErr := RequireAdminSession(mgr, authedGET); authErr == nil || authErr.Status != http.StatusUnauthorized {
		t.Fatalf("expired session must return 401, got %+v", authErr)
	}

	// 新建两条会话，验证 RevokeSession 与 RevokeAll。
	sA, _ := mgr.CreateSession()
	sB, _ := mgr.CreateSession()
	mgr.RevokeSession(sA.ID)
	reqA := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	reqA.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: sA.ID})
	reqB := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	reqB.AddCookie(&http.Cookie{Name: DefaultSessionCookieName, Value: sB.ID})
	if _, ok := mgr.ValidateRequest(reqA); ok {
		t.Fatal("revoked session sA still valid")
	}
	if _, ok := mgr.ValidateRequest(reqB); !ok {
		t.Fatal("unrevoked session sB should remain valid")
	}

	mgr.RevokeAll()
	if _, ok := mgr.ValidateRequest(reqB); ok {
		t.Fatal("session sB must be invalidated after RevokeAll")
	}
}

func TestSessionManagerLoginRateLimitControllableClock(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	mgr := NewSessionManager(SessionOptions{
		Now:              func() time.Time { return now },
		MaxLoginFailures: 5,
		LockoutWindow:    10 * time.Minute,
	})

	src := "198.51.100.25"
	for i := 1; i <= 4; i++ {
		locked, _ := mgr.RecordLoginFailure(src)
		if locked {
			t.Fatalf("unexpected lockout at failure %d", i)
		}
		if _, allowed := mgr.CheckRateLimit(src); !allowed {
			t.Fatalf("should still allow at failure %d", i)
		}
	}

	// 第 5 次连续失败触发冷却锁定。
	locked, retryAfter := mgr.RecordLoginFailure(src)
	if !locked || retryAfter != 10*time.Minute {
		t.Fatalf("5th failure must lock for 10m: locked=%v retryAfter=%v", locked, retryAfter)
	}
	if rem, allowed := mgr.CheckRateLimit(src); allowed || rem != 10*time.Minute {
		t.Fatalf("expected rate limited for 10m, got allowed=%v rem=%v", allowed, rem)
	}

	// 其它客户端来源不受影响。
	if _, allowed := mgr.CheckRateLimit("198.51.100.99"); !allowed {
		t.Fatal("other client IP must not be locked")
	}

	// 推进 9 分钟仍在冷却窗口内。
	now = now.Add(9 * time.Minute)
	if rem, allowed := mgr.CheckRateLimit(src); allowed || rem != 1*time.Minute {
		t.Fatalf("at +9m expected 1m remaining, got allowed=%v rem=%v", allowed, rem)
	}

	// 推进满 10 分钟后自动解除锁定。
	now = now.Add(1 * time.Minute)
	if _, allowed := mgr.CheckRateLimit(src); !allowed {
		t.Fatal("lockout must expire after full window")
	}

	// 连续失败 3 次后成功登录重置计数。
	for i := 0; i < 3; i++ {
		mgr.RecordLoginFailure(src)
	}
	mgr.RecordLoginSuccess(src)
	for i := 0; i < 4; i++ {
		if locked, _ := mgr.RecordLoginFailure(src); locked {
			t.Fatalf("failure count was not reset after RecordLoginSuccess (iter %d)", i)
		}
	}
}

func TestVerifySameOriginRFC6454CrossSchemeAndPortMatrix(t *testing.T) {
	t.Parallel()

	mgr := NewSessionManager(SessionOptions{})
	sess, err := mgr.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: mgr.CookieName(), Value: sess.ID}

	cases := []struct {
		name            string
		targetURL       string
		host            string
		tls             bool
		forwardedProto  string
		origin          string
		referer         string
		wantAllowed     bool
	}{
		{
			name:        "https_rejects_http_same_host_implicit_port",
			targetURL:   "https://console.example.com/api/settings",
			host:        "console.example.com",
			tls:         true,
			origin:      "http://console.example.com",
			wantAllowed: false,
		},
		{
			name:        "https_rejects_http_explicit_port_443",
			targetURL:   "https://console.example.com/api/settings",
			host:        "console.example.com",
			tls:         true,
			origin:      "http://console.example.com:443",
			wantAllowed: false,
		},
		{
			name:           "https_behind_proxy_rejects_http_origin",
			targetURL:      "http://console.example.com/api/settings",
			host:           "console.example.com",
			forwardedProto: "https",
			origin:         "http://console.example.com",
			wantAllowed:    false,
		},
		{
			name:        "https_custom_port_rejects_http_same_custom_port",
			targetURL:   "https://console.example.com:8443/api/settings",
			host:        "console.example.com:8443",
			tls:         true,
			origin:      "http://console.example.com:8443",
			wantAllowed: false,
		},
		{
			name:        "https_rejects_http_referer",
			targetURL:   "https://console.example.com/api/settings",
			host:        "console.example.com",
			tls:         true,
			referer:     "http://console.example.com/admin",
			wantAllowed: false,
		},
		{
			name:        "http_rejects_https_same_host",
			targetURL:   "http://console.example.com/api/settings",
			host:        "console.example.com",
			origin:      "https://console.example.com",
			wantAllowed: false,
		},
		{
			name:        "https_allows_https_implicit_and_explicit_443",
			targetURL:   "https://console.example.com/api/settings",
			host:        "console.example.com",
			tls:         true,
			origin:      "https://console.example.com:443",
			wantAllowed: true,
		},
		{
			name:        "http_allows_http_explicit_80",
			targetURL:   "http://console.example.com/api/settings",
			host:        "console.example.com",
			origin:      "http://console.example.com:80",
			wantAllowed: true,
		},
		{
			name:        "https_custom_port_allows_exact_match",
			targetURL:   "https://console.example.com:8443/api/settings",
			host:        "console.example.com:8443",
			tls:         true,
			origin:      "https://console.example.com:8443",
			wantAllowed: true,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, tc.targetURL, nil)
			req.Host = tc.host
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			} else {
				req.TLS = nil
			}
			if tc.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.referer != "" {
				req.Header.Set("Referer", tc.referer)
			}
			req.AddCookie(cookie)
			req.Header.Set(CSRFHeaderName, sess.CSRFToken)

			_, _, authErr := RequireAdminSession(mgr, req)
			if tc.wantAllowed && authErr != nil {
				t.Fatalf("expected allowed, got err=%+v", authErr)
			}
			if !tc.wantAllowed && (authErr == nil || authErr.Status != http.StatusForbidden) {
				t.Fatalf("expected 403 Forbidden, got %+v", authErr)
			}
		})
	}
}

func TestVerifySameOriginAndCSRFRejectMultiValueAndBlankHeaders(t *testing.T) {
	t.Parallel()

	mgr := NewSessionManager(SessionOptions{})
	sess, err := mgr.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: mgr.CookieName(), Value: sess.ID}

	newBaseReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://console.example.com/api/settings", nil)
		req.Host = "console.example.com"
		req.AddCookie(cookie)
		req.Header.Set(CSRFHeaderName, sess.CSRFToken)
		return req
	}

	originRefererCases := []struct {
		name string
		mut  func(r *http.Request)
	}{
		{
			name: "blank_origin_header",
			mut:  func(r *http.Request) { r.Header.Set("Origin", "   ") },
		},
		{
			name: "null_origin_header",
			mut:  func(r *http.Request) { r.Header.Set("Origin", "null") },
		},
		{
			name: "origin_with_path_or_comma",
			mut:  func(r *http.Request) { r.Header.Set("Origin", "http://console.example.com, https://evil.test") },
		},
		{
			name: "duplicate_origin_blank_then_evil",
			mut: func(r *http.Request) {
				r.Header.Add("Origin", "")
				r.Header.Add("Origin", "https://evil.test")
			},
		},
		{
			name: "duplicate_origin_valid_then_evil",
			mut: func(r *http.Request) {
				r.Header.Add("Origin", "http://console.example.com")
				r.Header.Add("Origin", "https://evil.test")
			},
		},
		{
			name: "blank_referer_header",
			mut:  func(r *http.Request) { r.Header.Set("Referer", "   ") },
		},
		{
			name: "duplicate_referer_blank_then_evil",
			mut: func(r *http.Request) {
				r.Header.Add("Referer", "")
				r.Header.Add("Referer", "https://evil.test/page")
			},
		},
		{
			name: "duplicate_referer_valid_then_evil",
			mut: func(r *http.Request) {
				r.Header.Add("Referer", "http://console.example.com/admin")
				r.Header.Add("Referer", "https://evil.test/page")
			},
		},
	}

	for _, tc := range originRefererCases {
		req := newBaseReq()
		tc.mut(req)
		_, _, authErr := RequireAdminSession(mgr, req)
		if authErr == nil || authErr.Status != http.StatusForbidden {
			t.Fatalf("%s: expected 403 Forbidden, got %+v", tc.name, authErr)
		}
	}

	// 多条 X-CSRF-Token 头（含首条合法第二条伪造，或首条为空第二条合法）一律按 403 csrf_invalid 拒绝。
	for _, vals := range [][]string{
		{sess.CSRFToken, "forged-token"},
		{"", sess.CSRFToken},
		{sess.CSRFToken, sess.CSRFToken},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://console.example.com/api/settings", nil)
		req.Host = "console.example.com"
		req.Header.Set("Origin", "http://console.example.com")
		req.AddCookie(cookie)
		for _, v := range vals {
			req.Header.Add(CSRFHeaderName, v)
		}
		_, _, authErr := RequireAdminSession(mgr, req)
		if authErr == nil || authErr.Status != http.StatusForbidden {
			t.Fatalf("duplicate CSRF headers %v: expected 403, got %+v", vals, authErr)
		}
	}
}

func TestSessionManagerFailureMapBoundedEvictionAndExpirySweep(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	mgr := NewSessionManager(SessionOptions{
		Now:               func() time.Time { return now },
		MaxLoginFailures:  3,
		LockoutWindow:     10 * time.Minute,
		MaxFailureSources: 4,
	})

	// 先让暴力破解源进入 10 分钟锁定状态。
	for i := 0; i < 3; i++ {
		mgr.RecordLoginFailure("203.0.113.1")
	}
	if _, allowed := mgr.CheckRateLimit("203.0.113.1"); allowed {
		t.Fatal("expected 203.0.113.1 to be locked")
	}

	// 模拟 20 个随机源 IP 扫描，确保限流表严格有界（<= 4）且不会冲掉已锁定的攻击源。
	for i := 0; i < 20; i++ {
		now = now.Add(time.Second)
		mgr.RecordLoginFailure("198.51.100." + string(rune('a'+i)))
		mgr.mu.Lock()
		size := len(mgr.failures)
		mgr.mu.Unlock()
		if size > 4 {
			t.Fatalf("failures map exceeded MaxFailureSources=4: got %d", size)
		}
	}
	if _, allowed := mgr.CheckRateLimit("203.0.113.1"); allowed {
		t.Fatal("random IP scan evicted an actively locked brute-force source")
	}

	// 推进超过冷却窗口后写入新记录，过期记录应被整体清扫。
	now = now.Add(15 * time.Minute)
	mgr.RecordLoginFailure("192.0.2.99")
	mgr.mu.Lock()
	afterSweepSize := len(mgr.failures)
	mgr.mu.Unlock()
	if afterSweepSize != 1 {
		t.Fatalf("expected expired failure entries to be swept leaving 1 entry, got %d", afterSweepSize)
	}
}
