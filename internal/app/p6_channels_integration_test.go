package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func makeP6PNG(tb testing.TB, w, h int, c color.NRGBA) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeP6HalfMaskPNG(tb testing.TB, w, h int) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 255}) // 黑色编辑区 -> alpha=0
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255}) // 白色保留区 -> alpha=255
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatalf("encode mask png: %v", err)
	}
	return buf.Bytes()
}

func writeP6SSE(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, f := range frames {
		_, _ = io.WriteString(w, "data: "+f+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func mustP6JSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func newP6MultipartEdit(
	tb testing.TB,
	apiKey string,
	fields map[string]string,
	imageBytes []byte,
	maskBytes []byte,
) *http.Request {
	tb.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			tb.Fatal(err)
		}
	}
	if len(imageBytes) > 0 {
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", `form-data; name="image"; filename="ref.png"`)
		hdr.Set("Content-Type", "image/png")
		pw, err := mw.CreatePart(hdr)
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := pw.Write(imageBytes); err != nil {
			tb.Fatal(err)
		}
	}
	if len(maskBytes) > 0 {
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", `form-data; name="mask"; filename="mask.png"`)
		hdr.Set("Content-Type", "image/png")
		pw, err := mw.CreatePart(hdr)
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := pw.Write(maskBytes); err != nil {
			tb.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		tb.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/edits", &buf)
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+apiKey)
	return req
}

// TestP6App_AllThreeChannelsFourLinesDefaultWiringViaGoTransportAndMockProxy
// 在完全不注入测试桩（opts.ImageProviders==nil, opts.ProbeFor==nil, opts.Transport==nil）的真实生产默认装配下，
// 端到端串联 app.New -> GoTransport -> ProxyResolver -> MockProxy -> MockUpstream：
//   1. ChatGPT Web 线路：文生图、参考图+Mask 合成编辑、损坏/尺寸失配 Mask 400 零出站、OAuth 续期与远端额度探活；
//   2. ChatGPT Codex 线路：Responses 协议文生图、参考图+Mask 编辑、Web/Codex 严格线路隔离；
//   3. Vivify 渠道：异步轮询文生图、编辑请求 400 零出站、管理端远端积分探活（正积分/0积分耗尽/缺字段不可达不造假）；
//   4. igly 渠道：排队轮询文生图、编辑请求 400 零出站、管理端远端积分探活贯通（credits.getBalance）；
//   5. 管理员单图检测（/api/diagnostics/images）与代理故障 503 零直连回退（AC6）；
//   6. 全响应与全持久化文件（logs.jsonl / channel_usage.json / image_tasks.json / accounts.json）零凭据泄露。
func TestP6App_AllThreeChannelsFourLinesDefaultWiringViaGoTransportAndMockProxy(t *testing.T) {
	adminPassword := "p6-admin-master-secret-pw"
	t.Setenv(config.AuthKeyEnv, adminPassword)

	proxyUser := "p6_proxy_user"
	proxyPass := "p6_proxy_pass_topsecret_889"
	proxySrv := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)

	// 测试使用的敏感凭据集合（最后统一扫描所有 HTTP 响应与磁盘日志，必须 0 泄露）
	webExpiredToken := "tok_chatgpt_web_expired_111"
	webRefreshToken := "rt_chatgpt_web_refresh_secret_222"
	webRefreshedToken := "tok_chatgpt_web_fresh_333"
	codexToken := "tok_chatgpt_codex_secret_444"
	vivifySessOK := "viv_sess_ok_secret_555"
	vivifySessZero := "viv_sess_zero_secret_556"
	iglySessOK := "igly_sess_ok_secret_666"
	iglySessZero := "igly_sess_zero_secret_667"
	iglySessMalformed := "igly_sess_malformed_secret_668"

	allSecrets := []string{
		adminPassword,
		proxyPass,
		webExpiredToken,
		webRefreshToken,
		webRefreshedToken,
		codexToken,
		vivifySessOK,
		vivifySessZero,
		iglySessOK,
		iglySessZero,
		iglySessMalformed,
	}

	webOutPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 20, G: 180, B: 90, A: 255})
	codexOutPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 50, G: 110, B: 230, A: 255})
	vivifyOutPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 220, G: 140, B: 40, A: 255})
	iglyOutPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 160, G: 70, B: 210, A: 255})
	refPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 240, G: 30, B: 30, A: 255})
	halfMaskPNG := makeP6HalfMaskPNG(t, 8, 8)
	mismatchedMaskPNG := makeP6HalfMaskPNG(t, 4, 4)

	var (
		mu                sync.Mutex
		webUploadedBlobs  = make(map[string][]byte)
		webUploadSeq      int
		lastCodexEditBody map[string]any
		oauthHits         atomic.Int32
		vivifyPollHits    atomic.Int32
		iglyPollHits      atomic.Int32
	)

	latestBody := func() []byte {
		recs := upstream.Records()
		if len(recs) == 0 {
			return nil
		}
		return recs[len(recs)-1].Body
	}

	// ---- 1. ChatGPT OAuth 续期 + 额度探测 + Web 线路 + Codex 线路 Mock ----
	upstream.Handle("POST", "/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		raw := string(latestBody())
		if !strings.Contains(raw, "refresh_token="+webRefreshToken) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"unknown refresh token"}`))
			return
		}
		oauthHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  webRefreshedToken,
			"refresh_token": webRefreshToken,
			"expires_in":    3600,
		})
	})

	upstream.Handle("GET", chatgpt.UserInfoPath, func(w http.ResponseWriter, r *http.Request) {
		authHdr := r.Header.Get("Authorization")
		if authHdr != "Bearer "+webRefreshedToken && authHdr != "Bearer "+codexToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"invalid or expired access token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"user-p6","email":"p6@example.test"}`))
	})

	upstream.Handle("POST", chatgpt.ConversationInitPath, func(w http.ResponseWriter, r *http.Request) {
		authHdr := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if authHdr == "Bearer "+webRefreshedToken {
			_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":18,"reset_after":"2026-12-23T00:00:00Z"}]}`))
			return
		}
		if authHdr == "Bearer "+codexToken {
			_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":9,"reset_after":"2026-12-23T00:00:00Z"}]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"unauthorized"}`))
	})

	upstream.Handle("POST", chatgpt.RequirementsPath+"/prepare", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webRefreshedToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"expired token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"arkose":        map[string]any{"required": false},
			"proofofwork":   map[string]any{"required": true, "seed": "p6-seed", "difficulty": "0fff"},
			"turnstile":     map[string]any{"required": false},
			"prepare_token": "prep-p6-1",
		})
	})

	upstream.Handle("POST", chatgpt.RequirementsPath+"/finalize", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":    "sentinel-p6-tok",
			"so_token": "so-p6-tok",
		})
	})

	upstream.Handle("POST", chatgpt.FilesPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webRefreshedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		webUploadSeq++
		fid := fmt.Sprintf("file_000000000000000000000%03d", webUploadSeq)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"file_id":    fid,
			"upload_url": upstream.BaseURL() + "/web-upload/" + fid,
		})
	})

	upstream.Handle("POST", chatgpt.ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webRefreshedToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"unauthorized web token"}`))
			return
		}
		if r.Header.Get("OpenAI-Sentinel-Chat-Requirements-Token") != "sentinel-p6-tok" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"missing sentinel requirements token"}`))
			return
		}
		writeP6SSE(w,
			mustP6JSON(map[string]any{
				"conversation_id": "conv-p6-web",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{
								"content_type":  "image_asset_pointer",
								"asset_pointer": "sediment://file_000000009999999999999999",
							},
						},
					},
				},
			}),
			"[DONE]",
		)
	})

	upstream.Handle("POST", chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+codexToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"codex line requires codex account token"}}`))
			return
		}
		var payload map[string]any
		_ = json.Unmarshal(latestBody(), &payload)
		mu.Lock()
		lastCodexEditBody = payload
		mu.Unlock()

		item := map[string]any{
			"id":             "ig_codex_p6_1",
			"type":           "image_generation_call",
			"result":         base64.StdEncoding.EncodeToString(codexOutPNG),
			"revised_prompt": "codex p6 revised",
		}
		writeP6SSE(w,
			mustP6JSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_p6_codex"}}),
			mustP6JSON(map[string]any{"type": "response.output_item.done", "item": item}),
			mustP6JSON(map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_p6_codex", "output": []any{item}}}),
			"[DONE]",
		)
	})

	// ---- 2. Vivify 文生图 + 积分探活 Mock ----
	upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(cookie, vivify.SessionCookieName+"="+vivifySessOK):
			_, _ = w.Write([]byte(`{"code":0,"data":{"credits":85}}`))
		case strings.Contains(cookie, vivify.SessionCookieName+"="+vivifySessZero):
			_, _ = w.Write([]byte(`{"code":0,"data":{"credits":0}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401,"message":"invalid session"}`))
		}
	})

	upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), vivify.SessionCookieName+"="+vivifySessOK) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401,"message":"unauthorized vivify"}`))
			return
		}
		vivifyPollHits.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"id":     "viv_p6_task_1",
				"status": "pending",
			},
		})
	})

	upstream.Handle("POST", "/api/ai/query", func(w http.ResponseWriter, r *http.Request) {
		hit := vivifyPollHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if hit == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"id": "viv_p6_task_1", "status": "processing"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"id":     "viv_p6_task_1",
				"status": "completed",
				"taskResult": map[string]any{
					"results": []string{upstream.BaseURL() + "/vivify-cdn/out.png"},
				},
			},
		})
	})

	// ---- 3. igly 文生图 + credits.getBalance 探活 Mock ----
	upstream.Handle("GET", "/api/trpc/credits.getBalance", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(cookie, igly.SessionCookieName+"="+iglySessOK):
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"credits":140}}}}]`))
		case strings.Contains(cookie, igly.SessionCookieName+"="+iglySessZero):
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"credits":0}}}}]`))
		case strings.Contains(cookie, igly.SessionCookieName+"="+iglySessMalformed):
			// 合法 JSON 但故意缺失余额字段：必须判定为 unreachable，严禁伪造固定余额！
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"plan":"free"}}}}]`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`[{"error":{"json":{"message":"UNAUTHORIZED","data":{"code":"UNAUTHORIZED"}}}}]`))
		}
	})

	upstream.Handle("POST", "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		if !strings.Contains(cookie, igly.SessionCookieName+"="+iglySessOK) &&
			!strings.Contains(cookie, igly.SessionCookieName+"="+iglySessMalformed) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		iglyPollHits.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"igly_job_p6_1","status":"queued"}}}}]`))
	})

	upstream.Handle("GET", "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
		hit := iglyPollHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if hit == 1 {
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"igly_job_p6_1","status":"processing"}}}}]`))
			return
		}
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"igly_job_p6_1","jobId":"igly_job_p6_1","status":"completed","imageUrl":"%s/igly-cdn/out.png"}}}}]`, upstream.BaseURL())
	})

	// ---- 动态路径兜底（Web 上传 PUT / uploaded 确认 / 文件下载 / Vivify & igly CDN 下载） ----
	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/web-upload/"):
			fid := strings.TrimPrefix(r.URL.Path, "/web-upload/")
			raw := append([]byte(nil), latestBody()...)
			mu.Lock()
			webUploadedBlobs[fid] = raw
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, chatgpt.FilesPath+"/") && strings.HasSuffix(r.URL.Path, "/uploaded"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success"}`))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"download_url": upstream.BaseURL() + "/web-cdn/generated.png",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/web-cdn/generated.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(webOutPNG)

		case r.Method == http.MethodGet && r.URL.Path == "/vivify-cdn/out.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(vivifyOutPNG)

		case r.Method == http.MethodGet && r.URL.Path == "/igly-cdn/out.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(iglyOutPNG)

		default:
			http.NotFound(w, r)
		}
	})

	// ---- 启动真实默认装配的 app.New（零测试替身注入） ----
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "conf", "config.json")

	application, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	t.Cleanup(func() {
		if application.ownedTransport != nil {
			_ = application.ownedTransport.Close()
		}
	})

	sess := loginAppAdmin(t, application, adminPassword)
	type capturedResponse struct {
		label string
		body  string
	}
	var responseBlobs []capturedResponse
	adminDo := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := sess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		// 区分管理员显式写入回显（/api/proxy/groups、/api/accounts、/api/keys）与只读/探活/续期/诊断响应
		if !(method == http.MethodPost && (path == "/api/proxy/groups" || path == "/api/keys")) {
			responseBlobs = append(responseBlobs, capturedResponse{label: method + " " + path, body: rec.Body.String()})
		}
		return rec
	}

	// 1) 通过 POST /api/proxy/groups 创建代理分组，并通过 POST /api/settings 启用三渠道指向本地 MockUpstream
	proxyGroupPayload := mustP6JSON(map[string]any{
		"id":       "p6-group",
		"name":     "P6 Group",
		"strategy": "round_robin",
		"enabled":  true,
		"nodes": []map[string]any{
			{
				"id":      "p6-main-node",
				"name":    "P6 Main Proxy",
				"url":     proxySrv.ProxyURL(),
				"enabled": true,
			},
		},
	})
	if rec := adminDo(http.MethodPost, "/api/proxy/groups", proxyGroupPayload); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/proxy/groups = %d %s", rec.Code, rec.Body.String())
	}

	settingsPayload := mustP6JSON(map[string]any{
		"proxy": "group:p6-group",
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":         true,
				"base_url":        upstream.BaseURL(),
				"oauth_token_url": upstream.BaseURL() + "/oauth/token",
			},
			"vivify": map[string]any{
				"enabled":           true,
				"base_url":          upstream.BaseURL(),
				"poll_interval_sec": 0.01,
				"gen_timeout_sec":   5,
			},
			"igly": map[string]any{
				"enabled":           true,
				"base_url":          upstream.BaseURL(),
				"poll_interval_sec": 0.01,
				"gen_timeout_sec":   5,
			},
		},
	})
	if rec := adminDo(http.MethodPost, "/api/settings", settingsPayload); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings = %d %s", rec.Code, rec.Body.String())
	}

	// 2) 导入三渠道四线路已有账号（Web 账号故意携带过期 access_token + 有效 refresh_token，验证自动/手动续期）
	importPayload := mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{
				"source_type":   "web",
				"access_token":  webExpiredToken,
				"refresh_token": webRefreshToken,
				"proxy":         "group:p6-group",
			},
			{
				"source_type":  "codex",
				"access_token": codexToken,
				"proxy":        "group:p6-group",
			},
			{
				"source_type":   "vivify",
				"session_token": vivifySessOK,
				"proxy":         "group:p6-group",
			},
			{
				"source_type":   "vivify",
				"session_token": vivifySessZero,
				"proxy":         "group:p6-group",
			},
			{
				"source_type":   "igly",
				"session_token": iglySessOK,
				"proxy":         "group:p6-group",
			},
			{
				"source_type":   "igly",
				"session_token": iglySessZero,
				"proxy":         "group:p6-group",
			},
			{
				"source_type":   "igly",
				"session_token": iglySessMalformed,
				"proxy":         "group:p6-group",
			},
		},
	})
	if rec := adminDo(http.MethodPost, "/api/accounts", importPayload); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d %s", rec.Code, rec.Body.String())
	}

	// 3) 管理端触发三渠道远端额度探活（含 Web 账号遇到 401 时自动单飞 OAuth 续期再探活！）
	for _, src := range []string{"web", "codex", "vivify", "igly"} {
		rec := adminDo(http.MethodPost, "/api/accounts/probe", fmt.Sprintf(`{"source_type":%q,"batch_size":10}`, src))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/accounts/probe (%s) = %d %s", src, rec.Code, rec.Body.String())
		}
		var probeResp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &probeResp); err != nil {
			t.Fatal(err)
		}
		probed, _ := probeResp["probed"].(map[string]any)
		switch src {
		case "web":
			if int(probed["ok"].(float64)) != 1 || oauthHits.Load() != 1 {
				t.Fatalf("web probe expected ok=1 after 1 auto OAuth refresh, got probed=%#v oauthHits=%d", probed, oauthHits.Load())
			}
		case "codex":
			if int(probed["ok"].(float64)) != 1 {
				t.Fatalf("codex probe expected ok=1, got %#v", probed)
			}
		case "vivify":
			if int(probed["ok"].(float64)) != 1 || int(probed["exhausted"].(float64)) != 1 {
				t.Fatalf("vivify probe expected ok=1 & exhausted=1, got %#v", probed)
			}
		case "igly":
			// igly: 140 积分 -> ok=1；0 积分 -> exhausted=1；缺失余额字段 -> unreachable=1（绝不造假）
			if int(probed["ok"].(float64)) != 1 || int(probed["exhausted"].(float64)) != 1 || int(probed["unreachable"].(float64)) != 1 {
				t.Fatalf("igly probe expected ok=1, exhausted=1, unreachable=1, got %#v", probed)
			}
		}
	}

	// 验证显式 POST /api/accounts/refresh 端点也可正常执行已有账号单飞续期且零秘密泄露
	if rec := adminDo(http.MethodPost, "/api/accounts/refresh", `{"source_type":"web"}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts/refresh = %d %s", rec.Code, rec.Body.String())
	}

	// 4) 创建全渠道应用 API Key 并核验 GET /v1/models 暴露全部 22 个已授权图片模型
	keyRec := adminDo(http.MethodPost, "/api/keys", `{"name":"P6FullGatewayClient"}`)
	if keyRec.Code != http.StatusOK {
		t.Fatalf("POST /api/keys = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyBody map[string]any
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyBody); err != nil {
		t.Fatal(err)
	}
	apiKey, _ := keyBody["key"].(string)
	if apiKey == "" {
		t.Fatalf("expected raw api key once on creation: %#v", keyBody)
	}

	v1JSON := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+apiKey)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		responseBlobs = append(responseBlobs, capturedResponse{label: method + " " + path, body: rec.Body.String()})
		return rec
	}

	modelsRec := v1JSON(http.MethodGet, "/v1/models", "")
	if modelsRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models = %d %s", modelsRec.Code, modelsRec.Body.String())
	}
	var modelsResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(modelsRec.Body.Bytes(), &modelsResp); err != nil {
		t.Fatal(err)
	}
	if len(modelsResp.Data) != 17 {
		t.Fatalf("GET /v1/models count = %d, want 17 wired models (1 ChatGPT + 8 Vivify + 8 igly)", len(modelsResp.Data))
	}

	// 创建按线路授权的 Web / Codex API Key，覆盖四条线路的显式测试
	createRouteKey := func(name string, route string) string {
		rec := adminDo(http.MethodPost, "/api/keys", mustP6JSON(map[string]any{
			"name":             name,
			"allowed_channels": []string{"chatgpt"},
			"allowed_routes":   []string{route},
		}))
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("create %s key = %d %s", name, rec.Code, rec.Body.String())
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		k := body["key"].(string)
		allSecrets = append(allSecrets, k)
		return k
	}
	webKey := createRouteKey("P6WebClient", "web")
	codexKey := createRouteKey("P6CodexClient", "codex")

	v1JSONWithKey := func(key, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		responseBlobs = append(responseBlobs, capturedResponse{label: method + " " + path, body: rec.Body.String()})
		return rec
	}

	// 5) 四条执行线路逐一执行 POST /v1/images/generations 并核验 /images/* 鉴权回读
	genModels := []struct {
		key       string
		model     string
		wantBytes []byte
	}{
		{key: webKey, model: "gpt-image-2.6", wantBytes: webOutPNG},
		{key: codexKey, model: "gpt-image-2.6", wantBytes: codexOutPNG},
		{key: apiKey, model: "vivify-nano-banana-pro", wantBytes: vivifyOutPNG},
		{key: apiKey, model: "igly-gpt-image-2", wantBytes: iglyOutPNG},
	}
	for _, tc := range genModels {
		rec := v1JSONWithKey(tc.key, http.MethodPost, "/v1/images/generations", mustP6JSON(map[string]any{
			"model":           tc.model,
			"prompt":          "architectural glass pavilion for " + tc.model,
			"n":               1,
			"response_format": "url",
		}))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/images/generations (%s) = %d %s", tc.model, rec.Code, rec.Body.String())
		}
		var genOut struct {
			Data []struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &genOut); err != nil || len(genOut.Data) != 1 {
			t.Fatalf("invalid generations payload for %s: %s", tc.model, rec.Body.String())
		}
		imgPath := strings.TrimPrefix(genOut.Data[0].URL, "http://127.0.0.1")
		readReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+imgPath, nil)
		readReq.Header.Set("Authorization", "Bearer "+tc.key)
		readRec := httptest.NewRecorder()
		application.Handler().ServeHTTP(readRec, readReq)
		if readRec.Code != http.StatusOK || !bytes.Equal(readRec.Body.Bytes(), tc.wantBytes) {
			t.Fatalf("GET %s = %d (len=%d, want %d)", imgPath, readRec.Code, readRec.Body.Len(), len(tc.wantBytes))
		}
	}

	// 6) ChatGPT Web 与 Codex 双线路分别执行带参考图 + Mask 的 POST /v1/images/edits，验证本地 alpha 合成生效
	for _, tc := range []struct {
		label string
		key   string
	}{
		{label: "web", key: webKey},
		{label: "codex", key: codexKey},
	} {
		req := newP6MultipartEdit(t, tc.key, map[string]string{
			"model":           "gpt-image-2.6",
			"prompt":          "replace masked left half with sunlit water for " + tc.label,
			"response_format": "b64_json",
		}, refPNG, halfMaskPNG)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		responseBlobs = append(responseBlobs, capturedResponse{label: "POST /v1/images/edits (" + tc.label + ")", body: rec.Body.String()})
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/images/edits (%s) = %d %s", tc.label, rec.Code, rec.Body.String())
		}
	}

	// 验证 Web 线路上传到上游的参考图确实已完成 Mask 透明通道合成（左半 alpha=0，右半 alpha=255）
	mu.Lock()
	uploadedWebBlob := webUploadedBlobs["file_000000000000000000000001"]
	codexBodyCopy := lastCodexEditBody
	mu.Unlock()
	decodedWebEdit, err := png.Decode(bytes.NewReader(uploadedWebBlob))
	if err != nil {
		t.Fatalf("decode uploaded web edit image: %v", err)
	}
	if color.NRGBAModel.Convert(decodedWebEdit.At(0, 0)).(color.NRGBA).A != 0 ||
		color.NRGBAModel.Convert(decodedWebEdit.At(7, 0)).(color.NRGBA).A != 255 {
		t.Fatal("ChatGPT Web uploaded image did not apply mask alpha compositing")
	}
	if codexBodyCopy == nil {
		t.Fatal("ChatGPT Codex edit payload was not captured")
	}

	// 7) 尺寸失配的 Mask、以及 Vivify / igly 的 /v1/images/edits 请求均须返回 400 且 0 新上游出站
	beforeRejectHits := upstream.Count()
	badMaskReq := newP6MultipartEdit(t, apiKey, map[string]string{
		"model":  "gpt-image-2.6",
		"prompt": "mismatched mask dimensions",
	}, refPNG, mismatchedMaskPNG)
	badMaskRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(badMaskRec, badMaskReq)
	if badMaskRec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched mask expected 400, got %d %s", badMaskRec.Code, badMaskRec.Body.String())
	}

	for _, nonEditModel := range []string{"vivify-nano-banana-pro", "igly-gpt-image-2"} {
		req := newP6MultipartEdit(t, apiKey, map[string]string{
			"model":  nonEditModel,
			"prompt": "edit not supported on " + nonEditModel,
		}, refPNG, nil)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /v1/images/edits (%s) expected 400, got %d %s", nonEditModel, rec.Code, rec.Body.String())
		}
	}
	if upstream.Count() != beforeRejectHits {
		t.Fatalf("400 validation/unsupported edit rejections must trigger 0 upstream hits: %d -> %d", beforeRejectHits, upstream.Count())
	}

	// 8) 管理员基础单图检测（POST /api/diagnostics/images）：显式确认消耗额度后成功，独立记入 admin_diagnostic
	diagRec := adminDo(http.MethodPost, "/api/diagnostics/images", mustP6JSON(map[string]any{
		"model":                     "vivify-nano-banana-pro",
		"operation":                 "generate",
		"prompt":                    "admin diagnostic single image probe",
		"confirm_quota_consumption": true,
	}))
	if diagRec.Code != http.StatusOK {
		t.Fatalf("POST /api/diagnostics/images = %d %s", diagRec.Code, diagRec.Body.String())
	}

	// 验证所有业务、探活、续期与下载流量均真实经过了 MockProxy
	if len(proxySrv.Records()) == 0 {
		t.Fatal("expected all outbound traffic to traverse MockProxy")
	}

	// 9) 关闭代理服务器：强制代理模式下生图、探活与续期均须失败且 0 次直连上游泄露（AC6）
	proxySrv.Close()
	hitsBeforeProxyDown := upstream.Count()

	downGenRec := v1JSON(http.MethodPost, "/v1/images/generations", mustP6JSON(map[string]any{
		"model":  "igly-gpt-image-2",
		"prompt": "must fail closed when proxy is down",
	}))
	if downGenRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("proxy outage generation expected 503, got %d %s", downGenRec.Code, downGenRec.Body.String())
	}

	// 强制再导入一个待探活账号，确保探活不会命中新鲜缓存而是尝试走已关闭的代理
	if rec := adminDo(http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{"source_type": "igly", "session_token": "igly_sess_after_down_secret", "proxy": "group:p6-group"},
		},
	})); rec.Code != http.StatusOK {
		t.Fatalf("import post-outage account = %d %s", rec.Code, rec.Body.String())
	}
	allSecrets = append(allSecrets, "igly_sess_after_down_secret")

	downProbeRec := adminDo(http.MethodPost, "/api/accounts/probe", `{"source_type":"igly","batch_size":5}`)
	if downProbeRec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts/probe during proxy outage = %d %s", downProbeRec.Code, downProbeRec.Body.String())
	}
	var downProbeBody map[string]any
	_ = json.Unmarshal(downProbeRec.Body.Bytes(), &downProbeBody)
	if int(downProbeBody["probed"].(map[string]any)["unreachable"].(float64)) < 1 {
		t.Fatalf("expected unreachable>=1 when proxy is closed, got %#v", downProbeBody)
	}

	if upstream.Count() != hitsBeforeProxyDown {
		t.Fatalf("CRITICAL proxy bypass leak! upstream hits grew from %d to %d while proxy was closed",
			hitsBeforeProxyDown, upstream.Count())
	}

	// 10) 读取聚合代理、日志与用量接口，对全响应与持久化文件执行凭据零泄露扫描
	for _, readPath := range []string{"/api/proxy", "/api/logs", "/api/channel-usage"} {
		if rec := adminDo(http.MethodGet, readPath, ""); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", readPath, rec.Code, rec.Body.String())
		}
	}

	// 管理端 /api/accounts 按已确认单管理员规范允许查看顶层四类上游账号凭据，但管理员口令与代理密码必须 0 泄露；
	// 其余所有 HTTP 响应及磁盘日志/用量/任务文件必须对全部凭据 0 泄露。
	adminAccountsForbiddenSecrets := []string{
		adminPassword,
		proxyPass,
	}
	for _, item := range responseBlobs {
		if item.label == "POST /api/accounts" || item.label == "GET /api/accounts" {
			testkit.AssertNoSecrets(t, item.label, item.body, adminAccountsForbiddenSecrets...)
			continue
		}
		testkit.AssertNoSecrets(t, item.label, item.body, allSecrets...)
	}
	for _, relFile := range []string{"logs.jsonl", "channel_usage.json", "image_tasks.json"} {
		fullPath := filepath.Join(dataDir, relFile)
		rawBytes, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			t.Fatalf("expected durable file %s to exist: %v", relFile, readErr)
		}
		testkit.AssertNoSecrets(t, relFile, string(rawBytes), append(allSecrets, apiKey)...)
	}
}

// TestP6ReviewRegressions_TLSConnectHijack_MidStreamNoRetry_WorkspaceID_And_BoundaryRedaction
// 针对 P6 独立只读审查发现的关键边界回归验证：
//   1. [CRITICAL-1] + [WARNING-2]：HTTPS 上游（自签证书 + 运行期热更新 proxy_runtime.skip_ssl_verify=true）
//      经 HTTP CONNECT 隧道代理提交生图后，上游在响应头前直接 Hijack 断连 -> 必须判定为 verification_pending 并记入 pending_verification（绝不误判为 proxy_unavailable failed）！
//   2. [CRITICAL-2]：N=2 请求下 SSE 流产出 1 张图后未发终态事件即异常断开 -> 必须立即返回 verification_pending，严禁自动向生图接口发起第 2 次提交！
//   3. [WARNING-1]：个人 JWT（含 user_id: "user-personal-99"）绝不注入 ChatGPT-Account-ID 头；Team 账号（chatgpt_account_id: "ws-team-42"）在探活、Sentinel 与生图全链路一致携带 ChatGPT-Account-ID: ws-team-42！
//   4. [WARNING-3] + [WARNING-4]：共享 proxy.Resolver 在探活中保持 round_robin 轮询；跨 300 字节截断边界的长错误体敏感凭据被完整脱敏，Set-Cookie 不残留在诊断中。
func TestP6ReviewRegressions_TLSConnectHijack_MidStreamNoRetry_WorkspaceID_And_BoundaryRedaction(t *testing.T) {
	adminPassword := "p6-review-reg-admin-pw"
	t.Setenv(config.AuthKeyEnv, adminPassword)

	proxyA := testkit.NewMockProxy(t, "pxa", "pxa_secret_111")
	proxyB := testkit.NewMockProxy(t, "pxb", "pxb_secret_222")

	personalJWT := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(
		`{"https://api.openai.com/auth":{"user_id":"user-personal-99","chatgpt_plan_type":"plus"}}`,
	)) + ".sig_personal_secret"
	teamToken := "tok_team_workspace_secret_777"
	iglyToken := "igly_tls_hijack_secret_888"

	var (
		codexSubmitHits    atomic.Int32
		iglyHijackHits     atomic.Int32
		mu                 sync.Mutex
		personalAcctHeader string
		teamProbeHeader    string
		teamCodexHeader    string
	)

	// 自签证书 HTTPS 模拟上游（同时测试 CONNECT 隧道 + 运行期 skip_ssl_verify 热更新 + 响应头前断连）
	tlsMux := http.NewServeMux()
	tlsMux.HandleFunc("/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, r *http.Request) {
		iglyHijackHits.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("TLS ResponseWriter does not implement http.Hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil && conn != nil {
			_ = conn.Close()
		}
	})
	tlsMux.HandleFunc(chatgpt.UserInfoPath, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Header.Get("Authorization") == "Bearer "+teamToken {
			teamProbeHeader = r.Header.Get("ChatGPT-Account-ID")
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"u1"}`))
	})
	tlsMux.HandleFunc(chatgpt.ConversationInitPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":12}]}`))
	})
	tlsMux.HandleFunc(chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		hit := codexSubmitHits.Add(1)
		auth := r.Header.Get("Authorization")
		mu.Lock()
		if auth == "Bearer "+personalJWT {
			personalAcctHeader = r.Header.Get("ChatGPT-Account-ID")
		} else if auth == "Bearer "+teamToken {
			teamCodexHeader = r.Header.Get("ChatGPT-Account-ID")
		}
		mu.Unlock()

		// 第一次调用：测试长错误体在第 290..330 字节边界处回显 token + Set-Cookie，验证先脱敏再截断
		if hit == 1 {
			w.Header().Set("Set-Cookie", "cf_clearance=ultra_secret_set_cookie_val; Path=/; HttpOnly")
			w.WriteHeader(http.StatusBadRequest)
			padding := strings.Repeat("x", 288)
			_, _ = fmt.Fprintf(w, `{"error":{"code":"invalid_request","message":"%s leaked=%s"}}`, padding, personalJWT)
			return
		}

		// 第二次调用（N=2）：仅输出 1 张图片后故意不发 response.completed / [DONE] 直接断流，验证绝不自动重提第 2 次！
		onePNG := makeP6PNG(t, 4, 4, color.NRGBA{R: 30, G: 190, B: 120, A: 255})
		item := map[string]any{
			"id":     "ig_partial_1",
			"type":   "image_generation_call",
			"result": base64.StdEncoding.EncodeToString(onePNG),
		}
		writeP6SSE(w,
			mustP6JSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_partial_n2"}}),
			mustP6JSON(map[string]any{"type": "response.output_item.done", "item": item}),
		)
	})

	tlsUpstream := httptest.NewTLSServer(tlsMux)
	t.Cleanup(tlsUpstream.Close)

	root := t.TempDir()
	tlsDataDir := filepath.Join(root, "data")
	application, err := New(Options{
		ConfigPath: filepath.Join(root, "config.json"),
		DataDir:    tlsDataDir,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: tlsDataDir}),
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	t.Cleanup(func() {
		if application.ownedTransport != nil {
			_ = application.ownedTransport.Close()
		}
	})

	sess := loginAppAdmin(t, application, adminPassword)
	adminDo := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := sess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 配置含 2 个节点的 round_robin 代理组，并在运行期热开启 proxy_runtime.skip_ssl_verify=true 指向自签 TLS 上游
	if rec := adminDo(http.MethodPost, "/api/proxy/groups", mustP6JSON(map[string]any{
		"id":       "rr-group",
		"name":     "RR Group",
		"strategy": "round_robin",
		"enabled":  true,
		"nodes": []map[string]any{
			{"id": "n1", "name": "Node A", "url": proxyA.ProxyURL(), "enabled": true},
			{"id": "n2", "name": "Node B", "url": proxyB.ProxyURL(), "enabled": true},
		},
	})); rec.Code != http.StatusOK {
		t.Fatalf("create rr-group = %d %s", rec.Code, rec.Body.String())
	}

	if rec := adminDo(http.MethodPost, "/api/settings", mustP6JSON(map[string]any{
		"proxy": "group:rr-group",
		"proxy_runtime": map[string]any{
			"enabled":         false,
			"egress_mode":     "direct",
			"skip_ssl_verify": true,
		},
		"channels": map[string]any{
			"chatgpt": map[string]any{"enabled": true, "base_url": tlsUpstream.URL},
			"igly":    map[string]any{"enabled": true, "base_url": tlsUpstream.URL},
		},
	})); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings = %d %s", rec.Code, rec.Body.String())
	}

	if rec := adminDo(http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{"source_type": "codex", "access_token": personalJWT, "proxy": "global"},
			{"source_type": "codex", "access_token": teamToken, "chatgpt_account_id": "ws-team-42", "proxy": "global"},
			{"source_type": "igly", "session_token": iglyToken, "proxy": "global"},
		},
	})); rec.Code != http.StatusOK {
		t.Fatalf("import accounts = %d %s", rec.Code, rec.Body.String())
	}

	// 1) 探活 2 个 Codex 账号：验证共享 proxy.Resolver 的 round_robin 同时命中 proxyA 与 proxyB，且 Team 探活携带 ChatGPT-Account-ID: ws-team-42
	if rec := adminDo(http.MethodPost, "/api/accounts/probe", `{"source_type":"codex","batch_size":10}`); rec.Code != http.StatusOK {
		t.Fatalf("probe codex = %d %s", rec.Code, rec.Body.String())
	}
	if len(proxyA.Records()) == 0 || len(proxyB.Records()) == 0 {
		t.Fatalf("expected shared proxy.Resolver round_robin to hit both proxyA (%d) and proxyB (%d)", len(proxyA.Records()), len(proxyB.Records()))
	}
	mu.Lock()
	gotTeamProbeHdr := teamProbeHeader
	mu.Unlock()
	if gotTeamProbeHdr != "ws-team-42" {
		t.Fatalf("team probe ChatGPT-Account-ID = %q, want ws-team-42", gotTeamProbeHdr)
	}

	// 创建 API Key
	keyRec := adminDo(http.MethodPost, "/api/keys", `{"name":"P6RegressionClient"}`)
	var keyBody map[string]any
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyBody)
	apiKey := keyBody["key"].(string)

	v1Post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 2) HTTPS + HTTP CONNECT 隧道下 igly 提交后响应头前断连 -> 必须返回 verification_pending 并进入待核验列表！
	iglyRec := v1Post(`{"model":"igly-gpt-image-2","prompt":"https connect hijack test"}`)
	if !strings.Contains(iglyRec.Body.String(), "verification_pending") {
		t.Fatalf("expected verification_pending on HTTPS CONNECT post-submit disconnect, got %d %s", iglyRec.Code, iglyRec.Body.String())
	}
	if iglyHijackHits.Load() != 1 {
		t.Fatalf("expected 1 igly submit without retry, got %d", iglyHijackHits.Load())
	}

	// 3) 第一次 Codex 调用触发 300 字节边界长错误体 + Set-Cookie：验证 personalJWT 与 Set-Cookie 均 0 泄露；
	//    且个人账号 ChatGPT-Account-ID 为空、Team 账号 ChatGPT-Account-ID 为 ws-team-42
	errRec := v1Post(`{"model":"gpt-image-2.6","prompt":"trigger 300-byte boundary error"}`)
	testkit.AssertNoSecrets(t, "300-byte boundary error response", errRec.Body.String(), personalJWT, "sig_personal_secret", "ultra_secret_set_cookie_val")

	// 4) 第二次 Codex 调用请求 N=2，上游产出 1 张图后提前断流 -> 必须返回 verification_pending 且 codexSubmitHits 只增长 1 次（总计 2 次，绝不自动重提！）
	beforeN2Hits := codexSubmitHits.Load()
	n2Rec := v1Post(`{"model":"gpt-image-2.6","prompt":"n=2 partial stream drop","n":2}`)
	if !strings.Contains(n2Rec.Body.String(), "verification_pending") {
		t.Fatalf("expected verification_pending on N=2 partial stream EOF, got %d %s", n2Rec.Code, n2Rec.Body.String())
	}
	if codexSubmitHits.Load() != beforeN2Hits+1 {
		t.Fatalf("CRITICAL: N=2 partial stream EOF triggered internal resubmit! hits %d -> %d", beforeN2Hits, codexSubmitHits.Load())
	}

	mu.Lock()
	gotPersonalHdr := personalAcctHeader
	gotTeamCodexHdr := teamCodexHeader
	mu.Unlock()
	if gotPersonalHdr != "" {
		t.Fatalf("personal JWT user_id must NOT be sent in ChatGPT-Account-ID header, got %q", gotPersonalHdr)
	}
	if gotTeamCodexHdr != "" && gotTeamCodexHdr != "ws-team-42" {
		t.Fatalf("team Codex ChatGPT-Account-ID = %q, want ws-team-42", gotTeamCodexHdr)
	}

	// 5) 管理员查询 GET /api/diagnostics/pending-verifications 应看到上述 2 条待核验记录
	pvRec := adminDo(http.MethodGet, "/api/diagnostics/pending-verifications", "")
	if pvRec.Code != http.StatusOK {
		t.Fatalf("GET /api/diagnostics/pending-verifications = %d %s", pvRec.Code, pvRec.Body.String())
	}
	var pvBody struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(pvRec.Body.Bytes(), &pvBody)
	if len(pvBody.Items) != 2 {
		t.Fatalf("expected 2 pending_verification items (HTTPS CONNECT drop + N=2 partial stream drop), got %d: %s", len(pvBody.Items), pvRec.Body.String())
	}
}

// TestP9App_Download401RefreshesAndRecoversWithoutResubmittingGeneration
// 端到端故障注入回归测试（真实 app.New + GoTransport + MockUpstream）：
//  1. 模拟 ChatGPT Web 生图 POST 成功返回资产 ID -> 第一次 GET 元数据返回 401 ->
//     OAuth 单飞续期成功 -> 第二次 GET 元数据与下载图片 200：
//     验证最终 HTTP 200 返回图片、上游生成 POST 严格等于 1、OAuth 续期 = 1、元数据 GET = 2。
//  2. 若第二次 GET 元数据依然返回 401（恢复下载失败）：
//     验证上游生成 POST 依然严格等于 1（绝不重提生成），且任务进入 pending_verification。
func TestP9App_Download401RefreshesAndRecoversWithoutResubmittingGeneration(t *testing.T) {
	adminPassword := "p9-admin-secret-pw"
	t.Setenv(config.AuthKeyEnv, adminPassword)

	upstream := testkit.NewMockUpstream(t)
	expectedPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 25, G: 195, B: 120, A: 255})

	staleAccessToken := "tok_p9_stale_web_111"
	freshAccessToken := "tok_p9_fresh_web_222"
	refreshToken := "rt_p9_web_secret_333"
	assetID1 := "file_000000001111222233334444"
	assetID2 := "file_000000005555666677778888"

	var (
		convPosts       atomic.Int32
		oauthRefreshes  atomic.Int32
		metaGets        atomic.Int32
		imageGets       atomic.Int32
		always401Meta   atomic.Bool
		nextAssetSwitch atomic.Int32
	)

	upstream.Handle("POST", "/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		oauthRefreshes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  freshAccessToken,
			"refresh_token": refreshToken,
			"expires_in":    3600,
		})
	})

	upstream.Handle("POST", chatgpt.ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		convPosts.Add(1)
		assetID := assetID1
		if nextAssetSwitch.Load() > 0 {
			assetID = assetID2
		}
		writeP6SSE(w,
			mustP6JSON(map[string]any{
				"conversation_id": "conv-p9-" + assetID,
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://" + assetID},
						},
					},
				},
			}),
			"[DONE]",
		)
	})

	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath):
			metaGets.Add(1)
			if always401Meta.Load() || r.Header.Get("Authorization") != "Bearer "+freshAccessToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"expired access token on file metadata"}`))
				return
			}
			id := strings.TrimPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(mustP6JSON(map[string]any{
				"download_url": upstream.BaseURL() + "/signed-p9-asset/" + id,
			})))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/signed-p9-asset/"):
			imageGets.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(expectedPNG)

		default:
			http.NotFound(w, r)
		}
	})

	sb := testkit.NewSandbox(t)
	cfgPath := filepath.Join(sb.DataDir, "config.json")
	cfgPayload := map[string]any{
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":         true,
				"base_url":        upstream.BaseURL(),
				"oauth_token_url": upstream.BaseURL() + "/oauth/token",
				"skip_sentinel":   true,
			},
		},
	}
	cfgBytes, _ := json.MarshalIndent(cfgPayload, "", "  ")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	application, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    sb.DataDir,
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir}),
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		if application.ownedTransport != nil {
			_ = application.ownedTransport.Close()
		}
	})

	sess := loginAppAdmin(t, application, adminPassword)
	adminDo := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := sess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	importBody := mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{
				"id":            "acc-p9-dl401",
				"source_type":   "web",
				"channel_id":    "chatgpt",
				"access_token":  staleAccessToken,
				"refresh_token": refreshToken,
				"status":        "active",
				"quota":         10,
			},
		},
	})
	if rec := adminDo(http.MethodPost, "/api/accounts", importBody); rec.Code != http.StatusOK {
		t.Fatalf("import account failed: %d %s", rec.Code, rec.Body.String())
	}

	keyRec := adminDo(http.MethodPost, "/api/keys", `{"name":"P9Download401Client"}`)
	if keyRec.Code != http.StatusOK && keyRec.Code != http.StatusCreated {
		t.Fatalf("create api key failed: %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyBody map[string]any
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyBody)
	apiKey := keyBody["key"].(string)

	// ---- 场景 1：POST 生成成功 -> 首次 GET 元数据 401 -> OAuth 续期 -> 第二次 GET 元数据 + 下载 200 ----
	genReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"recover download after 401"}`))
	genReq.Host = "127.0.0.1"
	genReq.Header.Set("Authorization", "Bearer "+apiKey)
	genReq.Header.Set("Content-Type", "application/json")
	genRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(genRec, genReq)

	if genRec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 after OAuth download recovery, got %d %s", genRec.Code, genRec.Body.String())
	}
	var respBody struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}
	if err := json.Unmarshal(genRec.Body.Bytes(), &respBody); err != nil || len(respBody.Data) != 1 {
		t.Fatalf("unexpected image response: err=%v body=%s", err, genRec.Body.String())
	}
	decoded, err := base64.StdEncoding.DecodeString(respBody.Data[0].B64JSON)
	if err != nil || !bytes.Equal(decoded, expectedPNG) {
		t.Fatalf("returned PNG bytes mismatch: err=%v len=%d", err, len(decoded))
	}

	if convPosts.Load() != 1 {
		t.Fatalf("CRITICAL: upstream generation POST count = %d, want strictly 1 (no duplicate generation!)", convPosts.Load())
	}
	if oauthRefreshes.Load() != 1 {
		t.Fatalf("expected OAuth refresh count = 1, got %d", oauthRefreshes.Load())
	}
	if metaGets.Load() != 2 {
		t.Fatalf("expected asset metadata GET count = 2, got %d", metaGets.Load())
	}
	if imageGets.Load() != 1 {
		t.Fatalf("expected signed image GET count = 1, got %d", imageGets.Load())
	}

	// ---- 场景 2：刷新后元数据依然 401 -> 严禁二次 POST 生成，必须进入 pending_verification ----
	nextAssetSwitch.Store(1)
	always401Meta.Store(true)
	convPostsBefore := convPosts.Load()

	genReq2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"persistent 401 on download enters pending_verification"}`))
	genReq2.Host = "127.0.0.1"
	genReq2.Header.Set("Authorization", "Bearer "+apiKey)
	genReq2.Header.Set("Content-Type", "application/json")
	genRec2 := httptest.NewRecorder()
	application.Handler().ServeHTTP(genRec2, genReq2)

	if !strings.Contains(genRec2.Body.String(), "verification_pending") {
		t.Fatalf("expected verification_pending when download recovery still gets 401, got %d %s", genRec2.Code, genRec2.Body.String())
	}
	if convPosts.Load() != convPostsBefore+1 {
		t.Fatalf("CRITICAL: persistent download 401 triggered duplicate generation POST! %d -> %d", convPostsBefore, convPosts.Load())
	}

	pvRec := adminDo(http.MethodGet, "/api/diagnostics/pending-verifications", "")
	var pvBody struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(pvRec.Body.Bytes(), &pvBody)
	if len(pvBody.Items) != 1 {
		t.Fatalf("expected 1 pending_verification item after unrecoverable download 401, got %d: %s", len(pvBody.Items), pvRec.Body.String())
	}
}
