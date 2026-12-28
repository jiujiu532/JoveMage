package app

import (
	"encoding/base64"
	"encoding/json"
	"image/color"
	"io"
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
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func makeP10UnsignedJWT(claims map[string]any) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	raw, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return hdr + "." + payload + ".sig"
}

// TestP10App_ConfigurableModelsAutoCodexRoutingDualCooldownDailyLimitAndClearCooldown
// 端到端集成验收：
//  1. 账号导入自动解析 JWT client_id 识别 is_codex，GET /api/accounts 返回 is_codex 与运行态字段；
//  2. 热更新 image_model_name / default_upstream_model_name / image_codex_model / image_codex_image_model 后，
//     /v1/models 与 /api/model-catalog 立即切换至新模型名，并透传对应上游模型参数；
//  3. API Key allowed_routes（自动分流 / 仅 Web / 仅 Codex）同步过滤 /v1/models 与 /v1/images/*；
//  4. 双轨冷却精确隔离：Codex 账号处于 UploadCooldown 时仍可执行 /v1/images/edits（内嵌参考图免上传），
//     而 Web 账号处于 UploadCooldown 时 /v1/images/edits 返回 429 但 /v1/images/generations 仍可执行；
//  5. 单号每日软上限（image_account_daily_limit）与一键解除冷却（POST /api/accounts/{id}/clear-cooldown）完整生效。
func TestP10App_ConfigurableModelsAutoCodexRoutingDualCooldownDailyLimitAndClearCooldown(t *testing.T) {
	adminPassword := "p10-admin-secret-pw"
	t.Setenv(config.AuthKeyEnv, adminPassword)

	upstream := testkit.NewMockUpstream(t)
	webPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 40, G: 130, B: 220, A: 255})
	codexPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 220, G: 90, B: 60, A: 255})
	refPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 120, G: 120, B: 120, A: 255})

	var (
		mu                    sync.Mutex
		lastWebModel          string
		lastCodexTop          string
		lastCodexTool         string
		lastCodexWorkspaceHdr string
		webHits               atomic.Int32
		codexHits             atomic.Int32
	)

	upstream.Handle("POST", chatgpt.ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		mu.Lock()
		lastWebModel, _ = parsed["model"].(string)
		mu.Unlock()
		webHits.Add(1)
		writeP6SSE(w,
			mustP6JSON(map[string]any{
				"conversation_id": "conv-p10-web",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_p10web0000000000000001"},
						},
					},
				},
			}),
			"[DONE]",
		)
	})
	upstream.Handle("POST", chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		mu.Lock()
		lastCodexWorkspaceHdr = r.Header.Get("ChatGPT-Account-ID")
		lastCodexTop, _ = parsed["model"].(string)
		if tools, ok := parsed["tools"].([]any); ok && len(tools) > 0 {
			if tool0, ok := tools[0].(map[string]any); ok {
				lastCodexTool, _ = tool0["model"].(string)
			}
		}
		mu.Unlock()
		codexHits.Add(1)
		writeP6SSE(w,
			mustP6JSON(map[string]any{
				"type": "response.output_item.done",
				"item": map[string]any{
					"id":     "img-p10-codex-1",
					"type":   "image_generation_call",
					"result": base64.StdEncoding.EncodeToString(codexPNG),
				},
			}),
			mustP6JSON(map[string]any{
				"type":     "response.completed",
				"response": map[string]any{"id": "resp-p10-codex-1", "output": []any{}},
			}),
		)
	})
	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(mustP6JSON(map[string]any{
				"download_url": upstream.BaseURL() + "/signed-p10-web.png",
			})))
		case r.Method == http.MethodGet && r.URL.Path == "/signed-p10-web.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(webPNG)
		default:
			http.NotFound(w, r)
		}
	})

	sb := testkit.NewSandbox(t)
	cfgPath := filepath.Join(sb.DataDir, "config.json")
	cfgBytes, _ := json.MarshalIndent(map[string]any{
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":       true,
				"base_url":      upstream.BaseURL(),
				"skip_sentinel": true,
			},
		},
	}, "", "  ")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	cooldownTracker := policy.NewCooldownTracker(policy.CooldownConfig{})
	application, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    sb.DataDir,
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir}),
		Cooldown:   cooldownTracker,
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

	codexJWT := makeP10UnsignedJWT(map[string]any{
		"client_id": accounts.CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "plus",
			"chatgpt_account_id": "acct-p10-codex-1",
		},
	})
	webJWT := makeP10UnsignedJWT(map[string]any{
		"client_id": chatgpt.OAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type": "free",
		},
	})

	// 1) 导入时故意都不传 source_type="codex"，验证系统自动凭 JWT client_id 识别 Codex 号
	importRec := adminDo(http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{"access_token": codexJWT, "email": "codex-auto@example.invalid", "status": "正常", "quota": 10},
			{"access_token": webJWT, "email": "web-auto@example.invalid", "status": "正常", "quota": 10},
		},
	}))
	if importRec.Code != http.StatusOK {
		t.Fatalf("import accounts = %d %s", importRec.Code, importRec.Body.String())
	}

	listRec := adminDo(http.MethodGet, "/api/accounts", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts = %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Items) != 2 {
		t.Fatalf("GET /api/accounts items = %s", listRec.Body.String())
	}
	var codexAccID, webAccID string
	for _, item := range listResp.Items {
		switch item["email"] {
		case "codex-auto@example.invalid":
			if item["is_codex"] != true {
				t.Fatalf("expected codex-auto to be auto-detected as is_codex=true, got %#v", item)
			}
			codexAccID, _ = item["id"].(string)
		case "web-auto@example.invalid":
			if item["is_codex"] != false {
				t.Fatalf("expected web-auto to have is_codex=false, got %#v", item)
			}
			webAccID, _ = item["id"].(string)
		}
	}
	if codexAccID == "" || webAccID == "" {
		t.Fatalf("missing account IDs: codex=%q web=%q", codexAccID, webAccID)
	}

	// 2) 热更新生图模型配置为自定义新模型名，并核验 /v1/models 与 /api/model-catalog 实时生效
	patchRec := adminDo(http.MethodPost, "/api/settings", mustP6JSON(map[string]any{
		"image_model_name":            "gpt-image-3",
		"default_upstream_model_name": "auto",
		"image_codex_model":           "gpt-6-luna",
		"image_codex_image_model":     "gpt-image-3-tool",
		"image_account_daily_limit":   0,
	}))
	if patchRec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings = %d %s", patchRec.Code, patchRec.Body.String())
	}

	createKey := func(name string, routes []string) string {
		payload := map[string]any{"name": name, "allowed_channels": []string{"chatgpt"}}
		if len(routes) > 0 {
			payload["allowed_routes"] = routes
		}
		rec := adminDo(http.MethodPost, "/api/keys", mustP6JSON(payload))
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/keys (%s) = %d %s", name, rec.Code, rec.Body.String())
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body["key"].(string)
	}
	webKey := createKey("p10-web", []string{"web"})
	codexKey := createKey("p10-codex", []string{"codex"})

	callV1 := func(apiKey, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+apiKey)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	modelsRec := callV1(codexKey, http.MethodGet, "/v1/models", "")
	if modelsRec.Code != http.StatusOK || !strings.Contains(modelsRec.Body.String(), `"gpt-image-3"`) || strings.Contains(modelsRec.Body.String(), `"gpt-image-2.6"`) {
		t.Fatalf("GET /v1/models after hot config update = %d %s", modelsRec.Code, modelsRec.Body.String())
	}

	// 旧名字应立刻被拒绝 400 unknown_model
	oldModelRec := callV1(codexKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-2.6","prompt":"old name"}`)
	if oldModelRec.Code != http.StatusBadRequest {
		t.Fatalf("old model name expected 400, got %d %s", oldModelRec.Code, oldModelRec.Body.String())
	}

	// 3) Codex 线路与 Web 线路分别通过自定义模型名 gpt-image-3 执行，并核验上游参数映射
	codexGenRec := callV1(codexKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-3","prompt":"codex custom model"}`)
	if codexGenRec.Code != http.StatusOK {
		t.Fatalf("codex generation failed: %d %s", codexGenRec.Code, codexGenRec.Body.String())
	}
	webGenRec := callV1(webKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-3","prompt":"web custom model"}`)
	if webGenRec.Code != http.StatusOK {
		t.Fatalf("web generation failed: %d %s", webGenRec.Code, webGenRec.Body.String())
	}
	mu.Lock()
	gotWebModel, gotCodexTop, gotCodexTool, gotCodexWorkspaceHdr := lastWebModel, lastCodexTop, lastCodexTool, lastCodexWorkspaceHdr
	mu.Unlock()
	if gotWebModel != "auto" || gotCodexTop != "gpt-6-luna" || gotCodexTool != "gpt-image-3-tool" {
		t.Fatalf("unexpected upstream model mapping: web=%q codexTop=%q codexTool=%q", gotWebModel, gotCodexTop, gotCodexTool)
	}
	// Major #1 端到端校验：个人 plus JWT 即使含 auth.chatgpt_account_id，也绝不发送 ChatGPT-Account-ID 头
	if gotCodexWorkspaceHdr != "" {
		t.Fatalf("personal plus JWT must not send ChatGPT-Account-ID header, got %q", gotCodexWorkspaceHdr)
	}

	// 4) 双轨上传冷却隔离：给 Codex 号与 Web 号都挂上 UploadCooldown（包括 CooldownTracker 的 upload scope）
	application.Accounts.RecordUploadCooldown(codexAccID, 10*time.Minute, "upload 429 test")
	application.Accounts.RecordUploadCooldown(webAccID, 10*time.Minute, "upload 429 test")
	cooldownTracker.Record(policy.UpstreamFeedback{
		Kind:       policy.FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  codexAccID,
		Scope:      "upload",
		RetryAfter: 10 * time.Minute,
		Reason:     "upload 429 test",
	})

	// Codex 编图内嵌参考图不走文件上传 -> 必须直接 200 成功！
	codexEditPayload := mustP6JSON(map[string]any{
		"model":  "gpt-image-3",
		"prompt": "codex edit ignores upload cooldown",
		"images": []string{"data:image/png;base64," + base64.StdEncoding.EncodeToString(refPNG)},
	})
	codexEditRec := callV1(codexKey, http.MethodPost, "/v1/images/edits", codexEditPayload)
	if codexEditRec.Code != http.StatusOK {
		t.Fatalf("codex edit should bypass upload cooldown, got %d %s", codexEditRec.Code, codexEditRec.Body.String())
	}

	// Web 纯文生图不受上传冷却影响 -> 仍 200 成功！
	webGenUnderUploadCD := callV1(webKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-3","prompt":"web text-to-image under upload cooldown"}`)
	if webGenUnderUploadCD.Code != http.StatusOK {
		t.Fatalf("web text-to-image should ignore upload cooldown, got %d %s", webGenUnderUploadCD.Code, webGenUnderUploadCD.Body.String())
	}

	// Web 编图需要上传参考图 -> 必须命中上传冷却返回 429！
	webEditRec := callV1(webKey, http.MethodPost, "/v1/images/edits", codexEditPayload)
	if webEditRec.Code != http.StatusTooManyRequests {
		t.Fatalf("web edit under upload cooldown expected 429, got %d %s", webEditRec.Code, webEditRec.Body.String())
	}

	// 5) 管理员一键解除冷却：给 Codex 号挂上生图冷却 + CooldownTracker 记录，先确认 429，解除后立刻恢复 200
	application.Accounts.RecordImageCooldown(codexAccID, 10*time.Minute, "image 429 test")
	cooldownTracker.Record(policy.UpstreamFeedback{
		Kind:       policy.FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  codexAccID,
		Scope:      "image",
		RetryAfter: 10 * time.Minute,
		Reason:     "image 429 test",
	})

	blockedRec := callV1(codexKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-3","prompt":"should be blocked by image cooldown"}`)
	if blockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("codex under image cooldown expected 429, got %d %s", blockedRec.Code, blockedRec.Body.String())
	}

	clearRec := adminDo(http.MethodPost, "/api/accounts/"+codexAccID+"/clear-cooldown", `{}`)
	if clearRec.Code != http.StatusOK || !strings.Contains(clearRec.Body.String(), `"cleared":true`) {
		t.Fatalf("POST clear-cooldown = %d %s", clearRec.Code, clearRec.Body.String())
	}

	recoveredRec := callV1(codexKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-3","prompt":"recovered right after clear-cooldown"}`)
	if recoveredRec.Code != http.StatusOK {
		t.Fatalf("codex after clear-cooldown expected 200, got %d %s", recoveredRec.Code, recoveredRec.Body.String())
	}

	// 6) 单号每日软上限热生效：已产出 >= 3 张后把 daily_limit 设为 3，下一次调用立刻 429 且 0 新增出站
	limitRec := adminDo(http.MethodPost, "/api/settings", mustP6JSON(map[string]any{
		"image_account_daily_limit": 3,
	}))
	if limitRec.Code != http.StatusOK {
		t.Fatalf("set daily limit = %d %s", limitRec.Code, limitRec.Body.String())
	}
	codexHitsBeforeLimit := codexHits.Load()
	cappedRec := callV1(codexKey, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-3","prompt":"over daily limit"}`)
	if cappedRec.Code != http.StatusTooManyRequests || codexHits.Load() != codexHitsBeforeLimit {
		t.Fatalf("daily limit expected 429 with 0 outbound: code=%d hits=%d->%d body=%s",
			cappedRec.Code, codexHitsBeforeLimit, codexHits.Load(), cappedRec.Body.String())
	}
}

// TestP10App_SourceTypeCodexCompatibleWithWebOnlyRoute 验证 Blocker 1：
// 池中同时存在 source_type:"codex"（无显式 line）与 source_type:"web" 两个账号时，
// 使用 allowed_routes:["web"] 的 API Key 连续调用 3 次 /v1/images/generations，
// 必须 3 次全部 200 且均走 Web 线路（绝不因轮询抽到 source_type:"codex" 账号而报 403！）。
func TestP10App_SourceTypeCodexCompatibleWithWebOnlyRoute(t *testing.T) {
	adminPassword := "p10-web-compat-admin-pw"
	t.Setenv(config.AuthKeyEnv, adminPassword)

	upstream := testkit.NewMockUpstream(t)
	webPNG := makeP6PNG(t, 8, 8, color.NRGBA{R: 50, G: 160, B: 210, A: 255})

	var (
		webHits   atomic.Int32
		codexHits atomic.Int32
	)
	upstream.Handle("POST", chatgpt.ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		webHits.Add(1)
		writeP6SSE(w,
			mustP6JSON(map[string]any{
				"conversation_id": "conv-p10-web-compat",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_p10compat000000000001"},
						},
					},
				},
			}),
			"[DONE]",
		)
	})
	upstream.Handle("POST", chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		codexHits.Add(1)
		http.Error(w, "codex endpoint must not be called by web-only key", http.StatusInternalServerError)
	})
	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(mustP6JSON(map[string]any{
				"download_url": upstream.BaseURL() + "/signed-p10-compat.png",
			})))
		case r.Method == http.MethodGet && r.URL.Path == "/signed-p10-compat.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(webPNG)
		default:
			http.NotFound(w, r)
		}
	})

	sb := testkit.NewSandbox(t)
	cfgPath := filepath.Join(sb.DataDir, "config.json")
	cfgBytes, _ := json.MarshalIndent(map[string]any{
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":       true,
				"base_url":      upstream.BaseURL(),
				"skip_sentinel": true,
			},
		},
	}, "", "  ")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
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

	// 导入 1 个 source_type:"codex"（无显式 line）与 1 个 source_type:"web" 账号
	importRec := adminDo(http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{"access_token": "tok-src-codex-no-explicit-line", "source_type": "codex", "status": "正常", "quota": 10},
			{"access_token": "tok-src-web-normal", "source_type": "web", "status": "正常", "quota": 10},
		},
	}))
	if importRec.Code != http.StatusOK {
		t.Fatalf("import accounts = %d %s", importRec.Code, importRec.Body.String())
	}

	keyRec := adminDo(http.MethodPost, "/api/keys", mustP6JSON(map[string]any{
		"name":             "p10-web-only-compat",
		"allowed_channels": []string{"chatgpt"},
		"allowed_routes":   []string{"web"},
	}))
	if keyRec.Code != http.StatusOK && keyRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/keys = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp map[string]any
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyResp)
	webOnlyKey := keyResp["key"].(string)

	// 连续调用 3 次（覆盖轮询抽中 source_type:"codex" 与 source_type:"web" 两个账号），必须全部 200 且仅命中 Web 端点
	for i := 1; i <= 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
			strings.NewReader(`{"model":"gpt-image-2.6","prompt":"web route compat round `+string(rune('0'+i))+`"}`))
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+webOnlyKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("round %d with allowed_routes=[web] expected 200, got %d %s", i, rec.Code, rec.Body.String())
		}
	}
	if webHits.Load() != 3 || codexHits.Load() != 0 {
		t.Fatalf("expected webHits=3 codexHits=0, got web=%d codex=%d", webHits.Load(), codexHits.Load())
	}
}
