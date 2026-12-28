package vivify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func samplePNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode sample png: %v", err)
	}
	return buf.Bytes()
}

func sampleJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.SetRGBA(0, 0, color.RGBA{R: 120, G: 180, B: 240, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode sample jpeg: %v", err)
	}
	return buf.Bytes()
}

// TestAllEightRegisteredModelsAndParameters 验证 registry.go 登记的全部 8 个 vivify-* 模型映射、
// 直返与异步轮询下载流程、Prompt/Size/Quality/N(1..4) 参数映射及真实图片字节输出。
func TestAllEightRegisteredModelsAndParameters(t *testing.T) {
	t.Parallel()

	desc, ok := channels.Default().Get(vivify.ChannelID)
	if !ok {
		t.Fatal("channels.Default() missing vivify descriptor")
	}
	listed := vivify.ListImageModels()
	if len(desc.ImageModels) != 8 || len(listed) != 8 {
		t.Fatalf("expected 8 vivify models, registry=%d package=%d", len(desc.ImageModels), len(listed))
	}
	for i := range desc.ImageModels {
		if desc.ImageModels[i] != listed[i] {
			t.Fatalf("model[%d] mismatch: registry=%q package=%q", i, desc.ImageModels[i], listed[i])
		}
	}

	pngA := samplePNGBytes(t, 4, 4, color.RGBA{R: 10, G: 200, B: 80, A: 255})
	jpgB := sampleJPEGBytes(t, 6, 4)

	cases := []struct {
		model        string
		size         string
		quality      string
		n            int
		asyncPoll    bool
		wantProvider string
		wantUpstream string
		wantAspect   string
		wantRes      string
		wantCredits  int
	}{
		{
			model: "vivify-gpt-image-2", size: "1024x1024", quality: "standard", n: 1, asyncPoll: false,
			wantProvider: "kie", wantUpstream: "gpt-image-2", wantAspect: "1:1", wantRes: "1K", wantCredits: 6,
		},
		{
			model: "vivify-gpt-image-2.5-flare", size: "1792x1024", quality: "high", n: 2, asyncPoll: true,
			wantProvider: "fal", wantUpstream: "gpt-image-2.5-flare", wantAspect: "16:9", wantRes: "1K", wantCredits: 22,
		},
		{
			model: "vivify-gpt-image-2.5-sunburst", size: "1024x1792", quality: "4K", n: 1, asyncPoll: false,
			wantProvider: "fal", wantUpstream: "gpt-image-2.5-sunburst", wantAspect: "9:16", wantRes: "1K", wantCredits: 11,
		},
		{
			model: "vivify-gpt-image-1.5", size: "3840x2160", quality: "auto", n: 3, asyncPoll: true,
			wantProvider: "kie", wantUpstream: "gpt-image-1.5", wantAspect: "16:9", wantRes: "4K", wantCredits: 48,
		},
		{
			model: "vivify-nano-banana-pro", size: "4:3", quality: "4K", n: 2, asyncPoll: false,
			wantProvider: "kie", wantUpstream: "nano-banana-pro", wantAspect: "4:3", wantRes: "4K", wantCredits: 48,
		},
		{
			model: "vivify-nano-banana-2", size: "1536x1024", quality: "high", n: 4, asyncPoll: true,
			wantProvider: "kie", wantUpstream: "nano-banana-2", wantAspect: "3:2", wantRes: "2K", wantCredits: 48,
		},
		{
			model: "vivify-wan-2.7-image", size: "21:9", quality: "4K", n: 1, asyncPoll: false,
			wantProvider: "kie", wantUpstream: "wan-2.7-image", wantAspect: "21:9", wantRes: "2K", wantCredits: 5,
		},
		{
			model: "vivify-flux-2", size: "2048x2048", quality: "high", n: 2, asyncPoll: true,
			wantProvider: "kie", wantUpstream: "flux-2", wantAspect: "1:1", wantRes: "2K", wantCredits: 48,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.model, func(t *testing.T) {
			t.Parallel()
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			var pollHits atomic.Int32
			taskID := "viv_task_" + tc.wantUpstream

			makeResultURLs := func() []string {
				urls := make([]string, tc.n)
				for i := 0; i < tc.n; i++ {
					if i%2 == 0 {
						urls[i] = fmt.Sprintf("%s/cdn/%d.png", upstream.BaseURL(), i)
					} else {
						urls[i] = fmt.Sprintf("/cdn/%d.jpg", i)
					}
				}
				return urls
			}

			upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
				cookie := r.Header.Get("Cookie")
				if !strings.Contains(cookie, vivify.SessionCookieName+"=sess_valid_token") {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"code":401,"message":"no auth"}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if !tc.asyncPoll {
					resp := map[string]any{
						"code": 0,
						"data": map[string]any{
							"id":     taskID,
							"status": "success",
							"taskResult": map[string]any{
								"results": makeResultURLs(),
							},
						},
					}
					_ = json.NewEncoder(w).Encode(resp)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"id":     taskID,
						"status": "pending",
					},
				})
			})

			upstream.Handle("POST", "/api/ai/query", func(w http.ResponseWriter, r *http.Request) {
				hit := pollHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if hit == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"id":     taskID,
							"status": "processing",
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"id":     taskID,
						"status": "completed",
						"taskResult": map[string]any{
							"results": makeResultURLs(),
						},
					},
				})
			})

			for i := 0; i < tc.n; i++ {
				if i%2 == 0 {
					path := fmt.Sprintf("/cdn/%d.png", i)
					upstream.Handle("GET", path, func(w http.ResponseWriter, r *http.Request) {
						if r.Header.Get("Cookie") != "" {
							t.Errorf("CDN image download should not leak session Cookie header")
						}
						w.Header().Set("Content-Type", "image/png")
						_, _ = w.Write(pngA)
					})
				} else {
					path := fmt.Sprintf("/cdn/%d.jpg", i)
					upstream.Handle("GET", path, func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "image/jpeg")
						_, _ = w.Write(jpgB)
					})
				}
			}

			plugin := vivify.NewPlugin(vivify.Config{
				BaseURL:      upstream.BaseURL(),
				Transport:    tr,
				PollInterval: 5 * time.Millisecond,
				PollTimeout:  3 * time.Second,
			})

			prompt := "cyberpunk botanical conservatory for " + tc.model
			res, err := plugin.Generate(context.Background(), channels.ImageRequest{
				Model:   strings.ToUpper(tc.model), // 同时验证大小写不敏感解析
				Prompt:  prompt,
				Size:    tc.size,
				Quality: tc.quality,
				N:       tc.n,
				Account: map[string]any{
					"source_type":   "vivify",
					"session_token": "sess_valid_token",
				},
			})
			if err != nil {
				t.Fatalf("Generate(%s) failed: %v", tc.model, err)
			}

			if res.ChannelID != "vivify" || res.LineID != "vivify" {
				t.Fatalf("unexpected channel/line: channel=%q line=%q", res.ChannelID, res.LineID)
			}
			if res.Model != tc.model {
				t.Fatalf("canonical model = %q, want %q", res.Model, tc.model)
			}
			if res.UpstreamID != taskID {
				t.Fatalf("UpstreamID = %q, want %q", res.UpstreamID, taskID)
			}
			if len(res.Images) != tc.n {
				t.Fatalf("len(Images) = %d, want %d", len(res.Images), tc.n)
			}
			for idx, img := range res.Images {
				if idx%2 == 0 {
					if img.ContentType != "image/png" || !bytes.Equal(img.Bytes, pngA) {
						t.Fatalf("image[%d] mismatch: ct=%q len=%d", idx, img.ContentType, len(img.Bytes))
					}
				} else {
					if img.ContentType != "image/jpeg" || !bytes.Equal(img.Bytes, jpgB) {
						t.Fatalf("image[%d] mismatch: ct=%q len=%d", idx, img.ContentType, len(img.Bytes))
					}
				}
			}

			if tc.asyncPoll && pollHits.Load() < 2 {
				t.Fatalf("expected >= 2 poll queries, got %d", pollHits.Load())
			}
			if !tc.asyncPoll && pollHits.Load() != 0 {
				t.Fatalf("expected 0 poll queries for immediate result, got %d", pollHits.Load())
			}

			// 校验提交到 /api/ai/generate 的真实负载字段
			recs := upstream.Records()
			if len(recs) == 0 || recs[0].Path != "/api/ai/generate" {
				t.Fatalf("first upstream call should be /api/ai/generate, got %+v", recs)
			}
			var body map[string]any
			if err := json.Unmarshal(recs[0].Body, &body); err != nil {
				t.Fatalf("unmarshal submit payload: %v", err)
			}
			if body["mediaType"] != "image" || body["scene"] != "text-to-image" {
				t.Fatalf("unexpected mediaType/scene: %+v", body)
			}
			if body["provider"] != tc.wantProvider || body["model"] != tc.wantUpstream || body["prompt"] != prompt {
				t.Fatalf("unexpected provider/model/prompt: %+v", body)
			}
			if int(body["credits"].(float64)) != tc.wantCredits {
				t.Fatalf("credits = %v, want %d", body["credits"], tc.wantCredits)
			}
			opts := body["options"].(map[string]any)
			if opts["aspect_ratio"] != tc.wantAspect || opts["resolution"] != tc.wantRes || int(opts["n"].(float64)) != tc.n {
				t.Fatalf("options = %+v, want aspect=%s res=%s n=%d", opts, tc.wantAspect, tc.wantRes, tc.n)
			}

			// 同步核对 Meter.CostOf 与实际提交积分一致
			cost := plugin.Meter().CostOf(channels.ImageRequest{
				Model:   tc.model,
				Size:    tc.size,
				Quality: tc.quality,
				N:       tc.n,
			})
			if cost == nil || *cost != tc.wantCredits {
				t.Fatalf("Meter.CostOf = %v, want %d", cost, tc.wantCredits)
			}
		})
	}
}

// TestEditStrictlyRejectedZeroOutbound 验证 Edit 在发起任何网络请求前直接返回 400 unsupported_operation（R13 / AC13）。
func TestEditStrictlyRejectedZeroOutbound(t *testing.T) {
	t.Parallel()

	upstream := testkit.NewMockUpstream(t)
	proxy := testkit.NewMockProxy(t, "", "")
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })

	plugin := vivify.NewPlugin(vivify.Config{
		BaseURL:      upstream.BaseURL(),
		Transport:    tr,
		DefaultProxy: proxy.ProxyURL(),
		RequireProxy: true,
	})

	imgBytes := samplePNGBytes(t, 2, 2, color.RGBA{R: 255, A: 255})
	_, err := plugin.Edit(context.Background(), channels.EditRequest{
		ImageRequest: channels.ImageRequest{
			AccessToken:  "sess_should_never_leave_process",
			Model:        "vivify-gpt-image-2",
			Prompt:       "turn day into night",
			Proxy:        proxy.ProxyURL(),
			RequireProxy: true,
		},
		ImageBytes:  imgBytes,
		ContentType: "image/png",
		Images: []channels.InputImage{
			{Bytes: imgBytes, ContentType: "image/png", FileName: "ref.png"},
		},
	})
	if err == nil {
		t.Fatal("expected Edit to be rejected")
	}

	var svcErr *media.ServiceError
	if !errors.As(err, &svcErr) || svcErr == nil {
		t.Fatalf("expected *media.ServiceError, got %T (%v)", err, err)
	}
	if svcErr.HTTPStatus != http.StatusBadRequest ||
		svcErr.Code != media.ErrCodeUnsupportedOperation ||
		svcErr.Type != media.ErrTypeInvalidRequest ||
		svcErr.Message != "vivify channel does not support image editing or reference images" {
		t.Fatalf("unexpected Edit ServiceError: %+v", svcErr)
	}

	if upstream.Count() != 0 {
		t.Fatalf("expected 0 upstream hits on Edit, got %d", upstream.Count())
	}
	if len(proxy.Records()) != 0 {
		t.Fatalf("expected 0 proxy hits on Edit, got %d", len(proxy.Records()))
	}
}

// TestPreOutboundValidationAndInvalidUpstreamPayloads 验证未知/已删渠道模型 0 出站拒绝，
// 且绝不把上游空响应、纯文本或损坏字节伪装成成功。
func TestPreOutboundValidationAndInvalidUpstreamPayloads(t *testing.T) {
	t.Parallel()

	t.Run("unknown_deleted_models_and_invalid_params_zero_outbound", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })
		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})

		badRequests := []channels.ImageRequest{
			{Model: "firefly-image-3", Prompt: "cat", AccessToken: "tok"},
			{Model: "gptimage2", Prompt: "cat", AccessToken: "tok"},
			{Model: "elss-flux", Prompt: "cat", AccessToken: "tok"},
			{Model: "tokshub-sd", Prompt: "cat", AccessToken: "tok"},
			{Model: "gpt-image-2", Prompt: "cat", AccessToken: "tok"}, // 裸名属 chatgpt
			{Model: "vivify-unknown-unregistered", Prompt: "cat", AccessToken: "tok"},
			{Model: "vivify-gpt-image-2", Prompt: "   ", AccessToken: "tok"},
			{Model: "vivify-gpt-image-2", Prompt: "cat", N: 5, AccessToken: "tok"},
			{Model: "vivify-gpt-image-2", Prompt: "cat", N: -1, AccessToken: "tok"},
			{
				Model:  "vivify-gpt-image-2",
				Prompt: "cat",
				Account: map[string]any{
					"source_type":   "firefly", // R11/AC13: 绝不接受 Firefly 来源账号
					"session_token": "tok_firefly_misclassified",
				},
			},
		}
		for i, req := range badRequests {
			if _, err := plugin.Generate(context.Background(), req); err == nil {
				t.Fatalf("case[%d] (%+v) expected error, got nil", i, req)
			}
		}
		if upstream.Count() != 0 {
			t.Fatalf("expected 0 upstream hits for invalid pre-outbound requests, got %d", upstream.Count())
		}
	})

	for _, badCase := range []struct {
		name string
		body []byte
		ct   string
	}{
		{name: "empty_bytes", body: nil, ct: "image/png"},
		{name: "plain_text", body: []byte("generation ok"), ct: "text/plain"},
		{name: "html_page", body: []byte("<!DOCTYPE html><html><body>error</body></html>"), ct: "text/html"},
		{name: "corrupt_png", body: []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01}, ct: "image/png"},
	} {
		badCase := badCase
		t.Run("reject_fake_image_"+badCase.name, func(t *testing.T) {
			t.Parallel()
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":0,"data":{"id":"t_bad","status":"success","taskResult":{"results":["/cdn/bad.png"]}}}`))
			})
			upstream.Handle("GET", "/cdn/bad.png", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", badCase.ct)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(badCase.body)
			})

			plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
			_, err := plugin.Generate(context.Background(), channels.ImageRequest{
				AccessToken: "sess_tok",
				Model:       "vivify-gpt-image-2",
				Prompt:      "mountain",
			})
			if err == nil {
				t.Fatalf("expected invalid payload %s to be rejected", badCase.name)
			}
			var pe *media.ProviderError
			if !errors.As(err, &pe) || pe.Stage != media.StageDownload {
				t.Fatalf("expected StageDownload *media.ProviderError, got %T (%+v)", err, err)
			}
		})
	}
}

// TestProxyForwardingAndFailClosedNoDirectFallback 验证提交、轮询、图片下载、额度探测、会话续期
// 全阶段均走指定出口代理，且代理不可用 + RequireProxy:true 时上游命中为 0（绝不静默直连）。
func TestProxyForwardingAndFailClosedNoDirectFallback(t *testing.T) {
	t.Parallel()

	upstream := testkit.NewMockUpstream(t)
	proxyUser := "viv_proxy_user"
	proxyPass := "viv_proxy_secret_pw_8899"
	mockProxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })

	validPNG := samplePNGBytes(t, 3, 3, color.RGBA{R: 50, G: 100, B: 200, A: 255})

	upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_px_1","status":"pending"}}`))
	})
	upstream.Handle("POST", "/api/ai/query", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"id":"task_px_1","status":"success","taskResult":{"results":["%s/cdn/px.png"]}}}`, upstream.BaseURL())
	})
	upstream.Handle("GET", "/cdn/px.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(validPNG)
	})
	upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"remainingCredits":30}}`))
	})
	upstream.Handle("GET", "/api/auth/get-session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", vivify.SessionCookieName+"=sess_rotated_after_refresh; Path=/; HttpOnly")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user":{"id":"u_viv_1","email":"owner@example.com","name":"Owner"},"session":{"id":"s1"}}`))
	})

	plugin := vivify.NewPlugin(vivify.Config{
		BaseURL:      upstream.BaseURL(),
		Transport:    tr,
		PollInterval: 5 * time.Millisecond,
	})

	// 1. 代理可用：提交 + 轮询 + 下载 + 额度探测 + 会话续期 5 笔请求全部经过 MockProxy
	genRes, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  "sess_proxy_ok_secret",
		Model:        "vivify-gpt-image-2",
		Prompt:       "lighthouse in fog",
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("Generate via proxy failed: %v", err)
	}
	if len(genRes.Images) != 1 || !bytes.Equal(genRes.Images[0].Bytes, validPNG) {
		t.Fatalf("unexpected generated image via proxy")
	}

	probeRes, err := plugin.QuotaProbe().Probe(context.Background(), map[string]any{
		"session_token": "sess_proxy_ok_secret",
		"proxy":         mockProxy.ProxyURL(),
		"require_proxy": true,
	})
	if err != nil || probeRes.Outcome != channels.ProbeOK || probeRes.Quota == nil || *probeRes.Quota != 30 {
		t.Fatalf("QuotaProbe via proxy failed: res=%+v err=%v", probeRes, err)
	}

	refRes, err := plugin.Refresher().Refresh(context.Background(), map[string]any{
		"session_token": "sess_proxy_ok_secret",
		"proxy":         mockProxy.ProxyURL(),
		"require_proxy": true,
	})
	if err != nil || refRes.AccessToken != "sess_rotated_after_refresh" {
		t.Fatalf("Refresher via proxy failed: res=%+v err=%v", refRes, err)
	}

	pxRecords := mockProxy.Records()
	if len(pxRecords) != 5 {
		t.Fatalf("expected all 5 requests (submit+poll+download+probe+refresh) through MockProxy, got %d: %+v", len(pxRecords), pxRecords)
	}
	wantPaths := []string{
		"/api/ai/generate",
		"/api/ai/query",
		"/cdn/px.png",
		"/api/user/get-user-credits",
		"/api/auth/get-session",
	}
	for i, wantPath := range wantPaths {
		if pxRecords[i].TargetPath != wantPath || !pxRecords[i].AuthAccepted {
			t.Fatalf("proxy record[%d] = %+v, want path=%s authAccepted=true", i, pxRecords[i], wantPath)
		}
	}

	// 2. 代理故障 + RequireProxy: true → 上游命中必须为 0（严禁静默回退直连），且错误零凭据泄露
	upstream.Reset()
	mockProxy.Reset()
	mockProxy.SetAvailable(false)

	_, genErr := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  "sess_proxy_down_secret",
		Model:        "vivify-gpt-image-2",
		Prompt:       "should never hit upstream",
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if genErr == nil {
		t.Fatal("expected Generate to fail when proxy is unavailable")
	}
	if !errors.Is(genErr, transport.ErrProxyUnavailable) {
		t.Fatalf("expected errors.Is(err, transport.ErrProxyUnavailable), got: %v", genErr)
	}
	var pe *media.ProviderError
	if !errors.As(genErr, &pe) || pe.UncertainAcceptance {
		t.Fatalf("proxy failure before reaching upstream must have UncertainAcceptance=false, got: %+v", pe)
	}
	testkit.AssertNoSecrets(t, "Generate proxy down error", genErr.Error(), proxyUser, proxyPass, "sess_proxy_down_secret")

	downProbeRes, probeErr := plugin.QuotaProbe().Probe(context.Background(), map[string]any{
		"session_token": "sess_proxy_down_secret",
		"proxy":         mockProxy.ProxyURL(),
		"require_proxy": true,
	})
	if probeErr == nil || downProbeRes.Outcome != channels.ProbeUnreachable || downProbeRes.Quota != nil {
		t.Fatalf("expected ProbeUnreachable with nil Quota when proxy down, got res=%+v err=%v", downProbeRes, probeErr)
	}
	testkit.AssertNoSecrets(t, "QuotaProbe proxy down error", probeErr.Error(), proxyUser, proxyPass, "sess_proxy_down_secret")

	_, refErr := plugin.Refresher().Refresh(context.Background(), map[string]any{
		"session_token": "sess_proxy_down_secret",
		"proxy":         mockProxy.ProxyURL(),
		"require_proxy": true,
	})
	if refErr == nil {
		t.Fatal("expected Refresh to fail when proxy is unavailable")
	}
	testkit.AssertNoSecrets(t, "Refresh proxy down error", refErr.Error(), proxyUser, proxyPass, "sess_proxy_down_secret")

	// 3. RequireProxy: true 且 proxy 为空或 "direct" → 同样 0 上游命中
	_, missingPxErr := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken:  "sess_proxy_down_secret",
		Model:        "vivify-gpt-image-2",
		Prompt:       "direct blocked",
		RequireProxy: true,
		Account:      map[string]any{"proxy": "direct"},
	})
	if missingPxErr == nil || !errors.Is(missingPxErr, transport.ErrProxyRequired) {
		t.Fatalf("expected ErrProxyRequired when RequireProxy=true and proxy=direct, got: %v", missingPxErr)
	}

	if upstream.Count() != 0 {
		t.Fatalf("CRITICAL: upstream received %d direct requests while proxy was unavailable/required!", upstream.Count())
	}
}

// TestQuotaProbeOutcomesAndNoFabricatedBalance 验证 QuotaProbe 正余额、已确认零余额（及低于最小消耗）、
// 凭据失效、响应缺字段与 500 故障不虚构固定余额。
func TestQuotaProbeOutcomesAndNoFabricatedBalance(t *testing.T) {
	t.Parallel()

	t.Run("positive_balance_ok", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.Header.Get("Cookie"), vivify.SessionCookieName+"=struct_cookie_tok") {
				t.Errorf("unexpected Cookie header: %q", r.Header.Get("Cookie"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"remainingCredits":18}}`))
		})

		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
		// 同时覆盖结构化 cookie 提取
		res, err := plugin.QuotaProbe().Probe(context.Background(), map[string]any{
			"source_type": "vivify",
			"cookie": []any{
				map[string]any{"name": vivify.SessionCookieName, "value": "struct_cookie_tok"},
				map[string]any{"name": "locale", "value": "zh"},
			},
		})
		if err != nil {
			t.Fatalf("unexpected probe error: %v", err)
		}
		if res.Outcome != channels.ProbeOK {
			t.Fatalf("Outcome = %q, want %q", res.Outcome, channels.ProbeOK)
		}
		if res.Quota == nil || *res.Quota != 18 {
			t.Fatalf("Quota = %v, want 18", res.Quota)
		}
		if res.ImageQuotaUnknown == nil || *res.ImageQuotaUnknown {
			t.Fatalf("ImageQuotaUnknown = %v, want false", res.ImageQuotaUnknown)
		}
	})

	t.Run("confirmed_zero_and_below_min_cost_exhausted", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{
			`{"code":0,"data":{"remainingCredits":0}}`,
			`{"code":0,"data":{"remainingCredits":2}}`, // 2 < MinCost(5)
			`{"code":1002,"message":"insufficient credits"}`,
		} {
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			respBody := body
			upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(respBody))
			})

			plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
			res, err := plugin.QuotaProbe().Probe(context.Background(), map[string]any{
				"cookie": vivify.SessionCookieName + "=tok_zero; theme=dark",
			})
			if err != nil {
				t.Fatalf("body=%s unexpected err: %v", respBody, err)
			}
			if res.Outcome != channels.ProbeExhausted {
				t.Fatalf("body=%s Outcome = %q, want exhausted", respBody, res.Outcome)
			}
			if res.Quota == nil || *res.Quota != 0 {
				t.Fatalf("body=%s Quota = %v, want 0", respBody, res.Quota)
			}
			if res.ImageQuotaUnknown == nil || *res.ImageQuotaUnknown {
				t.Fatalf("body=%s ImageQuotaUnknown = %v, want false", respBody, res.ImageQuotaUnknown)
			}
		}
	})

	t.Run("unauthorized_401_403_and_missing_cred_invalid", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			code := status
			upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"code":401,"message":"unauthorized"}`))
			})

			plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
			res, err := plugin.QuotaProbe().Probe(context.Background(), map[string]any{"access_token": "expired_tok"})
			if err != nil {
				t.Fatalf("status=%d unexpected err: %v", code, err)
			}
			if res.Outcome != channels.ProbeInvalid || res.Quota != nil {
				t.Fatalf("status=%d got %+v, want ProbeInvalid with nil Quota", code, res)
			}
		}

		// 空凭据与 firefly 来源账号均不出站直接返回 ProbeInvalid
		upstream := testkit.NewMockUpstream(t)
		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL()})
		for _, acc := range []map[string]any{
			nil,
			{},
			{"source_type": "firefly", "session_token": "firefly_tok"},
		} {
			res, err := plugin.QuotaProbe().Probe(context.Background(), acc)
			if err != nil || res.Outcome != channels.ProbeInvalid || res.Quota != nil {
				t.Fatalf("acc=%+v got res=%+v err=%v", acc, res, err)
			}
		}
		if upstream.Count() != 0 {
			t.Fatalf("expected 0 upstream hits for invalid accounts, got %d", upstream.Count())
		}
	})

	t.Run("missing_fields_and_500_never_fabricate_balance", func(t *testing.T) {
		t.Parallel()
		badResponses := []struct {
			status int
			body   string
		}{
			{status: http.StatusInternalServerError, body: `{"error":"internal server error"}`},
			{status: http.StatusServiceUnavailable, body: `service temporarily unavailable`},
			{status: http.StatusOK, body: ``},
			{status: http.StatusOK, body: `not-json`},
			{status: http.StatusOK, body: `{}`},
			{status: http.StatusOK, body: `{"code":0}`},
			{status: http.StatusOK, body: `{"code":0,"data":null}`},
			{status: http.StatusOK, body: `{"code":0,"data":{}}`},
			{status: http.StatusOK, body: `{"code":0,"data":{"unexpectedField":999}}`},
			{status: http.StatusOK, body: `{"code":0,"data":{"remainingCredits":""}}`},
		}

		for i, tc := range badResponses {
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			status, body := tc.status, tc.body
			upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			})

			plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
			res, err := plugin.QuotaProbe().Probe(context.Background(), map[string]any{"session_token": "valid_sess"})
			if err == nil {
				t.Fatalf("case[%d] (status=%d body=%q) expected error, got nil (res=%+v)", i, status, body, res)
			}
			if res.Outcome != channels.ProbeUnreachable {
				t.Fatalf("case[%d] Outcome = %q, want unreachable", i, res.Outcome)
			}
			if res.Quota != nil || res.ImageQuotaUnknown != nil {
				t.Fatalf("case[%d] fabricated quota on failure! res=%+v", i, res)
			}
		}
	})
}

// TestRiskClassificationsDisconnectUncertaintyAndZeroSecretLeakage 验证 5 类风控反馈映射、
// 提交断连/超时 UncertainAcceptance:true（绝不自动重提）与 testkit.AssertNoSecrets 零凭据泄露。
func TestRiskClassificationsDisconnectUncertaintyAndZeroSecretLeakage(t *testing.T) {
	t.Parallel()

	secretSess := "viv_super_secret_session_tok_778899"
	secretCookieExtra := "cf_clearance_secret_val_445566"
	rawCookie := fmt.Sprintf("%s=%s; cf_clearance=%s", vivify.SessionCookieName, secretSess, secretCookieExtra)

	t.Run("429_rate_limited_with_retry_after", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "42")
			w.Header().Set("Set-Cookie", vivify.SessionCookieName+"="+secretSess)
			w.WriteHeader(http.StatusTooManyRequests)
			// 故意在上游错误体中回显敏感凭据，检验脱敏
			_, _ = fmt.Fprintf(w, `{"error":"rate limit exceeded for cookie %s"}`, r.Header.Get("Cookie"))
		})

		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-gpt-image-2",
			Prompt:  "ocean",
			Account: map[string]any{"cookie": rawCookie},
		})
		if err == nil {
			t.Fatal("expected 429 error")
		}
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T", err)
		}
		if pe.FeedbackKind != policy.FeedbackRateLimited || pe.Stage != media.StageSubmit || pe.StatusCode != 429 || pe.RetryAfter != 42*time.Second {
			t.Fatalf("unexpected 429 ProviderError: %+v", pe)
		}
		if upstream.Count() != 1 {
			t.Fatalf("expected exactly 1 hit (no auto retry), got %d", upstream.Count())
		}
		testkit.AssertNoSecrets(t, "429 err.Error()", err.Error(), secretSess, secretCookieExtra)
		testkit.AssertNoSecrets(t, "429 pe.Message", pe.Message, secretSess, secretCookieExtra)
		testkit.AssertNoSecrets(t, "429 pe.Body", pe.Body, secretSess, secretCookieExtra)
		if _, leakedSetCookie := pe.Headers["Set-Cookie"]; leakedSetCookie {
			t.Fatal("ProviderError.Headers must not retain Set-Cookie")
		}
	})

	t.Run("quota_exhausted", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":1002,"message":"insufficient credits for token %s"}`, secretSess)
		})

		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-nano-banana-pro",
			Prompt:  "desert",
			Account: map[string]any{"session_token": secretSess},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || pe.FeedbackKind != policy.FeedbackQuotaExhausted {
			t.Fatalf("expected FeedbackQuotaExhausted, got %+v (err=%v)", pe, err)
		}
		if !plugin.Meter().IsExhausted(err) {
			t.Fatal("Meter.IsExhausted should return true for quota exhausted error")
		}
		testkit.AssertNoSecrets(t, "quota err", err.Error(), secretSess)
		testkit.AssertNoSecrets(t, "quota pe.Body", pe.Body, secretSess)
	})

	t.Run("cloudflare_verification_required", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cf-Mitigated", "challenge")
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html><title>Just a moment...</title><body>turnstile token=%s</body></html>`, secretSess)
		})

		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-flux-2",
			Prompt:  "forest",
			Account: map[string]any{"session_token": secretSess},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || pe.FeedbackKind != policy.FeedbackVerificationRequired {
			t.Fatalf("expected FeedbackVerificationRequired, got %+v (err=%v)", pe, err)
		}
		testkit.AssertNoSecrets(t, "cf challenge err", err.Error(), secretSess)
		testkit.AssertNoSecrets(t, "cf challenge body", pe.Body, secretSess)
	})

	t.Run("content_policy_explicit_reject_on_submit_and_poll", func(t *testing.T) {
		t.Parallel()
		// 1. 提交阶段直接 400 内容违规拒绝
		upstream1 := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream1.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"code":400,"message":"content_policy_violation: prompt blocked by moderation (%s)"}`, secretSess)
		})
		p1 := vivify.NewPlugin(vivify.Config{BaseURL: upstream1.BaseURL(), Transport: tr})
		_, err1 := p1.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-gpt-image-2",
			Prompt:  "blocked content",
			Account: map[string]any{"session_token": secretSess},
		})
		var pe1 *media.ProviderError
		if !errors.As(err1, &pe1) || pe1.FeedbackKind != policy.FeedbackExplicitReject || pe1.Stage != media.StageSubmit {
			t.Fatalf("expected submit FeedbackExplicitReject, got %+v", pe1)
		}
		testkit.AssertNoSecrets(t, "submit reject err", err1.Error(), secretSess)

		// 2. 异步轮询阶段任务 failed 且原因为 nsfw moderation
		upstream2 := testkit.NewMockUpstream(t)
		upstream2.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_rej_9","status":"pending"}}`))
		})
		upstream2.Handle("POST", "/api/ai/query", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"id":"task_rej_9","status":"failed","failReason":"safety moderation blocked nsfw content (%s)"}}`, secretSess)
		})
		p2 := vivify.NewPlugin(vivify.Config{
			BaseURL:      upstream2.BaseURL(),
			Transport:    tr,
			PollInterval: 5 * time.Millisecond,
		})
		_, err2 := p2.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-gpt-image-2",
			Prompt:  "blocked content",
			Account: map[string]any{"session_token": secretSess},
		})
		var pe2 *media.ProviderError
		if !errors.As(err2, &pe2) || pe2.FeedbackKind != policy.FeedbackExplicitReject || pe2.Stage != media.StagePoll || pe2.UpstreamID != "task_rej_9" {
			t.Fatalf("expected poll FeedbackExplicitReject with UpstreamID=task_rej_9, got %+v", pe2)
		}
		testkit.AssertNoSecrets(t, "poll reject err", err2.Error(), secretSess)
	})

	t.Run("submit_disconnect_and_timeout_uncertain_acceptance_no_retry", func(t *testing.T) {
		t.Parallel()

		// 场景 A：提交请求到达上游后 TCP 连接突然中断（Hijack + Close）
		upstreamDrop := testkit.NewMockUpstream(t)
		proxy := testkit.NewMockProxy(t, "pxu", "pxp_secret")
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstreamDrop.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("ResponseWriter does not support Hijacker")
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil && conn != nil {
				_ = conn.Close()
			}
		})

		// A1: 直连模式下提交后断连
		pluginDirect := vivify.NewPlugin(vivify.Config{BaseURL: upstreamDrop.BaseURL(), Transport: tr})
		_, dropErr := pluginDirect.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-gpt-image-2",
			Prompt:  "castle",
			Account: map[string]any{"session_token": secretSess},
		})
		var dropPE *media.ProviderError
		if !errors.As(dropErr, &dropPE) || !dropPE.UncertainAcceptance || dropPE.Stage != media.StageSubmit {
			t.Fatalf("expected UncertainAcceptance=true on submit disconnect, got %+v (err=%v)", dropPE, dropErr)
		}
		if !errors.Is(dropErr, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected errors.Is(err, media.ErrUncertainUpstreamAcceptance), got %v", dropErr)
		}
		if upstreamDrop.Count() != 1 {
			t.Fatalf("must NEVER auto-resubmit on uncertain acceptance! upstream hits = %d", upstreamDrop.Count())
		}
		testkit.AssertNoSecrets(t, "submit drop err", dropErr.Error(), secretSess)

		// A2: 经可用代理转发到上游后上游断连
		upstreamDrop.Reset()
		_, proxyDropErr := pluginDirect.Generate(context.Background(), channels.ImageRequest{
			Model:        "vivify-gpt-image-2",
			Prompt:       "castle via proxy",
			Proxy:        proxy.ProxyURL(),
			RequireProxy: true,
			Account:      map[string]any{"session_token": secretSess},
		})
		var proxyDropPE *media.ProviderError
		if !errors.As(proxyDropErr, &proxyDropPE) || !proxyDropPE.UncertainAcceptance {
			t.Fatalf("expected UncertainAcceptance=true when upstream dropped behind working proxy, got %+v", proxyDropPE)
		}
		if upstreamDrop.Count() != 1 {
			t.Fatalf("must NEVER auto-resubmit via proxy! upstream hits = %d", upstreamDrop.Count())
		}
		testkit.AssertNoSecrets(t, "proxy submit drop err", proxyDropErr.Error(), secretSess, "pxu", "pxp_secret")

		// 场景 B：提交请求发出后响应超时
		upstreamSlow := testkit.NewMockUpstream(t)
		unblock := make(chan struct{})
		defer close(unblock)
		upstreamSlow.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-unblock:
			case <-r.Context().Done():
			}
		})

		pluginTimeout := vivify.NewPlugin(vivify.Config{
			BaseURL:        upstreamSlow.BaseURL(),
			Transport:      tr,
			RequestTimeout: 60 * time.Millisecond,
		})
		_, timeoutErr := pluginTimeout.Generate(context.Background(), channels.ImageRequest{
			Model:   "vivify-gpt-image-2",
			Prompt:  "slow upstream",
			Account: map[string]any{"session_token": secretSess},
		})
		var timeoutPE *media.ProviderError
		if !errors.As(timeoutErr, &timeoutPE) || !timeoutPE.UncertainAcceptance || timeoutPE.Stage != media.StageSubmit {
			t.Fatalf("expected UncertainAcceptance=true on submit timeout, got %+v (err=%v)", timeoutPE, timeoutErr)
		}
		if !errors.Is(timeoutErr, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected ErrUncertainUpstreamAcceptance on timeout, got %v", timeoutErr)
		}
		if upstreamSlow.Count() != 1 {
			t.Fatalf("must NEVER auto-resubmit on submit timeout! upstream hits = %d", upstreamSlow.Count())
		}
		testkit.AssertNoSecrets(t, "submit timeout err", timeoutErr.Error(), secretSess)
	})
}

// TestCredentialNormalizationAndRefresherSemantics 验证已有账号凭据归一化（拒绝 Firefly 混用）与会话续期。
func TestCredentialNormalizationAndRefresherSemantics(t *testing.T) {
	t.Parallel()

	plugin := vivify.New(nil)
	refresher := plugin.Refresher()

	cred, err := refresher.Normalize(map[string]any{
		"source_type":   "vivify",
		"session_token": "tok_norm_123",
	})
	if err != nil {
		t.Fatalf("Normalize valid vivify credential: %v", err)
	}
	if cred.AccessToken != "tok_norm_123" || !strings.Contains(cred.Cookie, vivify.SessionCookieName+"=tok_norm_123") {
		t.Fatalf("unexpected normalized credential: %+v", cred)
	}
	if strings.Contains(strings.ToLower(fmt.Sprintf("%+v", cred)), "firefly") {
		t.Fatalf("normalized credential must never mention firefly: %+v", cred)
	}

	if _, err := refresher.Normalize(map[string]any{
		"source_type":   "firefly",
		"session_token": "tok_firefly_999",
	}); err == nil {
		t.Fatal("Normalize must reject firefly source_type")
	}

	// 验证会话失效（200 null）标记 IsTerminal() == true，而 503 故障标记 IsTerminal() == false
	upstream := testkit.NewMockUpstream(t)
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })

	var mode atomic.Int32
	upstream.Handle("GET", "/api/auth/get-session", func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`upstream maintenance`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`null`))
	})

	p := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
	_, err503 := p.Refresher().Refresh(context.Background(), map[string]any{"session_token": "sess_1"})
	if err503 == nil {
		t.Fatal("expected error on 503")
	}
	if term, ok := err503.(interface{ IsTerminal() bool }); ok && term.IsTerminal() {
		t.Fatal("503 temporary error must NOT mark credential permanently terminal")
	}

	mode.Store(1)
	_, errNull := p.Refresher().Refresh(context.Background(), map[string]any{"session_token": "sess_1"})
	if errNull == nil {
		t.Fatal("expected error on null session")
	}
	term, ok := errNull.(interface{ IsTerminal() bool })
	if !ok || !term.IsTerminal() {
		t.Fatalf("null get-session response should mark credential terminal, got %T (%v)", errNull, errNull)
	}
}
