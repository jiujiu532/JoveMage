package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/app"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// stripPythonFromPath 移除 PATH 中所有包含 python / uv / conda 的目录，确保无 Python 运行时。
func stripPythonFromPath(rawPath string) string {
	sep := string(os.PathListSeparator)
	var kept []string
	for _, entry := range strings.Split(rawPath, sep) {
		lower := strings.ToLower(strings.TrimSpace(entry))
		if lower == "" {
			continue
		}
		if strings.Contains(lower, "python") || strings.Contains(lower, "conda") || strings.Contains(lower, "windowsapps") || strings.Contains(lower, `\uv`) || strings.Contains(lower, `/uv`) {
			continue
		}
		kept = append(kept, entry)
	}
	return strings.Join(kept, sep)
}

type p8RunningInstance struct {
	BaseURL string
	Stop    func()
}

// startP8Instance 启动单进程网关实例：
//   - 当环境变量 JOVEMAGE_TEST_BIN 非空时，启动真实编译出的二进制子进程（剥离 PATH 中的 Python）；
//   - 默认 go test 下，经 parseOptions -> app.New + 真实 loopback TCP listener 启动，保持零外部构建依赖。
func startP8Instance(
	t *testing.T,
	binPath string,
	webRoot string,
	configPath string,
	dataDir string,
	backupDir string,
	versionPath string,
	extraEnv map[string]string,
) *p8RunningInstance {
	t.Helper()

	cleanPath := stripPythonFromPath(os.Getenv("PATH"))

	if strings.TrimSpace(binPath) != "" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("allocate free port: %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		ctx, cancel := context.WithCancel(context.Background())
		args := []string{
			"-listen", addr,
			"-config", configPath,
			"-data-dir", dataDir,
			"-backup-dir", backupDir,
			"-web-root", webRoot,
			"-version-file", versionPath,
		}
		cmd := exec.CommandContext(ctx, binPath, args...)
		var logBuf bytes.Buffer
		cmd.Stdout = &logBuf
		cmd.Stderr = &logBuf

		envList := []string{
			"PATH=" + cleanPath,
			"SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
			"WINDIR=" + os.Getenv("WINDIR"),
			"TEMP=" + os.TempDir(),
			"TMP=" + os.TempDir(),
		}
		for k, v := range extraEnv {
			envList = append(envList, k+"="+v)
		}
		cmd.Env = envList

		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatalf("start binary %s: %v", binPath, err)
		}

		baseURL := "http://" + addr
		waitP8Healthy(t, baseURL, func() string { return logBuf.String() })

		var once sync.Once
		stopFn := func() {
			once.Do(func() {
				cancel()
				done := make(chan error, 1)
				go func() { done <- cmd.Wait() }()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					<-done
				}
			})
		}
		t.Cleanup(stopFn)
		return &p8RunningInstance{BaseURL: baseURL, Stop: stopFn}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	addr := ln.Addr().String()

	args := []string{
		"-listen", addr,
		"-config", configPath,
		"-data-dir", dataDir,
		"-backup-dir", backupDir,
		"-web-root", webRoot,
		"-version-file", versionPath,
	}
	opts, err := parseOptions(args)
	if err != nil {
		_ = ln.Close()
		t.Fatalf("parseOptions: %v", err)
	}
	envMap := map[string]string{
		"PATH": cleanPath,
	}
	for k, v := range extraEnv {
		envMap[k] = v
	}
	opts.Env = func(key string) (string, bool) {
		v, ok := envMap[key]
		return v, ok
	}
	// P3 业务表接入前，旧 P8 业务联调夹具显式通过 Options.Storage 注入只读/可写测试夹具，
	// 生产路径与 cmd/jovemage/p2_fresh_install_joint_test.go 走全新 SQLite 引导且不再指定 STORAGE_BACKEND=json。
	opts.Storage = storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir})

	application, err := app.New(opts)
	if err != nil {
		_ = ln.Close()
		t.Fatalf("app.New: %v", err)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- application.Server.Serve(ln)
	}()

	baseURL := "http://" + addr
	waitP8Healthy(t, baseURL, func() string { return "in-process server" })

	var once sync.Once
	stopFn := func() {
		once.Do(func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = application.Server.Shutdown(shutCtx)
			<-serveErr
			_ = application.Close()
		})
	}
	t.Cleanup(stopFn)
	return &p8RunningInstance{BaseURL: baseURL, Stop: stopFn}
}

func waitP8Healthy(t *testing.T, baseURL string, diag func() string) {
	t.Helper()
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/health")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == `{"status":"ok"}` {
				return
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("instance at %s did not become healthy within 10s; logs:\n%s", baseURL, diag())
}

func makeP8PNG(tb testing.TB, w, h int, c color.NRGBA) []byte {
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

func makeP8MaskPNG(tb testing.TB, w, h int) []byte {
	tb.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatalf("encode mask png: %v", err)
	}
	return buf.Bytes()
}

func mustP8JSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func writeP8SSE(w http.ResponseWriter, frames ...string) {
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

// TestP8FreshInstall_LegacyMarkersFailClosedWithoutMutatingFiles 验证全新安装门禁（AC1 / AC2 / R4）：
// 发现旧版 register.json、go_migrate/ 或 config.json 中的 turnstile / go_migrate / domain_ban_rules 时
// 立即安全拒绝启动，且不清空、不修改任何既有文件。
func TestP8FreshInstall_LegacyMarkersFailClosedWithoutMutatingFiles(t *testing.T) {
	t.Run("rejects_data_register_json", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		regPath := filepath.Join(dataDir, "register.json")
		orig := []byte(`{"total":10,"threads":2}`)
		if err := os.WriteFile(regPath, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(root, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"valid-admin-secret-123"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		opts, err := parseOptions([]string{"-config", cfgPath, "-data-dir", dataDir, "-web-root", ""})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.New(opts); err == nil {
			t.Fatal("expected app.New to fail-closed when data/register.json exists")
		}
		after, err := os.ReadFile(regPath)
		if err != nil || !bytes.Equal(orig, after) {
			t.Fatalf("register.json was mutated or deleted: err=%v", err)
		}
	})

	t.Run("rejects_data_register_json_bak", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		bakPath := filepath.Join(dataDir, "register.json.bak")
		orig := []byte(`{"total":5}`)
		if err := os.WriteFile(bakPath, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(root, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"valid-admin-secret-123"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		opts, err := parseOptions([]string{"-config", cfgPath, "-data-dir", dataDir, "-web-root", ""})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.New(opts); err == nil {
			t.Fatal("expected app.New to fail-closed when data/register.json.bak exists")
		}
		after, err := os.ReadFile(bakPath)
		if err != nil || !bytes.Equal(orig, after) {
			t.Fatalf("register.json.bak was mutated or deleted: err=%v", err)
		}
	})

	t.Run("rejects_data_go_migrate_dir", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		migDir := filepath.Join(dataDir, "go_migrate")
		if err := os.MkdirAll(migDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(root, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"valid-admin-secret-123"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		opts, err := parseOptions([]string{"-config", cfgPath, "-data-dir", dataDir, "-web-root", ""})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.New(opts); err == nil {
			t.Fatal("expected app.New to fail-closed when data/go_migrate exists")
		}
		if info, statErr := os.Stat(migDir); statErr != nil || !info.IsDir() {
			t.Fatalf("data/go_migrate was mutated or deleted: %v", statErr)
		}
	})

	for _, legacyKey := range []string{"turnstile", "go_migrate", "domain_ban_rules"} {
		t.Run("rejects_legacy_config_"+legacyKey, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			cfgPath := filepath.Join(root, "config.json")
			orig := []byte(fmt.Sprintf(`{"auth-key":"valid-admin-secret-123",%q:{"enabled":true}}`, legacyKey))
			if err := os.WriteFile(cfgPath, orig, 0o600); err != nil {
				t.Fatal(err)
			}
			opts, err := parseOptions([]string{"-config", cfgPath, "-data-dir", dataDir, "-web-root", ""})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := app.New(opts); err == nil {
				t.Fatalf("expected app.New to fail-closed on legacy config key %q", legacyKey)
			}
			after, err := os.ReadFile(cfgPath)
			if err != nil || !bytes.Equal(orig, after) {
				t.Fatalf("config.json was mutated on legacy rejection: err=%v", err)
			}
		})
	}
}

// TestP8FreshInstall_EndToEndJointAcceptanceAC1ToAC13 在无 Python 隔离环境中，
// 通过真实 TCP HTTP 完整覆盖 AC1–AC13：
//   - Vue SPA 静态托管与严格 JSON-404 边界、最小化 /health、已移除路由负例（AC1/AC3/AC10/AC11）
//   - 单管理员登录、CSRF + Origin 防护、PBKDF2 密码升级与旧会话即时失效（AC8）
//   - 双独立应用 API Key 按渠道隔离、单次明文、一键轮换、停用与 /images/* 归属隔离（AC9）
//   - 三渠道四线路（ChatGPT Web/Codex 文生图+Mask 编辑+OAuth 续期+探活、Vivify 文生图+探活+400 禁编辑、
//     igly 文生图+credits.getBalance 探活+400 禁编辑）全量经由强制代理出站（AC4/AC6/AC12/AC13）
//   - 管理员单图诊断（confirm_quota_consumption=true、elapsed_ms、独立用量）（AC5）
//   - 风控明确拒绝零重提、提交后断连 pending_verification、进程重启恢复与代理宕机 503 零直连（AC6/AC7）
//   - 同版本快照备份导出（jovemage-v2）与全新隔离目录演练恢复并重启核验（AC2/AC4）
//   - 全链路 HTTP 响应与磁盘持久化文件零凭据泄露
func TestP8FreshInstall_EndToEndJointAcceptanceAC1ToAC13(t *testing.T) {
	t.Setenv("PATH", stripPythonFromPath(os.Getenv("PATH")))

	binPath := strings.TrimSpace(os.Getenv("JOVEMAGE_TEST_BIN"))
	webRoot := strings.TrimSpace(os.Getenv("JOVEMAGE_TEST_WEB_ROOT"))
	if webRoot == "" {
		webRoot = filepath.Join(t.TempDir(), "web_dist")
		if err := os.MkdirAll(filepath.Join(webRoot, "assets"), 0o755); err != nil {
			t.Fatal(err)
		}
		indexHTML := `<!doctype html><html><head><meta charset="utf-8"><title>JoveMage Console</title><script type="module" src="/assets/app-p8.js"></script></head><body><div id="app"></div></body></html>`
		if err := os.WriteFile(filepath.Join(webRoot, "index.html"), []byte(indexHTML), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(webRoot, "assets", "app-p8.js"), []byte(`console.log("JoveMage v2 SPA ready");`), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	versionFile := filepath.Join(t.TempDir(), "VERSION")
	if err := os.WriteFile(versionFile, []byte("0.9.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	initialAdminPass := "p8-init-admin-pass-9001"
	upgradedAdminPass := "p8-upgraded-pbkdf2-pass-9002"
	proxyUser := "p8_proxy_usr"
	proxyPass := "p8_proxy_secret_pass_7788"

	webExpiredTok := "p8_tok_web_expired_aaa111"
	webRefreshTok := "p8_rt_web_refresh_bbb222"
	webFreshTok := "p8_tok_web_fresh_ccc333"
	codexTok := "p8_tok_codex_ddd444"
	vivifySess := "p8_vivify_sess_eee555"
	iglySess := "p8_igly_sess_fff666"

	allSecrets := []string{
		initialAdminPass,
		upgradedAdminPass,
		proxyPass,
		webExpiredTok,
		webRefreshTok,
		webFreshTok,
		codexTok,
		vivifySess,
		iglySess,
	}

	proxySrv := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)

	webPNG := makeP8PNG(t, 8, 8, color.NRGBA{R: 25, G: 175, B: 95, A: 255})
	codexPNG := makeP8PNG(t, 8, 8, color.NRGBA{R: 45, G: 115, B: 235, A: 255})
	vivifyPNG := makeP8PNG(t, 8, 8, color.NRGBA{R: 225, G: 135, B: 35, A: 255})
	iglyPNG := makeP8PNG(t, 8, 8, color.NRGBA{R: 155, G: 65, B: 215, A: 255})
	refPNG := makeP8PNG(t, 8, 8, color.NRGBA{R: 240, G: 40, B: 40, A: 255})
	maskPNG := makeP8MaskPNG(t, 8, 8)

	var (
		mu             sync.Mutex
		uploadSeq      int
		vivifyPollHits atomic.Int32
		iglyPollHits   atomic.Int32
		iglyProbeHits  atomic.Int32
		dropConvHits   atomic.Int32
		rejectConvHits atomic.Int32
	)

	latestUpstreamBody := func() []byte {
		recs := upstream.Records()
		if len(recs) == 0 {
			return nil
		}
		return recs[len(recs)-1].Body
	}

	upstream.Handle("POST", "/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(string(latestUpstreamBody()), "refresh_token="+webRefreshTok) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  webFreshTok,
			"refresh_token": webRefreshTok,
			"expires_in":    3600,
		})
	})

	upstream.Handle("GET", chatgpt.UserInfoPath, func(w http.ResponseWriter, r *http.Request) {
		authHdr := r.Header.Get("Authorization")
		if authHdr != "Bearer "+webFreshTok && authHdr != "Bearer "+codexTok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"expired token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"user-p8","email":"p8@example.test"}`))
	})

	upstream.Handle("POST", chatgpt.ConversationInitPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":20,"reset_after":"2026-12-25T00:00:00Z"}]}`))
	})

	upstream.Handle("POST", chatgpt.RequirementsPath+"/prepare", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webFreshTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"arkose":        map[string]any{"required": false},
			"proofofwork":   map[string]any{"required": true, "seed": "p8-seed", "difficulty": "0fff"},
			"turnstile":     map[string]any{"required": false},
			"prepare_token": "prep-p8-1",
		})
	})

	upstream.Handle("POST", chatgpt.RequirementsPath+"/finalize", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "sentinel-p8-tok", "so_token": "so-p8-tok"})
	})

	upstream.Handle("POST", chatgpt.FilesPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webFreshTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		uploadSeq++
		fid := fmt.Sprintf("file_000000000000000000008%03d", uploadSeq)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"file_id":    fid,
			"upload_url": upstream.BaseURL() + "/web-upload/" + fid,
		})
	})

	upstream.Handle("POST", chatgpt.ImageConversationPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+webFreshTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		bodyStr := string(latestUpstreamBody())
		if strings.Contains(bodyStr, "TRIGGER_EXPLICIT_CONTENT_REJECT") {
			rejectConvHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":{"code":"content_policy_violation","message":"blocked by safety policy (Bearer ` + webFreshTok + `)"}}`))
			return
		}
		if strings.Contains(bodyStr, "TRIGGER_MID_STREAM_DROP") {
			dropConvHits.Add(1)
			// 发出已受理会话 ID 但不发 [DONE] 终态帧即提前关闭，模拟提交后连接中断
			writeP8SSE(w, mustP8JSON(map[string]any{"conversation_id": "conv-p8-uncertain-drop"}))
			return
		}
		writeP8SSE(w,
			mustP8JSON(map[string]any{
				"conversation_id": "conv-p8-web-ok",
				"message": map[string]any{
					"author":   map[string]any{"role": "tool"},
					"metadata": map[string]any{"async_task_type": "image_gen"},
					"content": map[string]any{
						"content_type": "multimodal_text",
						"parts": []any{
							map[string]any{
								"content_type":  "image_asset_pointer",
								"asset_pointer": "sediment://file_000000008888888888888888",
							},
						},
					},
				},
			}),
			"[DONE]",
		)
	})

	upstream.Handle("POST", chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+codexTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		item := map[string]any{
			"id":             "ig_codex_p8_1",
			"type":           "image_generation_call",
			"result":         base64.StdEncoding.EncodeToString(codexPNG),
			"revised_prompt": "codex p8 revised",
		}
		writeP8SSE(w,
			mustP8JSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_p8_codex"}}),
			mustP8JSON(map[string]any{"type": "response.output_item.done", "item": item}),
			mustP8JSON(map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_p8_codex", "output": []any{item}}}),
			"[DONE]",
		)
	})

	upstream.Handle("POST", "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), vivify.SessionCookieName+"="+vivifySess) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"credits":120}}`))
	})

	upstream.Handle("POST", "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), vivify.SessionCookieName+"="+vivifySess) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		vivifyPollHits.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_p8_1","status":"pending"}}`))
	})

	upstream.Handle("POST", "/api/ai/query", func(w http.ResponseWriter, r *http.Request) {
		hit := vivifyPollHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if hit == 1 {
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_p8_1","status":"processing"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"id":     "viv_p8_1",
				"status": "completed",
				"taskResult": map[string]any{
					"results": []string{upstream.BaseURL() + "/vivify-cdn/out.png"},
				},
			},
		})
	})

	upstream.Handle("GET", "/api/trpc/credits.getBalance", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), igly.SessionCookieName+"="+iglySess) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		iglyProbeHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"credits":95}}}}]`))
	})

	upstream.Handle("POST", "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Cookie"), igly.SessionCookieName+"="+iglySess) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		iglyPollHits.Store(0)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"igly_p8_1","status":"queued"}}}}]`))
	})

	upstream.Handle("GET", "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
		hit := iglyPollHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if hit == 1 {
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"igly_p8_1","status":"processing"}}}}]`))
			return
		}
		_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":"igly_p8_1","jobId":"igly_p8_1","status":"completed","imageUrl":"%s/igly-cdn/out.png"}}}}]`, upstream.BaseURL())
	})

	upstream.SetFallback(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/web-upload/"):
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, chatgpt.FilesPath+"/") && strings.HasSuffix(r.URL.Path, "/uploaded"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, chatgpt.FilesDownloadMetaPath):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"download_url": upstream.BaseURL() + "/web-cdn/out.png"})
		case r.Method == http.MethodGet && r.URL.Path == "/web-cdn/out.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(webPNG)
		case r.Method == http.MethodGet && r.URL.Path == "/vivify-cdn/out.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(vivifyPNG)
		case r.Method == http.MethodGet && r.URL.Path == "/igly-cdn/out.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(iglyPNG)
		default:
			http.NotFound(w, r)
		}
	})

	// ---- 准备全新空目录与初始配置（AC2） ----
	installRoot := t.TempDir()
	dataDir := filepath.Join(installRoot, "data")
	backupDir := filepath.Join(installRoot, "backups")
	configPath := filepath.Join(installRoot, "config.json")
	initCfg := mustP8JSON(map[string]any{
		"auth-key":      initialAdminPass,
		"log_levels":    []string{"info", "warning", "error"},
		"proxy_groups":  []any{},
		"proxy":         "",
		"image_storage": map[string]any{"enabled": false, "mode": "local"},
	})
	if err := os.WriteFile(configPath, []byte(initCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	inst := startP8Instance(t, binPath, webRoot, configPath, dataDir, backupDir, versionFile, nil)
	httpClient := &http.Client{Timeout: 15 * time.Second}

	var capturedBodies []string
	doReq := func(method, baseURL, path string, headers map[string]string, body []byte, contentType string) (int, http.Header, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, baseURL+path, reader)
		if err != nil {
			t.Fatalf("new request %s %s: %v", method, path, err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("HTTP %s %s failed: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		// 已认证管理员 /api/accounts 按已确认产品规范支持查看四类上游账号凭据（前端默认打码/眼睛展开），
		// 但必须严格屏蔽管理员口令与代理密码；其余所有 HTTP 响应（含 /api/proxy/*、/api/account-groups*、/v1/*）
		// 以及匿名/API Key 调用仍必须屏蔽包含全部上游凭据与代理密码在内的所有敏感信息。
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		isOneTimeKeySecretEcho := (method == http.MethodPost && (path == "/api/keys" || strings.HasSuffix(path, "/rotate")))
		if path == "/api/accounts" {
			testkit.AssertNoSecrets(t, method+" "+path, string(raw), initialAdminPass, upgradedAdminPass, proxyPass)
		} else if !strings.HasPrefix(ct, "image/") && !isOneTimeKeySecretEcho {
			capturedBodies = append(capturedBodies, fmt.Sprintf("[%s %s -> %d] %s", method, path, resp.StatusCode, string(raw)))
		}
		return resp.StatusCode, resp.Header, raw
	}

	// ---- 1. 核验最小化 /health、Vue 静态托管与严格 JSON-404 边界（AC1 / AC3 / AC10 / AC11） ----
	code, _, body := doReq(http.MethodGet, inst.BaseURL, "/health?format=json&detail=1", nil, nil, "")
	if code != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
		t.Fatalf("GET /health = %d %q, want 200 {\"status\":\"ok\"}", code, string(body))
	}
	code, _, body = doReq(http.MethodHead, inst.BaseURL, "/health", nil, nil, "")
	if code != http.StatusOK || len(body) != 0 {
		t.Fatalf("HEAD /health = %d len=%d, want 200 empty body", code, len(body))
	}

	code, hdr, spaHTML := doReq(http.MethodGet, inst.BaseURL, "/", nil, nil, "")
	if code != http.StatusOK || !strings.Contains(strings.ToLower(hdr.Get("Content-Type")), "text/html") || !strings.Contains(string(spaHTML), `<div id="app">`) {
		t.Fatalf("GET / SPA shell failed: status=%d ct=%q", code, hdr.Get("Content-Type"))
	}
	scriptRe := regexp.MustCompile(`src="(/assets/[^"]+\.js)"`)
	if m := scriptRe.FindStringSubmatch(string(spaHTML)); len(m) == 2 {
		jsCode, jsHdr, jsBody := doReq(http.MethodGet, inst.BaseURL, m[1], nil, nil, "")
		if jsCode != http.StatusOK || len(jsBody) == 0 || strings.Contains(strings.ToLower(jsHdr.Get("Content-Type")), "text/html") {
			t.Fatalf("GET %s = %d ct=%q len=%d", m[1], jsCode, jsHdr.Get("Content-Type"), len(jsBody))
		}
	} else {
		t.Fatalf("SPA index.html missing /assets/*.js script tag: %s", string(spaHTML))
	}

	// 缺失静态资源与所有已移除路由必须返回 JSON 404，严禁回落 SPA index.html
	removedRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/assets/missing-nonexistent-chunk.js"},
		{http.MethodGet, "/public/uptime"},
		{http.MethodGet, "/public/logs"},
		{http.MethodGet, "/version"},
		{http.MethodGet, "/api/register"},
		{http.MethodPost, "/api/register/start"},
		{http.MethodGet, "/api/solver/status"},
		{http.MethodGet, "/api/auth/users"},
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/v1/responses"},
		{http.MethodPost, "/v1/messages"},
		{http.MethodPost, "/v1/search"},
		{http.MethodPost, "/v1/videos"},
		{http.MethodPost, "/v1/videos/generations"},
		{http.MethodGet, "/v1/editable-file-tasks/123"},
	}
	for _, rr := range removedRoutes {
		rc, rh, rb := doReq(rr.method, inst.BaseURL, rr.path, nil, nil, "")
		if rc != http.StatusNotFound || strings.Contains(strings.ToLower(rh.Get("Content-Type")), "text/html") {
			t.Fatalf("%s %s = %d ct=%q body=%q, want 404 non-HTML", rr.method, rr.path, rc, rh.Get("Content-Type"), string(rb))
		}
	}

	// ---- 2. 单管理员登录、CSRF/Origin 防护、PBKDF2 密码升级与旧会话失效（AC8） ----
	loginAdmin := func(baseURL, password string) (cookieHdr string, csrfTok string) {
		t.Helper()
		lc, lh, lb := doReq(http.MethodPost, baseURL, "/auth/login", map[string]string{
			"Origin": baseURL,
		}, []byte(mustP8JSON(map[string]any{"password": password})), "application/json")
		if lc != http.StatusOK {
			t.Fatalf("POST /auth/login failed (%d): %s", lc, string(lb))
		}
		var parsed map[string]any
		if err := json.Unmarshal(lb, &parsed); err != nil {
			t.Fatal(err)
		}
		csrfTok, _ = parsed["csrf_token"].(string)
		for _, sc := range lh.Values("Set-Cookie") {
			if strings.Contains(sc, "HttpOnly") {
				cookieHdr = strings.SplitN(sc, ";", 2)[0]
				break
			}
		}
		if cookieHdr == "" || csrfTok == "" {
			t.Fatalf("missing HttpOnly cookie or csrf_token in login response: cookies=%v body=%s", lh.Values("Set-Cookie"), string(lb))
		}
		return cookieHdr, csrfTok
	}

	adminCookie1, csrf1 := loginAdmin(inst.BaseURL, initialAdminPass)

	// 缺少 CSRF 头或跨源 Origin 的管理端写请求必须被 403 拦截
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/api/settings", map[string]string{
		"Cookie": adminCookie1,
		"Origin": inst.BaseURL,
	}, []byte(`{"log_retention_days":25}`), "application/json"); c != http.StatusForbidden {
		t.Fatalf("POST /api/settings without CSRF = %d, want 403", c)
	}
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/api/settings", map[string]string{
		"Cookie":       adminCookie1,
		"Origin":       "https://evil-attacker.example",
		"X-CSRF-Token": csrf1,
	}, []byte(`{"log_retention_days":25}`), "application/json"); c != http.StatusForbidden {
		t.Fatalf("POST /api/settings cross-origin = %d, want 403", c)
	}

	// 修改管理员密码 -> 磁盘升级为 PBKDF2 admin_password_hash 并移除明文 auth-key，旧会话立即 401
	if c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/auth/password", map[string]string{
		"Cookie":       adminCookie1,
		"Origin":       inst.BaseURL,
		"X-CSRF-Token": csrf1,
	}, []byte(mustP8JSON(map[string]any{
		"current_password": initialAdminPass,
		"new_password":     upgradedAdminPass,
	})), "application/json"); c != http.StatusOK {
		t.Fatalf("POST /api/auth/password = %d: %s", c, string(b))
	}

	rawCfgBytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawCfgBytes), `"admin_password_hash"`) ||
		strings.Contains(string(rawCfgBytes), initialAdminPass) ||
		strings.Contains(string(rawCfgBytes), upgradedAdminPass) {
		t.Fatalf("config.json did not cleanly upgrade to PBKDF2 hash without plaintext secrets: %s", string(rawCfgBytes))
	}

	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, "/api/settings", map[string]string{
		"Cookie": adminCookie1,
	}, nil, ""); c != http.StatusUnauthorized {
		t.Fatalf("old session cookie after password reset = %d, want 401", c)
	}

	adminCookie, csrf := loginAdmin(inst.BaseURL, upgradedAdminPass)
	adminHeaders := func() map[string]string {
		return map[string]string{
			"Cookie":       adminCookie,
			"Origin":       inst.BaseURL,
			"X-CSRF-Token": csrf,
		}
	}

	// ---- 3. 配置强制出口代理组、三渠道上游地址与四条执行线路账号池（AC4 / AC6 / AC11–AC13） ----
	if c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/proxy/groups", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"id":       "p8-warp",
		"name":     "P8 WARP Group",
		"strategy": "round_robin",
		"enabled":  true,
		"nodes": []map[string]any{
			{"id": "warp-1", "name": "WARP-1", "url": proxySrv.ProxyURL(), "enabled": true},
		},
	})), "application/json"); c != http.StatusOK || !strings.Contains(string(b), "[REDACTED]@") {
		t.Fatalf("POST /api/proxy/groups = %d (must mask userinfo as [REDACTED]@): %s", c, string(b))
	}
	if c, _, b := doReq(http.MethodGet, inst.BaseURL, "/api/proxy/groups", adminHeaders(), nil, ""); c != http.StatusOK || !strings.Contains(string(b), "[REDACTED]@") {
		t.Fatalf("GET /api/proxy/groups = %d (must mask userinfo): %s", c, string(b))
	}

	if c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/settings", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"proxy": "group:p8-warp",
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":         true,
				"base_url":        upstream.BaseURL(),
				"oauth_token_url": upstream.BaseURL() + "/oauth/token",
			},
			"vivify": map[string]any{
				"enabled":           true,
				"base_url":          upstream.BaseURL(),
				"poll_interval_sec": 1,
				"gen_timeout_sec":   15,
			},
			"igly": map[string]any{
				"enabled":           true,
				"base_url":          upstream.BaseURL(),
				"poll_interval_sec": 1,
				"gen_timeout_sec":   15,
			},
		},
	})), "application/json"); c != http.StatusOK {
		t.Fatalf("POST /api/settings = %d: %s", c, string(b))
	}

	// 向已删除的四个旧渠道写设置或导入账号必须 400 拒绝（AC11）
	for _, deletedCh := range []string{"firefly", "gptimage2", "elss", "tokshub"} {
		if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/api/settings", adminHeaders(), []byte(mustP8JSON(map[string]any{
			"channels": map[string]any{deletedCh: map[string]any{"enabled": true}},
		})), "application/json"); c != http.StatusBadRequest {
			t.Fatalf("POST /api/settings for deleted channel %s = %d, want 400", deletedCh, c)
		}
		if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/api/accounts", adminHeaders(), []byte(mustP8JSON(map[string]any{
			"accounts": []map[string]any{{"source_type": deletedCh, "access_token": "legacy-tok"}},
		})), "application/json"); c != http.StatusBadRequest {
			t.Fatalf("POST /api/accounts for deleted channel %s = %d, want 400", deletedCh, c)
		}
	}

	// 导入三渠道四线路已有账号（均绑定强制代理 group:p8-warp）
	if c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/accounts", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"accounts": []map[string]any{
			{
				"email":         "web-line@p8.test",
				"source_type":   "chatgpt",
				"line":          "web",
				"access_token":  webExpiredTok,
				"refresh_token": webRefreshTok,
				"proxy":         "group:p8-warp",
			},
			{
				"email":        "codex-line@p8.test",
				"source_type":  "chatgpt",
				"line":         "codex",
				"access_token": codexTok,
				"proxy":        "group:p8-warp",
			},
			{
				"email":         "vivify@p8.test",
				"source_type":   "vivify",
				"session_token": vivifySess,
				"proxy":         "group:p8-warp",
			},
			{
				"source_type":       "igly",
				"session_token":     iglySess,
				"remaining_credits": 0,
				"proxy":             "group:p8-warp",
			},
		},
	})), "application/json"); c != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d: %s", c, string(b))
	}

	// 核对 Vivify 未被旧 Firefly 逻辑篡改来源，且无邮箱的 igly 获得稳定不透明 token:<10hex> ID
	_, _, accListRaw := doReq(http.MethodGet, inst.BaseURL, "/api/accounts", adminHeaders(), nil, "")
	var accListResp struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(accListRaw, &accListResp); err != nil || len(accListResp.Items) != 4 {
		t.Fatalf("GET /api/accounts count = %d err=%v body=%s", len(accListResp.Items), err, string(accListRaw))
	}
	var allAccIDs []string
	var webAccID string
	var sawVivify, sawIglyTokenID bool
	for _, item := range accListResp.Items {
		id, _ := item["id"].(string)
		st, _ := item["source_type"].(string)
		em, _ := item["email"].(string)
		if id == "" {
			t.Fatalf("account missing opaque id: %v", item)
		}
		allAccIDs = append(allAccIDs, id)
		if em == "web-line@p8.test" {
			webAccID = id
		}
		if st == "vivify" {
			sawVivify = true
		}
		if st == "igly" && strings.HasPrefix(id, "token:") {
			sawIglyTokenID = true
		}
	}
	if !sawVivify || !sawIglyTokenID || webAccID == "" {
		t.Fatalf("expected vivify source_type preserved, webAccID, and igly opaque token:<hex> id, got items=%s", string(accListRaw))
	}

	// POST /api/accounts/update 传入已删除渠道 channel_id 必须 400 拒绝（AC11）
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/api/accounts/update", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"id":         webAccID,
		"channel_id": "firefly",
	})), "application/json"); c != http.StatusBadRequest {
		t.Fatalf("POST /api/accounts/update with deleted channel_id=firefly = %d, want 400", c)
	}

	// 执行已有账号 OAuth 续期与全渠道远端额度探测（含 igly credits.getBalance 贯通）
	if c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/accounts/refresh", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"ids": []string{webAccID},
	})), "application/json"); c != http.StatusOK {
		t.Fatalf("POST /api/accounts/refresh = %d: %s", c, string(b))
	}
	if c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/accounts/probe", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"ids": allAccIDs,
	})), "application/json"); c != http.StatusOK {
		t.Fatalf("POST /api/accounts/probe = %d: %s", c, string(b))
	}
	if iglyProbeHits.Load() < 1 {
		t.Fatal("expected POST /api/accounts/probe to reach igly /api/trpc/credits.getBalance via Go ProbeRefresher")
	}

	// ---- 4. 身份隔离、两把按渠道授权的独立 API Key、四线路生图/编辑、图库归属隔离与轮换/停用（AC3 / AC9 / AC11–AC13） ----
	// 管理员会话严禁调用 /v1/models
	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, "/v1/models", adminHeaders(), nil, ""); c != http.StatusUnauthorized {
		t.Fatalf("admin cookie on GET /v1/models = %d, want 401", c)
	}

	createScopedKey := func(name string, channels []string, routes []string) (id string, secret string) {
		t.Helper()
		payload := map[string]any{
			"name":             name,
			"allowed_channels": channels,
		}
		if len(routes) > 0 {
			payload["allowed_routes"] = routes
		}
		c, _, b := doReq(http.MethodPost, inst.BaseURL, "/api/keys", adminHeaders(), []byte(mustP8JSON(payload)), "application/json")
		if c != http.StatusOK {
			t.Fatalf("POST /api/keys (%s) = %d: %s", name, c, string(b))
		}
		var resp struct {
			Key     string         `json:"key"`
			Summary map[string]any `json:"item"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Key == "" {
			var alt map[string]any
			_ = json.Unmarshal(b, &alt)
			if k, ok := alt["plaintext_key"].(string); ok {
				resp.Key = k
			}
			if item, ok := alt["key_item"].(map[string]any); ok && resp.Summary == nil {
				resp.Summary = item
			}
			if resp.Summary == nil {
				resp.Summary = alt
			}
		}
		id, _ = resp.Summary["id"].(string)
		if id == "" {
			var flat map[string]any
			_ = json.Unmarshal(b, &flat)
			id, _ = flat["id"].(string)
			if id == "" {
				if sub, ok := flat["api_key"].(map[string]any); ok {
					id, _ = sub["id"].(string)
				}
			}
		}
		if id == "" || resp.Key == "" {
			t.Fatalf("unexpected /api/keys create response: %s", string(b))
		}
		return id, resp.Key
	}

	keyAID, keyASecret := createScopedKey("KeyA-ChatGPT", []string{"chatgpt"}, nil)
	_, keyAWebSecret := createScopedKey("KeyA-ChatGPT-Web", []string{"chatgpt"}, []string{"web"})
	_, keyACodexSecret := createScopedKey("KeyA-ChatGPT-Codex", []string{"chatgpt"}, []string{"codex"})
	keyBID, keyBSecret := createScopedKey("KeyB-VivifyIgly", []string{"vivify", "igly"}, nil)
	allSecrets = append(allSecrets, keyASecret, keyAWebSecret, keyACodexSecret, keyBSecret)

	// GET /api/keys 严禁再次回显明文密钥；业务 API Key 严禁登录管理台或调 /api/*
	_, _, listKeysRaw := doReq(http.MethodGet, inst.BaseURL, "/api/keys", adminHeaders(), nil, "")
	if strings.Contains(string(listKeysRaw), keyASecret) || strings.Contains(string(listKeysRaw), keyBSecret) {
		t.Fatalf("GET /api/keys leaked plaintext API key!")
	}
	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, "/api/keys", map[string]string{"Authorization": "Bearer " + keyASecret}, nil, ""); c != http.StatusUnauthorized {
		t.Fatalf("API key on GET /api/keys = %d, want 401", c)
	}
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/auth/login", map[string]string{"Origin": inst.BaseURL}, []byte(mustP8JSON(map[string]any{"password": keyASecret})), "application/json"); c != http.StatusUnauthorized {
		t.Fatalf("API key used as admin password on /auth/login = %d, want 401", c)
	}

	// /v1/models 按密钥渠道范围严格过滤
	_, _, modelsARaw := doReq(http.MethodGet, inst.BaseURL, "/v1/models", map[string]string{"Authorization": "Bearer " + keyASecret}, nil, "")
	if !strings.Contains(string(modelsARaw), `"gpt-image-2.6"`) ||
		strings.Contains(string(modelsARaw), `"vivify-`) || strings.Contains(string(modelsARaw), `"igly-`) {
		t.Fatalf("KeyA /v1/models scope mismatch: %s", string(modelsARaw))
	}
	_, _, modelsBRaw := doReq(http.MethodGet, inst.BaseURL, "/v1/models", map[string]string{"Authorization": "Bearer " + keyBSecret}, nil, "")
	if !strings.Contains(string(modelsBRaw), `"vivify-gpt-image-2"`) || !strings.Contains(string(modelsBRaw), `"igly-gpt-image-2"`) ||
		strings.Contains(string(modelsBRaw), `"gpt-image-2.6"`) {
		t.Fatalf("KeyB /v1/models scope mismatch: %s", string(modelsBRaw))
	}

	// 跨渠道越权调用 403 且 0 出站；已删渠道或未知模型 400 unknown_model 且 0 出站（绝不回落 chatgpt）
	beforeHits := upstream.Count()
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{"Authorization": "Bearer " + keyASecret}, []byte(`{"model":"vivify-gpt-image-2","prompt":"cross scope"}`), "application/json"); c != http.StatusForbidden {
		t.Fatalf("KeyA calling vivify = %d, want 403", c)
	}
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{"Authorization": "Bearer " + keyBSecret}, []byte(`{"model":"gpt-image-2.6","prompt":"cross scope"}`), "application/json"); c != http.StatusForbidden {
		t.Fatalf("KeyB calling chatgpt = %d, want 403", c)
	}
	for _, invalidModel := range []string{"firefly-image-3", "gptimage2-v1", "elss-flux", "tokshub-sdxl", "sora-2", "unknown-vendor-x"} {
		if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{"Authorization": "Bearer " + keyASecret}, []byte(mustP8JSON(map[string]any{
			"model":  invalidModel,
			"prompt": "must reject before account selection",
		})), "application/json"); c != http.StatusBadRequest {
			t.Fatalf("invalid/deleted model %s = %d, want 400", invalidModel, c)
		}
	}
	if upstream.Count() != beforeHits {
		t.Fatalf("unauthorized or unknown models triggered %d outbound requests, want 0", upstream.Count()-beforeHits)
	}

	// 四条执行线路文生图 + ChatGPT 双线路参考图&Mask 编辑 + Vivify/igly 编辑 400 零出站
	callGenURL := func(apiKey, model, prompt string) string {
		t.Helper()
		c, _, b := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
			"Authorization": "Bearer " + apiKey,
		}, []byte(mustP8JSON(map[string]any{
			"model":           model,
			"prompt":          prompt,
			"n":               1,
			"size":            "1024x1024",
			"response_format": "url",
		})), "application/json")
		if c != http.StatusOK {
			t.Fatalf("POST /v1/images/generations (%s) = %d: %s", model, c, string(b))
		}
		var out struct {
			Data []struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if err := json.Unmarshal(b, &out); err != nil || len(out.Data) != 1 || out.Data[0].URL == "" {
			t.Fatalf("unexpected generation response for %s: %s", model, string(b))
		}
		u := out.Data[0].URL
		if idx := strings.Index(u, "/images/"); idx >= 0 {
			return u[idx:]
		}
		return u
	}

	buildMultipartEdit := func(model, prompt string, imgBytes, mskBytes []byte) ([]byte, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("model", model)
		_ = mw.WriteField("prompt", prompt)
		_ = mw.WriteField("response_format", "b64_json")
		ih := make(textproto.MIMEHeader)
		ih.Set("Content-Disposition", `form-data; name="image"; filename="ref.png"`)
		ih.Set("Content-Type", "image/png")
		ip, _ := mw.CreatePart(ih)
		_, _ = ip.Write(imgBytes)
		if len(mskBytes) > 0 {
			mh := make(textproto.MIMEHeader)
			mh.Set("Content-Disposition", `form-data; name="mask"; filename="mask.png"`)
			mh.Set("Content-Type", "image/png")
			mp, _ := mw.CreatePart(mh)
			_, _ = mp.Write(mskBytes)
		}
		_ = mw.Close()
		return buf.Bytes(), mw.FormDataContentType()
	}

	proxyHitsBeforeMedia := len(proxySrv.Records())
	webImgPath := callGenURL(keyAWebSecret, "gpt-image-2.6", "a serene lighthouse on ChatGPT Web")
	codexImgPath := callGenURL(keyACodexSecret, "gpt-image-2.6", "a serene lighthouse on ChatGPT Codex")
	vivifyImgPath := callGenURL(keyBSecret, "vivify-gpt-image-2", "a serene lighthouse on Vivify")
	iglyImgPath := callGenURL(keyBSecret, "igly-gpt-image-2", "a serene lighthouse on igly")
	if webImgPath == "" || codexImgPath == "" || vivifyImgPath == "" || iglyImgPath == "" {
		t.Fatal("expected non-empty /images/* paths across all 4 execution lines")
	}

	// 核验跨密钥 Idempotency-Key 隔离、同参重放 0 出站与改参重放 409（AC7 / AC9）
	sharedIdemKey := "p8-shared-idem-key-1"
	cIdemA1, _, bIdemA1 := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keyASecret,
		"Idempotency-Key": sharedIdemKey,
	}, []byte(`{"model":"gpt-image-2.6","prompt":"keyA scoped idempotency","response_format":"url"}`), "application/json")
	if cIdemA1 != http.StatusOK {
		t.Fatalf("KeyA initial idem request = %d: %s", cIdemA1, string(bIdemA1))
	}
	hitsBeforeReplayA := upstream.Count()
	cIdemA2, _, bIdemA2 := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keyASecret,
		"Idempotency-Key": sharedIdemKey,
	}, []byte(`{"model":"gpt-image-2.6","prompt":"keyA scoped idempotency","response_format":"url"}`), "application/json")
	if cIdemA2 != http.StatusOK || upstream.Count() != hitsBeforeReplayA || string(bIdemA1) != string(bIdemA2) {
		t.Fatalf("KeyA exact idem replay = %d upstreamDelta=%d", cIdemA2, upstream.Count()-hitsBeforeReplayA)
	}
	cIdemAConflict, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keyASecret,
		"Idempotency-Key": sharedIdemKey,
	}, []byte(`{"model":"gpt-image-2.6","prompt":"keyA DIFFERENT prompt","response_format":"url"}`), "application/json")
	if cIdemAConflict != http.StatusConflict {
		t.Fatalf("KeyA mutated idem replay = %d, want 409", cIdemAConflict)
	}
	cIdemB1, _, bIdemB1 := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keyBSecret,
		"Idempotency-Key": sharedIdemKey,
	}, []byte(`{"model":"vivify-gpt-image-2","prompt":"keyB independent idempotency","response_format":"url"}`), "application/json")
	if cIdemB1 != http.StatusOK {
		t.Fatalf("KeyB independent same Idempotency-Key = %d: %s", cIdemB1, string(bIdemB1))
	}

	for _, tc := range []struct {
		label string
		key   string
	}{
		{label: "web", key: keyAWebSecret},
		{label: "codex", key: keyACodexSecret},
	} {
		mpBody, mpCT := buildMultipartEdit("gpt-image-2.6", "replace left half sky ("+tc.label+")", refPNG, maskPNG)
		ec, _, eb := doReq(http.MethodPost, inst.BaseURL, "/v1/images/edits", map[string]string{
			"Authorization": "Bearer " + tc.key,
		}, mpBody, mpCT)
		if ec != http.StatusOK || !strings.Contains(string(eb), `"b64_json"`) {
			t.Fatalf("POST /v1/images/edits (%s) = %d: %s", tc.label, ec, string(eb))
		}
	}

	// Vivify 与 igly 必须拒绝 /v1/images/edits 且 0 出站（AC13）
	hitsBeforeUnsupportedEdits := upstream.Count()
	for _, unsupportedEditModel := range []string{"vivify-gpt-image-2", "igly-gpt-image-2"} {
		mpBody, mpCT := buildMultipartEdit(unsupportedEditModel, "edit unsupported", refPNG, nil)
		ec, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/edits", map[string]string{
			"Authorization": "Bearer " + keyBSecret,
		}, mpBody, mpCT)
		if ec != http.StatusBadRequest {
			t.Fatalf("POST /v1/images/edits (%s) = %d, want 400", unsupportedEditModel, ec)
		}
	}
	if upstream.Count() != hitsBeforeUnsupportedEdits {
		t.Fatalf("unsupported vivify/igly edits made %d upstream hits, want 0", upstream.Count()-hitsBeforeUnsupportedEdits)
	}
	if len(proxySrv.Records()) <= proxyHitsBeforeMedia {
		t.Fatal("expected all outbound media requests to traverse MockProxy")
	}

	// 核验 /images/* 归属隔离（匿名 401、其他 Key 403/404、所属 Key 200、管理员会话 200）
	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, webImgPath, nil, nil, ""); c != http.StatusUnauthorized {
		t.Fatalf("anonymous GET %s = %d, want 401", webImgPath, c)
	}
	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, webImgPath, map[string]string{"Authorization": "Bearer " + keyBSecret}, nil, ""); c != http.StatusForbidden && c != http.StatusNotFound {
		t.Fatalf("KeyB GET KeyA image %s = %d, want 403/404", webImgPath, c)
	}
	if c, h, b := doReq(http.MethodGet, inst.BaseURL, webImgPath, map[string]string{"Authorization": "Bearer " + keyAWebSecret}, nil, ""); c != http.StatusOK || !bytes.Equal(b, webPNG) || !strings.Contains(h.Get("Content-Type"), "image/png") {
		t.Fatalf("KeyAWeb GET own image = %d len=%d ct=%q", c, len(b), h.Get("Content-Type"))
	}
	if c, _, b := doReq(http.MethodGet, inst.BaseURL, webImgPath, adminHeaders(), nil, ""); c != http.StatusOK || !bytes.Equal(b, webPNG) {
		t.Fatalf("Admin GET KeyA image = %d len=%d", c, len(b))
	}

	// 轮换 KeyB 并验证旧密钥立即 401、新密钥生效且保留稳定 ID 与累计用量，停用后立即 401（AC9）
	rotC, _, rotB := doReq(http.MethodPost, inst.BaseURL, "/api/keys/"+keyBID+"/rotate", adminHeaders(), []byte(`{}`), "application/json")
	if rotC != http.StatusOK {
		t.Fatalf("rotate KeyB = %d: %s", rotC, string(rotB))
	}
	var rotParsed map[string]any
	_ = json.Unmarshal(rotB, &rotParsed)
	newKeyBSecret, _ := rotParsed["key"].(string)
	if newKeyBSecret == "" {
		newKeyBSecret, _ = rotParsed["plaintext_key"].(string)
	}
	if newKeyBSecret == "" || newKeyBSecret == keyBSecret {
		t.Fatalf("rotate KeyB did not issue new key: %s", string(rotB))
	}
	allSecrets = append(allSecrets, newKeyBSecret)

	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, "/v1/models", map[string]string{"Authorization": "Bearer " + keyBSecret}, nil, ""); c != http.StatusUnauthorized {
		t.Fatalf("old rotated KeyB on /v1/models = %d, want 401", c)
	}
	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, "/v1/models", map[string]string{"Authorization": "Bearer " + newKeyBSecret}, nil, ""); c != http.StatusOK {
		t.Fatalf("new rotated KeyB on /v1/models = %d, want 200", c)
	}
	if c, _, b := doReq(http.MethodPatch, inst.BaseURL, "/api/keys/"+keyBID, adminHeaders(), []byte(`{"enabled":false}`), "application/json"); c != http.StatusOK {
		t.Fatalf("disable KeyB = %d: %s", c, string(b))
	}
	if c, _, _ := doReq(http.MethodGet, inst.BaseURL, "/v1/models", map[string]string{"Authorization": "Bearer " + newKeyBSecret}, nil, ""); c != http.StatusUnauthorized {
		t.Fatalf("disabled KeyB on /v1/models = %d, want 401", c)
	}
	_ = keyAID

	// ---- 5. 管理员单图诊断测试（强制确认额度消耗、返回耗时与线路、用量独立隔离）（AC5） ----
	hitsBeforeUnconfirmedDiag := upstream.Count()
	if c, _, _ := doReq(http.MethodPost, inst.BaseURL, "/api/diagnostics/images", adminHeaders(), []byte(`{"model":"gpt-image-2.6","prompt":"unconfirmed"}`), "application/json"); c != http.StatusBadRequest {
		t.Fatalf("unconfirmed diagnostic = %d, want 400", c)
	}
	if upstream.Count() != hitsBeforeUnconfirmedDiag {
		t.Fatal("unconfirmed diagnostic must make 0 upstream calls")
	}

	diagC, _, diagB := doReq(http.MethodPost, inst.BaseURL, "/api/diagnostics/images", adminHeaders(), []byte(mustP8JSON(map[string]any{
		"model":                     "gpt-image-2.6",
		"prompt":                    "admin diagnostic single image",
		"confirm_quota_consumption": true,
	})), "application/json")
	if diagC != http.StatusOK || !strings.Contains(string(diagB), `"elapsed_ms"`) || !strings.Contains(string(diagB), `"admin_diagnostic"`) {
		t.Fatalf("POST /api/diagnostics/images = %d: %s", diagC, string(diagB))
	}

	// ---- 6. 明确拒绝不重提、提交后断连 pending_verification、真实进程重启恢复与代理故障 503 零直连（AC6 / AC7） ----
	rejectConvHits.Store(0)
	rejC, _, rejB := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + keyAWebSecret,
	}, []byte(`{"model":"gpt-image-2.6","prompt":"TRIGGER_EXPLICIT_CONTENT_REJECT"}`), "application/json")
	if rejC != http.StatusBadRequest || rejectConvHits.Load() != 1 {
		t.Fatalf("explicit content rejection = %d hits=%d body=%s, want 400 and 1 hit (no failover)", rejC, rejectConvHits.Load(), string(rejB))
	}

	dropConvHits.Store(0)
	dropC, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keyAWebSecret,
		"Idempotency-Key": "p8-idem-uncertain-1",
	}, []byte(`{"model":"gpt-image-2.6","prompt":"TRIGGER_MID_STREAM_DROP"}`), "application/json")
	if dropC < 500 || dropConvHits.Load() != 1 {
		t.Fatalf("mid-stream drop = %d hits=%d, want 5xx uncertain and exactly 1 upstream hit", dropC, dropConvHits.Load())
	}

	// 相同幂等键重放必须拦截且绝不再次出站提交
	replayC, _, _ := doReq(http.MethodPost, inst.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization":   "Bearer " + keyAWebSecret,
		"Idempotency-Key": "p8-idem-uncertain-1",
	}, []byte(`{"model":"gpt-image-2.6","prompt":"TRIGGER_MID_STREAM_DROP"}`), "application/json")
	if replayC != http.StatusConflict || dropConvHits.Load() != 1 {
		t.Fatalf("replay of pending_verification = %d hits=%d, want 409 and still 1 hit", replayC, dropConvHits.Load())
	}

	// 停止当前进程/实例并在原目录重启第二个实例：验证 PBKDF2 密码持久化与 RecoverOnStartup 待核验恢复
	inst.Stop()
	inst2 := startP8Instance(t, binPath, webRoot, configPath, dataDir, backupDir, versionFile, nil)
	adminCookie, csrf = loginAdmin(inst2.BaseURL, upgradedAdminPass)
	adminHeaders2 := func() map[string]string {
		return map[string]string{
			"Cookie":       adminCookie,
			"Origin":       inst2.BaseURL,
			"X-CSRF-Token": csrf,
		}
	}

	pvC, _, pvB := doReq(http.MethodGet, inst2.BaseURL, "/api/diagnostics/pending-verifications", adminHeaders2(), nil, "")
	if pvC != http.StatusOK {
		t.Fatalf("GET /api/diagnostics/pending-verifications after restart = %d: %s", pvC, string(pvB))
	}
	var pvList struct {
		Items []struct {
			TaskID          string `json:"task_id"`
			ChannelID       string `json:"channel_id"`
			Status          string `json:"status"`
			ResolutionToken string `json:"resolution_token"`
		} `json:"items"`
	}
	if err := json.Unmarshal(pvB, &pvList); err != nil || len(pvList.Items) != 1 || pvList.Items[0].Status != "pending_verification" || pvList.Items[0].ChannelID != "chatgpt" || pvList.Items[0].ResolutionToken == "" {
		t.Fatalf("expected 1 recovered pending_verification item with resolution_token after restart, got: %s", string(pvB))
	}
	if strings.Contains(string(pvB), "p8-idem-uncertain-1") {
		t.Fatalf("pending_verification response must not leak raw idempotency_key: %s", string(pvB))
	}
	resolvePayload := mustP8JSON(map[string]any{
		"action":           "confirm_failed",
		"resolution_token": pvList.Items[0].ResolutionToken,
		"reason":           "verified upstream not billed",
	})
	if resC, _, resB := doReq(http.MethodPost, inst2.BaseURL, "/api/diagnostics/pending-verifications/"+pvList.Items[0].TaskID+"/resolve", adminHeaders2(), []byte(resolvePayload), "application/json"); resC != http.StatusOK {
		t.Fatalf("resolve pending_verification = %d: %s", resC, string(resB))
	}

	// ---- 7. 同版本快照备份导出（jovemage-v2）与全新隔离目录恢复 + 第三个实例启动验证（AC4） ----
	bkC, _, bkB := doReq(http.MethodPost, inst2.BaseURL, "/api/backups", adminHeaders2(), []byte(`{}`), "application/json")
	if bkC != http.StatusOK {
		t.Fatalf("POST /api/backups = %d: %s", bkC, string(bkB))
	}
	var bkCreated struct {
		Item struct {
			ID       string `json:"id"`
			FileName string `json:"file_name"`
		} `json:"item"`
	}
	if err := json.Unmarshal(bkB, &bkCreated); err != nil || bkCreated.Item.ID == "" {
		t.Fatalf("unexpected backup create response: %s", string(bkB))
	}

	// 恢复到当前在用目录必须 409 拒绝
	if c, _, _ := doReq(http.MethodPost, inst2.BaseURL, "/api/backups/restore", adminHeaders2(), []byte(mustP8JSON(map[string]any{
		"id":              bkCreated.Item.ID,
		"target_data_dir": dataDir,
	})), "application/json"); c != http.StatusConflict {
		t.Fatalf("restore into active dataDir = %d, want 409", c)
	}

	restoreRoot := t.TempDir()
	restoredDataDir := filepath.Join(restoreRoot, "restored_data")
	restoredCfgPath := filepath.Join(restoreRoot, "restored_config.json")
	restC, _, restB := doReq(http.MethodPost, inst2.BaseURL, "/api/backups/restore", adminHeaders2(), []byte(mustP8JSON(map[string]any{
		"id":                 bkCreated.Item.ID,
		"target_data_dir":    restoredDataDir,
		"target_config_path": restoredCfgPath,
	})), "application/json")
	if restC != http.StatusOK || !strings.Contains(string(restB), `"jovemage-v2"`) {
		t.Fatalf("POST /api/backups/restore = %d: %s", restC, string(restB))
	}

	// 关闭模拟代理后验证强制代理请求立即 503 且上游 0 直连命中（AC6）
	proxySrv.Close()
	hitsBeforeProxyDown := upstream.Count()
	downC, _, downB := doReq(http.MethodPost, inst2.BaseURL, "/v1/images/generations", map[string]string{
		"Authorization": "Bearer " + keyASecret,
	}, []byte(`{"model":"gpt-image-2.6","prompt":"must fail 503 when proxy down"}`), "application/json")
	if downC != http.StatusServiceUnavailable || upstream.Count() != hitsBeforeProxyDown {
		t.Fatalf("proxy outage = %d upstreamDelta=%d body=%s, want 503 and 0 direct hits", downC, upstream.Count()-hitsBeforeProxyDown, string(downB))
	}
	inst2.Stop()

	// 在恢复出的全新目录启动第三个独立实例，验证账号、密钥、密码哈希与状态完整可用
	inst3 := startP8Instance(t, binPath, webRoot, restoredCfgPath, restoredDataDir, filepath.Join(restoreRoot, "backups3"), versionFile, nil)
	adminCookie3, csrf3 := loginAdmin(inst3.BaseURL, upgradedAdminPass)
	if c, _, _ := doReq(http.MethodGet, inst3.BaseURL, "/v1/models", map[string]string{"Authorization": "Bearer " + keyASecret}, nil, ""); c != http.StatusOK {
		t.Fatalf("restored instance KeyA /v1/models = %d, want 200", c)
	}
	if c, _, b := doReq(http.MethodGet, inst3.BaseURL, "/api/accounts", map[string]string{
		"Cookie":       adminCookie3,
		"Origin":       inst3.BaseURL,
		"X-CSRF-Token": csrf3,
	}, nil, ""); c != http.StatusOK || !strings.Contains(string(b), `"vivify@p8.test"`) {
		t.Fatalf("restored instance GET /api/accounts = %d: %s", c, string(b))
	}
	inst3.Stop()

	// ---- 8. 全链路 HTTP 响应与磁盘文件零凭据泄露及零 register.json 残留审计 ----
	for _, entry := range capturedBodies {
		testkit.AssertNoSecrets(t, "HTTP response", entry, allSecrets...)
	}
	for _, dirToAudit := range []string{dataDir, restoredDataDir} {
		if _, statErr := os.Stat(filepath.Join(dirToAudit, "register.json")); !os.IsNotExist(statErr) {
			t.Fatalf("register.json must never exist in fresh install dir %s", dirToAudit)
		}
		for _, auditFile := range []string{"auth_keys.json", "logs.jsonl", "channel_usage.json", "image_tasks.json", "image_index.json"} {
			p := filepath.Join(dirToAudit, auditFile)
			if raw, readErr := os.ReadFile(p); readErr == nil {
				testkit.AssertNoSecrets(t, p, string(raw), allSecrets...)
			}
		}
	}
	if restoredCfgRaw, readErr := os.ReadFile(restoredCfgPath); readErr == nil {
		testkit.AssertNoSecrets(t, restoredCfgPath, string(restoredCfgRaw), initialAdminPass, upgradedAdminPass)
	}
}
