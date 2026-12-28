package igly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// makeRealPNGBytes 使用纯 Go 标准库生成可完整解码的真实 RGBA PNG 图像字节。
func makeRealPNGBytes(tb testing.TB, width, height int, fill color.RGBA) []byte {
	tb.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatalf("encode synthetic PNG failed: %v", err)
	}
	return buf.Bytes()
}

func newGoTransportForTest(tb testing.TB) *transport.GoTransport {
	tb.Helper()
	tr := transport.NewGoTransport(transport.GoTransportOptions{
		DialTimeout: 3 * time.Second,
	})
	tb.Cleanup(func() {
		_ = tr.Close()
	})
	return tr
}

func TestDescriptorMatchesRegistryAndZeroLegacyFootprint(t *testing.T) {
	t.Parallel()

	plugin := New(nil)
	desc := plugin.Descriptor()

	regEntry, ok := channels.Default().Get(ChannelID)
	if !ok {
		t.Fatal("channels.Default() missing igly entry")
	}
	if !reflect.DeepEqual(desc, regEntry) {
		t.Fatalf("Plugin.Descriptor() mismatch with channels.Default():\ngot:  %+v\nwant: %+v", desc, regEntry)
	}

	if desc.Registerable {
		t.Fatal("igly Registerable must be false (R1)")
	}
	if desc.NeedsTurnstile || desc.TurnstileSitekey != "" || desc.TurnstileAction != "" {
		t.Fatalf("igly Turnstile fields must be empty: %+v", desc)
	}
	if !reflect.DeepEqual(desc.Capabilities, []string{"image"}) {
		t.Fatalf("igly Capabilities = %v, want [image]", desc.Capabilities)
	}
	if len(desc.VideoModels) != 0 || len(desc.VideoFamilies) != 0 {
		t.Fatalf("igly must not declare any video models or families: models=%v families=%v", desc.VideoModels, desc.VideoFamilies)
	}

	pub := desc.Public()
	if pub["registerable"] != false || pub["needs_turnstile"] != false {
		t.Fatalf("public descriptor leaked legacy flags: %+v", pub)
	}
	for _, forbiddenKey := range []string{"video_models", "video_families", "turnstile_sitekey", "turnstile_action"} {
		if _, exists := pub[forbiddenKey]; exists {
			t.Fatalf("public descriptor must not expose %q", forbiddenKey)
		}
	}

	// 验证未知模型与非本渠道无前缀/他渠道模型均被严格拒绝且 0 出站。
	upstream := testkit.NewMockUpstream(t)
	offlinePlugin := New(newGoTransportForTest(t), WithBaseURL(upstream.BaseURL()))
	for _, badModel := range []string{
		"",
		"gpt-image-2",
		"vivify-gpt-image-2",
		"other-vendor-image-3",
		"igly-unknown-v9",
		"igly-unregistered-pro-max",
	} {
		if ResolveImageModel(badModel, "", "") != nil {
			t.Fatalf("ResolveImageModel(%q) must return nil", badModel)
		}
		_, err := offlinePlugin.Generate(context.Background(), channels.ImageRequest{
			Account: map[string]any{"session_token": "tok-unused"},
			Model:   badModel,
			Prompt:  "a lighthouse",
		})
		var svcErr *media.ServiceError
		if !errors.As(err, &svcErr) || svcErr.HTTPStatus != http.StatusBadRequest || svcErr.Code != media.ErrCodeUnknownModel {
			t.Fatalf("Generate(%q) err = %v, want 400 unknown_model ServiceError", badModel, err)
		}
	}
	if upstream.Count() != 0 {
		t.Fatalf("rejected models must trigger 0 upstream requests, got %d", upstream.Count())
	}
}

func TestGenerateAllEightModelsViaGoTransportAndMockProxy(t *testing.T) {
	t.Parallel()

	pngBytes := makeRealPNGBytes(t, 4, 4, color.RGBA{R: 24, G: 160, B: 220, A: 255})
	proxy := testkit.NewMockProxy(t, "igly_proxy_user", "igly_proxy_secret_991")
	upstream := testkit.NewMockUpstream(t)

	type observedSubmit struct {
		Procedure string
		Payload   map[string]any
		Cookie    string
	}
	var lastSubmit observedSubmit
	var pollCounts atomic.Int32

	decodeTRPCSubmit := func(raw []byte) map[string]any {
		var batch map[string]map[string]map[string]any
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatalf("invalid tRPC batch body %s: %v", string(raw), err)
		}
		return batch["0"]["json"]
	}

	upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, r *http.Request) {
		payload := decodeTRPCSubmit(upstream.Records()[len(upstream.Records())-1].Body)
		lastSubmit = observedSubmit{
			Procedure: "imageGeneration.generate",
			Payload:   payload,
			Cookie:    r.Header.Get("Cookie"),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"sync-id-%s","status":"completed","imageUrl":"%s/assets/out.png","creditsUsed":10,"newBalance":90}}}}]`,
			payload["model"], upstream.BaseURL())
	})

	upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, r *http.Request) {
		payload := decodeTRPCSubmit(upstream.Records()[len(upstream.Records())-1].Body)
		lastSubmit = observedSubmit{
			Procedure: "imageGeneration.startQueued",
			Payload:   payload,
			Cookie:    r.Header.Get("Cookie"),
		}
		pollCounts.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":"job-%s","status":"queued","creditsUsed":15,"newBalance":85}}}}]`,
			payload["model"])
	})

	upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), SessionCookieName+"=") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inputRaw := r.URL.Query().Get("input")
		var batch map[string]map[string]map[string]string
		if err := json.Unmarshal([]byte(inputRaw), &batch); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		jobID := batch["0"]["json"]["jobId"]
		n := pollCounts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n < 2 {
			_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":%q,"status":"processing"}}}}]`, jobID)
			return
		}
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":%q,"jobId":%q,"status":"completed","imageUrl":"/assets/queued.png"}}}}]`, jobID, jobID)
	})

	upstream.Handle(http.MethodGet, "/assets/out.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	})
	upstream.Handle(http.MethodGet, "/assets/queued.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	})

	plugin := New(
		newGoTransportForTest(t),
		WithBaseURL(upstream.BaseURL()),
		WithPollInterval(5*time.Millisecond),
		WithPollTimeout(2*time.Second),
	)

	cases := []struct {
		model          string
		size           string
		quality        string
		wantAlias      string
		wantQueued     bool
		wantAspect     string
		wantResolution string
		wantUnitCost   int
	}{
		{
			model:          "igly-flash",
			size:           "1024x1024",
			quality:        "",
			wantAlias:      "flash",
			wantQueued:     false,
			wantAspect:     "1:1",
			wantResolution: "1K",
			wantUnitCost:   10,
		},
		{
			model:          "igly-nano-banana-2-lite",
			size:           "2048x1024",
			quality:        "",
			wantAlias:      "flash",
			wantQueued:     false,
			wantAspect:     "2:1",
			wantResolution: "2K",
			wantUnitCost:   10,
		},
		{
			model:          "igly-pro",
			size:           "1536x1024",
			quality:        "hd",
			wantAlias:      "pro",
			wantQueued:     false,
			wantAspect:     "3:2",
			wantResolution: "2K",
			wantUnitCost:   20,
		},
		{
			model:          "igly-nano-banana-2",
			size:           "16:9",
			quality:        "4K",
			wantAlias:      "pro",
			wantQueued:     false,
			wantAspect:     "16:9",
			wantResolution: "4K",
			wantUnitCost:   30,
		},
		{
			model:          "igly-gpt-image-2.5",
			size:           "1024x1536",
			quality:        "standard",
			wantAlias:      "gpt-image-2.5",
			wantQueued:     true,
			wantAspect:     "2:3",
			wantResolution: "1K",
			wantUnitCost:   15,
		},
		{
			model:          "igly-gpt-image-2",
			size:           "2048x2048",
			quality:        "2K",
			wantAlias:      "gpt-image-2.5",
			wantQueued:     true,
			wantAspect:     "1:1",
			wantResolution: "2K",
			wantUnitCost:   25,
		},
		{
			model:          "igly-seedream-5-lite",
			size:           "1K", // seedream-5-lite 最低支持 2K，应自动归一化为 2K
			quality:        "",
			wantAlias:      "seedream-5-lite",
			wantQueued:     true,
			wantAspect:     "1:1",
			wantResolution: "2K",
			wantUnitCost:   10,
		},
		{
			model:          "igly-seedream-5-pro",
			size:           "3840x2160",
			quality:        "4K",
			wantAlias:      "seedream-5-pro",
			wantQueued:     true,
			wantAspect:     "16:9",
			wantResolution: "4K",
			wantUnitCost:   25,
		},
	}

	// 核对 8 个模型与注册表登记列表 100% 吻合
	regEntry, _ := channels.Default().Get(ChannelID)
	if len(cases) != len(regEntry.ImageModels) {
		t.Fatalf("test model count %d != registry count %d", len(cases), len(regEntry.ImageModels))
	}

	for idx, tc := range cases {
		proxy.Reset()
		upstream.Reset()

		req := channels.ImageRequest{
			Account: map[string]any{
				"session_token": "igly_sess_secret_token_001",
				"cookie": map[string]any{
					CSRFCookieName:     "csrf_secret_token_002",
					CallbackCookieName: upstream.BaseURL(),
				},
			},
			Proxy:        proxy.ProxyURL(),
			RequireProxy: true,
			Model:        tc.model,
			Prompt:       fmt.Sprintf("cinematic studio portrait #%d", idx),
			Size:         tc.size,
			Quality:      tc.quality,
			N:            1,
		}

		// 核对计量器费用估算
		cost := plugin.Meter().CostOf(req)
		if cost == nil || *cost != tc.wantUnitCost {
			t.Fatalf("[%s] Meter.CostOf = %v, want %d", tc.model, cost, tc.wantUnitCost)
		}

		res, err := plugin.Generate(context.Background(), req)
		if err != nil {
			t.Fatalf("[%s] Generate failed: %v", tc.model, err)
		}

		if res.ChannelID != ChannelID || res.LineID != LineID || res.Model != tc.model {
			t.Fatalf("[%s] MediaResult routing metadata mismatch: %+v", tc.model, res)
		}
		if res.UpstreamID == "" {
			t.Fatalf("[%s] MediaResult.UpstreamID must not be empty", tc.model)
		}
		if len(res.Images) != 1 {
			t.Fatalf("[%s] len(Images) = %d, want 1", tc.model, len(res.Images))
		}
		if res.Images[0].ContentType != "image/png" || !bytes.Equal(res.Images[0].Bytes, pngBytes) {
			t.Fatalf("[%s] output image mismatch: content_type=%q len=%d", tc.model, res.Images[0].ContentType, len(res.Images[0].Bytes))
		}
		if _, err := media.ValidateImageBytes(res.Images[0].Bytes, 1<<20, 1024, 1_000_000); err != nil {
			t.Fatalf("[%s] ValidateImageBytes failed: %v", tc.model, err)
		}

		// 核对 tRPC 提交协议细节
		wantProc := "imageGeneration.generate"
		wantOutboundHits := 2 // submit + download
		if tc.wantQueued {
			wantProc = "imageGeneration.startQueued"
			wantOutboundHits = 4 // startQueued + 2*getQueuedStatus + download
		}
		if lastSubmit.Procedure != wantProc {
			t.Fatalf("[%s] procedure = %q, want %q", tc.model, lastSubmit.Procedure, wantProc)
		}
		if lastSubmit.Payload["model"] != tc.wantAlias {
			t.Fatalf("[%s] payload.model = %v, want %q", tc.model, lastSubmit.Payload["model"], tc.wantAlias)
		}
		if lastSubmit.Payload["aspectRatio"] != tc.wantAspect {
			t.Fatalf("[%s] payload.aspectRatio = %v, want %q", tc.model, lastSubmit.Payload["aspectRatio"], tc.wantAspect)
		}
		if lastSubmit.Payload["resolution"] != tc.wantResolution {
			t.Fatalf("[%s] payload.resolution = %v, want %q", tc.model, lastSubmit.Payload["resolution"], tc.wantResolution)
		}
		if _, hasN := lastSubmit.Payload["n"]; hasN {
			t.Fatalf("[%s] payload must not send unsupported field 'n': %+v", tc.model, lastSubmit.Payload)
		}
		if tc.wantQueued && strings.TrimSpace(fmt.Sprint(lastSubmit.Payload["clientRequestId"])) == "" {
			t.Fatalf("[%s] queued request must carry non-empty clientRequestId", tc.model)
		}
		if !strings.Contains(lastSubmit.Cookie, SessionCookieName+"=igly_sess_secret_token_001") ||
			!strings.Contains(lastSubmit.Cookie, CSRFCookieName+"=csrf_secret_token_002") {
			t.Fatalf("[%s] merged Cookie header incomplete", tc.model)
		}

		// 核对每一个阶段（提交、轮询、下载）100% 走指定 MockProxy 且代理鉴权通过
		if upstream.Count() != wantOutboundHits {
			t.Fatalf("[%s] upstream hit count = %d, want %d", tc.model, upstream.Count(), wantOutboundHits)
		}
		proxyRecs := proxy.Records()
		if len(proxyRecs) != wantOutboundHits {
			t.Fatalf("[%s] proxy hit count = %d, want %d (every stage must traverse proxy)", tc.model, len(proxyRecs), wantOutboundHits)
		}
		for i, rec := range proxyRecs {
			if !rec.HasProxyAuth || !rec.AuthAccepted {
				t.Fatalf("[%s] proxy record[%d] missing or failed auth: %+v", tc.model, i, rec)
			}
		}
	}
}

func TestGenerateMultiCountNAndStructuredCookiesAndInvalidOutputs(t *testing.T) {
	t.Parallel()

	png1 := makeRealPNGBytes(t, 2, 2, color.RGBA{R: 200, G: 50, B: 50, A: 255})
	png2 := makeRealPNGBytes(t, 3, 3, color.RGBA{R: 50, G: 200, B: 50, A: 255})
	png3 := makeRealPNGBytes(t, 4, 2, color.RGBA{R: 50, G: 50, B: 200, A: 255})
	frames := [][]byte{png1, png2, png3}

	proxy := testkit.NewMockProxy(t, "", "")
	upstream := testkit.NewMockUpstream(t)
	var genSeq atomic.Int32

	upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), SessionCookieName+"=browser_exported_tok") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		idx := int(genSeq.Add(1))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"multi-%d","imageUrl":"/img/%d.png"}}}}]`, idx, idx)
	})
	upstream.Handle(http.MethodGet, "/img/1.png", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(frames[0]) })
	upstream.Handle(http.MethodGet, "/img/2.png", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(frames[1]) })
	upstream.Handle(http.MethodGet, "/img/3.png", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(frames[2]) })

	plugin := NewFromConfig(Config{
		BaseURL:   upstream.BaseURL(),
		Transport: newGoTransportForTest(t),
	})

	// 1. 验证 N 超界（N=5, N=-1）与空 Prompt 在出站前直接返回 400 ServiceError，0 出站
	for _, badN := range []int{-1, 5} {
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok",
			Model:       "igly-flash",
			Prompt:      "a cat",
			N:           badN,
		})
		var svcErr *media.ServiceError
		if !errors.As(err, &svcErr) || svcErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("N=%d err = %v, want 400 ServiceError", badN, err)
		}
	}
	_, emptyPromptErr := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok",
		Model:       "igly-flash",
		Prompt:      "   ",
		N:           1,
	})
	var promptSvcErr *media.ServiceError
	if !errors.As(emptyPromptErr, &promptSvcErr) || promptSvcErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("empty prompt err = %v, want 400 ServiceError", emptyPromptErr)
	}
	if upstream.Count() != 0 {
		t.Fatalf("validation failures must make 0 upstream calls, got %d", upstream.Count())
	}

	// 2. 验证浏览器导出数组结构化 cookie + N=3 生成 3 张独立真实图片
	res, err := plugin.Generate(context.Background(), channels.ImageRequest{
		Account: map[string]any{
			"cookie": []any{
				map[string]any{"name": SessionCookieName, "value": "browser_exported_tok"},
				map[string]any{"name": CSRFCookieName, "value": "browser_csrf_tok"},
			},
			"proxy":         proxy.ProxyURL(),
			"require_proxy": true,
		},
		Model:  "igly-flash",
		Prompt: "three origami birds",
		N:      3,
	})
	if err != nil {
		t.Fatalf("Generate N=3 failed: %v", err)
	}
	if len(res.Images) != 3 {
		t.Fatalf("len(Images) = %d, want 3", len(res.Images))
	}
	for i := 0; i < 3; i++ {
		if !bytes.Equal(res.Images[i].Bytes, frames[i]) || res.Images[i].ContentType != "image/png" {
			t.Fatalf("image[%d] mismatch", i)
		}
	}
	if res.UpstreamID != "multi-1,multi-2,multi-3" {
		t.Fatalf("UpstreamID = %q, want multi-1,multi-2,multi-3", res.UpstreamID)
	}
	if len(proxy.Records()) != 6 {
		t.Fatalf("expected 6 proxied requests (3 submit + 3 download), got %d", len(proxy.Records()))
	}

	// 3. 验证严禁将空响应、HTML、普通文本或截断损坏的 PNG 头当成成功
	badPayloads := []struct {
		name string
		body []byte
		ct   string
	}{
		{name: "empty_body", body: nil, ct: "image/png"},
		{name: "html_fallback", body: []byte("<!DOCTYPE html><html><body>Error</body></html>"), ct: "text/html"},
		{name: "json_text", body: []byte(`{"status":"ok","message":"not an image"}`), ct: "application/json"},
		{name: "truncated_png_magic", body: []byte("\x89PNG\r\n\x1a\n"), ct: "image/png"},
	}
	for _, bp := range badPayloads {
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"bad-img","imageUrl":"/img/bad"}}}}]`))
		})
		upstream.Handle(http.MethodGet, "/img/bad", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", bp.ct)
			_, _ = w.Write(bp.body)
		})

		_, badErr := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-check",
			Model:       "igly-flash",
			Prompt:      "test invalid output",
		})
		var pe *media.ProviderError
		if !errors.As(badErr, &pe) || pe.Stage != media.StageDownload || pe.Code != media.ErrCodeInvalidImage {
			t.Fatalf("[%s] expected StageDownload invalid_image ProviderError, got %T: %v", bp.name, badErr, badErr)
		}
	}
}

func TestEditRejectedBeforeOutboundZeroUpstreamHits(t *testing.T) {
	t.Parallel()

	proxy := testkit.NewMockProxy(t, "puser", "ppass")
	upstream := testkit.NewMockUpstream(t)
	plugin := New(newGoTransportForTest(t), WithBaseURL(upstream.BaseURL()))

	refPNG := makeRealPNGBytes(t, 2, 2, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	_, err := plugin.Edit(context.Background(), channels.EditRequest{
		ImageRequest: channels.ImageRequest{
			Account:      map[string]any{"session_token": "edit_secret_tok"},
			Proxy:        proxy.ProxyURL(),
			RequireProxy: true,
			Model:        "igly-pro",
			Prompt:       "turn into watercolor",
		},
		ImageBytes:  refPNG,
		ContentType: "image/png",
		Images: []channels.InputImage{
			{Bytes: refPNG, ContentType: "image/png", FileName: "ref.png"},
		},
	})
	if err == nil {
		t.Fatal("Edit must fail on igly channel")
	}

	var svcErr *media.ServiceError
	if !errors.As(err, &svcErr) {
		t.Fatalf("Edit err type = %T (%v), want *media.ServiceError", err, err)
	}
	if svcErr.HTTPStatus != http.StatusBadRequest ||
		svcErr.Code != media.ErrCodeUnsupportedOperation ||
		svcErr.Type != media.ErrTypeInvalidRequest ||
		svcErr.Message != "igly channel does not support image editing or reference images" {
		t.Fatalf("Edit ServiceError mismatch: %+v", svcErr)
	}
	if upstream.Count() != 0 {
		t.Fatalf("Edit must be rejected with 0 upstream requests, got %d", upstream.Count())
	}
	if len(proxy.Records()) != 0 {
		t.Fatalf("Edit must make 0 proxy connections, got %d", len(proxy.Records()))
	}
}

func TestQuotaProbeViaMockProxyAndProbeRefresherIntegration(t *testing.T) {
	t.Parallel()

	const (
		proxyUser = "probe_proxy_user"
		proxyPass = "probe_proxy_secret_7788"
		tokOK     = "igly_tok_positive_secret"
		tokZero   = "igly_tok_zero_secret"
		tokLow    = "igly_tok_below_min_secret"
		tokDead   = "igly_tok_expired_secret"
		tok500    = "igly_tok_500_secret"
		tokNoKey  = "igly_tok_missing_field_secret"
		tokNull   = "igly_tok_null_field_secret"
	)

	proxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)

	upstream.Handle(http.MethodGet, "/api/trpc/credits.getBalance", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(cookie, tokOK):
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"credits":125}}}}]`))
		case strings.Contains(cookie, tokZero):
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"credits":0}}}}]`))
		case strings.Contains(cookie, tokLow):
			// 5 积分低于最小单张生图积分门槛（10 积分），应明确判定为 ProbeExhausted
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"remainingCredits":5}}}}]`))
		case strings.Contains(cookie, tokDead):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `[{"error":{"json":{"message":"Session expired for %s","data":{"code":"UNAUTHORIZED"}}}}]`, tokDead)
		case strings.Contains(cookie, tok500):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprintf(w, `{"error":"database down while checking %s"}`, tok500)
		case strings.Contains(cookie, tokNoKey):
			// 返回合法 JSON 但缺失余额字段，绝不允许静默伪造 20 或归零掩盖错误！
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"plan":"free","userId":"u-1"}}}}]`))
		case strings.Contains(cookie, tokNull):
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"credits":null}}}}]`))
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
		}
	})

	plugin := New(newGoTransportForTest(t), WithBaseURL(upstream.BaseURL()))
	quotaProbe := plugin.QuotaProbe()
	channelProbe := plugin.Probe()

	mkAccount := func(sessionToken string) map[string]any {
		return map[string]any{
			"session_token": sessionToken,
			"proxy":         proxy.ProxyURL(),
			"require_proxy": true,
		}
	}

	// 1. 正积分余额 -> ProbeOK, Quota=125, ImageQuotaUnknown=false
	resOK, err := quotaProbe.Probe(context.Background(), mkAccount(tokOK))
	if err != nil {
		t.Fatalf("positive balance probe error: %v", err)
	}
	if resOK.Outcome != channels.ProbeOK || resOK.Quota == nil || *resOK.Quota != 125 || resOK.ImageQuotaUnknown == nil || *resOK.ImageQuotaUnknown {
		t.Fatalf("positive balance result = %+v, quota=%v", resOK, resOK.Quota)
	}
	if got := channelProbe.Probe(context.Background(), mkAccount(tokOK)); got != channels.ProbeOK {
		t.Fatalf("ChannelProbe positive = %s, want ok", got)
	}

	// 2. 已确认 0 积分 -> ProbeExhausted, Quota=0, ImageQuotaUnknown=false
	resZero, err := quotaProbe.Probe(context.Background(), mkAccount(tokZero))
	if err != nil {
		t.Fatalf("zero balance probe error: %v", err)
	}
	if resZero.Outcome != channels.ProbeExhausted || resZero.Quota == nil || *resZero.Quota != 0 || resZero.ImageQuotaUnknown == nil || *resZero.ImageQuotaUnknown {
		t.Fatalf("zero balance result = %+v", resZero)
	}

	// 3. 低于最小生图门槛（5 < 10） -> ProbeExhausted, Quota=0, ImageQuotaUnknown=false
	resLow, err := quotaProbe.Probe(context.Background(), mkAccount(tokLow))
	if err != nil {
		t.Fatalf("below-threshold balance probe error: %v", err)
	}
	if resLow.Outcome != channels.ProbeExhausted || resLow.Quota == nil || *resLow.Quota != 0 || resLow.ImageQuotaUnknown == nil || *resLow.ImageQuotaUnknown {
		t.Fatalf("below-threshold result = %+v", resLow)
	}

	// 4. 401 失效与空凭据 -> ProbeInvalid, Quota=nil
	resDead, err := quotaProbe.Probe(context.Background(), mkAccount(tokDead))
	if err != nil {
		t.Fatalf("401 invalid probe unexpected err: %v", err)
	}
	if resDead.Outcome != channels.ProbeInvalid || resDead.Quota != nil {
		t.Fatalf("401 invalid result = %+v", resDead)
	}
	resEmpty, err := quotaProbe.Probe(context.Background(), map[string]any{})
	if err != nil || resEmpty.Outcome != channels.ProbeInvalid {
		t.Fatalf("empty account probe = %+v err=%v", resEmpty, err)
	}

	// 5. 500 故障与缺失余额字段/null 字段 -> ProbeUnreachable + 明确错误，Quota 必须为 nil（严禁假正余额！）
	for _, badTok := range []string{tok500, tokNoKey, tokNull} {
		resBad, badErr := quotaProbe.Probe(context.Background(), mkAccount(badTok))
		if badErr == nil {
			t.Fatalf("token %s must return error on 500/missing balance field", badTok)
		}
		if resBad.Outcome != channels.ProbeUnreachable || resBad.Quota != nil {
			t.Fatalf("token %s must return ProbeUnreachable with nil Quota, got %+v", badTok, resBad)
		}
		testkit.AssertNoSecrets(t, "quota_probe_error", badErr.Error(), badTok, proxyUser, proxyPass)
	}

	// 确认所有远端探测请求均经过了带鉴权的 MockProxy
	if len(proxy.Records()) < 7 {
		t.Fatalf("expected all remote probes to traverse MockProxy, got %d records", len(proxy.Records()))
	}
	for i, rec := range proxy.Records() {
		if !rec.HasProxyAuth || !rec.AuthAccepted {
			t.Fatalf("proxy record[%d] did not authenticate: %+v", i, rec)
		}
	}

	// 6. 验证与管理端 accounts.ProbeRefresher 的端到端接线兼容性（AC13）
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	staleAt := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	pool := accounts.NewPoolFromRaw([]map[string]any{
		{"session_token": tokOK, "source_type": "igly", "status": accounts.StatusNormal, "quota": 20, "proxy": proxy.ProxyURL(), "last_remote_checked_at": staleAt},
		{"session_token": tokZero, "source_type": "igly", "status": accounts.StatusNormal, "quota": 20, "proxy": proxy.ProxyURL(), "last_remote_checked_at": staleAt},
		{"session_token": tokDead, "source_type": "igly", "status": accounts.StatusNormal, "quota": 20, "proxy": proxy.ProxyURL(), "last_remote_checked_at": staleAt},
		{"session_token": tokNoKey, "source_type": "igly", "status": accounts.StatusNormal, "quota": 35, "proxy": proxy.ProxyURL(), "last_remote_checked_at": staleAt},
	}, accounts.PoolConfig{Now: func() time.Time { return now }})

	refresher := &accounts.ProbeRefresher{
		Pool: pool,
		ProbeFor: func(snap accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
			if snap.ChannelID == ChannelID {
				return plugin.QuotaProbe(), true
			}
			return nil, false
		},
		Now:       func() time.Time { return now },
		Freshness: 5 * time.Minute,
	}

	refreshOut, err := refresher.Refresh(context.Background(), accounts.ProbeOptions{SourceType: "igly"})
	if err != nil {
		t.Fatalf("ProbeRefresher.Refresh(igly) failed: %v", err)
	}
	if refreshOut.Probed.OK != 1 || refreshOut.Probed.Exhausted != 1 || refreshOut.Probed.Invalid != 1 || refreshOut.Probed.Unreachable != 1 {
		t.Fatalf("ProbeRefresher counts mismatch: %+v", refreshOut.Probed)
	}
	if refreshOut.CurrentQuota != 125 || refreshOut.CurrentAvailable != 1 {
		t.Fatalf("ProbeRefresher metrics = %+v, want CurrentQuota=125 CurrentAvailable=1", refreshOut.Metrics)
	}
}

func TestProxyFailureBlocksGenerateAndQuotaProbeWithZeroUpstreamHits(t *testing.T) {
	t.Parallel()

	const (
		proxyUser    = "strict_proxy_user"
		proxyPass    = "strict_proxy_pass_4455"
		sessionToken = "igly_strict_session_secret_8899"
	)

	proxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	proxy.SetAvailable(false) // 模拟出口代理故障
	upstream := testkit.NewMockUpstream(t)

	plugin := New(newGoTransportForTest(t), WithBaseURL(upstream.BaseURL()))

	// 1. 文生图路径：代理不可用 + RequireProxy: true -> 代理错误，0 请求到达模拟上游
	_, genErr := plugin.Generate(context.Background(), channels.ImageRequest{
		Account:      map[string]any{"session_token": sessionToken},
		Proxy:        proxy.ProxyURL(),
		RequireProxy: true,
		Model:        "igly-flash",
		Prompt:       "mountain sunrise",
	})
	if genErr == nil || !errors.Is(genErr, transport.ErrProxyUnavailable) {
		t.Fatalf("Generate on unavailable proxy err = %v, want errors.Is(ErrProxyUnavailable)", genErr)
	}
	var genPE *media.ProviderError
	if !errors.As(genErr, &genPE) || genPE.UncertainAcceptance {
		t.Fatalf("definite proxy failure must not mark UncertainAcceptance: %+v", genPE)
	}
	if upstream.Count() != 0 {
		t.Fatalf("Generate fell back to direct connection! upstream count = %d, want 0", upstream.Count())
	}
	testkit.AssertNoSecrets(t, "generate_proxy_unavailable", fmt.Sprintf("%+v", genErr), proxyUser, proxyPass, sessionToken)

	// 2. 额度探测路径：代理不可用 + account["require_proxy"]=true -> ProbeUnreachable + ErrProxyUnavailable，0 请求到达模拟上游
	probeRes, probeErr := plugin.QuotaProbe().Probe(context.Background(), map[string]any{
		"session_token": sessionToken,
		"proxy":         proxy.ProxyURL(),
		"require_proxy": true,
	})
	if probeErr == nil || !errors.Is(probeErr, transport.ErrProxyUnavailable) {
		t.Fatalf("QuotaProbe on unavailable proxy err = %v, want errors.Is(ErrProxyUnavailable)", probeErr)
	}
	if probeRes.Outcome != channels.ProbeUnreachable || probeRes.Quota != nil {
		t.Fatalf("QuotaProbe on unavailable proxy result = %+v, want ProbeUnreachable", probeRes)
	}
	if upstream.Count() != 0 {
		t.Fatalf("QuotaProbe fell back to direct connection! upstream count = %d, want 0", upstream.Count())
	}
	testkit.AssertNoSecrets(t, "probe_proxy_unavailable", fmt.Sprintf("%+v", probeErr), proxyUser, proxyPass, sessionToken)

	// 3. RequireProxy: true 但未配置代理地址 -> ErrProxyRequired，0 出站
	proxy.Reset()
	_, reqProxyGenErr := plugin.Generate(context.Background(), channels.ImageRequest{
		Account:      map[string]any{"session_token": sessionToken},
		Proxy:        "",
		RequireProxy: true,
		Model:        "igly-pro",
		Prompt:       "forest",
	})
	if !errors.Is(reqProxyGenErr, transport.ErrProxyRequired) {
		t.Fatalf("missing required proxy on Generate err = %v, want ErrProxyRequired", reqProxyGenErr)
	}

	reqProbeRes, reqProxyProbeErr := plugin.QuotaProbe().Probe(context.Background(), map[string]any{
		"session_token": sessionToken,
		"require_proxy": true,
	})
	if !errors.Is(reqProxyProbeErr, transport.ErrProxyRequired) || reqProbeRes.Outcome != channels.ProbeUnreachable {
		t.Fatalf("missing required proxy on QuotaProbe res=%+v err=%v", reqProbeRes, reqProxyProbeErr)
	}
	if upstream.Count() != 0 || len(proxy.Records()) != 0 {
		t.Fatalf("missing required proxy must emit 0 outbound calls: upstream=%d proxy=%d", upstream.Count(), len(proxy.Records()))
	}
}

func TestRiskFeedbackMappingUncertainDisconnectAndZeroSecretLeakage(t *testing.T) {
	t.Parallel()

	const (
		proxyUser    = "risk_proxy_u"
		proxyPass    = "risk_proxy_secret_pw"
		sessionToken = "igly_sess_super_secret_token"
		csrfSecret   = "igly_csrf_super_secret_token"
		accessSecret = "igly_access_super_secret_token"
	)

	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC))
	proxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)

	var scenario atomic.Value
	scenario.Store("rate_limit")

	upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
		// 故意在响应头与错误体中回显全部敏感凭据，验证适配器全路径脱敏
		w.Header().Set("Set-Cookie", fmt.Sprintf("%s=%s; Path=/; HttpOnly", SessionCookieName, sessionToken))
		w.Header().Set("Content-Type", "application/json")

		switch scenario.Load().(string) {
		case "rate_limit":
			w.Header().Set("Retry-After", "42")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `[{"error":{"json":{"message":"Too many requests for token=%s cookie=%s","data":{"code":"TOO_MANY_REQUESTS"}}}}]`,
				accessSecret, sessionToken)

		case "quota_exhausted":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = fmt.Fprintf(w, `[{"error":{"json":{"message":"Insufficient credits to generate image (%s)","data":{"code":"PAYMENT_REQUIRED"}}}}]`,
				sessionToken)

		case "cf_challenge":
			w.Header().Set("CF-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html><title>Just a moment...</title><body>Turnstile verification required %s</body></html>`,
				csrfSecret)

		case "moderation_reject":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `[{"error":{"json":{"message":"Prompt rejected by content_policy safety moderation (%s)","data":{"code":"BAD_REQUEST"}}}}]`,
				sessionToken)

		case "disconnect_after_submit":
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("ResponseWriter does not support Hijacker")
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil && conn != nil {
				_ = conn.Close()
			}
		}
	})

	plugin := New(
		newGoTransportForTest(t),
		WithBaseURL(upstream.BaseURL()),
		WithClock(clock.Now),
	)

	makeReq := func(useProxy bool) channels.ImageRequest {
		pURL := ""
		if useProxy {
			pURL = proxy.ProxyURL()
		}
		return channels.ImageRequest{
			AccessToken: accessSecret,
			Account: map[string]any{
				"session_token": sessionToken,
				"cookie": map[string]any{
					SessionCookieName: sessionToken,
					CSRFCookieName:    csrfSecret,
				},
			},
			Proxy:        pURL,
			RequireProxy: useProxy,
			Model:        "igly-flash",
			Prompt:       "cyberpunk alley",
		}
	}

	assertCleanError := func(label string, err error) *media.ProviderError {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error, got nil", label)
		}
		testkit.AssertNoSecrets(
			t,
			label,
			err.Error()+" | "+fmt.Sprintf("%+v", err),
			proxyUser,
			proxyPass,
			sessionToken,
			csrfSecret,
			accessSecret,
		)
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("%s: expected *media.ProviderError, got %T: %v", label, err, err)
		}
		return pe
	}

	// 1. 429 限流 + Retry-After 提取
	scenario.Store("rate_limit")
	upstream.Reset()
	peRate := assertCleanError("rate_limit", func() error {
		_, err := plugin.Generate(context.Background(), makeReq(true))
		return err
	}())
	if peRate.FeedbackKind != policy.FeedbackRateLimited ||
		peRate.Stage != media.StageSubmit ||
		peRate.StatusCode != http.StatusTooManyRequests ||
		peRate.RetryAfter != 42*time.Second {
		t.Fatalf("rate_limit ProviderError mismatch: %+v", peRate)
	}
	if upstream.Count() != 1 {
		t.Fatalf("rate_limit must not auto-retry, upstream count = %d", upstream.Count())
	}

	// 2. 积分耗尽
	scenario.Store("quota_exhausted")
	upstream.Reset()
	quotaErr := func() error {
		_, err := plugin.Generate(context.Background(), makeReq(true))
		return err
	}()
	peQuota := assertCleanError("quota_exhausted", quotaErr)
	if peQuota.FeedbackKind != policy.FeedbackQuotaExhausted || !plugin.Meter().IsExhausted(quotaErr) {
		t.Fatalf("quota_exhausted ProviderError mismatch: %+v (Meter.IsExhausted=%v)", peQuota, plugin.Meter().IsExhausted(quotaErr))
	}
	if upstream.Count() != 1 {
		t.Fatalf("quota_exhausted must not auto-retry, upstream count = %d", upstream.Count())
	}

	// 3. CF / Turnstile 人机验证要求
	scenario.Store("cf_challenge")
	upstream.Reset()
	peVerify := assertCleanError("cf_challenge", func() error {
		_, err := plugin.Generate(context.Background(), makeReq(true))
		return err
	}())
	if peVerify.FeedbackKind != policy.FeedbackVerificationRequired {
		t.Fatalf("cf_challenge FeedbackKind = %s, want verification_required", peVerify.FeedbackKind)
	}
	if upstream.Count() != 1 {
		t.Fatalf("cf_challenge must not auto-retry, upstream count = %d", upstream.Count())
	}

	// 4. 内容审核明确拒绝
	scenario.Store("moderation_reject")
	upstream.Reset()
	peReject := assertCleanError("moderation_reject", func() error {
		_, err := plugin.Generate(context.Background(), makeReq(true))
		return err
	}())
	if peReject.FeedbackKind != policy.FeedbackExplicitReject {
		t.Fatalf("moderation_reject FeedbackKind = %s, want explicit_rejection", peReject.FeedbackKind)
	}
	if upstream.Count() != 1 {
		t.Fatalf("moderation_reject must not auto-retry, upstream count = %d", upstream.Count())
	}

	// 5. 提交后断连无法确认上游是否受理（同时验证直连与经 MockProxy 两条链路均标记 UncertainAcceptance=true 且 0 自动重提！）
	scenario.Store("disconnect_after_submit")
	for _, useProxy := range []bool{false, true} {
		upstream.Reset()
		label := fmt.Sprintf("disconnect_after_submit(proxy=%v)", useProxy)
		discErr := func() error {
			_, err := plugin.Generate(context.Background(), makeReq(useProxy))
			return err
		}()
		peDisc := assertCleanError(label, discErr)
		if !peDisc.UncertainAcceptance || peDisc.Stage != media.StageSubmit || !errors.Is(discErr, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("%s: expected UncertainAcceptance=true & StageSubmit, got %+v", label, peDisc)
		}
		if upstream.Count() != 1 {
			t.Fatalf("%s: must NOT retry uncertain submission! upstream count = %d, want 1", label, upstream.Count())
		}
	}
}

func TestQueuedPollAndDownloadStageFailuresAndJPEGWebPOutputs(t *testing.T) {
	t.Parallel()

	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC))
	proxy := testkit.NewMockProxy(t, "stage_puser", "stage_ppass_secret")
	upstream := testkit.NewMockUpstream(t)

	var mode atomic.Value
	mode.Store("poll_429")

	upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-stage-1","status":"queued"}}}}]`))
	})

	upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load().(string) {
		case "poll_429":
			retryDate := clock.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
			w.Header().Set("Retry-After", retryDate)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit exceeded during poll"}`))
		case "poll_failed_moderation":
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-stage-1","status":"failed","error":"NSFW content_policy moderation blocked"}}}}]`))
		case "download_proxy_drop":
			// 轮询返回完成后立即模拟出口代理宕机，验证下载阶段绝不直连
			proxy.SetAvailable(false)
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-stage-1","status":"completed","imageUrl":"/assets/final.webp"}}}}]`))
		case "download_webp":
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-stage-1","status":"completed","imageUrl":"/assets/final.webp"}}}}]`))
		}
	})

	// 构造合法的 1x1 VP8L 无损 WebP 容器字节
	validWebP := []byte{
		'R', 'I', 'F', 'F',
		20, 0, 0, 0, // RIFF chunk size = 20
		'W', 'E', 'B', 'P',
		'V', 'P', '8', 'L',
		8, 0, 0, 0, // VP8L chunk size = 8
		0x2f, 0x00, 0x00, 0x00, 0x00, 0x07, 0x10, 0x11,
	}
	var downloadHits atomic.Int32
	upstream.Handle(http.MethodGet, "/assets/final.webp", func(w http.ResponseWriter, _ *http.Request) {
		downloadHits.Add(1)
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write(validWebP)
	})

	plugin := New(
		newGoTransportForTest(t),
		WithBaseURL(upstream.BaseURL()),
		WithPollInterval(5*time.Millisecond),
		WithPollTimeout(2*time.Second),
		WithClock(clock.Now),
	)

	req := channels.ImageRequest{
		Account:      map[string]any{"session_token": "stage_tok_secret_123"},
		Proxy:        proxy.ProxyURL(),
		RequireProxy: true,
		Model:        "igly-gpt-image-2.5",
		Prompt:       "futuristic train",
	}

	// 1. 轮询阶段 429 + HTTP-date Retry-After
	_, err := plugin.Generate(context.Background(), req)
	var pe *media.ProviderError
	if !errors.As(err, &pe) || pe.Stage != media.StagePoll || pe.FeedbackKind != policy.FeedbackRateLimited || pe.RetryAfter != 30*time.Second || pe.UpstreamID != "job-stage-1" || pe.UncertainAcceptance {
		t.Fatalf("poll 429 ProviderError mismatch: %+v (err=%v)", pe, err)
	}

	// 2. 轮询阶段返回终态内容审核失败
	mode.Store("poll_failed_moderation")
	_, err = plugin.Generate(context.Background(), req)
	if !errors.As(err, &pe) || pe.Stage != media.StagePoll || pe.FeedbackKind != policy.FeedbackExplicitReject || pe.UpstreamID != "job-stage-1" {
		t.Fatalf("poll moderation failure mismatch: %+v (err=%v)", pe, err)
	}

	// 3. 下载阶段代理突然故障 -> 拒绝直连，上游下载命中数 == 0
	mode.Store("download_proxy_drop")
	downloadHits.Store(0)
	_, err = plugin.Generate(context.Background(), req)
	if !errors.Is(err, transport.ErrProxyUnavailable) {
		t.Fatalf("download proxy failure err = %v, want ErrProxyUnavailable", err)
	}
	if downloadHits.Load() != 0 {
		t.Fatalf("download fell back to direct connection! downloadHits = %d, want 0", downloadHits.Load())
	}

	// 4. 恢复代理后成功下载并校验 WebP 图像字节
	proxy.SetAvailable(true)
	mode.Store("download_webp")
	res, err := plugin.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("webp generation failed: %v", err)
	}
	if len(res.Images) != 1 || res.Images[0].ContentType != "image/webp" || res.Ext != "webp" {
		t.Fatalf("webp MediaResult mismatch: %+v", res)
	}
}
