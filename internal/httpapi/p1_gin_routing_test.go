package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// TestP1Gin_Q1_CORSPolicyAndPreflightBoundaries 验证 P1-Q1 / D-03：
//   - 业务 API 与私有媒体允许无 Cookie 跨域，显式放行必要头；有效 OPTIONS 不需密钥且不触发出站/计量；
//   - 业务错误响应（400/401/403/405）同样保留 CORS 头供浏览器客户端读取；
//   - 管理与认证接口仅同源（无 Allow-Origin 头，OPTIONS 返回 405）；
//   - 未知/已删后端路径发 OPTIONS 一律返回 JSON 404（绝不无条件返回 204）；
//   - 跨源媒体请求严禁借管理员 Cookie 读图。
func TestP1Gin_Q1_CORSPolicyAndPreflightBoundaries(t *testing.T) {
	fx := newP5HTTPFixture(t)

	// 先由 vivifyKey 生成一张图，获取受保护原图相对路径并同步写入缩略图。
	genReq := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"cors media seed","response_format":"url"}`))
	genReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	genReq.Header.Set("Origin", "https://draw.example.com")
	genRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusOK {
		t.Fatalf("seed generate = %d body=%s", genRec.Code, genRec.Body.String())
	}
	if got := genRec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("v1 generate Allow-Origin = %q, want *", got)
	}
	if cred := genRec.Header().Get("Access-Control-Allow-Credentials"); cred != "" {
		t.Fatalf("v1 generate must not set Allow-Credentials, got %q", cred)
	}
	var genBody struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(genRec.Body.Bytes(), &genBody); err != nil || len(genBody.Data) != 1 {
		t.Fatalf("parse seed generate body: %s", genRec.Body.String())
	}
	idx := strings.Index(genBody.Data[0].URL, "/images/")
	if idx < 0 {
		t.Fatalf("unexpected image url: %s", genBody.Data[0].URL)
	}
	imagePath := genBody.Data[0].URL[idx:]
	hitsBeforePreflight := fx.outboundHits.Load()

	// 1. 合法业务预检（规范路径与单尾斜杠别名）：不带 API Key 返回 204、零出站、显式允许头且带 Request-ID。
	preflightCases := []struct {
		path      string
		reqMethod string
		wantAllow string
	}{
		{"/v1/models", "GET", "GET, HEAD, OPTIONS"},
		{"/v1/models/", "HEAD", "GET, HEAD, OPTIONS"},
		{"/v1/images/generations", "POST", "POST, OPTIONS"},
		{"/v1/images/generations/", "POST", "POST, OPTIONS"},
		{"/v1/images/edits", "POST", "POST, OPTIONS"},
		{"/v1/images/edits/", "POST", "POST, OPTIONS"},
		{"/health", "GET", "GET, HEAD, OPTIONS"},
		{imagePath, "GET", "GET, HEAD, OPTIONS"},
	}
	for _, tc := range preflightCases {
		req := httptest.NewRequest(http.MethodOptions, tc.path, nil)
		req.Header.Set("Origin", "https://draw.example.com")
		req.Header.Set("Access-Control-Request-Method", tc.reqMethod)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS %s (%s) = %d body=%s, want 204", tc.path, tc.reqMethod, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("OPTIONS %s missing Allow-Origin=*", tc.path)
		}
		if rec.Header().Get("Access-Control-Allow-Methods") != tc.wantAllow {
			t.Fatalf("OPTIONS %s Allow-Methods = %q, want %q", tc.path, rec.Header().Get("Access-Control-Allow-Methods"), tc.wantAllow)
		}
		if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("OPTIONS %s must not set Allow-Credentials", tc.path)
		}
		if rec.Header().Get("X-Request-ID") == "" || rec.Header().Get("X-Trace-ID") == "" {
			t.Fatalf("OPTIONS %s missing trace/request IDs", tc.path)
		}
		if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Access-Control-Request-Method") {
			t.Fatalf("OPTIONS %s Vary = %q, want Access-Control-Request-Method", tc.path, vary)
		}
		if strings.HasPrefix(tc.path, "/v1/") {
			ah := rec.Header().Get("Access-Control-Allow-Headers")
			for _, need := range []string{"*", "Authorization", "Content-Type", "Idempotency-Key"} {
				if !strings.Contains(ah, need) {
					t.Fatalf("OPTIONS %s Allow-Headers=%q missing %q", tc.path, ah, need)
				}
			}
		}
		if tc.path == "/health" {
			ah := rec.Header().Get("Access-Control-Allow-Headers")
			for _, need := range []string{"X-Request-ID", "X-Trace-ID"} {
				if !strings.Contains(ah, need) {
					t.Fatalf("OPTIONS /health Allow-Headers=%q missing %q", ah, need)
				}
			}
		}
	}
	// W-2：模拟浏览器端官方 OpenAI JS/TS SDK 预检携带 x-stainless-* 扩展头，预检放行 204 且同时允许 * 与 Authorization。
	sdkPre := httptest.NewRequest(http.MethodOptions, "/v1/images/generations", nil)
	sdkPre.Header.Set("Origin", "https://studio.example.com")
	sdkPre.Header.Set("Access-Control-Request-Method", "POST")
	sdkPre.Header.Set("Access-Control-Request-Headers", "authorization, content-type, x-stainless-arch, x-stainless-lang, x-stainless-os")
	sdkPreRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(sdkPreRec, sdkPre)
	if sdkPreRec.Code != http.StatusNoContent ||
		!strings.Contains(sdkPreRec.Header().Get("Access-Control-Allow-Headers"), "*") ||
		!strings.Contains(sdkPreRec.Header().Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("OpenAI JS SDK preflight = %d Allow-Headers=%q", sdkPreRec.Code, sdkPreRec.Header().Get("Access-Control-Allow-Headers"))
	}
	if fx.outboundHits.Load() != hitsBeforePreflight {
		t.Fatalf("preflight triggered outbound calls: before=%d after=%d", hitsBeforePreflight, fx.outboundHits.Load())
	}

	// 2. 预检请求不允许的方法、空白方法头或多条重复方法头 → 一律 405（带 CORS 头与 Vary）（W-3）
	for _, acrmVals := range [][]string{
		{"DELETE"},
		{"   "},
		{"POST", "DELETE"},
		{"", "POST"},
		{"POST, DELETE"},
	} {
		badPre := httptest.NewRequest(http.MethodOptions, "/v1/images/generations", nil)
		badPre.Header.Set("Origin", "https://draw.example.com")
		for _, v := range acrmVals {
			badPre.Header.Add("Access-Control-Request-Method", v)
		}
		badPreRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(badPreRec, badPre)
		if badPreRec.Code != http.StatusMethodNotAllowed ||
			badPreRec.Header().Get("Access-Control-Allow-Origin") != "*" ||
			!strings.Contains(badPreRec.Header().Get("Vary"), "Access-Control-Request-Method") {
			t.Fatalf("disallowed preflight %v = %d origin=%q vary=%q",
				acrmVals, badPreRec.Code, badPreRec.Header().Get("Access-Control-Allow-Origin"), badPreRec.Header().Get("Vary"))
		}
	}

	// 3. 业务错误响应（未鉴权 401、未知模型 400、错误方法 405）同样附带 CORS 头供浏览器客户端读取。
	for _, errCase := range []struct {
		name       string
		method     string
		path       string
		bearer     string
		body       string
		wantStatus int
	}{
		{"v1_401", http.MethodGet, "/v1/models", "", "", http.StatusUnauthorized},
		{"v1_400", http.MethodPost, "/v1/images/generations", fx.vivifyKey, `{"model":"unknown-model","prompt":"hi"}`, http.StatusBadRequest},
		{"v1_405", http.MethodDelete, "/v1/images/generations", fx.vivifyKey, "", http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(errCase.method, errCase.path, strings.NewReader(errCase.body))
		req.Header.Set("Origin", "https://draw.example.com")
		if errCase.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+errCase.bearer)
		}
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != errCase.wantStatus {
			t.Fatalf("%s status = %d, want %d", errCase.name, rec.Code, errCase.wantStatus)
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s missing Allow-Origin=* on error response", errCase.name)
		}
	}

	// 4. 管理接口与认证接口严格同源：不返回 Allow-Origin，OPTIONS 返回 405 而非 204。
	adminSameOriginPaths := []string{"/auth/status", "/auth/login", "/api/settings", "/api/accounts", "/api/keys"}
	for _, p := range adminSameOriginPaths {
		optReq := httptest.NewRequest(http.MethodOptions, p, nil)
		optReq.Header.Set("Origin", "https://evil.example.com")
		optRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(optRec, optReq)
		if optRec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("OPTIONS %s = %d body=%s, want 405", p, optRec.Code, optRec.Body.String())
		}
		if optRec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("OPTIONS %s must not expose Allow-Origin, got %q", p, optRec.Header().Get("Access-Control-Allow-Origin"))
		}
	}
	statusReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/settings", nil)
	statusRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK || statusRec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("GET /api/settings = %d Allow-Origin=%q", statusRec.Code, statusRec.Header().Get("Access-Control-Allow-Origin"))
	}

	// 5. 未知/已删后端路径及空媒体路径发 OPTIONS → 均返回 JSON 404，绝不无条件 204。
	for _, p := range []string{
		"/v1/chat/completions",
		"/api/register/start",
		"/health/",
		"/health/detail",
		"/images",
		"/images/",
		"/images/..%2fsecret.png",
		"/image-thumbnails",
		"/image-thumbnails/",
		"/public/uptime",
		"/version",
	} {
		req := httptest.NewRequest(http.MethodOptions, p, nil)
		req.Header.Set("Origin", "https://draw.example.com")
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("OPTIONS %s = %d body=%s, want 404", p, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("OPTIONS %s 404 must not expose Allow-Origin", p)
		}
	}

	// 5b. 非法/空/非图片扩展名媒体路径在 GET/HEAD/POST 下均统一返回无 Allow 与无 CORS 头的 JSON 404（HEAD 空体）（W-4）。
	for _, badMediaPath := range []string{
		"/images/",
		"/images/..%2fsecret.png",
		"/images/2026/08/24/a.png%20",
		"/images/2026/08/24/clip.mp4",
		"/image-thumbnails/",
		"/image-thumbnails/..%2fsecret.png",
		"/image-thumbnails/2026/08/24/a.png%20",
		"/image-thumbnails/2026/08/24/clip.mp4",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			req := httptest.NewRequest(method, badMediaPath, nil)
			req.Header.Set("Origin", "https://draw.example.com")
			rec := httptest.NewRecorder()
			fx.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s = %d body=%s, want 404", method, badMediaPath, rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Allow") != "" || rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("%s %s 404 leaked headers: Allow=%q CORS=%q", method, badMediaPath, rec.Header().Get("Allow"), rec.Header().Get("Access-Control-Allow-Origin"))
			}
			if method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s 404 must have empty body, got %d", badMediaPath, rec.Body.Len())
			}
		}
	}

	// 5c. HEAD 405 与 HEAD 503 响应必须返回 0 字节正文并带对应域 JSON Content-Type。
	headV1405 := httptest.NewRecorder()
	fx.handler.ServeHTTP(headV1405, httptest.NewRequest(http.MethodHead, "/v1/images/generations", nil))
	if headV1405.Code != http.StatusMethodNotAllowed || headV1405.Body.Len() != 0 ||
		!strings.Contains(headV1405.Header().Get("Content-Type"), "application/json") ||
		headV1405.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("HEAD /v1/images/generations 405 = %d len=%d ct=%q cors=%q",
			headV1405.Code, headV1405.Body.Len(), headV1405.Header().Get("Content-Type"), headV1405.Header().Get("Access-Control-Allow-Origin"))
	}
	headAuth405 := httptest.NewRecorder()
	fx.handler.ServeHTTP(headAuth405, httptest.NewRequest(http.MethodHead, "/auth/login", nil))
	if headAuth405.Code != http.StatusMethodNotAllowed || headAuth405.Body.Len() != 0 ||
		!strings.Contains(headAuth405.Header().Get("Content-Type"), "application/json") ||
		headAuth405.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("HEAD /auth/login 405 = %d len=%d ct=%q cors=%q",
			headAuth405.Code, headAuth405.Body.Len(), headAuth405.Header().Get("Content-Type"), headAuth405.Header().Get("Access-Control-Allow-Origin"))
	}
	unavailHealth := NewWithOptions(Options{})
	head503 := httptest.NewRecorder()
	unavailHealth.ServeHTTP(head503, httptest.NewRequest(http.MethodHead, "/health", nil))
	if head503.Code != http.StatusServiceUnavailable || head503.Body.Len() != 0 || !strings.Contains(head503.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("HEAD /health 503 = %d len=%d ct=%q", head503.Code, head503.Body.Len(), head503.Header().Get("Content-Type"))
	}

	// 6. 媒体跨域严禁借管理员 Cookie 读图：
	//    - 同源管理员 Cookie → 200
	//    - 跨源 Origin / 跨源 Referer / Sec-Fetch-Site: cross-site + 管理员 Cookie（无 API Key）→ 401
	//    - 跨源 Origin + 管理员 Cookie + 归属 API Key → 200；+ 非属主 API Key → 404
	cookie, _ := loginAdminTestSession(t, fx.handler, fx.adminSecret)

	sameOriginAdmin := httptest.NewRequest(http.MethodGet, imagePath, nil)
	sameOriginAdmin.Host = "gateway.local"
	sameOriginAdmin.Header.Set("Origin", "http://gateway.local")
	sameOriginAdmin.AddCookie(cookie)
	sameRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(sameRec, sameOriginAdmin)
	if sameRec.Code != http.StatusOK {
		t.Fatalf("same-origin admin GET %s = %d, want 200", imagePath, sameRec.Code)
	}
	// W-5：管理员 Cookie 放行分支严禁输出 Access-Control-Allow-Origin，且必须设置 Cross-Origin-Resource-Policy: same-origin，
	// 防止内网明文 HTTP 下同 IP 异端口网页通过 <img referrerpolicy="no-referrer"> 借 SameSite=Lax Cookie 嵌图。
	if gotCORS := sameRec.Header().Get("Access-Control-Allow-Origin"); gotCORS != "" {
		t.Fatalf("same-origin admin media must not expose Allow-Origin, got %q", gotCORS)
	}
	if corp := sameRec.Header().Get("Cross-Origin-Resource-Policy"); corp != "same-origin" {
		t.Fatalf("same-origin admin media CORP = %q, want same-origin", corp)
	}

	// 模拟内网明文 HTTP（无 Origin、无 Referer、无 Sec-Fetch-Site）仅凭 Cookie 访问时，同样强制带 CORP: same-origin 且无 CORS 头。
	lanPlainAdmin := httptest.NewRequest(http.MethodGet, imagePath, nil)
	lanPlainAdmin.Host = "192.168.1.50:8080"
	lanPlainAdmin.AddCookie(cookie)
	lanPlainRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(lanPlainRec, lanPlainAdmin)
	if lanPlainRec.Code != http.StatusOK ||
		lanPlainRec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
		lanPlainRec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("LAN plain HTTP admin media headers invalid: code=%d corp=%q cors=%q",
			lanPlainRec.Code, lanPlainRec.Header().Get("Cross-Origin-Resource-Policy"), lanPlainRec.Header().Get("Access-Control-Allow-Origin"))
	}

	for _, crossCase := range []struct {
		name string
		mut  func(r *http.Request)
	}{
		{"cross_origin", func(r *http.Request) { r.Header.Set("Origin", "https://thirdparty.example.com") }},
		{"null_origin", func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{"blank_origin", func(r *http.Request) { r.Header.Set("Origin", "   ") }},
		{"duplicate_origin", func(r *http.Request) {
			r.Header.Add("Origin", "http://gateway.local")
			r.Header.Add("Origin", "https://thirdparty.example.com")
		}},
		{"cross_referer", func(r *http.Request) { r.Header.Set("Referer", "https://thirdparty.example.com/page") }},
		{"duplicate_referer", func(r *http.Request) {
			r.Header.Add("Referer", "")
			r.Header.Add("Referer", "https://thirdparty.example.com/page")
		}},
		{"sec_fetch_cross_site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"sec_fetch_same_site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }},
		{"sec_fetch_unknown", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "unknown-value") }},
		{"sec_fetch_blank", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "   ") }},
		{"sec_fetch_duplicate", func(r *http.Request) {
			r.Header.Add("Sec-Fetch-Site", "same-origin")
			r.Header.Add("Sec-Fetch-Site", "cross-site")
		}},
	} {
		req := httptest.NewRequest(http.MethodGet, imagePath, nil)
		req.Host = "gateway.local"
		crossCase.mut(req)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with admin cookie only must be 401, got %d body=%s", crossCase.name, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" || rec.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("%s CORS headers invalid: origin=%q creds=%q", crossCase.name, rec.Header().Get("Access-Control-Allow-Origin"), rec.Header().Get("Access-Control-Allow-Credentials"))
		}
	}

	// 跨源 + 管理员 Cookie + 归属 API Key → 放行 200（保留 Allow-Origin: * 且不设 CORP: same-origin）；+ 非属主 API Key → 404
	crossOwner := httptest.NewRequest(http.MethodGet, imagePath, nil)
	crossOwner.Host = "gateway.local"
	crossOwner.Header.Set("Origin", "https://thirdparty.example.com")
	crossOwner.AddCookie(cookie)
	crossOwner.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	crossOwnerRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(crossOwnerRec, crossOwner)
	if crossOwnerRec.Code != http.StatusOK ||
		crossOwnerRec.Header().Get("Access-Control-Allow-Origin") != "*" ||
		crossOwnerRec.Header().Get("Cross-Origin-Resource-Policy") != "" {
		t.Fatalf("cross-origin owner API key GET = %d cors=%q corp=%q, want 200/*/<empty>",
			crossOwnerRec.Code, crossOwnerRec.Header().Get("Access-Control-Allow-Origin"), crossOwnerRec.Header().Get("Cross-Origin-Resource-Policy"))
	}

	crossOther := httptest.NewRequest(http.MethodGet, imagePath, nil)
	crossOther.Host = "gateway.local"
	crossOther.Header.Set("Origin", "https://thirdparty.example.com")
	crossOther.AddCookie(cookie)
	crossOther.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	crossOtherRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(crossOtherRec, crossOther)
	if crossOtherRec.Code != http.StatusNotFound {
		t.Fatalf("cross-origin non-owner API key (even with admin cookie) must be 404, got %d", crossOtherRec.Code)
	}
}

// TestP1Gin_Q3_TrailingSlashAliasesRedirectsAndIdempotency 验证 P1-Q3 / D-01 / D-02 / AC3：
//   - /health/ 及子路径、/images、/image-thumbnails 一律 JSON 404（HEAD 空体，无 301）；
//   - 部署前端时 GET/HEAD /index.html 为唯一 301 例外（Location: /，HEAD 空体）；
//   - 不扩展大小写纠正、双斜杠或未知路径；
//   - 合法 /v1/* 与 /api/* 单尾斜杠别名内部直配无跳转，动态参数不吞固定路径；
//   - 同一密钥 + 幂等键跨规范路径与单尾斜杠别名提交（JSON 与 multipart），共生成 1 次、计量 1 次。
func TestP1Gin_Q3_TrailingSlashAliasesRedirectsAndIdempotency(t *testing.T) {
	fx := newP5HTTPFixture(t)

	// 1. /health/、/health/sub、/images、/image-thumbnails、大小写错、双斜杠、/auth/login/ 全部 JSON 404 且无跳转。
	strict404 := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/health/"},
		{http.MethodHead, "/health/"},
		{http.MethodPost, "/health/"},
		{http.MethodGet, "/health/live"},
		{http.MethodGet, "/images"},
		{http.MethodHead, "/images"},
		{http.MethodGet, "/image-thumbnails"},
		{http.MethodHead, "/image-thumbnails"},
		{http.MethodGet, "/V1/Models"},
		{http.MethodGet, "/API/Accounts"},
		{http.MethodGet, "/v1/models//"},
		{http.MethodPost, "/v1/images/generations//"},
		{http.MethodGet, "/api//accounts"},
		{http.MethodGet, "/api/nonexistent/"},
		{http.MethodPost, "/auth/login/"},
		{http.MethodGet, "/index.html/"},
		{http.MethodHead, "/index.html/"},
		{http.MethodGet, "//index.html"},
		{http.MethodHead, "//index.html"},
		{http.MethodGet, "/./index.html"},
		{http.MethodGet, "/sub/../index.html"},
		{http.MethodGet, "/INDEX.HTML"},
		{http.MethodHead, "/INDEX.HTML"},
		{http.MethodGet, "/%69ndex.html"},
		{http.MethodGet, "/assets/app.js/"},
		{http.MethodHead, "/assets/app.js/"},
		{http.MethodGet, "//assets/app.js"},
		{http.MethodGet, "/./assets/app.js"},
		{http.MethodGet, "/ASSETS/APP.JS"},
		{http.MethodGet, "//dashboard"},
		{http.MethodGet, "/./dashboard"},
	}
	for _, tc := range strict404 {
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d loc=%q body=%q, want 404", tc.method, tc.path, rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
		if rec.Header().Get("Location") != "" {
			t.Fatalf("%s %s unexpected redirect Location=%q", tc.method, tc.path, rec.Header().Get("Location"))
		}
		if testkit.IsSPAShellBody(rec.Header().Get("Content-Type"), rec.Body.String()) {
			t.Fatalf("%s %s must not fall back to SPA HTML", tc.method, tc.path)
		}
		if tc.method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s 404 must return empty body, got %d bytes", tc.path, rec.Body.Len())
		}
	}

	// W-1：即使子目录下存在真实 sub/index.html 静态文件，ServeContent 也应直接返回 200 而绝不触发 http.ServeFile 的隐式 301 -> ./。
	if err := os.MkdirAll(filepath.Join(fx.sandbox.WebRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.sandbox.WebRoot, "sub", "index.html"), []byte("SUB_STATIC_DOC"), 0o644); err != nil {
		t.Fatal(err)
	}
	subRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(subRec, httptest.NewRequest(http.MethodGet, "/sub/index.html", nil))
	if subRec.Code != http.StatusOK || subRec.Header().Get("Location") != "" || subRec.Body.String() != "SUB_STATIC_DOC" {
		t.Fatalf("GET /sub/index.html = %d loc=%q body=%q, want 200 without implicit redirect",
			subRec.Code, subRec.Header().Get("Location"), subRec.Body.String())
	}

	// 2. 唯一 301 例外：部署前端时 GET/HEAD /index.html → 301 Location: /（带查询串时保留 ?RawQuery），HEAD 无正文。
	for _, tc := range []struct {
		target  string
		wantLoc string
	}{
		{"/index.html", "/"},
		{"/index.html?redirect=%2Fkeys&tab=1", "/?redirect=%2Fkeys&tab=1"},
	} {
		for _, m := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			fx.handler.ServeHTTP(rec, httptest.NewRequest(m, tc.target, nil))
			if rec.Code != http.StatusMovedPermanently {
				t.Fatalf("%s %s = %d, want 301", m, tc.target, rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != tc.wantLoc {
				t.Fatalf("%s %s Location = %q, want %q", m, tc.target, loc, tc.wantLoc)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
				t.Fatalf("%s %s Cache-Control = %q, want no-cache", m, tc.target, cc)
			}
			if m == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s must have empty body, got %d", tc.target, rec.Body.Len())
			}
		}
	}
	// 未部署前端（WebRoot == ""）时 /index.html 返回 JSON 404
	noWebHandler := NewWithOptions(Options{Storage: storage.Memory{}})
	noWebRec := httptest.NewRecorder()
	noWebHandler.ServeHTTP(noWebRec, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if noWebRec.Code != http.StatusNotFound {
		t.Fatalf("GET /index.html without WebRoot = %d, want 404", noWebRec.Code)
	}

	// 3. 合法 /v1 与 /api 单尾斜杠别名（含查询参数与动态路径参数）：无跳转、同语义。
	for _, path := range []string{"/v1/models", "/v1/models/", "/v1/models/?foo=bar"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" {
			t.Fatalf("GET %s = %d loc=%q body=%s", path, rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
	}
	// 错误方法在单尾斜杠别名上也返回 OpenAI 405（不返 404 也不跳转）
	alias405 := httptest.NewRecorder()
	fx.handler.ServeHTTP(alias405, httptest.NewRequest(http.MethodPost, "/v1/models/", nil))
	if alias405.Code != http.StatusMethodNotAllowed || !strings.Contains(alias405.Body.String(), `"error"`) {
		t.Fatalf("POST /v1/models/ = %d body=%s, want 405 OpenAI error", alias405.Code, alias405.Body.String())
	}
	// 单尾斜杠别名与规范路径保持一致的鉴权与 CSRF 边界（401 / 403）
	aliasAnonV1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(aliasAnonV1, httptest.NewRequest(http.MethodPost, "/v1/images/generations/", strings.NewReader(`{}`)))
	if aliasAnonV1.Code != http.StatusUnauthorized {
		t.Fatalf("anon POST /v1/images/generations/ = %d, want 401", aliasAnonV1.Code)
	}
	aliasAnonAPI := httptest.NewRecorder()
	fx.handler.ServeHTTP(aliasAnonAPI, httptest.NewRequest(http.MethodGet, "/api/accounts/", nil))
	if aliasAnonAPI.Code != http.StatusUnauthorized {
		t.Fatalf("anon GET /api/accounts/ = %d, want 401", aliasAnonAPI.Code)
	}
	aliasCookie, _ := loginAdminTestSession(t, fx.handler, fx.adminSecret)
	aliasNoCSRF := httptest.NewRequest(http.MethodPost, "/api/settings/", strings.NewReader(`{}`))
	aliasNoCSRF.AddCookie(aliasCookie)
	aliasNoCSRFRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(aliasNoCSRFRec, aliasNoCSRF)
	if aliasNoCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("no-CSRF POST /api/settings/ = %d, want 403", aliasNoCSRFRec.Code)
	}
	aliasCrossCh := httptest.NewRequest(http.MethodPost, "/v1/images/generations/", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"forbidden via slash"}`))
	aliasCrossCh.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	aliasCrossChRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(aliasCrossChRec, aliasCrossCh)
	if aliasCrossChRec.Code != http.StatusForbidden {
		t.Fatalf("cross-channel POST /v1/images/generations/ = %d, want 403", aliasCrossChRec.Code)
	}
	// 管理带查询串单尾斜杠与动态参数单尾斜杠，确认动态参数不吞固定路径
	adminAliasCases := []struct {
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{http.MethodGet, "/api/accounts/?source_type=chatgpt&page=1", "", http.StatusOK},
		{http.MethodGet, "/api/accounts/ids/", "", http.StatusOK},
		{http.MethodPost, "/api/accounts/acc-web-1/clear-cooldown/", "", http.StatusOK},
		{http.MethodPost, "/api/accounts/update/", `{}`, http.StatusServiceUnavailable},
		{http.MethodGet, "/api/keys/", "", http.StatusOK},
		{http.MethodPatch, "/api/keys/key-vivify/", `{"name":"Vivify Renamed"}`, http.StatusOK},
		{http.MethodPost, "/api/keys/key-vivify/rotate/", `{}`, http.StatusOK},
	}
	for _, tc := range adminAliasCases {
		req := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus || rec.Header().Get("Location") != "" {
			t.Fatalf("%s %s = %d loc=%q body=%s, want %d", tc.method, tc.path, rec.Code, rec.Header().Get("Location"), rec.Body.String(), tc.wantStatus)
		}
	}

	// 4. 关键 AC3 / Q3：同一密钥 + 同一 Idempotency-Key 分别发 POST /v1/images/generations 与 POST /v1/images/generations/
	//    → 均无重定向、均 200 且结果一致，上游出站总计严格 == 1，用量记账总计严格 == 1！
	hitsBeforeGen := fx.outboundHits.Load()
	genBodyStr := `{"model":"gpt-image-2.6","prompt":"same idempotency across trailing slash","response_format":"b64_json"}`
	reqGen1 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(genBodyStr))
	reqGen1.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	reqGen1.Header.Set("Idempotency-Key", "p1-q3-gen-slash-idem")
	recGen1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recGen1, reqGen1)
	if recGen1.Code != http.StatusOK || recGen1.Header().Get("Location") != "" {
		t.Fatalf("POST /v1/images/generations = %d body=%s", recGen1.Code, recGen1.Body.String())
	}

	reqGen2 := httptest.NewRequest(http.MethodPost, "/v1/images/generations/", strings.NewReader(genBodyStr))
	reqGen2.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	reqGen2.Header.Set("Idempotency-Key", "p1-q3-gen-slash-idem")
	recGen2 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recGen2, reqGen2)
	if recGen2.Code != http.StatusOK || recGen2.Header().Get("Location") != "" {
		t.Fatalf("POST /v1/images/generations/ = %d body=%s", recGen2.Code, recGen2.Body.String())
	}
	if recGen1.Body.String() != recGen2.Body.String() {
		t.Fatalf("trailing slash replay returned different payload")
	}
	if got := fx.outboundHits.Load() - hitsBeforeGen; got != 1 {
		t.Fatalf("cross-alias generations outbound hits = %d, want 1", got)
	}

	// 5. multipart POST /v1/images/edits 与 POST /v1/images/edits/ 同幂等键 → 共出站 1 次、计量 1 次！
	hitsBeforeEdit := fx.outboundHits.Load()
	refPNG := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 50, G: 100, B: 200, A: 255})
	buildEditReq := func(target string) *http.Request {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("model", "gpt-image-2.6")
		_ = mw.WriteField("prompt", "same multipart edit across trailing slash")
		_ = mw.WriteField("response_format", "b64_json")
		fw, _ := mw.CreateFormFile("image", "ref.png")
		_, _ = fw.Write(refPNG)
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, target, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
		req.Header.Set("Idempotency-Key", "p1-q3-edit-slash-idem")
		return req
	}
	recEdit1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recEdit1, buildEditReq("/v1/images/edits"))
	if recEdit1.Code != http.StatusOK || recEdit1.Header().Get("Location") != "" {
		t.Fatalf("POST /v1/images/edits = %d body=%s", recEdit1.Code, recEdit1.Body.String())
	}
	recEdit2 := httptest.NewRecorder()
	fx.handler.ServeHTTP(recEdit2, buildEditReq("/v1/images/edits/"))
	if recEdit2.Code != http.StatusOK || recEdit2.Header().Get("Location") != "" {
		t.Fatalf("POST /v1/images/edits/ = %d body=%s", recEdit2.Code, recEdit2.Body.String())
	}
	if recEdit1.Body.String() != recEdit2.Body.String() {
		t.Fatalf("trailing slash multipart edit replay returned different payload")
	}
	if got := fx.outboundHits.Load() - hitsBeforeEdit; got != 1 {
		t.Fatalf("cross-alias multipart edits outbound hits = %d, want 1", got)
	}

	// 核对持久化 channel_usage 恰好仅记录 2 条（1 次 generations + 1 次 edits）
	usageRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(usageRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/channel-usage?channel=chatgpt", nil))
	var usageResp struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(usageRec.Body.Bytes(), &usageResp); err != nil {
		t.Fatalf("decode usage: %v", err)
	}
	if usageResp.Total != 2 {
		t.Fatalf("chatgpt usage count = %d, want 2 (1 gen + 1 edit)", usageResp.Total)
	}

	// 6. AC3：经单尾斜杠路径 /v1/images/generations/ 发生提交后断连 → 转入 pending_verification，
	//    再用规范路径 /v1/images/generations 携同幂等键重放时直接拦截不重复出站！
	hitsBeforePending := fx.outboundHits.Load()
	fx.execHook = func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, &media.ProviderError{
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "simulated post-submit disconnect",
			UncertainAcceptance: true,
			Err:                 errors.New("eof"),
		}
	}
	pendReq1 := httptest.NewRequest(http.MethodPost, "/v1/images/generations/", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"disconnect via trailing slash"}`))
	pendReq1.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	pendReq1.Header.Set("Idempotency-Key", "p1-q3-disconnect-slash")
	pendRec1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(pendRec1, pendReq1)
	if pendRec1.Code != http.StatusBadGateway || !strings.Contains(pendRec1.Body.String(), media.ErrCodeVerificationPending) {
		t.Fatalf("disconnect via slash = %d body=%s, want 502 verification_pending", pendRec1.Code, pendRec1.Body.String())
	}
	// 用规范路径重放同一幂等键必须命中同一 pending_verification 账本，0 新增出站。
	pendReq2 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"disconnect via trailing slash"}`))
	pendReq2.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	pendReq2.Header.Set("Idempotency-Key", "p1-q3-disconnect-slash")
	pendRec2 := httptest.NewRecorder()
	fx.handler.ServeHTTP(pendRec2, pendReq2)
	fx.execHook = nil
	if pendRec2.Code != http.StatusConflict {
		t.Fatalf("replay pending via canonical path = %d body=%s, want 409", pendRec2.Code, pendRec2.Body.String())
	}
	if !strings.Contains(pendRec2.Body.String(), media.ErrCodeVerificationPending) {
		t.Fatalf("expected verification_pending on canonical replay, got %s", pendRec2.Body.String())
	}
	if got := fx.outboundHits.Load() - hitsBeforePending; got != 1 {
		t.Fatalf("pending disconnect replay across alias triggered extra outbound=%d, want 1", got)
	}
}

// TestP1Gin_C1_EncodedSlashParamDecodingAndAntiSmuggling 验证 C-1：
//   - 含 '/'、'+'、'%' 及中文的动态路径参数（如 DELETE /api/images/tags/:tag 与单尾斜杠别名）经 %2F 编码后精确命中并按 PathUnescape 还原；
//   - '+' 不会被 Gin QueryUnescape 误转为空格；
//   - 向 /api/keys/:id、/api/tasks/:id、/api/accounts/:id/* 注入 %2F 绝不跨子路由走私触发 rotate / cancel / clear-cooldown。
func TestP1Gin_C1_EncodedSlashParamDecodingAndAntiSmuggling(t *testing.T) {
	// 1. 含 '/'、'+'、'%2B'、'%' 及 UTF-8 中文的标签写入与 DELETE /api/images/tags/:tag（含单尾斜杠别名）精确删除闭环
	tagHandler, tagStore, _ := galleryWriteHTTPFixture(t)
	setReq := newAdminAuthedRequest(t, tagHandler, "test-admin", http.MethodPost, "/api/images/tags",
		strings.NewReader(`{"path":"2026/08/24/a.png","tags":["2026/holiday","c++20+hdr/v1","春节+2026/海报","100%"]}`))
	setRec := httptest.NewRecorder()
	tagHandler.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("POST /api/images/tags = %d body=%s", setRec.Code, setRec.Body.String())
	}

	for _, tc := range []struct {
		rawTag         string
		encodedSegment string
		trailingSlash  bool
	}{
		{"2026/holiday", url.PathEscape("2026/holiday"), false},
		{"c++20+hdr/v1", url.PathEscape("c++20+hdr/v1"), true},
		// 模拟前端 encodeURIComponent 将 '+' 编码为 '%2B'、'/' 编码为 '%2F' 及 UTF-8 中文编码
		{"春节+2026/海报", strings.ReplaceAll(url.PathEscape("春节+2026/海报"), "+", "%2B"), false},
		{"100%", url.PathEscape("100%"), false},
	} {
		target := "/api/images/tags/" + tc.encodedSegment
		if tc.trailingSlash {
			target += "/"
		}
		delReq := newAdminAuthedRequest(t, tagHandler, "test-admin", http.MethodDelete, target, nil)
		delRec := httptest.NewRecorder()
		tagHandler.ServeHTTP(delRec, delReq)
		if delRec.Code != http.StatusOK {
			t.Fatalf("DELETE %s = %d body=%s, want 200", target, delRec.Code, delRec.Body.String())
		}
		var payload struct {
			OK          bool `json:"ok"`
			RemovedFrom int  `json:"removed_from"`
		}
		if err := json.Unmarshal(delRec.Body.Bytes(), &payload); err != nil || !payload.OK || payload.RemovedFrom != 1 {
			t.Fatalf("DELETE %s payload=%s, want ok=true removed_from=1", target, delRec.Body.String())
		}
	}
	if remaining := tagStore.Get("2026/08/24/a.png"); len(remaining) != 0 {
		t.Fatalf("expected all 4 tags deleted, remaining=%v", remaining)
	}

	// 构造非法 RawPath 转义（%ZZ）时安全返回 400 JSON 错误，不崩溃不越界。
	badEscapeReq := newAdminAuthedRequest(t, tagHandler, "test-admin", http.MethodDelete, "/api/images/tags/placeholder", nil)
	badEscapeReq.URL.RawPath = "/api/images/tags/bad%ZZescape"
	badEscapeRec := httptest.NewRecorder()
	tagHandler.ServeHTTP(badEscapeRec, badEscapeReq)
	if badEscapeRec.Code != http.StatusBadRequest {
		t.Fatalf("malformed RawPath escape = %d body=%s, want 400", badEscapeRec.Code, badEscapeRec.Body.String())
	}

	// 2. 跨子路由参数走私防护：POST /api/keys/key-vivify%2Frotate 绝不能命中 /api/keys/:id/rotate 废止原密钥！
	fx := newP5HTTPFixture(t)
	smuggleRotate := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost,
		"/api/keys/key-vivify%2Frotate", strings.NewReader(`{"name":"Should Not Rotate Victim"}`))
	smuggleRotateRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(smuggleRotateRec, smuggleRotate)
	if smuggleRotateRec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/keys/key-vivify%%2Frotate = %d body=%s, want 404 on key id 'key-vivify/rotate'",
			smuggleRotateRec.Code, smuggleRotateRec.Body.String())
	}
	// 原 fx.vivifyKey 必须完好有效，未被误轮换废止！
	verifyKeyReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	verifyKeyReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	verifyKeyRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(verifyKeyRec, verifyKeyReq)
	if verifyKeyRec.Code != http.StatusOK {
		t.Fatalf("victim key-vivify broke after %%2Frotate smuggle probe: status=%d body=%s",
			verifyKeyRec.Code, verifyKeyRec.Body.String())
	}

	// 同理：/api/tasks/task-1%2Fcancel 仅匹配单段 :id（只允许 GET/HEAD → 405），/api/accounts/acc-web-1%2Fclear-cooldown 返回 404。
	smuggleCancel := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/tasks/task-1%2Fcancel", nil)
	smuggleCancelRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(smuggleCancelRec, smuggleCancel)
	if smuggleCancelRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/tasks/task-1%%2Fcancel = %d body=%s, want 405", smuggleCancelRec.Code, smuggleCancelRec.Body.String())
	}
	smuggleCooldown := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/accounts/acc-web-1%2Fclear-cooldown", nil)
	smuggleCooldownRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(smuggleCooldownRec, smuggleCooldown)
	if smuggleCooldownRec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/accounts/acc-web-1%%2Fclear-cooldown = %d body=%s, want 404", smuggleCooldownRec.Code, smuggleCooldownRec.Body.String())
	}
}

type panickingAccountsStorage struct {
	storage.Memory
	shouldPanic  *bool
	panicPayload string
}

func (p panickingAccountsStorage) LoadAccounts() []map[string]any {
	if p.shouldPanic != nil && *p.shouldPanic {
		panic(p.panicPayload)
	}
	return p.Memory.LoadAccounts()
}

// TestP1Gin_RecoverySanitizedAccessLogAndContextCancellation 在真实 NewServer(...).Handler() 生产路由链上验证：
//   - Panic Recovery 按路径域输出脱敏 500（/v1 保留业务 CORS + OpenAI error，/api 无 CORS + FastAPI detail，HEAD 空体）；
//   - 访问日志与恢复日志绝不记录查询串、明文凭据或 panic 载荷；
//   - Gin 引擎显式关闭 ForwardedByClientIP，且取消上下文与动态参数经生产 adaptHandler 无损透传。
func TestP1Gin_RecoverySanitizedAccessLogAndContextCancellation(t *testing.T) {
	logger := observability.NewLogger([]string{"debug", "info", "warning", "error"})
	adminPW := "secret-admin-pw-log-check"
	appKey := "sk-prod-panic-probe-key-7788"

	store, err := config.LoadFromMap(map[string]any{"auth-key": adminPW}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	var shouldPanicV1 bool
	var shouldPanicAdmin bool
	var sawCanceledCtx bool
	var sawKeyID string
	srv := NewServer(Options{
		Config: store,
		Logger: logger,
		Storage: panickingAccountsStorage{
			Memory: storage.Memory{
				AuthKeys: []map[string]any{
					testkit.SyntheticAPIKeyRecord("key-panic-probe", "Panic Probe", appKey, []string{"vivify"}, true),
				},
			},
			shouldPanic:  &shouldPanicAdmin,
			panicPayload: "boom secret-admin-panic-payload",
		},
		IPAccessPolicy: IPAccessPolicyFunc(func(ctx context.Context, keyID string) (IPAccessSnapshot, error) {
			sawCanceledCtx = ctx.Err() == context.Canceled
			sawKeyID = keyID
			if shouldPanicV1 {
				panic("boom secret-v1-panic-payload")
			}
			return IPAccessSnapshot{}, nil
		}),
	})
	if srv.engine.ForwardedByClientIP {
		t.Fatal("engine.ForwardedByClientIP must be explicitly false (N-2)")
	}
	prodHandler := srv.Handler()

	// 1. 验证访问日志不记录 RawQuery、Authorization 或 Cookie
	req := httptest.NewRequest(http.MethodGet, "/health?secret_token=sk-query-should-never-log", nil)
	req.Header.Set("Authorization", "Bearer sk-header-should-never-log")
	req.Header.Set("Cookie", "jovemage_session=cookie-should-never-log")
	rec := httptest.NewRecorder()
	prodHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health = %d", rec.Code)
	}

	// 2. 验证真实生产路由链上的取消上下文透传（GET /v1/models -> adaptHandler -> enforceBusinessIPAccess）
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil).WithContext(canceledCtx)
	cancelReq.Header.Set("Authorization", "Bearer "+appKey)
	cancelRec := httptest.NewRecorder()
	prodHandler.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK || !sawCanceledCtx || sawKeyID != "key-panic-probe" {
		t.Fatalf("production context propagation: code=%d canceled=%v keyID=%q", cancelRec.Code, sawCanceledCtx, sawKeyID)
	}

	// 3. 验证真实生产路由链上的 Panic Recovery（/v1 GET + HEAD 保留业务 CORS 且空体；/api GET + HEAD 无 CORS 且返回 detail）
	shouldPanicV1 = true
	v1GetReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	v1GetReq.Header.Set("Authorization", "Bearer "+appKey)
	pRec1 := httptest.NewRecorder()
	prodHandler.ServeHTTP(pRec1, v1GetReq)
	if pRec1.Code != http.StatusInternalServerError ||
		!strings.Contains(pRec1.Body.String(), `"error"`) ||
		strings.Contains(pRec1.Body.String(), "secret-v1-panic-payload") {
		t.Fatalf("production v1 panic recovery = %d body=%s", pRec1.Code, pRec1.Body.String())
	}
	if pRec1.Header().Get("Access-Control-Allow-Origin") != "*" || pRec1.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("production v1 panic recovery CORS headers invalid: origin=%q creds=%q",
			pRec1.Header().Get("Access-Control-Allow-Origin"), pRec1.Header().Get("Access-Control-Allow-Credentials"))
	}

	v1HeadReq := httptest.NewRequest(http.MethodHead, "/v1/models", nil)
	v1HeadReq.Header.Set("Authorization", "Bearer "+appKey)
	pRecHead := httptest.NewRecorder()
	prodHandler.ServeHTTP(pRecHead, v1HeadReq)
	if pRecHead.Code != http.StatusInternalServerError || pRecHead.Body.Len() != 0 || pRecHead.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("production v1 HEAD panic recovery = %d bodyLen=%d cors=%q",
			pRecHead.Code, pRecHead.Body.Len(), pRecHead.Header().Get("Access-Control-Allow-Origin"))
	}

	shouldPanicV1 = false
	shouldPanicAdmin = true
	adminGetReq := newAdminAuthedRequest(t, prodHandler, adminPW, http.MethodGet, "/api/channels", nil)
	pRec2 := httptest.NewRecorder()
	prodHandler.ServeHTTP(pRec2, adminGetReq)
	if pRec2.Code != http.StatusInternalServerError ||
		!strings.Contains(pRec2.Body.String(), `"detail"`) ||
		strings.Contains(pRec2.Body.String(), "secret-admin-panic-payload") ||
		pRec2.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("production api panic recovery = %d body=%s cors=%q",
			pRec2.Code, pRec2.Body.String(), pRec2.Header().Get("Access-Control-Allow-Origin"))
	}

	adminHeadReq := newAdminAuthedRequest(t, prodHandler, adminPW, http.MethodHead, "/api/channels", nil)
	pRecAdminHead := httptest.NewRecorder()
	prodHandler.ServeHTTP(pRecAdminHead, adminHeadReq)
	if pRecAdminHead.Code != http.StatusInternalServerError || pRecAdminHead.Body.Len() != 0 {
		t.Fatalf("production api HEAD panic recovery = %d bodyLen=%d", pRecAdminHead.Code, pRecAdminHead.Body.Len())
	}

	recsJSON, _ := json.Marshal(logger.Records(100))
	if !strings.Contains(string(recsJSON), "http_request") || !strings.Contains(string(recsJSON), "http_panic_recovered") {
		t.Fatalf("expected http_request and http_panic_recovered log records, got %s", string(recsJSON))
	}
	testkit.AssertNoSecrets(t, "gin access and panic logs", string(recsJSON),
		"sk-query-should-never-log",
		"sk-header-should-never-log",
		"cookie-should-never-log",
		"secret_token",
		appKey,
		"secret-v1-panic-payload",
		"secret-admin-panic-payload",
	)
}
