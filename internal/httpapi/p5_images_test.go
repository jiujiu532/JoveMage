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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func mustMakeTestPNG(t *testing.T, w, h int, fill color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

type p5HTTPFixture struct {
	sandbox      *testkit.Sandbox
	handler      http.Handler
	adminSecret  string
	vivifyKey    string
	chatgptKey   string
	outboundHits atomic.Int32
	execHook     func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error)
}

func newP5HTTPFixture(t *testing.T) *p5HTTPFixture {
	t.Helper()
	return newP5HTTPFixtureWithIPAccess(t, nil, nil)
}

func newP5HTTPFixtureWithIPAccess(t *testing.T, provider IPAccessPolicyProvider, trustedProxies []string) *p5HTTPFixture {
	t.Helper()
	sb := testkit.NewSandbox(t)
	adminSecret := "admin-p5-secret-password-8899"
	vivifyKey := "sk-p5-vivify-app-secret-1111"
	chatgptKey := "sk-p5-chatgpt-app-secret-2222"

	store, err := config.LoadFromMap(map[string]any{
		"auth-key": adminSecret,
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	rawAccounts := []map[string]any{
		{
			"id":           "acc-web-1",
			"source_type":  "web",
			"status":       "正常",
			"enabled":      true,
			"quota":        5,
			"access_token": "secret-web-token-aaaa",
		},
		{
			"id":           "acc-codex-1",
			"source_type":  "codex",
			"status":       "正常",
			"enabled":      true,
			"quota":        5,
			"access_token": "secret-codex-token-bbbb",
		},
		{
			"id":                "acc-vivify-1",
			"source_type":       "vivify",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "secret-vivify-session-cccc",
		},
		{
			"id":                "acc-igly-1",
			"source_type":       "igly",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "secret-igly-session-dddd",
		},
	}

	authKeysPath := filepath.Join(sb.DataDir, "auth_keys.json")
	usagePath := filepath.Join(sb.DataDir, "channel_usage.json")
	logsPath := filepath.Join(sb.DataDir, "logs.jsonl")
	catalogPath := filepath.Join(sb.DataDir, "image_index.json")
	tasksPath := filepath.Join(sb.DataDir, "image_tasks.json")
	imagesDir := filepath.Join(sb.DataDir, "images")

	writer := storage.NewJSONWriter(storage.JSONOptions{
		AccountsPath: filepath.Join(sb.DataDir, "accounts.json"),
		AuthKeysPath: authKeysPath,
	})
	if err := writer.SaveAccounts(context.Background(), rawAccounts); err != nil {
		t.Fatal(err)
	}
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		testkit.SyntheticAPIKeyRecord("key-vivify", "Vivify App", vivifyKey, []string{"vivify"}, true),
		testkit.SyntheticAPIKeyRecord("key-chatgpt", "ChatGPT App", chatgptKey, []string{"chatgpt"}, true),
	}); err != nil {
		t.Fatal(err)
	}

	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})
	reg := channels.Default()
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{})
	blobs, err := media.NewLazyLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := media.OpenJSONCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	gallery := &media.Gallery{
		Blobs:   blobs,
		Catalog: catalog,
	}
	usageRepo := usage.NewUsageDomain(usagePath)
	logsRepo := logs.NewLogsDomain(logsPath)
	keysRepo := auth.NewKeyRepository(writer, reader, authKeysPath, reg, store.VerifyAdminPassword)

	fx := &p5HTTPFixture{
		sandbox:     sb,
		adminSecret: adminSecret,
		vivifyKey:   vivifyKey,
		chatgptKey:  chatgptKey,
	}
	defaultPNG := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 40, G: 140, B: 220, A: 255})

	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionStorePath: tasksPath,
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModel(modelID)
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
		Executor: media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
			fx.outboundHits.Add(1)
			if fx.execHook != nil {
				return fx.execHook(ctx, req)
			}
			items := make([]media.ProviderImageOutput, req.N)
			for i := 0; i < req.N; i++ {
				items[i] = media.ProviderImageOutput{
					Bytes:         defaultPNG,
					ContentType:   "image/png",
					RevisedPrompt: req.Prompt + " [ok]",
				}
			}
			return media.ProviderOutput{
				Images:        items,
				UpstreamID:    "up-" + req.TaskID,
				OutboundCount: req.N,
			}, nil
		}),
		Pool:      pool,
		Gallery:   *gallery,
		UsageRepo: usageRepo,
		CallLogs:  logsRepo,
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
		IPAccessPolicy: provider,
		TrustedProxies: trustedProxies,
	})
	return fx
}

func TestP5HTTP_GenerationsIdempotencyKeyIsolationAndMediaOwnership(t *testing.T) {
	fx := newP5HTTPFixture(t)

	// 1. Key A（仅授权 vivify）请求已删除/未知模型及无权限渠道模型：全部在选号出站前被拦截（0 出站）。
	for _, rejected := range []struct {
		model      string
		wantStatus int
		wantCode   string
	}{
		{model: "firefly-gpt-image-2", wantStatus: http.StatusBadRequest, wantCode: media.ErrCodeUnknownModel},
		{model: "gptimage2-gpt-image-2", wantStatus: http.StatusBadRequest, wantCode: media.ErrCodeUnknownModel},
		{model: "elss-gpt-image-2", wantStatus: http.StatusBadRequest, wantCode: media.ErrCodeUnknownModel},
		{model: "tokshub-gpt-image-2", wantStatus: http.StatusBadRequest, wantCode: media.ErrCodeUnknownModel},
		{model: "sora2", wantStatus: http.StatusBadRequest, wantCode: media.ErrCodeUnknownModel},
		{model: "gpt-4o", wantStatus: http.StatusBadRequest, wantCode: media.ErrCodeUnknownModel},
		{model: "gpt-image-2.6", wantStatus: http.StatusForbidden, wantCode: media.ErrCodePermissionDenied},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
			strings.NewReader(`{"model":"`+rejected.model+`","prompt":"cube"}`))
		req.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != rejected.wantStatus {
			t.Fatalf("model %s status = %d, want %d body=%s", rejected.model, rec.Code, rejected.wantStatus, rec.Body.String())
		}
		var errPayload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &errPayload); err != nil {
			t.Fatal(err)
		}
		errObj, _ := errPayload["error"].(map[string]any)
		if errObj["code"] != rejected.wantCode {
			t.Fatalf("model %s error.code = %v, want %s", rejected.model, errObj["code"], rejected.wantCode)
		}
	}
	if fx.outboundHits.Load() != 0 {
		t.Fatalf("rejected models must trigger 0 outbound calls, got %d", fx.outboundHits.Load())
	}

	// 2. 在文生图入口附带参考图字段一律 400 拒绝，绝不静默丢弃降级。
	sneakyRefReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"cube","image":"aGVsbG8="}`))
	sneakyRefReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	sneakyRefReq.Header.Set("Content-Type", "application/json")
	sneakyRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(sneakyRec, sneakyRefReq)
	if sneakyRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 0 {
		t.Fatalf("sneaky reference image on /v1/images/generations must 400 with 0 outbound: code=%d hits=%d", sneakyRec.Code, fx.outboundHits.Load())
	}

	// 3. Key A 与 Key B 使用相同的 Idempotency-Key "shared-idem-1"：必须按来源严格隔离，各执行 1 次出站！
	doGenURL := func(apiKey, model, prompt, idem string) (int, map[string]any) {
		body := `{"model":"` + model + `","prompt":"` + prompt + `","response_format":"url"}`
		req := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations", strings.NewReader(body))
		req.Host = "gateway.test"
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	codeA1, bodyA1 := doGenURL(fx.vivifyKey, "vivify-gpt-image-2", "violet sunset", "shared-idem-1")
	if codeA1 != http.StatusOK || fx.outboundHits.Load() != 1 {
		t.Fatalf("Key A first call failed: code=%d hits=%d body=%#v", codeA1, fx.outboundHits.Load(), bodyA1)
	}
	// 同密钥同参数重放：0 新增出站，返回同一 URL。
	codeA2, bodyA2 := doGenURL(fx.vivifyKey, "vivify-gpt-image-2", "violet sunset", "shared-idem-1")
	if codeA2 != http.StatusOK || fx.outboundHits.Load() != 1 {
		t.Fatalf("Key A replay must not hit upstream again: code=%d hits=%d", codeA2, fx.outboundHits.Load())
	}
	urlA := bodyA1["data"].([]any)[0].(map[string]any)["url"].(string)
	urlA2 := bodyA2["data"].([]any)[0].(map[string]any)["url"].(string)
	if urlA != urlA2 || !strings.Contains(urlA, "/images/") {
		t.Fatalf("replayed URL mismatch: %q vs %q", urlA, urlA2)
	}

	// 同密钥同 Idempotency-Key 但改了 prompt：409 idempotency_conflict，0 新增出站。
	codeConflict, conflictBody := doGenURL(fx.vivifyKey, "vivify-gpt-image-2", "different prompt", "shared-idem-1")
	if codeConflict != http.StatusConflict || fx.outboundHits.Load() != 1 {
		t.Fatalf("expected 409 idempotency_conflict, got %d body=%#v", codeConflict, conflictBody)
	}

	// Key B 使用相同 Idempotency-Key "shared-idem-1"：完全隔离，正常执行第 2 次出站。
	codeB1, bodyB1 := doGenURL(fx.chatgptKey, "gpt-image-2.6", "blue ocean", "shared-idem-1")
	if codeB1 != http.StatusOK || fx.outboundHits.Load() != 2 {
		t.Fatalf("Key B isolated call failed: code=%d hits=%d body=%#v", codeB1, fx.outboundHits.Load(), bodyB1)
	}
	urlB := bodyB1["data"].([]any)[0].(map[string]any)["url"].(string)
	pathA := strings.TrimPrefix(urlA, "http://gateway.test")
	pathB := strings.TrimPrefix(urlB, "http://gateway.test")

	// 4. 验证媒体静态路径按密钥归属严格隔离：Key A 能读 pathA（200），读 pathB 必须 404；管理员会话两者均 200。
	getMedia := func(path, bearer string) int {
		req := httptest.NewRequest(http.MethodGet, "http://gateway.test"+path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := getMedia(pathA, fx.vivifyKey); got != http.StatusOK {
		t.Fatalf("Key A reading own image = %d, want 200", got)
	}
	if got := getMedia(pathB, fx.vivifyKey); got != http.StatusNotFound {
		t.Fatalf("Key A reading Key B image = %d, want 404", got)
	}
	if got := getMedia(pathA, ""); got != http.StatusUnauthorized {
		t.Fatalf("anonymous reading image = %d, want 401", got)
	}
	adminReadReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, pathB, nil)
	adminReadRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(adminReadRec, adminReadReq)
	if adminReadRec.Code != http.StatusOK {
		t.Fatalf("admin reading image = %d, want 200", adminReadRec.Code)
	}
}

func TestP5HTTP_EditsMultipartAndJSONAndDiagnosticsQuotaIsolation(t *testing.T) {
	fx := newP5HTTPFixture(t)
	refPNG := mustMakeTestPNG(t, 6, 6, color.RGBA{R: 200, G: 80, B: 80, A: 255})
	maskPNG := mustMakeTestPNG(t, 6, 6, color.RGBA{R: 255, G: 255, B: 255, A: 0})

	// 1. Vivify 渠道模型调用 POST /v1/images/edits 必须 400 unsupported_operation 拦截，0 出站。
	var badEditBuf bytes.Buffer
	badMW := multipart.NewWriter(&badEditBuf)
	_ = badMW.WriteField("model", "vivify-gpt-image-2")
	_ = badMW.WriteField("prompt", "edit this")
	fw, _ := badMW.CreateFormFile("image", "ref.png")
	_, _ = fw.Write(refPNG)
	_ = badMW.Close()

	badEditReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", &badEditBuf)
	badEditReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	badEditReq.Header.Set("Content-Type", badMW.FormDataContentType())
	badEditRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(badEditRec, badEditReq)
	if badEditRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 0 {
		t.Fatalf("vivify edit must return 400 with 0 outbound: code=%d hits=%d body=%s",
			badEditRec.Code, fx.outboundHits.Load(), badEditRec.Body.String())
	}

	// 2. ChatGPT Web 线路通过 multipart/form-data（image[] + mask）成功执行图片编辑。
	var editBuf bytes.Buffer
	mw := multipart.NewWriter(&editBuf)
	_ = mw.WriteField("model", "gpt-image-2.6")
	_ = mw.WriteField("prompt", "replace background")
	imgPart, _ := mw.CreateFormFile("image[]", "input.png")
	_, _ = imgPart.Write(refPNG)
	maskPart, _ := mw.CreateFormFile("mask", "mask.png")
	_, _ = maskPart.Write(maskPNG)
	_ = mw.Close()

	editReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", &editBuf)
	editReq.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	editReq.Header.Set("Content-Type", mw.FormDataContentType())
	editRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusOK || fx.outboundHits.Load() != 1 {
		t.Fatalf("chatgpt multipart edit failed: code=%d hits=%d body=%s",
			editRec.Code, fx.outboundHits.Load(), editRec.Body.String())
	}

	// 3. ChatGPT 通过 JSON data:image/png;base64,... 成功执行参考图编辑；远程 URL 输入必须 400 拒绝防 SSRF。
	ssrfReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"edit","image":"https://127.0.0.1:9999/internal.png"}`))
	ssrfReq.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	ssrfReq.Header.Set("Content-Type", "application/json")
	ssrfRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(ssrfRec, ssrfReq)
	if ssrfRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 1 {
		t.Fatalf("remote URL image must be rejected 400 without outbound: code=%d hits=%d", ssrfRec.Code, fx.outboundHits.Load())
	}

	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(refPNG)
	jsonEditReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"stylize","images":["`+dataURL+`"]}`))
	jsonEditReq.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	jsonEditReq.Header.Set("Content-Type", "application/json")
	jsonEditRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(jsonEditRec, jsonEditReq)
	if jsonEditRec.Code != http.StatusOK || fx.outboundHits.Load() != 2 {
		t.Fatalf("codex JSON edit failed: code=%d hits=%d body=%s",
			jsonEditRec.Code, fx.outboundHits.Load(), jsonEditRec.Body.String())
	}

	// 4. 管理员单图检测 POST /api/diagnostics/images：
	//    - 未确认额度消耗提示 -> 400 quota_confirmation_required（0 新增出站）；
	//    - 确认后 -> 200 返回图片、耗时与线路，且该次检测用量不计入任何应用 API Key 的 usage_summary！
	unconfirmedDiag := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/images",
		strings.NewReader(`{"channel_id":"igly","model":"igly-gpt-image-2","prompt":"diag test"}`))
	unconfirmedDiag.Header.Set("Content-Type", "application/json")
	unconfirmedRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(unconfirmedRec, unconfirmedDiag)
	if unconfirmedRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 2 {
		t.Fatalf("unconfirmed diagnostic must return 400 with 0 outbound: code=%d body=%s",
			unconfirmedRec.Code, unconfirmedRec.Body.String())
	}

	confirmedDiag := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/images",
		strings.NewReader(`{"channel_id":"igly","model":"igly-gpt-image-2","prompt":"diag test","confirm_quota_consumption":true}`))
	confirmedDiag.Header.Set("Content-Type", "application/json")
	confirmedRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(confirmedRec, confirmedDiag)
	if confirmedRec.Code != http.StatusOK || fx.outboundHits.Load() != 3 {
		t.Fatalf("confirmed diagnostic failed: code=%d hits=%d body=%s",
			confirmedRec.Code, fx.outboundHits.Load(), confirmedRec.Body.String())
	}
	var diagPayload map[string]any
	if err := json.Unmarshal(confirmedRec.Body.Bytes(), &diagPayload); err != nil {
		t.Fatal(err)
	}
	if diagPayload["channel_id"] != "igly" || diagPayload["caller_kind"] != "admin_diagnostic" {
		t.Fatalf("unexpected diagnostic payload: %#v", diagPayload)
	}

	// 核对 GET /api/keys：ChatGPT App 只有刚才 2 次编辑调用，Vivify App 为 0 次，管理员单图检测未混入应用密钥统计！
	keysReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/keys", nil)
	keysRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(keysRec, keysReq)
	if keysRec.Code != http.StatusOK {
		t.Fatalf("GET /api/keys = %d %s", keysRec.Code, keysRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "GET /api/keys", keysRec.Body.String(),
		fx.adminSecret, fx.vivifyKey, fx.chatgptKey, "secret-web-token-aaaa", "secret-igly-session-dddd")
	var keysPayload struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(keysRec.Body.Bytes(), &keysPayload); err != nil {
		t.Fatal(err)
	}
	for _, item := range keysPayload.Items {
		summary, _ := item["usage_summary"].(map[string]any)
		switch item["id"] {
		case "key-chatgpt":
			if summary["success_calls"] != float64(2) || summary["total_calls"] != float64(2) {
				t.Fatalf("key-chatgpt usage_summary = %#v, want 2/2", summary)
			}
		case "key-vivify":
			if summary["total_calls"] != float64(0) {
				t.Fatalf("key-vivify usage_summary = %#v, want 0", summary)
			}
		}
	}
}

func TestP5HTTP_DisconnectPendingVerificationAndAdminResolution(t *testing.T) {
	fx := newP5HTTPFixture(t)
	fx.execHook = func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, &media.ProviderError{
			UncertainAcceptance: true,
			UpstreamID:          "up-uncertain-77",
			Message:             "socket closed after POST with Bearer secret-web-token-aaaa",
		}
	}

	req1 := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"uncertain"}`))
	req1.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Idempotency-Key", "idem-disconnect-1")
	rec1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec1, req1)
	testkit.AssertNoSecrets(t, "disconnect response", rec1.Body.String(), "secret-web-token-aaaa")
	if rec1.Code != http.StatusBadGateway || fx.outboundHits.Load() != 1 {
		t.Fatalf("expected 502 verification_pending on disconnect, got %d hits=%d body=%s",
			rec1.Code, fx.outboundHits.Load(), rec1.Body.String())
	}

	// 未人工核验前再次重放同一 Idempotency-Key：必须 409 verification_pending，绝不重发第 2 次出站！
	fx.execHook = nil
	req2 := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"uncertain"}`))
	req2.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", "idem-disconnect-1")
	rec2 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict || fx.outboundHits.Load() != 1 {
		t.Fatalf("replay while pending_verification must return 409 with 0 extra outbound: code=%d hits=%d",
			rec2.Code, fx.outboundHits.Load())
	}

	// 管理员查询待核验列表并人工确认 allow_retry 后，原 Idempotency-Key 可正常提交成功。
	listReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodGet, "/api/diagnostics/pending-verifications", nil)
	listRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET pending-verifications = %d %s", listRec.Code, listRec.Body.String())
	}
	var pendingList struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &pendingList); err != nil || len(pendingList.Items) != 1 {
		t.Fatalf("expected 1 pending item, got %#v err=%v", pendingList.Items, err)
	}
	taskID := pendingList.Items[0]["task_id"].(string)
	resToken, _ := pendingList.Items[0]["resolution_token"].(string)
	if strings.TrimSpace(resToken) == "" {
		t.Fatalf("expected non-empty resolution_token in pending item, got %#v", pendingList.Items[0])
	}

	// 缺少 resolution_token 必须返回 409 stale_resolution_token，且不释放原幂等锁。
	noTokenReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost,
		"/api/diagnostics/pending-verifications/"+taskID+"/resolve",
		strings.NewReader(`{"action":"allow_retry","reason":"missing token should fail"}`))
	noTokenReq.Header.Set("Content-Type", "application/json")
	noTokenRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(noTokenRec, noTokenReq)
	if noTokenRec.Code != http.StatusConflict || !strings.Contains(noTokenRec.Body.String(), media.ErrCodeStaleResolutionToken) {
		t.Fatalf("resolve without resolution_token = %d %s, want 409 %s", noTokenRec.Code, noTokenRec.Body.String(), media.ErrCodeStaleResolutionToken)
	}

	resolvePayload, _ := json.Marshal(map[string]any{
		"action":           "allow_retry",
		"resolution_token": resToken,
		"reason":           "confirmed upstream did not accept",
	})
	resolveReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost,
		"/api/diagnostics/pending-verifications/"+taskID+"/resolve",
		bytes.NewReader(resolvePayload))
	resolveReq.Header.Set("Content-Type", "application/json")
	resolveRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(resolveRec, resolveReq)
	if resolveRec.Code != http.StatusOK {
		t.Fatalf("POST resolve pending = %d %s", resolveRec.Code, resolveRec.Body.String())
	}

	req3 := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"uncertain"}`))
	req3.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Idempotency-Key", "idem-disconnect-1")
	rec3 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || fx.outboundHits.Load() != 2 {
		t.Fatalf("retry after allow_retry failed: code=%d hits=%d body=%s",
			rec3.Code, fx.outboundHits.Load(), rec3.Body.String())
	}
}

func TestP5HTTP_ReviewRegressions_PostUpstreamCancelRedactionAndValidation(t *testing.T) {
	fx := newP5HTTPFixture(t)
	validPNG := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 90, G: 180, B: 90, A: 255})

	// 1. C1 回归：上游已成功返回图片但客户端请求 ctx 恰好取消时，后端仍以独立上下文完成图库落盘、用量记账与 succeeded 推进，不丢图、不卡死 submitting。
	ctxReq, cancelClient := context.WithCancel(context.Background())
	fx.execHook = func(_ context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		cancelClient()
		return media.ProviderOutput{
			Images:        []media.ProviderImageOutput{{Bytes: validPNG, ContentType: "image/png"}},
			UpstreamID:    "up-after-client-cancel",
			OutboundCount: 1,
		}, nil
	}
	reqCancel := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"survive disconnect","response_format":"url"}`)).WithContext(ctxReq)
	reqCancel.Host = "gateway.test"
	reqCancel.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	reqCancel.Header.Set("Content-Type", "application/json")
	reqCancel.Header.Set("X-Forwarded-Proto", "https, http")
	reqCancel.Header.Set("Idempotency-Key", "idem-c1-cancel")
	recCancel := httptest.NewRecorder()
	fx.handler.ServeHTTP(recCancel, reqCancel)
	fx.execHook = nil
	if recCancel.Code != http.StatusOK {
		t.Fatalf("C1 post-upstream cancel should still settle 200, got %d body=%s", recCancel.Code, recCancel.Body.String())
	}
	// N2 回归：多跳 X-Forwarded-Proto: https, http 取首段 https。
	if !strings.Contains(recCancel.Body.String(), `"https://gateway.test/images/`) {
		t.Fatalf("N2 multi-hop X-Forwarded-Proto produced malformed URL: %s", recCancel.Body.String())
	}
	// 再次同幂等键重放应直接返回 200（而非卡在 409 request_in_progress），且无新增出站。
	replayReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"survive disconnect","response_format":"url"}`))
	replayReq.Host = "gateway.test"
	replayReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.Header.Set("Idempotency-Key", "idem-c1-cancel")
	replayRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK || fx.outboundHits.Load() != 1 {
		t.Fatalf("C1 replay after client cancel failed: code=%d hits=%d body=%s",
			replayRec.Code, fx.outboundHits.Load(), replayRec.Body.String())
	}

	// 2. N1 & W3 回归：显式 n=0、诊断 generate 模式带 reference_images、以及未知 multipart 文件字段全部 400 拦截（0 新增出站）。
	nZeroReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"zero","n":0}`))
	nZeroReq.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	nZeroReq.Header.Set("Content-Type", "application/json")
	nZeroRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(nZeroRec, nZeroReq)
	if nZeroRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 1 {
		t.Fatalf("N1 explicit n=0 must return 400, got %d body=%s", nZeroRec.Code, nZeroRec.Body.String())
	}

	b64PNG := base64.StdEncoding.EncodeToString(validPNG)
	diagSneakyRef := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/images",
		strings.NewReader(`{"channel_id":"vivify","model":"vivify-gpt-image-2","operation":"generate","prompt":"sneaky","confirm_quota_consumption":true,"reference_images":["`+b64PNG+`"]}`))
	diagSneakyRef.Header.Set("Content-Type", "application/json")
	diagSneakyRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(diagSneakyRec, diagSneakyRef)
	if diagSneakyRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 1 {
		t.Fatalf("W3 diagnostic generate with reference_images must 400 without outbound: code=%d body=%s",
			diagSneakyRec.Code, diagSneakyRec.Body.String())
	}

	var unknownPartBuf bytes.Buffer
	umw := multipart.NewWriter(&unknownPartBuf)
	_ = umw.WriteField("model", "gpt-image-2")
	_ = umw.WriteField("prompt", "edit")
	ufw, _ := umw.CreateFormFile("unexpected_file_field", "ref.png")
	_, _ = ufw.Write(validPNG)
	_ = umw.Close()
	unknownPartReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/edits", &unknownPartBuf)
	unknownPartReq.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	unknownPartReq.Header.Set("Content-Type", umw.FormDataContentType())
	unknownPartRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(unknownPartRec, unknownPartReq)
	if unknownPartRec.Code != http.StatusBadRequest || fx.outboundHits.Load() != 1 {
		t.Fatalf("W3 unexpected multipart file field must 400: code=%d body=%s",
			unknownPartRec.Code, unknownPartRec.Body.String())
	}

	// 3. W4 回归：多段 Cookie 头、cf_clearance 与超长内嵌 b64_json 在截断前全部彻底脱敏。
	longFakeB64 := strings.Repeat("QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=", 30)
	fx.execHook = func(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, &media.ProviderError{
			StatusCode: http.StatusBadGateway,
			Message:    `upstream failed Cookie: lang=en; igly_auth=super_cookie_secret_9988; cf_clearance=cf_clear_secret_7766 payload={"b64_json":"` + longFakeB64 + `"}`,
		}
	}
	errReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2","prompt":"test redaction"}`))
	errReq.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	errReq.Header.Set("Content-Type", "application/json")
	errRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(errRec, errReq)
	fx.execHook = nil
	testkit.AssertNoSecrets(t, "W4 multi-cookie & b64 error response", errRec.Body.String(),
		"super_cookie_secret_9988", "cf_clear_secret_7766", "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=")
}

// TestDiagnosticsCrossChannelMismatchUsesConfiguredImageModelName 验证 Major 2：
// 管理员热更新 image_model_name="gpt-image-3" 后，向 POST /api/diagnostics/images 提交
// channel_id="vivify", model="gpt-image-3" 必须在前置校验中返回 400 且 0 出站！
func TestDiagnosticsCrossChannelMismatchUsesConfiguredImageModelName(t *testing.T) {
	sb := testkit.NewSandbox(t)
	adminSecret := "admin-diag-hot-model-secret"
	cfgPath := filepath.Join(sb.DataDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+adminSecret+`","channels":{"chatgpt":{"enabled":true},"vivify":{"enabled":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: testkit.CleanEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	// 热更新 ChatGPT 对外模型名为 gpt-image-3
	if _, err := store.Update(context.Background(), config.SettingsUpdateRequest{
		Patch: map[string]any{"image_model_name": "gpt-image-3"},
	}, "admin"); err != nil {
		t.Fatalf("hot update image_model_name: %v", err)
	}

	reg := channels.Default()
	pool := accounts.NewPoolFromRaw([]map[string]any{
		{"id": "acc-web-diag", "source_type": "web", "status": "正常", "quota": 5, "access_token": "tok-web-diag"},
		{"id": "acc-viv-diag", "source_type": "vivify", "status": "正常", "remaining_credits": 50, "session_token": "tok-viv-diag"},
	}, accounts.PoolConfig{})
	blobs, err := media.NewLazyLocalBlobStore(filepath.Join(sb.DataDir, "images"))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := media.OpenJSONCatalog(filepath.Join(sb.DataDir, "image_index.json"))
	if err != nil {
		t.Fatal(err)
	}
	gallery := &media.Gallery{Blobs: blobs, Catalog: catalog}

	var outbound atomic.Int32
	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionStorePath: filepath.Join(sb.DataDir, "image_tasks.json"),
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModelWithConfig(store, modelID)
			if !ok {
				return media.ResolvedModel{}, false
			}
			return media.ResolvedModel{
				ID:             spec.ID,
				ChannelID:      spec.ChannelID,
				LineID:         spec.LineID,
				OwnedBy:        spec.OwnedBy,
				SupportsImage:  spec.SupportsImage,
				SupportsEdit:   spec.SupportsEdit,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		},
		Executor: media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
			outbound.Add(1)
			return media.ProviderOutput{}, nil
		}),
		Pool:    pool,
		Gallery: *gallery,
	})
	if err != nil {
		t.Fatal(err)
	}

	handler := NewWithOptions(Options{
		Config:       store,
		Storage:      storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir}),
		Channels:     reg,
		Accounts:     pool,
		Media:        gallery,
		ImageService: svc,
		DataDir:      sb.DataDir,
		WebRoot:      sb.WebRoot,
	})

	req := newAdminAuthedRequest(t, handler, adminSecret, http.MethodPost, "/api/diagnostics/images",
		strings.NewReader(`{"channel_id":"vivify","model":"gpt-image-3","prompt":"mismatch check","confirm_quota_consumption":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on hot-configured cross-channel mismatch, got %d body=%s", rec.Code, rec.Body.String())
	}
	if outbound.Load() != 0 {
		t.Fatalf("expected 0 outbound calls on diagnostics mismatch, got %d", outbound.Load())
	}
	if !strings.Contains(rec.Body.String(), "gpt-image-3") || !strings.Contains(rec.Body.String(), "chatgpt") {
		t.Fatalf("expected mismatch detail mentioning gpt-image-3 and chatgpt, got %s", rec.Body.String())
	}
}
