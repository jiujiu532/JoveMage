package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// c08BuildTestJWT 构造仅用于离线单测的合成 JWT（含 client_id），验证 Web / Codex 线路识别。
func c08BuildTestJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(body)
	return header + "." + payload + ".c08sig"
}

type c08FixtureOptions struct {
	imageModelName string
	rawAccounts    []map[string]any
	proxyResolver  *proxy.Resolver
	executor       media.ChannelExecutor
	ipAccessPolicy IPAccessPolicyProvider
	trustedProxies []string
}

type c08DocsFixture struct {
	sandbox         *testkit.Sandbox
	store           *config.Store
	handler         http.Handler
	adminSecret     string
	allChannelsKey  string
	secondAllKey    string
	vivifyOnlyKey   string
	chatgptWebKey   string
	chatgptCodexKey string
	defaultPNG      []byte

	outboundHits atomic.Int32
	mu           sync.Mutex
	recordedReqs []media.ProviderRequest
	execHook     func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error)
}

func c08DefaultAccounts() []map[string]any {
	webJWT := c08BuildTestJWT(map[string]any{
		"client_id": "app_web_client_c08_test",
	})
	codexJWT := c08BuildTestJWT(map[string]any{
		"client_id": accounts.CodexOAuthClientID,
	})
	return []map[string]any{
		{
			"id":           "acc-web-1",
			"source_type":  "web",
			"line":         "web",
			"status":       "正常",
			"enabled":      true,
			"quota":        10,
			"access_token": webJWT,
		},
		{
			"id":           "acc-codex-1",
			"source_type":  "codex",
			"line":         "codex",
			"is_codex":     true,
			"status":       "正常",
			"enabled":      true,
			"quota":        10,
			"access_token": codexJWT,
		},
		{
			"id":                "acc-vivify-1",
			"source_type":       "vivify",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "secret-vivify-session-c08-cccc",
		},
		{
			"id":                "acc-igly-1",
			"source_type":       "igly",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "secret-igly-session-c08-dddd",
		},
	}
}

func newC08DocsFixture(t *testing.T, opts c08FixtureOptions) *c08DocsFixture {
	t.Helper()
	sb := testkit.NewSandbox(t)
	adminSecret := "admin-c08-secret-password-9091"
	allChannelsKey := "sk-c08-all-channels-1111"
	secondAllKey := "sk-c08-peer-app-2222"
	vivifyOnlyKey := "sk-c08-vivify-only-3333"
	chatgptWebKey := "sk-c08-chatgpt-web-4444"
	chatgptCodexKey := "sk-c08-chatgpt-codex-5555"

	cfgMap := map[string]any{
		"auth-key": adminSecret,
		"channels": map[string]any{
			"chatgpt": map[string]any{"enabled": true},
			"vivify":  map[string]any{"enabled": true},
			"igly":    map[string]any{"enabled": true},
		},
	}
	cfgBytes, err := json.Marshal(cfgMap)
	if err != nil {
		t.Fatalf("marshal c08 config: %v", err)
	}
	if err := os.WriteFile(sb.ConfigPath, cfgBytes, 0o600); err != nil {
		t.Fatalf("write c08 config: %v", err)
	}
	store, err := config.Load(config.LoadOptions{
		Path:    sb.ConfigPath,
		Version: "0.9.1-c08-test",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatalf("load c08 config: %v", err)
	}
	if strings.TrimSpace(opts.imageModelName) != "" {
		if _, err := store.Update(context.Background(), config.SettingsUpdateRequest{
			Patch: map[string]any{"image_model_name": strings.TrimSpace(opts.imageModelName)},
		}, "admin"); err != nil {
			t.Fatalf("hot update image_model_name: %v", err)
		}
	}

	rawAccounts := opts.rawAccounts
	if rawAccounts == nil {
		rawAccounts = c08DefaultAccounts()
	}

	authKeysPath := filepath.Join(sb.DataDir, "auth_keys.json")
	usagePath := filepath.Join(sb.DataDir, "channel_usage.json")
	logsPath := filepath.Join(sb.DataDir, "logs.jsonl")
	catalogPath := filepath.Join(sb.DataDir, "image_index.json")
	tasksPath := filepath.Join(sb.DataDir, "image_tasks.json")
	imagesDir := filepath.Join(sb.DataDir, "images")
	thumbsDir := filepath.Join(sb.DataDir, "image_thumbnails")

	writer := storage.NewJSONWriter(storage.JSONOptions{
		AccountsPath: filepath.Join(sb.DataDir, "accounts.json"),
		AuthKeysPath: authKeysPath,
	})
	if err := writer.SaveAccounts(context.Background(), rawAccounts); err != nil {
		t.Fatalf("save accounts: %v", err)
	}

	webKeyRec := testkit.SyntheticAPIKeyRecord("key-c08-chatgpt-web", "ChatGPT Web Only", chatgptWebKey, []string{"chatgpt"}, true)
	webKeyRec["allowed_routes"] = []string{"web"}
	codexKeyRec := testkit.SyntheticAPIKeyRecord("key-c08-chatgpt-codex", "ChatGPT Codex Only", chatgptCodexKey, []string{"chatgpt"}, true)
	codexKeyRec["allowed_routes"] = []string{"codex"}

	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		testkit.SyntheticAPIKeyRecord("key-c08-all", "All Channels App", allChannelsKey, nil, true),
		testkit.SyntheticAPIKeyRecord("key-c08-peer", "Peer App", secondAllKey, nil, true),
		testkit.SyntheticAPIKeyRecord("key-c08-vivify", "Vivify Only App", vivifyOnlyKey, []string{"vivify"}, true),
		webKeyRec,
		codexKeyRec,
	}); err != nil {
		t.Fatalf("save auth keys: %v", err)
	}

	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})
	reg := channels.Default()
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{})
	blobs, err := media.NewLazyLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(images): %v", err)
	}
	thumbBlobs, err := media.NewLazyLocalBlobStore(thumbsDir)
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(thumbs): %v", err)
	}
	thumbCache, err := media.NewThumbnailCache(thumbsDir, media.ThumbnailCacheOptions{})
	if err != nil {
		t.Fatalf("NewThumbnailCache: %v", err)
	}
	catalog, err := media.OpenJSONCatalog(catalogPath)
	if err != nil {
		t.Fatalf("OpenJSONCatalog: %v", err)
	}
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		Catalog:    catalog,
		Blobs:      blobs,
		Thumbnails: thumbCache,
	})
	if err != nil {
		t.Fatalf("NewReplicaManager: %v", err)
	}
	gallery := &media.Gallery{
		Blobs:      blobs,
		Catalog:    catalog,
		Thumbnails: thumbBlobs,
		Replicas:   replicaMgr,
	}
	usageRepo := usage.NewUsageDomain(usagePath)
	logsRepo := logs.NewLogsDomain(logsPath)
	keysRepo := auth.NewKeyRepository(writer, reader, authKeysPath, reg, store.VerifyAdminPassword)

	fx := &c08DocsFixture{
		sandbox:         sb,
		store:           store,
		adminSecret:     adminSecret,
		allChannelsKey:  allChannelsKey,
		secondAllKey:    secondAllKey,
		vivifyOnlyKey:   vivifyOnlyKey,
		chatgptWebKey:   chatgptWebKey,
		chatgptCodexKey: chatgptCodexKey,
		defaultPNG:      mustMakeTestPNG(t, 8, 8, color.RGBA{R: 32, G: 112, B: 208, A: 255}),
	}

	executor := opts.executor
	if executor == nil {
		executor = media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
			fx.outboundHits.Add(1)
			fx.mu.Lock()
			fx.recordedReqs = append(fx.recordedReqs, req)
			hook := fx.execHook
			fx.mu.Unlock()
			if hook != nil {
				return hook(ctx, req)
			}
			items := make([]media.ProviderImageOutput, req.N)
			for i := 0; i < req.N; i++ {
				items[i] = media.ProviderImageOutput{
					Bytes:         fx.defaultPNG,
					ContentType:   "image/png",
					RevisedPrompt: req.Prompt + " [c08]",
				}
			}
			return media.ProviderOutput{
				Images:        items,
				UpstreamID:    "up-c08-" + req.TaskID,
				OutboundCount: req.N,
			}, nil
		})
	}

	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionStorePath: tasksPath,
		// 使用 ResolveImageModelWithConfig，保证动态 image_model_name 与 /v1/models 完全一致。
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModelWithConfig(store, modelID)
			if !ok {
				return media.ResolvedModel{}, false
			}
			live, liveOK := reg.Live(store, spec.ChannelID)
			return media.ResolvedModel{
				ID:             spec.ID,
				ChannelID:      spec.ChannelID,
				LineID:         spec.LineID,
				OwnedBy:        spec.OwnedBy,
				SupportsImage:  spec.SupportsImage,
				SupportsEdit:   spec.SupportsEdit,
				ChannelEnabled: liveOK && live.Enabled,
				ProviderWired:  true,
			}, true
		},
		Executor:       executor,
		Pool:           pool,
		ProxyResolver:  opts.proxyResolver,
		Gallery:        *gallery,
		ReplicaManager: replicaMgr,
		UsageRepo:      usageRepo,
		CallLogs:       logsRepo,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	fx.handler = NewWithOptions(Options{
		Config:         store,
		Storage:        reader,
		Channels:       reg,
		Accounts:       pool,
		Media:          gallery,
		Keys:           keysRepo,
		LogsRepo:       logsRepo,
		LogsPath:       logsPath,
		UsageRepo:      usageRepo,
		ImageService:   svc,
		DataDir:        sb.DataDir,
		WebRoot:        sb.WebRoot,
		IPAccessPolicy: opts.ipAccessPolicy,
		TrustedProxies: opts.trustedProxies,
	})
	return fx
}

func (fx *c08DocsFixture) lastRecordedReq(t *testing.T) media.ProviderRequest {
	t.Helper()
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.recordedReqs) == 0 {
		t.Fatal("expected at least one recorded provider request, got 0")
	}
	return fx.recordedReqs[len(fx.recordedReqs)-1]
}

func c08DecodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not valid JSON (status=%d ct=%q): %v body=%s",
			rec.Code, rec.Header().Get("Content-Type"), err, rec.Body.String())
	}
	return payload
}

// c08AssertOpenAIError 统一校验 /v1/* 错误响应符合标准 OpenAI 错误信封：
// {"error":{"message":"...","type":"...","param":...,"code":"..."}}，且绝不回落 SPA HTML。
func c08AssertOpenAIError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string, wantType string) map[string]any {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; ct=%q body=%s",
			rec.Code, wantStatus, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	ct := strings.ToLower(rec.Header().Get("Content-Type"))
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json; body=%s", ct, rec.Body.String())
	}
	if testkit.IsSPAShellBody(ct, rec.Body.String()) {
		t.Fatalf("unexpected SPA HTML fallback on error response: %s", rec.Body.String())
	}
	payload := c08DecodeJSON(t, rec)
	errObj, ok := payload["error"].(map[string]any)
	if !ok || errObj == nil {
		t.Fatalf("expected OpenAI error envelope {\"error\":{...}}, got %#v", payload)
	}
	if msg, _ := errObj["message"].(string); strings.TrimSpace(msg) == "" {
		t.Fatalf("expected non-empty error.message, got %#v", errObj)
	}
	errType, _ := errObj["type"].(string)
	if strings.TrimSpace(errType) == "" {
		t.Fatalf("expected non-empty error.type, got %#v", errObj)
	}
	if wantType != "" && errType != wantType {
		t.Fatalf("error.type = %q, want %q (full=%#v)", errType, wantType, errObj)
	}
	if _, hasParam := errObj["param"]; !hasParam {
		t.Fatalf("expected error.param key to exist, got %#v", errObj)
	}
	errCode, _ := errObj["code"].(string)
	if strings.TrimSpace(errCode) == "" {
		t.Fatalf("expected non-empty error.code, got %#v", errObj)
	}
	if wantCode != "" && errCode != wantCode {
		t.Fatalf("error.code = %q, want %q (full=%#v)", errCode, wantCode, errObj)
	}
	return errObj
}

// c08AssertFastAPIError 校验非 /v1 路径（如受保护媒体或管理接口）返回标准 FastAPI {"detail": ...} JSON 错误信封；
// 对 HEAD 请求强制断言空正文且仍输出 application/json。
func c08AssertFastAPIError(t *testing.T, method string, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("%s status = %d, want %d; ct=%q body=%s",
			method, rec.Code, wantStatus, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	ct := strings.ToLower(rec.Header().Get("Content-Type"))
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("%s Content-Type = %q, want application/json; body=%s", method, ct, rec.Body.String())
	}
	if strings.EqualFold(method, http.MethodHead) {
		if rec.Body.Len() != 0 {
			t.Fatalf("HEAD error response must have empty body, got len=%d body=%q", rec.Body.Len(), rec.Body.String())
		}
		return
	}
	if testkit.IsSPAShellBody(ct, rec.Body.String()) {
		t.Fatalf("unexpected SPA HTML fallback on FastAPI error response: %s", rec.Body.String())
	}
	payload := c08DecodeJSON(t, rec)
	detail, hasDetail := payload["detail"]
	if !hasDetail || detail == nil {
		t.Fatalf("expected FastAPI {\"detail\": ...} envelope, got %#v", payload)
	}
	if wantCode != "" {
		detailMap, ok := detail.(map[string]any)
		if !ok || detailMap["code"] != wantCode {
			t.Fatalf("expected detail.code = %q, got %#v", wantCode, detail)
		}
		if errMsg, _ := detailMap["error"].(string); strings.TrimSpace(errMsg) == "" {
			t.Fatalf("expected non-empty detail.error, got %#v", detailMap)
		}
	}
}

func c08DecodeValidPNG(t *testing.T, raw []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("expected valid PNG bytes (len=%d): %v", len(raw), err)
	}
	return img
}

func c08DoJSONWithRemoteAddr(
	handler http.Handler,
	method, target, bearer, body, remoteAddr string,
	extraHeaders map[string]string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = "gateway.test"
	if strings.TrimSpace(remoteAddr) != "" {
		req.RemoteAddr = remoteAddr
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func c08DoJSON(handler http.Handler, method, target, bearer, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	return c08DoJSONWithRemoteAddr(handler, method, target, bearer, body, "", extraHeaders)
}

func c08BuildMultipartEdit(
	t *testing.T,
	fields map[string]string,
	imageField string,
	images [][]byte,
	mask []byte,
	extraTextFields [][2]string,
) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField %s: %v", k, err)
		}
	}
	for _, kv := range extraTextFields {
		if err := mw.WriteField(kv[0], kv[1]); err != nil {
			t.Fatalf("WriteField extra %s: %v", kv[0], err)
		}
	}
	for i, imgBytes := range images {
		fw, err := mw.CreateFormFile(imageField, "ref-"+string(rune('a'+i%26))+".png")
		if err != nil {
			t.Fatalf("CreateFormFile %s: %v", imageField, err)
		}
		if _, err := fw.Write(imgBytes); err != nil {
			t.Fatalf("write image part: %v", err)
		}
	}
	if len(mask) > 0 {
		mwPart, err := mw.CreateFormFile("mask", "mask.png")
		if err != nil {
			t.Fatalf("CreateFormFile mask: %v", err)
		}
		if _, err := mwPart.Write(mask); err != nil {
			t.Fatalf("write mask part: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

// c08AssertProtectedMediaAccess 对受保护原图（/images/<rel>）或缩略图（/image-thumbnails/<rel>）
// 执行完整的权限与跨源矩阵验证（同 Key 200、异 Key 404、匿名 401、跨源管理员 Cookie 401、同源管理员 Cookie 200）。
func c08AssertProtectedMediaAccess(t *testing.T, fx *c08DocsFixture, relURL string) {
	t.Helper()

	// 同 Key GET -> 200 合法 PNG；HEAD -> 200 空正文。
	ownerGet := c08DoJSON(fx.handler, http.MethodGet, "http://gateway.test"+relURL, fx.allChannelsKey, "", nil)
	if ownerGet.Code != http.StatusOK {
		t.Fatalf("owner GET %s = %d body=%s", relURL, ownerGet.Code, ownerGet.Body.String())
	}
	if !strings.HasPrefix(strings.ToLower(ownerGet.Header().Get("Content-Type")), "image/") {
		t.Fatalf("owner GET %s Content-Type = %q, want image/*", relURL, ownerGet.Header().Get("Content-Type"))
	}
	c08DecodeValidPNG(t, ownerGet.Body.Bytes())

	ownerHead := c08DoJSON(fx.handler, http.MethodHead, "http://gateway.test"+relURL, fx.allChannelsKey, "", nil)
	if ownerHead.Code != http.StatusOK || ownerHead.Body.Len() != 0 {
		t.Fatalf("owner HEAD %s = %d bodyLen=%d, want 200 / 0", relURL, ownerHead.Code, ownerHead.Body.Len())
	}
	if !strings.HasPrefix(strings.ToLower(ownerHead.Header().Get("Content-Type")), "image/") {
		t.Fatalf("owner HEAD %s Content-Type = %q, want image/*", relURL, ownerHead.Header().Get("Content-Type"))
	}

	// 另一把合法 API Key -> 404（GET 返回 FastAPI JSON detail 信封，HEAD 空正文）。
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		peerRec := c08DoJSON(fx.handler, m, "http://gateway.test"+relURL, fx.secondAllKey, "", nil)
		c08AssertFastAPIError(t, m, peerRec, http.StatusNotFound, "")
	}

	// 匿名请求 -> 401（GET 返回 FastAPI JSON detail 信封，HEAD 空正文）。
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		anonRec := c08DoJSON(fx.handler, m, "http://gateway.test"+relURL, "", "", nil)
		c08AssertFastAPIError(t, m, anonRec, http.StatusUnauthorized, "")
	}

	// 跨源 Origin + 管理员 Cookie 必须被拒绝（绝不借用管理员 Cookie 跨源读图）。
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		crossOriginReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, m, "http://gateway.test"+relURL, nil)
		crossOriginReq.Host = "gateway.test"
		crossOriginReq.Header.Set("Origin", "https://evil.example")
		crossOriginRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(crossOriginRec, crossOriginReq)
		c08AssertFastAPIError(t, m, crossOriginRec, http.StatusUnauthorized, "")
	}

	crossSiteReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "http://gateway.test"+relURL, nil)
	crossSiteReq.Host = "gateway.test"
	crossSiteReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossSiteRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(crossSiteRec, crossSiteReq)
	c08AssertFastAPIError(t, http.MethodGet, crossSiteRec, http.StatusUnauthorized, "")

	// 对照：同源管理员 Cookie 允许读取并设置 CORP: same-origin 且无 ACAO。
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		sameOriginAdminReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, m, "http://gateway.test"+relURL, nil)
		sameOriginAdminReq.Host = "gateway.test"
		sameOriginAdminReq.Header.Set("Origin", "http://gateway.test")
		sameOriginAdminReq.Header.Set("Sec-Fetch-Site", "same-origin")
		sameOriginAdminRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(sameOriginAdminRec, sameOriginAdminReq)
		if sameOriginAdminRec.Code != http.StatusOK {
			t.Fatalf("same-origin admin cookie %s %s = %d, want 200 body=%s", m, relURL, sameOriginAdminRec.Code, sameOriginAdminRec.Body.String())
		}
		if sameOriginAdminRec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
			sameOriginAdminRec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("same-origin admin %s %s headers mismatch: CORP=%q ACAO=%q",
				m, relURL,
				sameOriginAdminRec.Header().Get("Cross-Origin-Resource-Policy"),
				sameOriginAdminRec.Header().Get("Access-Control-Allow-Origin"))
		}
		if m == http.MethodHead {
			if sameOriginAdminRec.Body.Len() != 0 {
				t.Fatalf("same-origin admin HEAD %s must have empty body, got len=%d", relURL, sameOriginAdminRec.Body.Len())
			}
		} else {
			c08DecodeValidPNG(t, sameOriginAdminRec.Body.Bytes())
		}
	}
}

// TestC08DocsExamples_ThreeV1RoutesAndAuthIsolation 验证：
//  1. 唯一三条 /v1 业务接口（含 GET/HEAD、单尾斜杠无重定向、/v1/models 条目结构及 405 OpenAI 信封）均符合契约；
//  2. 已移除/不存在的业务路由一律返回 JSON 404（bad_request / invalid_request_error，不回落 SPA HTML）；
//  3. 管理员 Cookie 会话、应用 API Key、匿名访问三方身份严格隔离。
func TestC08DocsExamples_ThreeV1RoutesAndAuthIsolation(t *testing.T) {
	fx := newC08DocsFixture(t, c08FixtureOptions{})
	refPNG := mustMakeTestPNG(t, 6, 6, color.RGBA{R: 210, G: 90, B: 60, A: 255})

	// 1. /v1/models 支持 GET/HEAD 及单尾斜杠，无 301/307 重定向，且条目字段符合 OpenAI 列表契约。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/models"},
		{http.MethodGet, "/v1/models/"},
		{http.MethodHead, "/v1/models"},
		{http.MethodHead, "/v1/models/"},
	} {
		rec := c08DoJSON(fx.handler, tc.method, "http://gateway.test"+tc.path, fx.allChannelsKey, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s status = %d, want 200 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(strings.ToLower(rec.Header().Get("Content-Type")), "application/json") {
			t.Fatalf("%s %s Content-Type = %q, want application/json", tc.method, tc.path, rec.Header().Get("Content-Type"))
		}
		if tc.method == http.MethodHead {
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s must return empty body, got len=%d", tc.path, rec.Body.Len())
			}
			continue
		}
		payload := c08DecodeJSON(t, rec)
		if payload["object"] != "list" {
			t.Fatalf("GET %s object = %v, want list", tc.path, payload["object"])
		}
		data, ok := payload["data"].([]any)
		if !ok || len(data) == 0 {
			t.Fatalf("GET %s expected non-empty data list, got %#v", tc.path, payload)
		}
		for idx, rawItem := range data {
			item, ok := rawItem.(map[string]any)
			if !ok {
				t.Fatalf("GET %s data[%d] is not object: %#v", tc.path, idx, rawItem)
			}
			id, _ := item["id"].(string)
			ownedBy, _ := item["owned_by"].(string)
			perm, permOK := item["permission"].([]any)
			parentVal, hasParent := item["parent"]
			if strings.TrimSpace(id) == "" ||
				item["object"] != "model" ||
				item["created"] != float64(0) ||
				strings.TrimSpace(ownedBy) == "" ||
				!permOK || len(perm) != 0 ||
				item["root"] != id ||
				!hasParent || parentVal != nil {
				t.Fatalf("GET %s data[%d] schema mismatch: %#v", tc.path, idx, item)
			}
		}
	}

	// 2. /v1/images/generations 与 /v1/images/edits（含可选尾斜杠）正常工作。
	for _, genPath := range []string{"/v1/images/generations", "/v1/images/generations/"} {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test"+genPath, fx.allChannelsKey,
			`{"model":"gpt-image-2.6","prompt":"bauhaus poster"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status = %d, want 200 body=%s", genPath, rec.Code, rec.Body.String())
		}
	}
	for _, editPath := range []string{"/v1/images/edits", "/v1/images/edits/"} {
		buf, ct := c08BuildMultipartEdit(t, map[string]string{
			"model":  "gpt-image-2.6",
			"prompt": "neon night lighting",
		}, "image", [][]byte{refPNG}, nil, nil)
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test"+editPath, buf)
		req.Host = "gateway.test"
		req.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status = %d, want 200 body=%s", editPath, rec.Code, rec.Body.String())
		}
	}

	hitsBeforeNegatives := fx.outboundHits.Load()

	// 2b. 方法不匹配（GET /v1/images/generations）必须返回 405 OpenAI 错误信封（0 出站）。
	wrongMethodRec := c08DoJSON(fx.handler, http.MethodGet, "http://gateway.test/v1/images/generations", fx.allChannelsKey, "", nil)
	c08AssertOpenAIError(t, wrongMethodRec, http.StatusMethodNotAllowed, "bad_request", "invalid_request_error")

	// 3. 已移除/不存在的业务路由一律返回 JSON 404（bad_request + invalid_request_error），绝不回落 SPA HTML。
	for _, removedPath := range []string{
		"/v1/chat/completions",
		"/v1/responses",
		"/v1/videos",
		"/v1/embeddings",
	} {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test"+removedPath, fx.allChannelsKey,
			`{"model":"gpt-image-2.6"}`, nil)
		c08AssertOpenAIError(t, rec, http.StatusNotFound, "bad_request", "invalid_request_error")
	}

	// 4. 管理员 Cookie 会话（含 CSRF）访问三条 /v1/* 均必须返回 401，且 0 出站。
	adminModelsReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "http://gateway.test/v1/models", nil)
	adminModelsRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(adminModelsRec, adminModelsReq)
	c08AssertOpenAIError(t, adminModelsRec, http.StatusUnauthorized, "invalid_api_key", "authentication_error")

	adminGenReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"forbidden admin cookie"}`))
	adminGenReq.Header.Set("Content-Type", "application/json")
	adminGenRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(adminGenRec, adminGenReq)
	c08AssertOpenAIError(t, adminGenRec, http.StatusUnauthorized, "invalid_api_key", "authentication_error")

	editBuf, editCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "forbidden admin edit",
	}, "image", [][]byte{refPNG}, nil, nil)
	adminEditReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "http://gateway.test/v1/images/edits", editBuf)
	adminEditReq.Header.Set("Content-Type", editCT)
	adminEditRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(adminEditRec, adminEditReq)
	c08AssertOpenAIError(t, adminEditRec, http.StatusUnauthorized, "invalid_api_key", "authentication_error")

	// 管理员密码作为 Bearer 访问 /v1/models 同样 401。
	adminAsBearerRec := c08DoJSON(fx.handler, http.MethodGet, "http://gateway.test/v1/models", fx.adminSecret, "", nil)
	c08AssertOpenAIError(t, adminAsBearerRec, http.StatusUnauthorized, "invalid_api_key", "authentication_error")
	testkit.AssertNoSecrets(t, "admin bearer error", adminAsBearerRec.Body.String(), fx.adminSecret)

	// 匿名访问三条 /v1/* 一律 401。
	for _, anon := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/models", ""},
		{http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-2.6","prompt":"anon"}`},
		{http.MethodPost, "/v1/images/edits", `{"model":"gpt-image-2.6","prompt":"anon"}`},
	} {
		rec := c08DoJSON(fx.handler, anon.method, "http://gateway.test"+anon.path, "", anon.body, nil)
		c08AssertOpenAIError(t, rec, http.StatusUnauthorized, "invalid_api_key", "authentication_error")
	}

	// 5. 应用 API Key 访问管理端点（/api/settings、/api/keys、/api/accounts 等）均被 401 拒绝。
	for _, adminEndpoint := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/settings", ""},
		{http.MethodPost, "/api/settings", `{"patch":{"image_model_name":"hacked"}}`},
		{http.MethodGet, "/api/keys", ""},
		{http.MethodGet, "/api/accounts", ""},
	} {
		rec := c08DoJSON(fx.handler, adminEndpoint.method, "http://gateway.test"+adminEndpoint.path, fx.allChannelsKey, adminEndpoint.body, nil)
		c08AssertFastAPIError(t, adminEndpoint.method, rec, http.StatusUnauthorized, "")
		testkit.AssertNoSecrets(t, "admin 401", rec.Body.String(), fx.adminSecret, fx.allChannelsKey)
	}

	if fx.outboundHits.Load() != hitsBeforeNegatives {
		t.Fatalf("negative routes/auth checks must trigger 0 extra outbound calls: before=%d after=%d",
			hitsBeforeNegatives, fx.outboundHits.Load())
	}
}

// TestC08DocsExamples_DynamicModelNameKeyScopeAndAllowedRoutes 验证：
//  1. 热配置自定义 image_model_name 后，/v1/models 与 /v1/images/* 使用 ResolveImageModelWithConfig 同步生效；
//  2. 旧默认名 gpt-image-2.6 返回 400 unknown_model（0 出站）；
//  3. 单渠道 Key（仅 vivify）目录与调用严格隔离，越权渠道返回 403 permission_denied（0 出站）；
//  4. ChatGPT 仅 Web Key 与仅 Codex Key 严格按线路选号，缺对应线路账号时返回 503 no_available_account，绝不越线借号；
//  5. 仅凭 JWT client_id（无显式 line / is_codex 字段）自动识别为 Codex 账号并路由至 codex 线路。
func TestC08DocsExamples_DynamicModelNameKeyScopeAndAllowedRoutes(t *testing.T) {
	const customModel = "gpt-image-custom-c08"
	fx := newC08DocsFixture(t, c08FixtureOptions{
		imageModelName: customModel,
	})

	extractModelIDs := func(t *testing.T, handler http.Handler, apiKey string) []string {
		t.Helper()
		rec := c08DoJSON(handler, http.MethodGet, "http://gateway.test/v1/models", apiKey, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/models status = %d body=%s", rec.Code, rec.Body.String())
		}
		payload := c08DecodeJSON(t, rec)
		rawData, ok := payload["data"].([]any)
		if !ok {
			t.Fatalf("GET /v1/models missing data slice: %#v", payload)
		}
		out := make([]string, 0, len(rawData))
		for _, item := range rawData {
			obj, _ := item.(map[string]any)
			id, _ := obj["id"].(string)
			out = append(out, id)
		}
		return out
	}

	// 1. 全渠道 Key 看到 1 个自定义 ChatGPT 模型 + 8 款 vivify-* + 8 款 igly-* = 17 个。
	allIDs := extractModelIDs(t, fx.handler, fx.allChannelsKey)
	if len(allIDs) != 17 {
		t.Fatalf("all-channel /v1/models count = %d (%v), want 17", len(allIDs), allIDs)
	}
	var hasCustom, hasOldDefault bool
	var vivifyCount, iglyCount int
	for _, id := range allIDs {
		switch {
		case id == customModel:
			hasCustom = true
		case id == "gpt-image-2.6":
			hasOldDefault = true
		case strings.HasPrefix(id, "vivify-"):
			vivifyCount++
		case strings.HasPrefix(id, "igly-"):
			iglyCount++
		}
	}
	if !hasCustom || hasOldDefault || vivifyCount != 8 || iglyCount != 8 {
		t.Fatalf("unexpected model list: custom=%v oldDefault=%v vivify=%d igly=%d list=%v",
			hasCustom, hasOldDefault, vivifyCount, iglyCount, allIDs)
	}

	// 2. 请求旧默认名 gpt-image-2.6 返回 400 unknown_model 且 0 出站。
	oldModelRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
		`{"model":"gpt-image-2.6","prompt":"stale default model"}`, nil)
	c08AssertOpenAIError(t, oldModelRec, http.StatusBadRequest, media.ErrCodeUnknownModel, media.ErrTypeInvalidRequest)
	if fx.outboundHits.Load() != 0 {
		t.Fatalf("stale default model must trigger 0 outbound, got %d", fx.outboundHits.Load())
	}

	// 3. 单渠道 Key（仅 vivify）：/v1/models 仅含 8 款 vivify-*，调用 chatgpt/igly 均 403 permission_denied（0 出站）。
	vivifyIDs := extractModelIDs(t, fx.handler, fx.vivifyOnlyKey)
	if len(vivifyIDs) != 8 {
		t.Fatalf("vivify-only /v1/models count = %d (%v), want 8", len(vivifyIDs), vivifyIDs)
	}
	for _, id := range vivifyIDs {
		if !strings.HasPrefix(id, "vivify-") {
			t.Fatalf("vivify-only key saw unauthorized model %q", id)
		}
	}
	for _, forbiddenModel := range []string{customModel, "igly-gpt-image-2"} {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.vivifyOnlyKey,
			`{"model":"`+forbiddenModel+`","prompt":"unauthorized channel"}`, nil)
		c08AssertOpenAIError(t, rec, http.StatusForbidden, media.ErrCodePermissionDenied, media.ErrTypePermission)
	}
	if fx.outboundHits.Load() != 0 {
		t.Fatalf("unauthorized channel calls must trigger 0 outbound, got %d", fx.outboundHits.Load())
	}

	// 4. 双线路同时存在时：仅 Web Key 始终命中 web 线路账号，仅 Codex Key 始终命中 codex 线路账号。
	for i := 0; i < 3; i++ {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.chatgptWebKey,
			`{"model":"`+customModel+`","prompt":"web route only"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("web-only key generation failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		gotReq := fx.lastRecordedReq(t)
		if gotReq.AccountID != "acc-web-1" || gotReq.Model.LineID != "web" {
			t.Fatalf("web-only key routed to account=%q line=%q, want acc-web-1 / web", gotReq.AccountID, gotReq.Model.LineID)
		}
	}
	for i := 0; i < 3; i++ {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.chatgptCodexKey,
			`{"model":"`+customModel+`","prompt":"codex route only"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("codex-only key generation failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		gotReq := fx.lastRecordedReq(t)
		if gotReq.AccountID != "acc-codex-1" || gotReq.Model.LineID != "codex" {
			t.Fatalf("codex-only key routed to account=%q line=%q, want acc-codex-1 / codex", gotReq.AccountID, gotReq.Model.LineID)
		}
	}

	// 5. 缺少对应线路账号时返回 503 no_available_account，绝不越线借用另一条线路。
	t.Run("NoWebAccountBlocksWebOnlyKey", func(t *testing.T) {
		codexOnlyFX := newC08DocsFixture(t, c08FixtureOptions{
			imageModelName: customModel,
			rawAccounts: []map[string]any{
				{
					"id":           "acc-codex-only",
					"source_type":  "codex",
					"line":         "codex",
					"is_codex":     true,
					"status":       "正常",
					"enabled":      true,
					"quota":        10,
					"access_token": c08BuildTestJWT(map[string]any{"client_id": accounts.CodexOAuthClientID}),
				},
			},
		})
		if models := extractModelIDs(t, codexOnlyFX.handler, codexOnlyFX.chatgptWebKey); len(models) != 0 {
			t.Fatalf("web-only key should see 0 models when only line=codex account exists, got %v", models)
		}
		rec := c08DoJSON(codexOnlyFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", codexOnlyFX.chatgptWebKey,
			`{"model":"`+customModel+`","prompt":"must not borrow codex"}`, nil)
		c08AssertOpenAIError(t, rec, http.StatusServiceUnavailable, media.ErrCodeNoAvailableAccount, media.ErrTypeServer)
		if codexOnlyFX.outboundHits.Load() != 0 {
			t.Fatalf("web-only key with no web account must trigger 0 outbound, got %d", codexOnlyFX.outboundHits.Load())
		}
		// 对照：同池下 Codex 仅限 Key 可正常命中 codex 线路。
		okRec := c08DoJSON(codexOnlyFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", codexOnlyFX.chatgptCodexKey,
			`{"model":"`+customModel+`","prompt":"codex succeeds"}`, nil)
		if okRec.Code != http.StatusOK {
			t.Fatalf("codex-only key should succeed, got %d body=%s", okRec.Code, okRec.Body.String())
		}
		if got := codexOnlyFX.lastRecordedReq(t); got.AccountID != "acc-codex-only" || got.Model.LineID != "codex" {
			t.Fatalf("unexpected codex route: account=%q line=%q", got.AccountID, got.Model.LineID)
		}
	})

	t.Run("NoCodexAccountBlocksCodexOnlyKey", func(t *testing.T) {
		webOnlyFX := newC08DocsFixture(t, c08FixtureOptions{
			imageModelName: customModel,
			rawAccounts: []map[string]any{
				{
					"id":           "acc-web-only",
					"source_type":  "web",
					"line":         "web",
					"status":       "正常",
					"enabled":      true,
					"quota":        10,
					"access_token": c08BuildTestJWT(map[string]any{"client_id": "app_web_client_only"}),
				},
			},
		})
		if models := extractModelIDs(t, webOnlyFX.handler, webOnlyFX.chatgptCodexKey); len(models) != 0 {
			t.Fatalf("codex-only key should see 0 models when only web account exists, got %v", models)
		}
		rec := c08DoJSON(webOnlyFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", webOnlyFX.chatgptCodexKey,
			`{"model":"`+customModel+`","prompt":"must not borrow web"}`, nil)
		c08AssertOpenAIError(t, rec, http.StatusServiceUnavailable, media.ErrCodeNoAvailableAccount, media.ErrTypeServer)
		if webOnlyFX.outboundHits.Load() != 0 {
			t.Fatalf("codex-only key with no codex account must trigger 0 outbound, got %d", webOnlyFX.outboundHits.Load())
		}
		// 对照：同池下 Web 仅限 Key 可正常命中 web 线路。
		okRec := c08DoJSON(webOnlyFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", webOnlyFX.chatgptWebKey,
			`{"model":"`+customModel+`","prompt":"web succeeds"}`, nil)
		if okRec.Code != http.StatusOK {
			t.Fatalf("web-only key should succeed, got %d body=%s", okRec.Code, okRec.Body.String())
		}
		if got := webOnlyFX.lastRecordedReq(t); got.AccountID != "acc-web-only" || got.Model.LineID != "web" {
			t.Fatalf("unexpected web route: account=%q line=%q", got.AccountID, got.Model.LineID)
		}
	})

	// 6. 仅凭账号自身 JWT client_id（app_EMoamEEZ73f0CkXaXp7hrann），无显式 line 与 is_codex 字段时，
	//    自动识别为 Codex 账号并同时对自动分流 Key 与 Codex 专属 Key 路由至 codex 线路。
	t.Run("JWTClientIDOnlyIdentifiesCodexWithoutExplicitLineOrFlag", func(t *testing.T) {
		jwtCodexFX := newC08DocsFixture(t, c08FixtureOptions{
			imageModelName: customModel,
			rawAccounts: []map[string]any{
				{
					"id":           "acc-jwt-codex-only",
					"source_type":  "web",
					"status":       "正常",
					"enabled":      true,
					"quota":        10,
					"access_token": c08BuildTestJWT(map[string]any{"client_id": accounts.CodexOAuthClientID}),
				},
			},
		})
		if models := extractModelIDs(t, jwtCodexFX.handler, jwtCodexFX.chatgptCodexKey); len(models) != 1 || models[0] != customModel {
			t.Fatalf("codex-only key /v1/models = %v, want [%s]", models, customModel)
		}
		// 自动分流 Key 自动识别为 codex 线路。
		autoRec := c08DoJSON(jwtCodexFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", jwtCodexFX.allChannelsKey,
			`{"model":"`+customModel+`","prompt":"auto detect jwt codex"}`, nil)
		if autoRec.Code != http.StatusOK {
			t.Fatalf("auto key generation with JWT-only codex failed: %d %s", autoRec.Code, autoRec.Body.String())
		}
		if got := jwtCodexFX.lastRecordedReq(t); got.AccountID != "acc-jwt-codex-only" || got.Model.LineID != "codex" {
			t.Fatalf("auto key routed to account=%q line=%q, want acc-jwt-codex-only / codex", got.AccountID, got.Model.LineID)
		}
		// Codex 专属 Key 同样命中 codex 线路。
		codexRec := c08DoJSON(jwtCodexFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", jwtCodexFX.chatgptCodexKey,
			`{"model":"`+customModel+`","prompt":"codex key jwt detect"}`, nil)
		if codexRec.Code != http.StatusOK {
			t.Fatalf("codex-only key generation with JWT-only codex failed: %d %s", codexRec.Code, codexRec.Body.String())
		}
		if got := jwtCodexFX.lastRecordedReq(t); got.AccountID != "acc-jwt-codex-only" || got.Model.LineID != "codex" {
			t.Fatalf("codex-only key routed to account=%q line=%q, want acc-jwt-codex-only / codex", got.AccountID, got.Model.LineID)
		}
	})
}

// TestC08DocsExamples_GenerationsAndPrivateMediaOwnership 验证：
//  1. 省略 response_format 默认返回 b64_json（可解码为合法 PNG，无 url）；
//  2. 显式 response_format="url" 返回 /images/...，对原图 /images/<rel> 与缩略图 /image-thumbnails/<rel>
//     统一校验同 Key 200（HEAD 空体）、异 Key 404（HEAD 空体 / GET FastAPI detail）、匿名 401（HEAD 空体 / GET FastAPI detail）、
//     跨源 Origin/Sec-Fetch-Site + 管理员 Cookie 401、同源管理员 Cookie 200（CORP: same-origin 无 ACAO）；
//  3. multipart / 暗带参考图字段返回 400 unsupported_operation，n=0/n=5 返回 400 invalid_request，已删四渠道与未知模型返回 400 unknown_model（全部 0 出站）。
func TestC08DocsExamples_GenerationsAndPrivateMediaOwnership(t *testing.T) {
	fx := newC08DocsFixture(t, c08FixtureOptions{})

	// 1. 省略 response_format 默认返回 b64_json（无 url），且可解码为合法 PNG。
	b64Rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
		`{"model":"gpt-image-2.6","prompt":"minimalist paper collage"}`, nil)
	if b64Rec.Code != http.StatusOK {
		t.Fatalf("default b64_json generation failed: %d %s", b64Rec.Code, b64Rec.Body.String())
	}
	b64Payload := c08DecodeJSON(t, b64Rec)
	b64Items, ok := b64Payload["data"].([]any)
	if !ok || len(b64Items) != 1 {
		t.Fatalf("expected 1 image item, got %#v", b64Payload)
	}
	firstB64, _ := b64Items[0].(map[string]any)
	if _, hasURL := firstB64["url"]; hasURL {
		t.Fatalf("default b64_json response must not include url: %#v", firstB64)
	}
	encoded, _ := firstB64["b64_json"].(string)
	rawPNG, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode b64_json: %v", err)
	}
	decodedImg := c08DecodeValidPNG(t, rawPNG)
	if decodedImg.Bounds().Dx() != 8 || decodedImg.Bounds().Dy() != 8 {
		t.Fatalf("decoded PNG size = %v, want 8x8", decodedImg.Bounds())
	}

	// 2. 显式 response_format="url" 返回 /images/... 并校验原图与缩略图双路径私图归属读取边界。
	urlRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
		`{"model":"gpt-image-2.6","prompt":"private gallery check","response_format":"url"}`, nil)
	if urlRec.Code != http.StatusOK {
		t.Fatalf("url generation failed: %d %s", urlRec.Code, urlRec.Body.String())
	}
	urlPayload := c08DecodeJSON(t, urlRec)
	urlItems := urlPayload["data"].([]any)
	firstURLItem := urlItems[0].(map[string]any)
	if _, hasB64 := firstURLItem["b64_json"]; hasB64 {
		t.Fatalf("response_format=url must not include b64_json: %#v", firstURLItem)
	}
	fullURL, _ := firstURLItem["url"].(string)
	if !strings.HasPrefix(fullURL, "http://gateway.test/images/") {
		t.Fatalf("unexpected image url = %q", fullURL)
	}
	mediaRelURL := strings.TrimPrefix(fullURL, "http://gateway.test")
	thumbRelURL := "/image-thumbnails/" + strings.TrimPrefix(mediaRelURL, "/images/")

	t.Run("ProtectedOriginalImage", func(t *testing.T) {
		c08AssertProtectedMediaAccess(t, fx, mediaRelURL)
	})
	t.Run("ProtectedThumbnailImage", func(t *testing.T) {
		c08AssertProtectedMediaAccess(t, fx, thumbRelURL)
	})

	hitsBeforeReject := fx.outboundHits.Load()

	// 3. multipart/form-data 请求文生图 -> 400 unsupported_operation（0 出站）。
	mpBuf, mpCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "multipart on generations",
	}, "image", [][]byte{fx.defaultPNG}, nil, nil)
	mpGenReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations", mpBuf)
	mpGenReq.Host = "gateway.test"
	mpGenReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	mpGenReq.Header.Set("Content-Type", mpCT)
	mpGenRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(mpGenRec, mpGenReq)
	c08AssertOpenAIError(t, mpGenRec, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest)

	// JSON 暗带 image / images / mask 字段 -> 400 unsupported_operation（0 出站）。
	b64Sample := base64.StdEncoding.EncodeToString(fx.defaultPNG)
	for _, payload := range []string{
		`{"model":"gpt-image-2.6","prompt":"x","image":"` + b64Sample + `"}`,
		`{"model":"gpt-image-2.6","prompt":"x","images":["` + b64Sample + `"]}`,
		`{"model":"gpt-image-2.6","prompt":"x","mask":"` + b64Sample + `"}`,
	} {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, payload, nil)
		c08AssertOpenAIError(t, rec, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest)
	}

	// n=0 与 n=5 -> 400 invalid_request（0 出站）。
	for _, payload := range []string{
		`{"model":"gpt-image-2.6","prompt":"x","n":0}`,
		`{"model":"gpt-image-2.6","prompt":"x","n":5}`,
	} {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, payload, nil)
		c08AssertOpenAIError(t, rec, http.StatusBadRequest, media.ErrCodeInvalidRequest, media.ErrTypeInvalidRequest)
	}

	// 已删四渠道（firefly / gptimage2 / elss / tokshub）与未知模型 -> 400 unknown_model（0 出站）。
	for _, badModel := range []string{
		"firefly-gpt-image-2",
		"gptimage2-gpt-image-2",
		"elss-gpt-image-2",
		"tokshub-gpt-image-2",
		"unknown-c08-model",
		"gpt-4o",
	} {
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
			`{"model":"`+badModel+`","prompt":"cube"}`, nil)
		c08AssertOpenAIError(t, rec, http.StatusBadRequest, media.ErrCodeUnknownModel, media.ErrTypeInvalidRequest)
	}

	if fx.outboundHits.Load() != hitsBeforeReject {
		t.Fatalf("rejected generation requests must trigger 0 extra outbound calls: before=%d after=%d",
			hitsBeforeReject, fx.outboundHits.Load())
	}
}

// c08ChatGPTExecutorBridge 将真实 chatgpt.Plugin 桥接为 media.ChannelExecutor，
// 用于在无外网环境下真实校验 ChatGPT 编辑链路的本地 Mask 尺寸校验（0 出站拦截）。
func c08ChatGPTExecutorBridge(plugin chatgpt.Plugin) media.ChannelExecutor {
	return media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		tok, _ := req.AccountProviderView["access_token"].(string)
		imgReq := channels.ImageRequest{
			AccessToken:   tok,
			LineID:        req.Model.LineID,
			Account:       req.AccountProviderView,
			Proxy:         req.ProxyURL,
			RequireProxy:  req.RequireProxy,
			SkipSSLVerify: req.SkipSSLVerify,
			Model:         req.Model.ID,
			Prompt:        req.Prompt,
			Size:          req.Size,
			Quality:       req.Quality,
			N:             req.N,
		}
		var (
			res channels.MediaResult
			err error
		)
		if req.Operation == media.OpEdit {
			editReq := channels.EditRequest{
				ImageRequest: imgReq,
				Images:       make([]channels.InputImage, 0, len(req.Images)),
			}
			for i, in := range req.Images {
				editReq.Images = append(editReq.Images, channels.InputImage{
					Bytes:       in.Bytes,
					ContentType: in.ContentType,
					FileName:    in.FileName,
				})
				if i == 0 {
					editReq.ImageBytes = in.Bytes
					editReq.ContentType = in.ContentType
				}
			}
			if req.Mask != nil {
				editReq.Mask = &channels.InputImage{
					Bytes:       req.Mask.Bytes,
					ContentType: req.Mask.ContentType,
					FileName:    req.Mask.FileName,
				}
			}
			res, err = plugin.Edit(ctx, editReq)
		} else {
			res, err = plugin.Generate(ctx, imgReq)
		}
		if err != nil {
			return media.ProviderOutput{}, err
		}
		outputs := make([]media.ProviderImageOutput, 0, len(res.Images))
		for _, img := range res.Images {
			outputs = append(outputs, media.ProviderImageOutput{
				Bytes:         img.Bytes,
				ContentType:   img.ContentType,
				RevisedPrompt: img.RevisedPrompt,
			})
		}
		return media.ProviderOutput{
			Images:        outputs,
			UpstreamID:    res.UpstreamID,
			OutboundCount: req.N,
		}, nil
	})
}

// TestC08DocsExamples_EditsMultiRefMaskAndChannelRejection 验证：
//  1. ChatGPT multipart 多参考图（image 与 image[] 字段）+ 同尺寸 PNG Alpha mask 编辑，覆盖默认 b64_json 与 url；
//  2. ChatGPT JSON 同时传 images（纯 Base64 与 data:image/png;base64,...）与 mask（data URL）编辑成功；
//  3. 真实 chatgpt.Plugin 遇到 8x8 参考图 + 4x4 PNG mask 尺寸失配时返回 400 invalid_image 且 0 出站；
//  4. Vivify 与 igly 渠道编辑一律返回 400 unsupported_operation 且 0 选号、0 出站；
//  5. 远程 URL（JSON 与 multipart 文本字段）、缺参考图、超过 16 张参考图全部按精确错误码 400 拒绝且 0 出站。
func TestC08DocsExamples_EditsMultiRefMaskAndChannelRejection(t *testing.T) {
	fx := newC08DocsFixture(t, c08FixtureOptions{})
	ref1 := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 220, G: 60, B: 60, A: 255})
	ref2 := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 60, G: 180, B: 90, A: 255})
	maskAlpha := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 255, G: 255, B: 255, A: 0})

	// 1. ChatGPT multipart 2 张参考图（image 字段）+ 1 张同尺寸 PNG Alpha mask（默认 b64_json）。
	mpBuf, mpCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "merge two references using alpha mask",
	}, "image", [][]byte{ref1, ref2}, maskAlpha, nil)
	mpReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", mpBuf)
	mpReq.Host = "gateway.test"
	mpReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	mpReq.Header.Set("Content-Type", mpCT)
	mpRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(mpRec, mpReq)
	if mpRec.Code != http.StatusOK {
		t.Fatalf("ChatGPT multipart multi-ref + mask edit failed: %d %s", mpRec.Code, mpRec.Body.String())
	}
	gotMPReq := fx.lastRecordedReq(t)
	if gotMPReq.Operation != media.OpEdit || len(gotMPReq.Images) != 2 || gotMPReq.Mask == nil {
		t.Fatalf("Executor received unexpected edit request: op=%q images=%d maskNil=%v",
			gotMPReq.Operation, len(gotMPReq.Images), gotMPReq.Mask == nil)
	}
	if !bytes.Equal(gotMPReq.Images[0].Bytes, ref1) || !bytes.Equal(gotMPReq.Images[1].Bytes, ref2) || !bytes.Equal(gotMPReq.Mask.Bytes, maskAlpha) {
		t.Fatal("Executor reference images or mask bytes do not match uploaded PNGs")
	}
	mpPayload := c08DecodeJSON(t, mpRec)
	mpFirst := mpPayload["data"].([]any)[0].(map[string]any)
	if _, hasURL := mpFirst["url"]; hasURL {
		t.Fatalf("default edit b64_json response must not include url: %#v", mpFirst)
	}
	mpDecoded, err := base64.StdEncoding.DecodeString(mpFirst["b64_json"].(string))
	if err != nil {
		t.Fatalf("decode edit b64_json: %v", err)
	}
	c08DecodeValidPNG(t, mpDecoded)

	// 1b. ChatGPT multipart 使用 image[] 字段上传多参考图 + mask。
	mpBracketBuf, mpBracketCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "merge two references via image[] field",
	}, "image[]", [][]byte{ref1, ref2}, maskAlpha, nil)
	mpBracketReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", mpBracketBuf)
	mpBracketReq.Host = "gateway.test"
	mpBracketReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	mpBracketReq.Header.Set("Content-Type", mpBracketCT)
	mpBracketRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(mpBracketRec, mpBracketReq)
	if mpBracketRec.Code != http.StatusOK {
		t.Fatalf("ChatGPT multipart image[] + mask edit failed: %d %s", mpBracketRec.Code, mpBracketRec.Body.String())
	}
	gotBracketReq := fx.lastRecordedReq(t)
	if gotBracketReq.Operation != media.OpEdit || len(gotBracketReq.Images) != 2 || gotBracketReq.Mask == nil {
		t.Fatalf("Executor image[] edit mismatch: op=%q images=%d maskNil=%v",
			gotBracketReq.Operation, len(gotBracketReq.Images), gotBracketReq.Mask == nil)
	}
	if !bytes.Equal(gotBracketReq.Images[0].Bytes, ref1) || !bytes.Equal(gotBracketReq.Images[1].Bytes, ref2) || !bytes.Equal(gotBracketReq.Mask.Bytes, maskAlpha) {
		t.Fatal("Executor image[] reference images or mask bytes mismatch")
	}

	// 1c. ChatGPT multipart 显式 response_format="url" 返回同 Key 可读 /images/...。
	mpURLBuf, mpURLCT := c08BuildMultipartEdit(t, map[string]string{
		"model":           "gpt-image-2.6",
		"prompt":          "edit returning url",
		"response_format": "url",
	}, "image", [][]byte{ref1, ref2}, maskAlpha, nil)
	mpURLReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", mpURLBuf)
	mpURLReq.Host = "gateway.test"
	mpURLReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	mpURLReq.Header.Set("Content-Type", mpURLCT)
	mpURLRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(mpURLRec, mpURLReq)
	if mpURLRec.Code != http.StatusOK {
		t.Fatalf("ChatGPT multipart url edit failed: %d %s", mpURLRec.Code, mpURLRec.Body.String())
	}
	editURL := c08DecodeJSON(t, mpURLRec)["data"].([]any)[0].(map[string]any)["url"].(string)
	editMediaGet := c08DoJSON(fx.handler, http.MethodGet, editURL, fx.allChannelsKey, "", nil)
	if editMediaGet.Code != http.StatusOK {
		t.Fatalf("GET %s with owner key = %d, want 200", editURL, editMediaGet.Code)
	}
	c08DecodeValidPNG(t, editMediaGet.Body.Bytes())

	// 2. ChatGPT JSON 同时支持 images（纯 Base64 + data:image/png;base64,...）与 mask（data URL）。
	rawB64 := base64.StdEncoding.EncodeToString(ref1)
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(ref2)
	maskDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(maskAlpha)
	jsonBody, _ := json.Marshal(map[string]any{
		"model":  "gpt-image-2.6",
		"prompt": "json base64, data url and mask edit",
		"images": []string{rawB64, dataURL},
		"mask":   maskDataURL,
	})
	jsonEditRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/edits", fx.allChannelsKey, string(jsonBody), nil)
	if jsonEditRec.Code != http.StatusOK {
		t.Fatalf("ChatGPT JSON images + mask edit failed: %d %s", jsonEditRec.Code, jsonEditRec.Body.String())
	}
	gotJSONReq := fx.lastRecordedReq(t)
	if len(gotJSONReq.Images) != 2 || gotJSONReq.Mask == nil ||
		!bytes.Equal(gotJSONReq.Images[0].Bytes, ref1) ||
		!bytes.Equal(gotJSONReq.Images[1].Bytes, ref2) ||
		!bytes.Equal(gotJSONReq.Mask.Bytes, maskAlpha) {
		t.Fatalf("JSON edit decoded images/mask mismatch: len=%d maskNil=%v", len(gotJSONReq.Images), gotJSONReq.Mask == nil)
	}

	// 2b. 桥接真实 chatgpt.Plugin 验证 8x8 参考图 + 4x4 PNG mask 尺寸失配在本地返回 400 invalid_image 且 0 出站！
	t.Run("RealChatGPTPluginMaskDimensionMismatchZeroOutbound", func(t *testing.T) {
		var upstreamHits atomic.Int32
		mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer mockUpstream.Close()

		goTr := transport.NewGoTransport(transport.GoTransportOptions{DialTimeout: 2 * time.Second})
		t.Cleanup(func() { _ = goTr.Close() })

		plugin := chatgpt.Plugin{
			Transport:      goTr,
			BaseURL:        mockUpstream.URL,
			ImageModelName: "gpt-image-2.6",
			Requirements:   chatgpt.StaticRequirements{},
		}
		realFX := newC08DocsFixture(t, c08FixtureOptions{
			executor: c08ChatGPTExecutorBridge(plugin),
		})
		mismatchMask4x4 := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 255, G: 255, B: 255, A: 0})

		// multipart 尺寸失配
		badMaskBuf, badMaskCT := c08BuildMultipartEdit(t, map[string]string{
			"model":  "gpt-image-2.6",
			"prompt": "mismatched mask dimensions multipart",
		}, "image", [][]byte{ref1}, mismatchMask4x4, nil)
		badMaskReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", badMaskBuf)
		badMaskReq.Host = "gateway.test"
		badMaskReq.Header.Set("Authorization", "Bearer "+realFX.allChannelsKey)
		badMaskReq.Header.Set("Content-Type", badMaskCT)
		badMaskRec := httptest.NewRecorder()
		realFX.handler.ServeHTTP(badMaskRec, badMaskReq)
		c08AssertOpenAIError(t, badMaskRec, http.StatusBadRequest, media.ErrCodeInvalidImage, media.ErrTypeInvalidRequest)

		// JSON 尺寸失配
		badMaskJSON, _ := json.Marshal(map[string]any{
			"model":  "gpt-image-2.6",
			"prompt": "mismatched mask dimensions json",
			"images": []string{rawB64},
			"mask":   "data:image/png;base64," + base64.StdEncoding.EncodeToString(mismatchMask4x4),
		})
		badMaskJSONRec := c08DoJSON(realFX.handler, http.MethodPost, "http://gateway.test/v1/images/edits", realFX.allChannelsKey, string(badMaskJSON), nil)
		c08AssertOpenAIError(t, badMaskJSONRec, http.StatusBadRequest, media.ErrCodeInvalidImage, media.ErrTypeInvalidRequest)

		if upstreamHits.Load() != 0 {
			t.Fatalf("mask dimension mismatch must trigger 0 outbound requests, got %d", upstreamHits.Load())
		}
	})

	hitsBeforeReject := fx.outboundHits.Load()

	// 3. Vivify 与 igly 使用全渠道 Key 发起编辑：一律 400 unsupported_operation 且 0 出站。
	for _, modelID := range []string{"vivify-gpt-image-2", "igly-gpt-image-2"} {
		// multipart 提交
		buf, ct := c08BuildMultipartEdit(t, map[string]string{
			"model":  modelID,
			"prompt": "unsupported channel edit",
		}, "image", [][]byte{ref1}, nil, nil)
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", buf)
		req.Host = "gateway.test"
		req.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		c08AssertOpenAIError(t, rec, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest)

		// JSON 提交
		jRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/edits", fx.allChannelsKey,
			`{"model":"`+modelID+`","prompt":"unsupported json edit","images":["`+dataURL+`"]}`, nil)
		c08AssertOpenAIError(t, jRec, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest)
	}

	// 3b. 验证 0 选号（即使号池里完全没有 vivify / igly 账号，也必须在选号前返回 400 unsupported_operation 而非 503 no_available_account）。
	emptyPoolFX := newC08DocsFixture(t, c08FixtureOptions{
		rawAccounts: []map[string]any{},
	})
	for _, modelID := range []string{"vivify-gpt-image-2", "igly-gpt-image-2"} {
		buf, ct := c08BuildMultipartEdit(t, map[string]string{
			"model":  modelID,
			"prompt": "zero account selection proof",
		}, "image", [][]byte{ref1}, nil, nil)
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", buf)
		req.Host = "gateway.test"
		req.Header.Set("Authorization", "Bearer "+emptyPoolFX.allChannelsKey)
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		emptyPoolFX.handler.ServeHTTP(rec, req)
		c08AssertOpenAIError(t, rec, http.StatusBadRequest, media.ErrCodeUnsupportedOperation, media.ErrTypeInvalidRequest)
	}
	if emptyPoolFX.outboundHits.Load() != 0 {
		t.Fatalf("emptyPoolFX unsupported edits must trigger 0 outbound, got %d", emptyPoolFX.outboundHits.Load())
	}

	// 4. 远程 URL 拒绝（JSON 与 multipart 非法 URL 字段）-> 400 invalid_image（0 出站）。
	remoteJSONRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/edits", fx.allChannelsKey,
		`{"model":"gpt-image-2.6","prompt":"ssrf","images":["https://example.com/ref.png"]}`, nil)
	c08AssertOpenAIError(t, remoteJSONRec, http.StatusBadRequest, media.ErrCodeInvalidImage, media.ErrTypeInvalidRequest)

	remoteMPBuf, remoteMPCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "ssrf multipart",
	}, "image", nil, nil, [][2]string{{"image", "https://example.com/ref.png"}})
	remoteMPReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", remoteMPBuf)
	remoteMPReq.Host = "gateway.test"
	remoteMPReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	remoteMPReq.Header.Set("Content-Type", remoteMPCT)
	remoteMPRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(remoteMPRec, remoteMPReq)
	c08AssertOpenAIError(t, remoteMPRec, http.StatusBadRequest, media.ErrCodeInvalidImage, media.ErrTypeInvalidRequest)

	// 5. 缺参考图（JSON 与 multipart）-> 400 missing_image（0 出站）。
	missingJSONRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/edits", fx.allChannelsKey,
		`{"model":"gpt-image-2.6","prompt":"missing image"}`, nil)
	c08AssertOpenAIError(t, missingJSONRec, http.StatusBadRequest, media.ErrCodeMissingImage, media.ErrTypeInvalidRequest)

	missingMPBuf, missingMPCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "missing multipart image",
	}, "image", nil, nil, nil)
	missingMPReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", missingMPBuf)
	missingMPReq.Host = "gateway.test"
	missingMPReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	missingMPReq.Header.Set("Content-Type", missingMPCT)
	missingMPRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(missingMPRec, missingMPReq)
	c08AssertOpenAIError(t, missingMPRec, http.StatusBadRequest, media.ErrCodeMissingImage, media.ErrTypeInvalidRequest)

	// 6. 超过 16 张参考图（17 张，覆盖 JSON 与 multipart）-> 400 invalid_image（0 出站）。
	seventeenB64 := make([]string, 17)
	seventeenRaw := make([][]byte, 17)
	for i := 0; i < 17; i++ {
		seventeenB64[i] = rawB64
		seventeenRaw[i] = ref1
	}
	tooManyJSONBytes, _ := json.Marshal(map[string]any{
		"model":  "gpt-image-2.6",
		"prompt": "too many images json",
		"images": seventeenB64,
	})
	tooManyJSONRec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/edits", fx.allChannelsKey, string(tooManyJSONBytes), nil)
	c08AssertOpenAIError(t, tooManyJSONRec, http.StatusBadRequest, media.ErrCodeInvalidImage, media.ErrTypeInvalidRequest)

	tooManyMPBuf, tooManyMPCT := c08BuildMultipartEdit(t, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "too many images multipart",
	}, "image", seventeenRaw, nil, nil)
	tooManyMPReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", tooManyMPBuf)
	tooManyMPReq.Host = "gateway.test"
	tooManyMPReq.Header.Set("Authorization", "Bearer "+fx.allChannelsKey)
	tooManyMPReq.Header.Set("Content-Type", tooManyMPCT)
	tooManyMPRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(tooManyMPRec, tooManyMPReq)
	c08AssertOpenAIError(t, tooManyMPRec, http.StatusBadRequest, media.ErrCodeInvalidImage, media.ErrTypeInvalidRequest)

	if fx.outboundHits.Load() != hitsBeforeReject {
		t.Fatalf("all rejected edit requests must trigger 0 extra outbound calls: before=%d after=%d",
			hitsBeforeReject, fx.outboundHits.Load())
	}
}

// TestC08DocsExamples_IPAccessPolicyEnforcement 验证双层 IP/CIDR 访问控制：
//   - 被全局或密钥级黑白名单拒绝的来源 IP 请求 /v1/models、/v1/images/generations 返回 403 OpenAI 信封（ip_not_allowed，0 出站）；
//   - 请求 /images/<rel> 与 /image-thumbnails/<rel> 返回 403 FastAPI {"detail":{"error":...,"code":"ip_not_allowed"}}（HEAD 空体）；
//   - 允许来源 IP 正常放行。
func TestC08DocsExamples_IPAccessPolicyEnforcement(t *testing.T) {
	policyProvider := IPAccessPolicyFunc(func(_ context.Context, keyID string) (IPAccessSnapshot, error) {
		snap := IPAccessSnapshot{
			Global: IPListRule{
				Allow: []string{"203.0.113.0/24"},
				Deny:  []string{"203.0.113.99/32"},
			},
		}
		if keyID == "key-c08-all" {
			snap.Key = IPListRule{
				Deny: []string{"203.0.113.50/32"},
			}
		}
		return snap, nil
	})
	fx := newC08DocsFixture(t, c08FixtureOptions{
		ipAccessPolicy: policyProvider,
	})

	const allowedRemote = "203.0.113.10:44321"
	// 先由允许 IP 生成一张图片，用于后续测试 /images/<rel> 与 /image-thumbnails/<rel> 的 IP 拒绝。
	genOK := c08DoJSONWithRemoteAddr(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
		`{"model":"gpt-image-2.6","prompt":"ip policy seed","response_format":"url"}`, allowedRemote, nil)
	if genOK.Code != http.StatusOK {
		t.Fatalf("allowed IP generation failed: %d %s", genOK.Code, genOK.Body.String())
	}
	fullURL := c08DecodeJSON(t, genOK)["data"].([]any)[0].(map[string]any)["url"].(string)
	mediaRelURL := strings.TrimPrefix(fullURL, "http://gateway.test")
	thumbRelURL := "/image-thumbnails/" + strings.TrimPrefix(mediaRelURL, "/images/")

	// 允许 IP 可正常访问 /v1/models 与私有原图。
	modelsOK := c08DoJSONWithRemoteAddr(fx.handler, http.MethodGet, "http://gateway.test/v1/models", fx.allChannelsKey, "", allowedRemote, nil)
	if modelsOK.Code != http.StatusOK {
		t.Fatalf("allowed IP GET /v1/models = %d, want 200", modelsOK.Code)
	}
	mediaOK := c08DoJSONWithRemoteAddr(fx.handler, http.MethodGet, "http://gateway.test"+mediaRelURL, fx.allChannelsKey, "", allowedRemote, nil)
	if mediaOK.Code != http.StatusOK {
		t.Fatalf("allowed IP GET %s = %d, want 200", mediaRelURL, mediaOK.Code)
	}

	hitsBeforeDeny := fx.outboundHits.Load()

	// 覆盖三类被拒 IP：不在全局白名单、命中全局黑名单、命中密钥级黑名单。
	for _, tc := range []struct {
		name       string
		remoteAddr string
	}{
		{"outside_global_allow", "198.51.100.7:12345"},
		{"in_global_deny", "203.0.113.99:12345"},
		{"in_key_deny", "203.0.113.50:12345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// /v1/models -> 403 OpenAI 信封 ip_not_allowed
			mRec := c08DoJSONWithRemoteAddr(fx.handler, http.MethodGet, "http://gateway.test/v1/models", fx.allChannelsKey, "", tc.remoteAddr, nil)
			c08AssertOpenAIError(t, mRec, http.StatusForbidden, "ip_not_allowed", media.ErrTypePermission)

			// /v1/images/generations -> 403 OpenAI 信封 ip_not_allowed（0 出站）
			gRec := c08DoJSONWithRemoteAddr(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
				`{"model":"gpt-image-2.6","prompt":"blocked by ip"}`, tc.remoteAddr, nil)
			c08AssertOpenAIError(t, gRec, http.StatusForbidden, "ip_not_allowed", media.ErrTypePermission)

			// /images/<rel> 与 /image-thumbnails/<rel> -> 403 FastAPI {"detail":{"error":...,"code":"ip_not_allowed"}}
			for _, rel := range []string{mediaRelURL, thumbRelURL} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					pRec := c08DoJSONWithRemoteAddr(fx.handler, method, "http://gateway.test"+rel, fx.allChannelsKey, "", tc.remoteAddr, nil)
					c08AssertFastAPIError(t, method, pRec, http.StatusForbidden, "ip_not_allowed")
				}
			}
		})
	}

	if fx.outboundHits.Load() != hitsBeforeDeny {
		t.Fatalf("IP-blocked requests must trigger 0 extra outbound calls: before=%d after=%d",
			hitsBeforeDeny, fx.outboundHits.Load())
	}
}

// c08VivifyExecutorBridge 将真实 vivify.Plugin（由真实 GoTransport 驱动）桥接为 media.ChannelExecutor，
// 用于无外部网络的回环端到端测试（提交窗口断连 PreUpstream=false 与强制代理 503 零直连泄露）。
func c08VivifyExecutorBridge(plugin *vivify.Plugin) media.ChannelExecutor {
	return media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		tok, _ := req.AccountProviderView["session_token"].(string)
		res, err := plugin.Generate(ctx, channels.ImageRequest{
			AccessToken:   tok,
			LineID:        req.Model.LineID,
			Account:       req.AccountProviderView,
			Proxy:         req.ProxyURL,
			RequireProxy:  req.RequireProxy,
			SkipSSLVerify: req.SkipSSLVerify,
			Model:         req.Model.ID,
			Prompt:        req.Prompt,
			Size:          req.Size,
			Quality:       req.Quality,
			N:             req.N,
		})
		if err != nil {
			return media.ProviderOutput{}, err
		}
		outputs := make([]media.ProviderImageOutput, 0, len(res.Images))
		for _, img := range res.Images {
			outputs = append(outputs, media.ProviderImageOutput{
				Bytes:         img.Bytes,
				ContentType:   img.ContentType,
				RevisedPrompt: img.RevisedPrompt,
			})
		}
		return media.ProviderOutput{
			Images:        outputs,
			UpstreamID:    res.UpstreamID,
			OutboundCount: req.N,
		}, nil
	})
}

// TestC08DocsExamples_IdempotencyPendingVerificationAndMandatoryProxyFailClosed 验证：
//  1. Idempotency-Key 同载荷复用结果（Executor 仅 1 次），同键异载荷返回 409 idempotency_conflict；
//  2. 提交窗口经代理转发后断连（transport.ProxyError.PreUpstream == false）进入 pending_verification，
//     首次返回 502 verification_pending（不自动重提），同键重放返回 409 verification_pending（0 新增出站）；
//  3. 真实 proxy.Resolver + transport.GoTransport 指向已关闭 loopback 代理端口时返回 503 proxy_unavailable，
//     且本地 httptest.Server 模拟上游收到 0 次直连请求、响应体零凭据泄露。
func TestC08DocsExamples_IdempotencyPendingVerificationAndMandatoryProxyFailClosed(t *testing.T) {
	t.Run("IdempotencyReplayAndConflict", func(t *testing.T) {
		fx := newC08DocsFixture(t, c08FixtureOptions{})
		headers := map[string]string{"Idempotency-Key": "idem-c08-replay-1"}
		payload := `{"model":"gpt-image-2.6","prompt":"deterministic poster","response_format":"url"}`

		rec1 := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, payload, headers)
		if rec1.Code != http.StatusOK || fx.outboundHits.Load() != 1 {
			t.Fatalf("first call failed: code=%d hits=%d body=%s", rec1.Code, fx.outboundHits.Load(), rec1.Body.String())
		}
		url1 := c08DecodeJSON(t, rec1)["data"].([]any)[0].(map[string]any)["url"].(string)

		// 同 Idempotency-Key + 同请求体：直接复用结果，Executor 仍仅调用 1 次。
		rec2 := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, payload, headers)
		if rec2.Code != http.StatusOK || fx.outboundHits.Load() != 1 {
			t.Fatalf("replay failed: code=%d hits=%d body=%s", rec2.Code, fx.outboundHits.Load(), rec2.Body.String())
		}
		url2 := c08DecodeJSON(t, rec2)["data"].([]any)[0].(map[string]any)["url"].(string)
		if url1 != url2 {
			t.Fatalf("idempotent replay url mismatch: %q vs %q", url1, url2)
		}

		// 同 Idempotency-Key + 不同请求体：409 idempotency_conflict，0 新增出站。
		conflictPayload := `{"model":"gpt-image-2.6","prompt":"mutated prompt","response_format":"url"}`
		rec3 := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, conflictPayload, headers)
		c08AssertOpenAIError(t, rec3, http.StatusConflict, media.ErrCodeIdempotencyConflict, media.ErrTypeInvalidRequest)
		if fx.outboundHits.Load() != 1 {
			t.Fatalf("idempotency conflict must not trigger outbound: hits=%d", fx.outboundHits.Load())
		}
	})

	t.Run("SubmitDisconnectPendingVerificationNoAutoRetry", func(t *testing.T) {
		var upstreamHits atomic.Int32
		// 本地模拟上游：收到提交 POST 后直接 Hijack 掐断连接，模拟隧道建立后提交窗口断连（PreUpstream == false）。
		disconnectUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamHits.Add(1)
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer disconnectUpstream.Close()

		mockProxy := testkit.NewMockProxy(t, "", "")
		proxyReg := proxy.NewGroupRegistry()
		proxyReg.SetDefaultReference(mockProxy.ProxyURL())
		proxyResolver := proxy.NewResolver(proxyReg, nil)

		goTr := transport.NewGoTransport(transport.GoTransportOptions{
			DialTimeout: 2 * time.Second,
		})
		t.Cleanup(func() { _ = goTr.Close() })

		vivifyPlugin := vivify.NewPlugin(vivify.Config{
			Transport:      goTr,
			BaseURL:        disconnectUpstream.URL,
			RequestTimeout: 5 * time.Second,
		})

		fx := newC08DocsFixture(t, c08FixtureOptions{
			proxyResolver: proxyResolver,
			executor:      c08VivifyExecutorBridge(vivifyPlugin),
		})

		idemHeaders := map[string]string{"Idempotency-Key": "idem-c08-disconnect-preupstream-false"}
		body := `{"model":"vivify-gpt-image-2","prompt":"drop after submit"}`

		// 首次请求：经 MockProxy 转发至上游后上游断连（PreUpstream == false），
		// 返回 502 verification_pending 并落入待核验态，且绝不自动重提（upstreamHits == 1）。
		rec1 := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, body, idemHeaders)
		c08AssertOpenAIError(t, rec1, http.StatusBadGateway, media.ErrCodeVerificationPending, media.ErrTypeServer)
		if upstreamHits.Load() != 1 {
			t.Fatalf("submit disconnect must not auto-retry: upstreamHits = %d, want 1", upstreamHits.Load())
		}
		if proxyRecords := mockProxy.Records(); len(proxyRecords) != 1 {
			t.Fatalf("expected exactly 1 proxied request, got %d", len(proxyRecords))
		}

		// 再次以相同 Idempotency-Key 与相同请求体重放：必须返回 409 verification_pending，0 新增出站！
		rec2 := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey, body, idemHeaders)
		c08AssertOpenAIError(t, rec2, http.StatusConflict, media.ErrCodeVerificationPending, media.ErrTypeInvalidRequest)
		if upstreamHits.Load() != 1 {
			t.Fatalf("replay in pending_verification must not hit upstream again: upstreamHits = %d, want 1", upstreamHits.Load())
		}

		// 核对管理端待核验列表已入账该任务。
		listReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/diagnostics/pending-verifications", nil)
		listRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(listRec, listReq)
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/diagnostics/pending-verifications = %d body=%s", listRec.Code, listRec.Body.String())
		}
		var pendingPayload struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(listRec.Body.Bytes(), &pendingPayload); err != nil || len(pendingPayload.Items) != 1 {
			t.Fatalf("expected 1 pending verification item, got %#v err=%v", pendingPayload.Items, err)
		}
	})

	t.Run("MandatoryProxyUnreachableFailClosedZeroDirectLeak", func(t *testing.T) {
		var directUpstreamHits atomic.Int32
		// 本地模拟上游：若代理失败后发生静默回退直连，此计数器必 > 0。
		directUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			directUpstreamHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		}))
		defer directUpstream.Close()

		// 分配并立即关闭 loopback 端口，构造必然不可达的本地代理地址。
		closedLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("allocate loopback port: %v", err)
		}
		closedProxyAddr := closedLn.Addr().String()
		_ = closedLn.Close()

		const proxySecret = "proxypass-c08-must-not-leak"
		const sessionSecret = "secret-vivify-proxy-test-token-9988"
		unreachableProxyURL := "http://proxyuser:" + proxySecret + "@" + closedProxyAddr

		proxyReg := proxy.NewGroupRegistry()
		proxyReg.SetDefaultReference(unreachableProxyURL)
		proxyResolver := proxy.NewResolver(proxyReg, nil)

		goTr := transport.NewGoTransport(transport.GoTransportOptions{
			DialTimeout: 2 * time.Second,
		})
		t.Cleanup(func() { _ = goTr.Close() })

		vivifyPlugin := vivify.NewPlugin(vivify.Config{
			Transport:      goTr,
			BaseURL:        directUpstream.URL,
			RequestTimeout: 5 * time.Second,
		})

		fx := newC08DocsFixture(t, c08FixtureOptions{
			rawAccounts: []map[string]any{
				{
					"id":                "acc-vivify-proxy-1",
					"source_type":       "vivify",
					"status":            "正常",
					"enabled":           true,
					"remaining_credits": 100,
					"session_token":     sessionSecret,
					"require_proxy":     true,
				},
			},
			proxyResolver: proxyResolver,
			executor:      c08VivifyExecutorBridge(vivifyPlugin),
		})

		// 1. 经真实 proxy.Resolver + transport.GoTransport 拨号已关闭代理端口 -> 503 proxy_unavailable，且上游 0 直连！
		rec := c08DoJSON(fx.handler, http.MethodPost, "http://gateway.test/v1/images/generations", fx.allChannelsKey,
			`{"model":"vivify-gpt-image-2","prompt":"mandatory proxy unreachable"}`, nil)
		c08AssertOpenAIError(t, rec, http.StatusServiceUnavailable, media.ErrCodeProxyUnavailable, media.ErrTypeServer)
		if directUpstreamHits.Load() != 0 {
			t.Fatalf("mandatory proxy failure leaked %d direct request(s) to upstream, want 0", directUpstreamHits.Load())
		}
		testkit.AssertNoSecrets(t, "proxy_unavailable response", rec.Body.String(), proxySecret, sessionSecret)

		// 2. 账号绑定不存在/停用的代理组引用：在 proxy.Resolver 解析层即返回 503 proxy_unavailable，同样 0 直连。
		unresolvedFX := newC08DocsFixture(t, c08FixtureOptions{
			rawAccounts: []map[string]any{
				{
					"id":                "acc-vivify-badgroup",
					"source_type":       "vivify",
					"status":            "正常",
					"enabled":           true,
					"remaining_credits": 100,
					"session_token":     sessionSecret,
					"proxy":             "group:missing-c08-group",
				},
			},
			proxyResolver: proxy.NewResolver(proxy.NewGroupRegistry(), nil),
			executor:      c08VivifyExecutorBridge(vivifyPlugin),
		})
		recUnresolved := c08DoJSON(unresolvedFX.handler, http.MethodPost, "http://gateway.test/v1/images/generations", unresolvedFX.allChannelsKey,
			`{"model":"vivify-gpt-image-2","prompt":"unresolved proxy group"}`, nil)
		c08AssertOpenAIError(t, recUnresolved, http.StatusServiceUnavailable, media.ErrCodeProxyUnavailable, media.ErrTypeServer)
		if directUpstreamHits.Load() != 0 {
			t.Fatalf("unresolved proxy group leaked %d direct request(s) to upstream, want 0", directUpstreamHits.Load())
		}
	})
}
