package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/color"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// TestP1BaselineGaps_All31HEADRoutesAndPartialCoverage 补齐 P0 登记的 31 条支持 HEAD 路由
// （重点覆盖 7 条零单测与 2 条局部覆盖），验证响应码、关键内容类型与空响应体不变量。
func TestP1BaselineGaps_All31HEADRoutesAndPartialCoverage(t *testing.T) {
	sb := testkit.NewSandbox(t)
	adminPassword := "p1-head-admin-secret-9001"
	keySecret := "sk-p1-head-key-owner-1111"
	otherSecret := "sk-p1-head-key-other-2222"

	cfgPath := sb.ConfigPath
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+adminPassword+`","channels":{"vivify":{"enabled":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Env: testkit.CleanEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{
		AccountsPath: filepath.Join(sb.DataDir, "accounts.json"),
		AuthKeysPath: filepath.Join(sb.DataDir, "auth_keys.json"),
	})
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{
			"id":                "acc-vivify-head",
			"source_type":       "vivify",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 50,
			"session_token":     "vivify-head-secret",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		testkit.SyntheticAPIKeyRecord("key-owner", "Owner", keySecret, []string{"vivify"}, true),
		testkit.SyntheticAPIKeyRecord("key-other", "Other", otherSecret, []string{"vivify"}, true),
	}); err != nil {
		t.Fatal(err)
	}

	// 准备受保护原图与缩略图
	imagesDir := filepath.Join(sb.DataDir, "images")
	thumbsDir := filepath.Join(sb.DataDir, "image_thumbnails")
	rel := "2026/12/27/head-test.png"
	pngBytes := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 12, G: 120, B: 220, A: 255})
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "12", "27"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(thumbsDir, "2026", "12", "27"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, filepath.FromSlash(rel)), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(thumbsDir, filepath.FromSlash(rel)+".png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	blobs, err := media.NewLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	thumbs, err := media.NewLocalBlobStore(thumbsDir)
	if err != nil {
		t.Fatal(err)
	}
	cat := media.NewMemoryCatalog()
	if err := cat.Upsert(media.MediaMetadata{
		Rel:   rel,
		Size:  int64(len(pngBytes)),
		Extra: map[string]any{"api_key_id": "key-owner"},
	}); err != nil {
		t.Fatal(err)
	}

	// 准备后台任务与实时监控调用记录
	tm := tasks.NewManager()
	restoreTask(t, tm, tasks.Snapshot{
		TaskID: "task-head-1",
		Type:   "probe",
		Status: tasks.StatusRunning,
		Total:  1,
	})
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{
		Endpoint:  "/v1/images/generations",
		Model:     "vivify-gpt-image-2",
		ChannelID: "vivify",
		Operation: "image",
	})
	started.Complete(http.StatusOK, nil)
	callSnap := calls.Snapshot()
	if len(callSnap) == 0 {
		t.Fatal("expected recorded call in CallRecorder")
	}
	callID := callSnap[0].CallID

	handler := NewWithOptions(Options{
		Config:     store,
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir}),
		Calls:      calls,
		Tasks:      tm,
		Media:      &media.Gallery{Catalog: cat, Blobs: blobs, Thumbnails: thumbs},
		BackupDir:  sb.BackupDir,
		DataDir:    sb.DataDir,
		ConfigPath: cfgPath,
		WebRoot:    sb.WebRoot,
	})

	// 1. 匿名 HEAD：/health、/auth/status（未登）、/、/assets/app.js、/accounts(SPA)、缺失静态与保留前缀
	anonCases := []struct {
		name       string
		path       string
		wantStatus int
		wantCT     string
	}{
		{"health", "/health", http.StatusOK, "application/json"},
		{"auth_status_unauthed", "/auth/status", http.StatusOK, "application/json"},
		{"spa_root", "/", http.StatusOK, "text/html"},
		{"static_asset", "/assets/app.js", http.StatusOK, ""},
		{"spa_deep_route", "/accounts", http.StatusOK, "text/html"},
		{"missing_static_404", "/assets/missing.js", http.StatusNotFound, "application/json"},
		{"reserved_api_404", "/api/nonexistent-head", http.StatusNotFound, "application/json"},
	}
	for _, tc := range anonCases {
		t.Run("anon_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, tc.path, nil))
			if rec.Code != tc.wantStatus {
				t.Fatalf("HEAD %s status = %d, want %d", tc.path, rec.Code, tc.wantStatus)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s must return empty body, got %d bytes", tc.path, rec.Body.Len())
			}
			if tc.wantCT != "" && !strings.Contains(rec.Header().Get("Content-Type"), tc.wantCT) {
				t.Fatalf("HEAD %s Content-Type = %q, want contains %q", tc.path, rec.Header().Get("Content-Type"), tc.wantCT)
			}
		})
	}

	// 2. 应用 API Key HEAD：/v1/models、/images/*、/image-thumbnails/*（含归属隔离与无凭据 401）
	keyCases := []struct {
		name       string
		path       string
		bearer     string
		wantStatus int
	}{
		{"v1_models_ok", "/v1/models", keySecret, http.StatusOK},
		{"v1_models_unauth", "/v1/models", "", http.StatusUnauthorized},
		{"images_owner_ok", "/images/" + rel, keySecret, http.StatusOK},
		{"images_other_404", "/images/" + rel, otherSecret, http.StatusNotFound},
		{"images_unauth_401", "/images/" + rel, "", http.StatusUnauthorized},
		{"thumbs_owner_ok", "/image-thumbnails/" + rel, keySecret, http.StatusOK},
		{"thumbs_other_404", "/image-thumbnails/" + rel, otherSecret, http.StatusNotFound},
		{"thumbs_unauth_401", "/image-thumbnails/" + rel, "", http.StatusUnauthorized},
	}
	for _, tc := range keyCases {
		t.Run("key_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodHead, tc.path, nil)
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("HEAD %s status = %d, want %d", tc.path, rec.Code, tc.wantStatus)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s must return empty body, got %d bytes", tc.path, rec.Body.Len())
			}
			if tc.wantStatus == http.StatusOK && (strings.HasPrefix(tc.path, "/images/") || strings.HasPrefix(tc.path, "/image-thumbnails/")) {
				if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
					t.Fatalf("HEAD %s Content-Type = %q, want image/png", tc.path, ct)
				}
				if cl := rec.Header().Get("Content-Length"); cl == "" || cl == "0" {
					t.Fatalf("HEAD %s Content-Length = %q, want non-zero", tc.path, cl)
				}
			}
		})
	}

	// 3. 管理员会话 HEAD：全量覆盖剩余全部管理员 GET/HEAD 路由（含此前零实测与 200 缺口）
	adminCases := []struct {
		path       string
		wantStatus int
	}{
		{"/auth/status", http.StatusOK},
		{"/api/channels", http.StatusOK},
		{"/api/settings", http.StatusOK},
		{"/api/model-catalog", http.StatusOK},
		{"/api/storage/info", http.StatusOK},
		{"/api/accounts", http.StatusOK},
		{"/api/accounts/ids", http.StatusOK},
		{"/api/account-groups", http.StatusOK},
		{"/api/keys", http.StatusOK},
		{"/api/proxy", http.StatusOK},
		{"/api/proxy/profiles", http.StatusOK},
		{"/api/proxy/groups", http.StatusOK},
		{"/api/proxy/runtime", http.StatusOK},
		{"/api/tasks", http.StatusOK},
		{"/api/tasks/task-head-1", http.StatusOK},
		{"/api/tasks/missing-task-id", http.StatusNotFound},
		{"/api/images", http.StatusOK},
		{"/api/images/tags", http.StatusOK},
		{"/api/images/storage", http.StatusOK},
		{"/images/" + rel, http.StatusOK},
		{"/image-thumbnails/" + rel, http.StatusOK},
		{"/api/runtime-logs", http.StatusOK},
		{"/api/logs", http.StatusOK},
		{"/api/monitor/realtime", http.StatusOK},
		{"/api/monitor/realtime/" + callID, http.StatusOK},
		{"/api/monitor/realtime/missing-call-id", http.StatusNotFound},
		{"/api/usage", http.StatusOK},
		{"/api/channel-usage", http.StatusOK},
		{"/api/backups", http.StatusOK},
		{"/api/diagnostics/pending-verifications", http.StatusOK},
	}
	for _, tc := range adminCases {
		t.Run("admin_"+tc.path, func(t *testing.T) {
			req := newAdminAuthedRequest(t, handler, adminPassword, http.MethodHead, tc.path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("HEAD %s status = %d, want %d", tc.path, rec.Code, tc.wantStatus)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s must return empty body, got %d bytes", tc.path, rec.Body.Len())
			}
			if tc.wantStatus == http.StatusOK && (strings.HasPrefix(tc.path, "/images/") || strings.HasPrefix(tc.path, "/image-thumbnails/")) {
				if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
					t.Fatalf("HEAD %s Content-Type = %q, want image/png", tc.path, ct)
				}
				if cl := rec.Header().Get("Content-Length"); cl == "" || cl == "0" {
					t.Fatalf("HEAD %s Content-Length = %q, want non-zero", tc.path, cl)
				}
			}
		})
	}
}

// TestP1BaselineGaps_D07All19MethodNotAllowedRoutes 逐项锁定 D-07 核实的全部 19 条真实 405 缺口，
// 同时验证「方法检查早于鉴权」（匿名请求发非法方法同样返 405 而非 401）及双错误信封契约。
func TestP1BaselineGaps_D07All19MethodNotAllowedRoutes(t *testing.T) {
	fx := newP5HTTPFixture(t)
	cases := []struct {
		id     string
		method string
		path   string
		isV1   bool
	}{
		{"R-02", http.MethodPost, "/auth/status", false},
		{"R-03", http.MethodGet, "/auth/login", false},
		{"R-04", http.MethodGet, "/auth/logout", false},
		{"R-05", http.MethodGet, "/api/auth/password", false},
		{"R-07", http.MethodGet, "/v1/images/generations", true},
		{"R-08", http.MethodGet, "/v1/images/edits", true},
		{"R-09", http.MethodPost, "/api/channels", false},
		{"R-10", http.MethodPut, "/api/settings", false},
		{"R-18", http.MethodGet, "/api/accounts/refresh", false},
		{"R-19", http.MethodGet, "/api/accounts/acc-web-1/clear-cooldown", false},
		{"R-22", http.MethodGet, "/api/accounts/group", false},
		{"R-23", http.MethodPut, "/api/keys", false},
		{"R-24", http.MethodGet, "/api/keys/key-vivify", false},
		{"R-25", http.MethodGet, "/api/keys/key-vivify/rotate", false},
		{"R-33", http.MethodPost, "/api/tasks/task-1", false},
		{"R-40", http.MethodPost, "/image-thumbnails/2026/08/24/a.png", false},
		{"R-52", http.MethodGet, "/api/diagnostics/images", false},
		{"R-53", http.MethodPost, "/api/diagnostics/pending-verifications", false},
		{"R-54", http.MethodGet, "/api/diagnostics/pending-verifications/task-1/resolve", false},
	}

	for _, tc := range cases {
		t.Run(tc.id+"_anon_"+tc.method+"_"+tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			fx.handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s %s (anon) status = %d body=%q, want 405", tc.id, tc.method, tc.path, rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("%s invalid JSON 405 body %q: %v", tc.id, rec.Body.String(), err)
			}
			if tc.isV1 {
				errObj, _ := payload["error"].(map[string]any)
				if errObj == nil || strings.TrimSpace(asStringForTest(errObj["message"])) == "" {
					t.Fatalf("%s /v1 405 missing OpenAI error envelope: %#v", tc.id, payload)
				}
			} else {
				if _, ok := payload["detail"]; !ok {
					t.Fatalf("%s non-/v1 405 missing detail envelope: %#v", tc.id, payload)
				}
			}
		})
	}
}

// TestP1BaselineGaps_D04MissingOriginRefererCSRFMatrix 验证管理写请求在同时缺失 Origin 与 Referer 时，
// 严格由 X-CSRF-Token 决定放行与拒绝（正例 200，缺头 403 csrf_missing，错值 403 csrf_invalid）。
func TestP1BaselineGaps_D04MissingOriginRefererCSRFMatrix(t *testing.T) {
	fx := newP5HTTPFixture(t)
	cookie, csrfToken := loginAdminTestSession(t, fx.handler, fx.adminSecret)

	// 1. 无 Origin / 无 Referer + 缺 X-CSRF-Token → 403 csrf_missing
	reqMissing := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{}`))
	reqMissing.AddCookie(cookie)
	recMissing := httptest.NewRecorder()
	fx.handler.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF without Origin/Referer = %d body=%s, want 403", recMissing.Code, recMissing.Body.String())
	}
	if !strings.Contains(recMissing.Body.String(), "csrf_missing") {
		t.Fatalf("expected csrf_missing, got %s", recMissing.Body.String())
	}

	// 2. 无 Origin / 无 Referer + 错 X-CSRF-Token → 403 csrf_invalid
	reqBad := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{}`))
	reqBad.AddCookie(cookie)
	reqBad.Header.Set(auth.CSRFHeaderName, "wrong-csrf-token")
	recBad := httptest.NewRecorder()
	fx.handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("invalid CSRF without Origin/Referer = %d body=%s, want 403", recBad.Code, recBad.Body.String())
	}
	if !strings.Contains(recBad.Body.String(), "csrf_invalid") {
		t.Fatalf("expected csrf_invalid, got %s", recBad.Body.String())
	}

	// 3. 无 Origin / 无 Referer + 有效 X-CSRF-Token → 放行 200
	reqOK := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{}`))
	reqOK.AddCookie(cookie)
	reqOK.Header.Set(auth.CSRFHeaderName, csrfToken)
	recOK := httptest.NewRecorder()
	fx.handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid CSRF without Origin/Referer = %d body=%s, want 200", recOK.Code, recOK.Body.String())
	}
}

// TestP1BaselineGaps_D05AccountRefreshNegativeMatrix 补齐 POST /api/accounts/refresh 完整 HTTP 负向契约。
func TestP1BaselineGaps_D05AccountRefreshNegativeMatrix(t *testing.T) {
	adminPW := "p1-refresh-admin-pw"
	keySecret := "sk-p1-refresh-key-1111"
	sb := testkit.NewSandbox(t)
	store, err := config.LoadFromMap(map[string]any{"auth-key": adminPW}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: filepath.Join(sb.DataDir, "auth_keys.json")})
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		testkit.SyntheticAPIKeyRecord("key-r", "Refresh Test", keySecret, []string{"chatgpt"}, true),
	}); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})

	// 1. 未装配 TokenRefresher 的服务
	unwiredHandler := NewWithOptions(Options{Config: store, Storage: reader})

	// 匿名 → 401
	rec := httptest.NewRecorder()
	unwiredHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/accounts/refresh", strings.NewReader(`{}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon refresh = %d, want 401", rec.Code)
	}
	// API Key → 401
	reqKey := httptest.NewRequest(http.MethodPost, "/api/accounts/refresh", strings.NewReader(`{}`))
	reqKey.Header.Set("Authorization", "Bearer "+keySecret)
	rec = httptest.NewRecorder()
	unwiredHandler.ServeHTTP(rec, reqKey)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api key refresh = %d, want 401", rec.Code)
	}
	// 缺 CSRF → 403
	cookie, csrf := loginAdminTestSession(t, unwiredHandler, adminPW)
	reqNoCSRF := httptest.NewRequest(http.MethodPost, "/api/accounts/refresh", strings.NewReader(`{}`))
	reqNoCSRF.AddCookie(cookie)
	rec = httptest.NewRecorder()
	unwiredHandler.ServeHTTP(rec, reqNoCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no CSRF refresh = %d, want 403", rec.Code)
	}
	// 非法 JSON → 400
	reqBadJSON := httptest.NewRequest(http.MethodPost, "/api/accounts/refresh", strings.NewReader(`{not-json`))
	reqBadJSON.AddCookie(cookie)
	reqBadJSON.Header.Set(auth.CSRFHeaderName, csrf)
	rec = httptest.NewRecorder()
	unwiredHandler.ServeHTTP(rec, reqBadJSON)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON refresh = %d, want 400", rec.Code)
	}
	// TokenRefresher == nil → 503
	reqNil := httptest.NewRequest(http.MethodPost, "/api/accounts/refresh", strings.NewReader(`{}`))
	reqNil.AddCookie(cookie)
	reqNil.Header.Set(auth.CSRFHeaderName, csrf)
	rec = httptest.NewRecorder()
	unwiredHandler.ServeHTTP(rec, reqNil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil refresher = %d body=%s, want 503", rec.Code, rec.Body.String())
	}

	// 2. 已装配 TokenRefresher 但传入非法 source_type → 400
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	wiredHandler := NewWithOptions(Options{
		Config:         store,
		Storage:        reader,
		TokenRefresher: &accounts.TokenRefresher{Pool: pool},
	})
	reqBadSource := newAdminAuthedRequest(t, wiredHandler, adminPW, http.MethodPost, "/api/accounts/refresh", strings.NewReader(`{"source_type":"firefly"}`))
	rec = httptest.NewRecorder()
	wiredHandler.ServeHTTP(rec, reqBadSource)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("deleted source_type refresh = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

// TestP1BaselineGaps_D06DiagnosticsAuthMultipartAndConfirmSucceeded 补齐诊断三端点负向鉴权、
// 未装配 503、multipart 单图诊断与 HTTP confirm_succeeded 裁决。
func TestP1BaselineGaps_D06DiagnosticsAuthMultipartAndConfirmSucceeded(t *testing.T) {
	fx := newP5HTTPFixture(t)

	// 1. 匿名与 API Key 访问三个诊断端点 → 全部 401，0 出站
	diagRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/diagnostics/images"},
		{http.MethodGet, "/api/diagnostics/pending-verifications"},
		{http.MethodPost, "/api/diagnostics/pending-verifications/task-x/resolve"},
	}
	for _, rt := range diagRoutes {
		recAnon := httptest.NewRecorder()
		fx.handler.ServeHTTP(recAnon, httptest.NewRequest(rt.method, rt.path, strings.NewReader(`{}`)))
		if recAnon.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s = %d, want 401", rt.method, rt.path, recAnon.Code)
		}
		reqKey := httptest.NewRequest(rt.method, rt.path, strings.NewReader(`{}`))
		reqKey.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
		recKey := httptest.NewRecorder()
		fx.handler.ServeHTTP(recKey, reqKey)
		if recKey.Code != http.StatusUnauthorized {
			t.Fatalf("api key %s %s = %d, want 401", rt.method, rt.path, recKey.Code)
		}
	}
	// 缺 CSRF → 403
	cookie, _ := loginAdminTestSession(t, fx.handler, fx.adminSecret)
	for _, path := range []string{"/api/diagnostics/images", "/api/diagnostics/pending-verifications/task-x/resolve"} {
		reqNoCSRF := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		reqNoCSRF.AddCookie(cookie)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, reqNoCSRF)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("no CSRF POST %s = %d, want 403", path, rec.Code)
		}
	}
	if fx.outboundHits.Load() != 0 {
		t.Fatalf("unauthorized diagnostic probes triggered outbound=%d", fx.outboundHits.Load())
	}

	// 2. multipart 形式管理员单图编辑诊断 → 200
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("confirm_quota_consumption", "true")
	_ = mw.WriteField("operation", "edit")
	_ = mw.WriteField("model", "gpt-image-2.6")
	_ = mw.WriteField("prompt", "multipart diagnostic edit")
	fw, err := mw.CreateFormFile("image", "ref.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(mustMakeTestPNG(t, 8, 8, color.RGBA{R: 200, G: 80, B: 40, A: 255}))
	_ = mw.Close()
	reqMP := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/images", &mp)
	reqMP.Header.Set("Content-Type", mw.FormDataContentType())
	recMP := httptest.NewRecorder()
	fx.handler.ServeHTTP(recMP, reqMP)
	if recMP.Code != http.StatusOK {
		t.Fatalf("multipart diagnostic edit = %d body=%s, want 200", recMP.Code, recMP.Body.String())
	}

	// 3. 制造 pending_verification 后，依次校验空动作 400、缺 resolution_token 409，再先取 token 完成
	//    confirm_succeeded / confirm_failed / allow_retry 三动作 HTTP 回归，并验证响应不含敏感字段。
	fx.execHook = func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, &media.ProviderError{
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			UpstreamID:          "up-secret-trace-id-999",
			Message:             "simulated disconnect",
			UncertainAcceptance: true,
			Err:                 errors.New("eof"),
		}
	}
	createPendingAndReadToken := func(idemKey string) (taskID string, token string) {
		t.Helper()
		genReq := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"pending then resolve `+idemKey+`"}`))
		genReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
		genReq.Header.Set("Idempotency-Key", idemKey)
		genRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(genRec, genReq)
		if genRec.Code != http.StatusBadGateway {
			t.Fatalf("disconnect generate (%s) = %d body=%s, want 502", idemKey, genRec.Code, genRec.Body.String())
		}
		listRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(listRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/diagnostics/pending-verifications", nil))
		if listRec.Code != http.StatusOK {
			t.Fatalf("pending list (%s) = %d body=%s, want 200", idemKey, listRec.Code, listRec.Body.String())
		}
		if cc := listRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("pending list missing Cache-Control: no-store, got %q", cc)
		}
		// 严格脱敏：列表响应绝不泄露 scope_key / idempotency_key / fingerprint / upstream_id / proxy_source。
		for _, forbidden := range []string{`"scope_key"`, `"idempotency_key"`, `"fingerprint"`, `"upstream_id"`, `"proxy_source"`, idemKey, "up-secret-trace-id-999"} {
			if strings.Contains(listRec.Body.String(), forbidden) {
				t.Fatalf("pending list leaked sensitive token/field %q: %s", forbidden, listRec.Body.String())
			}
		}
		var listBody struct {
			Items []struct {
				TaskID          string `json:"task_id"`
				ResolutionToken string `json:"resolution_token"`
			} `json:"items"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil || len(listBody.Items) == 0 {
			t.Fatalf("pending list decode (%s) = %d body=%s", idemKey, listRec.Code, listRec.Body.String())
		}
		if strings.TrimSpace(listBody.Items[0].ResolutionToken) == "" {
			t.Fatalf("pending list item missing resolution_token: %s", listRec.Body.String())
		}
		return listBody.Items[0].TaskID, listBody.Items[0].ResolutionToken
	}

	taskSucc, tokSucc := createPendingAndReadToken("p1-gap-confirm-succeeded")

	// 3.1 空动作与未知动作一律 400（禁止默认 confirm_failed）
	for _, badBody := range []string{`{"resolution_token":"` + tokSucc + `"}`, `{"action":"","resolution_token":"` + tokSucc + `"}`, `{"action":"force_ok","resolution_token":"` + tokSucc + `"}`} {
		badRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(badRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost,
			"/api/diagnostics/pending-verifications/"+taskSucc+"/resolve", strings.NewReader(badBody)))
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("invalid action %s = %d body=%s, want 400", badBody, badRec.Code, badRec.Body.String())
		}
	}

	// 3.2 缺失或伪造 resolution_token 一律 409 stale_resolution_token 且不改变原 pending 状态
	for _, badTokBody := range []string{
		`{"action":"confirm_failed"}`,
		`{"action":"confirm_failed","resolution_token":"forged.invalid"}`,
	} {
		staleRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(staleRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost,
			"/api/diagnostics/pending-verifications/"+taskSucc+"/resolve", strings.NewReader(badTokBody)))
		if staleRec.Code != http.StatusConflict || !strings.Contains(staleRec.Body.String(), media.ErrCodeStaleResolutionToken) {
			t.Fatalf("missing/forged token %s = %d body=%s, want 409 %s", badTokBody, staleRec.Code, staleRec.Body.String(), media.ErrCodeStaleResolutionToken)
		}
	}

	// 3.3 合法 token 执行 confirm_succeeded → 200 且响应脱敏
	recoveredB64 := base64.StdEncoding.EncodeToString(mustMakeTestPNG(t, 6, 6, color.RGBA{R: 10, G: 210, B: 90, A: 255}))
	resolveSuccBody, _ := json.Marshal(map[string]any{
		"action":           "confirm_succeeded",
		"resolution_token": tokSucc,
		"upstream_id":      "up-recovered-1",
		"images":           []string{"data:image/png;base64," + recoveredB64},
	})
	resRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(resRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/pending-verifications/"+taskSucc+"/resolve", bytes.NewReader(resolveSuccBody)))
	if resRec.Code != http.StatusOK {
		t.Fatalf("HTTP confirm_succeeded = %d body=%s, want 200", resRec.Code, resRec.Body.String())
	}
	if !strings.Contains(resRec.Body.String(), `"succeeded"`) {
		t.Fatalf("expected succeeded item, got %s", resRec.Body.String())
	}
	for _, forbidden := range []string{`"scope_key"`, `"idempotency_key"`, `"fingerprint"`, `"upstream_id"`, `"proxy_source"`, `"revised_prompt"`, "up-recovered-1"} {
		if strings.Contains(resRec.Body.String(), forbidden) {
			t.Fatalf("resolve response leaked sensitive field %q: %s", forbidden, resRec.Body.String())
		}
	}

	// 3.4 合法 token 执行 confirm_failed → 200，任务终态为 failed
	taskFail, tokFail := createPendingAndReadToken("p1-gap-confirm-failed")
	resolveFailBody, _ := json.Marshal(map[string]any{
		"action":           "confirm_failed",
		"resolution_token": tokFail,
		"reason":           "verified failed upstream",
	})
	failRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(failRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/pending-verifications/"+taskFail+"/resolve", bytes.NewReader(resolveFailBody)))
	if failRec.Code != http.StatusOK || !strings.Contains(failRec.Body.String(), `"failed"`) {
		t.Fatalf("HTTP confirm_failed = %d body=%s, want 200 failed", failRec.Code, failRec.Body.String())
	}

	// 3.5 合法 token 执行 allow_retry → 200，释放原幂等限制，再次用同一 token 复调返回 404
	taskRetry, tokRetry := createPendingAndReadToken("p1-gap-allow-retry")
	resolveRetryBody, _ := json.Marshal(map[string]any{
		"action":           "allow_retry",
		"resolution_token": tokRetry,
		"reason":           "verified not accepted",
	})
	retryRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(retryRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/pending-verifications/"+taskRetry+"/resolve", bytes.NewReader(resolveRetryBody)))
	if retryRec.Code != http.StatusOK {
		t.Fatalf("HTTP allow_retry = %d body=%s, want 200", retryRec.Code, retryRec.Body.String())
	}
	replayDeletedRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(replayDeletedRec, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/pending-verifications/"+taskRetry+"/resolve", bytes.NewReader(resolveRetryBody)))
	if replayDeletedRec.Code != http.StatusNotFound {
		t.Fatalf("HTTP resolve already-deleted task = %d body=%s, want 404", replayDeletedRec.Code, replayDeletedRec.Body.String())
	}

	// 4. ImageService == nil 时 /api/diagnostics/images、/resolve 与 /v1/images/* 均返回 503
	store, err := config.LoadFromMap(map[string]any{"auth-key": fx.adminSecret}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	nilSvcHandler := NewWithOptions(Options{
		Config:  store,
		Storage: storage.NewJSONReader(storage.JSONOptions{DataDir: fx.sandbox.DataDir}),
	})
	for _, path := range []string{"/api/diagnostics/images", "/api/diagnostics/pending-verifications/t1/resolve"} {
		rec := httptest.NewRecorder()
		nilSvcHandler.ServeHTTP(rec, newAdminAuthedRequest(t, nilSvcHandler, fx.adminSecret, http.MethodPost, path, strings.NewReader(`{}`)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil ImageService %s = %d, want 503", path, rec.Code)
		}
	}
	for _, path := range []string{"/v1/images/generations", "/v1/images/edits"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"hi"}`))
		req.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
		rec := httptest.NewRecorder()
		nilSvcHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil ImageService %s = %d body=%s, want 503", path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"channel_unavailable"`) {
			t.Fatalf("nil ImageService %s expected OpenAI channel_unavailable, got %s", path, rec.Body.String())
		}
	}
}

// TestP1BaselineGaps_AuthClearCooldownAndTasksNegatives 补齐认证、clear-cooldown 与 tasks/{id} 负向契约。
func TestP1BaselineGaps_AuthClearCooldownAndTasksNegatives(t *testing.T) {
	// 1. 未配置管理员密码（Config==nil）→ POST /auth/login 返回 503 admin_not_configured，
	//    已持会话调用 POST /api/auth/password 返回 503 write_not_enabled（R-05）
	sm := auth.NewSessionManager(auth.SessionOptions{})
	unconfigured := NewWithOptions(Options{Sessions: sm})
	rec := httptest.NewRecorder()
	unconfigured.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"any"}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "admin_not_configured") {
		t.Fatalf("unconfigured login = %d body=%s, want 503 admin_not_configured", rec.Code, rec.Body.String())
	}
	sess, err := sm.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	reqUnconfPW := httptest.NewRequest(http.MethodPost, "/api/auth/password", strings.NewReader(`{"current_password":"old-password-123","new_password":"new-password-456"}`))
	reqUnconfPW.AddCookie(&http.Cookie{Name: sm.CookieName(), Value: sess.ID})
	reqUnconfPW.Header.Set(auth.CSRFHeaderName, sess.CSRFToken)
	recUnconfPW := httptest.NewRecorder()
	unconfigured.ServeHTTP(recUnconfPW, reqUnconfPW)
	if recUnconfPW.Code != http.StatusServiceUnavailable || !strings.Contains(recUnconfPW.Body.String(), "write_not_enabled") {
		t.Fatalf("unconfigured POST /api/auth/password = %d body=%s, want 503 write_not_enabled", recUnconfPW.Code, recUnconfPW.Body.String())
	}

	// 2. /auth/login 非法 JSON → 400；/api/auth/password 缺字段 → 400、旧密码错误 → 401
	fx := newP5HTTPFixture(t)
	recBadLogin := httptest.NewRecorder()
	fx.handler.ServeHTTP(recBadLogin, httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`not-json`)))
	if recBadLogin.Code != http.StatusBadRequest {
		t.Fatalf("malformed login = %d, want 400", recBadLogin.Code)
	}

	recBadPW := httptest.NewRecorder()
	fx.handler.ServeHTTP(recBadPW, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/auth/password", strings.NewReader(`{"current_password":"only-one"}`)))
	if recBadPW.Code != http.StatusBadRequest {
		t.Fatalf("missing new_password = %d, want 400", recBadPW.Code)
	}

	recWrongOld := httptest.NewRecorder()
	fx.handler.ServeHTTP(recWrongOld, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/auth/password", strings.NewReader(`{"current_password":"wrong-old-pw","new_password":"new-strong-password-123"}`)))
	if recWrongOld.Code != http.StatusUnauthorized || !strings.Contains(recWrongOld.Body.String(), "invalid_credentials") {
		t.Fatalf("wrong old password = %d body=%s, want 401 invalid_credentials", recWrongOld.Code, recWrongOld.Body.String())
	}

	// 3. POST /api/accounts/{id}/clear-cooldown 匿名 401、API Key 401、不存在 ID 404
	recAnonCC := httptest.NewRecorder()
	fx.handler.ServeHTTP(recAnonCC, httptest.NewRequest(http.MethodPost, "/api/accounts/acc-web-1/clear-cooldown", nil))
	if recAnonCC.Code != http.StatusUnauthorized {
		t.Fatalf("anon clear-cooldown = %d, want 401", recAnonCC.Code)
	}
	reqKeyCC := httptest.NewRequest(http.MethodPost, "/api/accounts/acc-web-1/clear-cooldown", nil)
	reqKeyCC.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	recKeyCC := httptest.NewRecorder()
	fx.handler.ServeHTTP(recKeyCC, reqKeyCC)
	if recKeyCC.Code != http.StatusUnauthorized {
		t.Fatalf("api key clear-cooldown = %d, want 401", recKeyCC.Code)
	}
	rec404CC := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec404CC, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/accounts/nonexistent-account/clear-cooldown", nil))
	if rec404CC.Code != http.StatusNotFound {
		t.Fatalf("missing account clear-cooldown = %d body=%s, want 404", rec404CC.Code, rec404CC.Body.String())
	}

	// 4. GET /api/tasks/{id} 未登录 401
	recTaskAnon := httptest.NewRecorder()
	fx.handler.ServeHTTP(recTaskAnon, httptest.NewRequest(http.MethodGet, "/api/tasks/any-id", nil))
	if recTaskAnon.Code != http.StatusUnauthorized {
		t.Fatalf("anon GET /api/tasks/{id} = %d, want 401", recTaskAnon.Code)
	}
}

func asStringForTest(v any) string {
	s, _ := v.(string)
	return s
}
