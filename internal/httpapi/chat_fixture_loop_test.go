package httpapi

// Track A — ChatGPT 本地业务主链「真实端到端」闭环（HTTP handler 级）。
//
// 本文件把 /v1/chat/completions 与 /v1/messages 完整 HTTP 闭环接到本地 Python
// golden fixture（scripts/chatgpt_upstream_fixture.py），不再使用进程内 fake upstream，
// 从而冻结真实上游契约：非流式 200、多帧 SSE 顺序（含 patch 空格保真与
// server_ste_metadata 事件）、取消后不再收到后续帧或 [DONE]、错误状态码/envelope、
// 以及响应与 ledger 的脱敏。
//
// 链路（默认，in-process bridge helper）：
//
//	/v1/chat/completions 或 /v1/messages
//	  → auth / channel scope / model resolution
//	  → chatAttemptCoordinator + AccountPool（fake account tok-shadow）
//	  → chatgpt.Plugin.Complete/Stream（StreamConversation）
//	  → transport.HTTPBridge（NDJSON 桥协议客户端）
//	  → fakeBridgeHelper（本包 chat_loop_test.go 的协议级 helper，转发到 fixture）
//	  → scripts/chatgpt_upstream_fixture.py（Python golden fixture 子进程）
//	  → conversation parser → OpenAI/Anthropic 投影 → 最终响应/SSE/取消/错误
//
// TestChatFixtureLoopThroughRealBridge 额外接入真实 scripts/curl_cffi_bridge.py
// 子进程（跳过条件：python/curl_cffi 不可用），证明迁移期完整传输链在 handler 级
// 也能闭环。
//
// 约束：只使用 loopback Python fixture + loopback HTTP；不访问真实外网；不运行
// Docker/数据库；不打开任何 Go flag；不修改产品代码。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// ---------------------------------------------------------------------------
// python / fixture / bridge 子进程发现
// ---------------------------------------------------------------------------

func chatFixtureRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("repo root (go.mod) not found from %s", dir)
		}
		dir = parent
	}
}

func chatFixturePython(t *testing.T, root string) string {
	t.Helper()
	if p := os.Getenv("PYTHON"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	candidates := []string{
		filepath.Join(root, ".venv", "Scripts", "python.exe"),
		filepath.Join(root, ".venv", "bin", "python"),
		"python",
		"python3",
	}
	for _, candidate := range candidates {
		if strings.Contains(candidate, string(os.PathSeparator)) {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
			continue
		}
		if resolved, err := exec.LookPath(candidate); err == nil {
			return resolved
		}
	}
	t.Skip("python executable not found; skipping ChatGPT real-fixture loop test")
	return ""
}

type chatFixtureProc struct {
	baseURL string
	cmd     *exec.Cmd
}

// chatStartFixture 启动 scripts/chatgpt_upstream_fixture.py，读取 stdout 的
// `{"host":...,"port":...}` 行，返回可访问的 base URL。`--scenario` 设置 fixture
// 的 default_scenario，这样 client 请求 /backend-api/conversation（无 scenario
// 查询参数）即命中该场景。
func chatStartFixture(t *testing.T, scenario string) *chatFixtureProc {
	t.Helper()
	root := chatFixtureRoot(t)
	python := chatFixturePython(t, root)
	cmd := exec.Command(python, filepath.Join("scripts", "chatgpt_upstream_fixture.py"), "--port", "0", "--scenario", scenario)
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("fixture stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fixture: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		if readErr != nil {
			errCh <- readErr
			return
		}
		lineCh <- strings.TrimSpace(line)
	}()
	var line string
	select {
	case line = <-lineCh:
	case readErr := <-errCh:
		t.Fatalf("read fixture stdout: %v", readErr)
	case <-time.After(5 * time.Second):
		t.Fatal("fixture did not report its port in time")
	}
	var info struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if err := json.Unmarshal([]byte(line), &info); err != nil || info.Port == 0 {
		t.Fatalf("fixture stdout line %q: %v", line, err)
	}
	return &chatFixtureProc{
		baseURL: fmt.Sprintf("http://%s:%d", info.Host, info.Port),
		cmd:     cmd,
	}
}

func chatFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func chatWaitForTCP(t *testing.T, host string, port int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("tcp %s:%d did not accept connections", host, port)
}

// chatStartBridge 启动真实 scripts/curl_cffi_bridge.py 子进程，等待其监听。
func chatStartBridge(t *testing.T, root, python string, port int) {
	t.Helper()
	cmd := exec.Command(
		python, filepath.Join("scripts", "curl_cffi_bridge.py"),
		"--host", "127.0.0.1", "--port", fmt.Sprintf("%d", port),
		"--token", "fixture-bridge-token",
	)
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start bridge: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	chatWaitForTCP(t, "127.0.0.1", port, 5*time.Second)
}

// ---------------------------------------------------------------------------
// handler 装配：HTTPBridge + fakeBridgeHelper（转发到真实 fixture）
// ---------------------------------------------------------------------------

// chatFixtureLoopHandler 组装完整 handler：真实 HTTPBridge + 本包协议级 bridge
// helper + 真实 Python fixture（scenario=mode）。ledger 非 nil 时注入，供脱敏断言。
// 返回 *Server，调用方用 .Handler() 发请求，并可读取 .Accounts/.Ledger 断言。
func chatFixtureLoopHandler(t *testing.T, mode string, ledger *usage.Ledger) *Server {
	t.Helper()
	f := chatStartFixture(t, mode)
	bridge := httptest.NewServer(fakeBridgeHelper(f.baseURL, "fixture-bridge-secret"))
	t.Cleanup(bridge.Close)
	provider := chatgpt.New(transport.NewHTTPBridge(transport.HTTPBridgeOptions{
		Endpoint:       bridge.URL,
		AuthToken:      "fixture-bridge-secret",
		AllowedTargets: []string{"chatgpt.com"},
	}))
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "messages": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewServer(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      storage.Memory{},
		ChatProvider: provider,
		Accounts:     shadowTestPool("tok-shadow"),
		Ledger:       ledger,
	})
}

func doChatFixture(t *testing.T, server *Server, method, path string, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

// ---------------------------------------------------------------------------
// 真实端到端：非流式 / SSE / Anthropic / blocked / 错误 / 取消
// ---------------------------------------------------------------------------

// TestChatFixtureLoopNonStreamText 通过真实 Python fixture 证明非流式 200 与
// golden 文本/会话 ID，并扫描响应与 ledger 不泄 credential。
func TestChatFixtureLoopNonStreamText(t *testing.T) {
	ledger := usage.NewLedger()
	handler := chatFixtureLoopHandler(t, "text_ok", ledger)
	rec := doChatFixture(t, handler, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-5","messages":[{"role":"user","content":"hello"}]}`,
		map[string]string{"Authorization": "Bearer test-auth"})
	if rec.Code != http.StatusOK {
		t.Fatalf("non-stream status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "chat.completion" {
		t.Fatalf("object = %#v", payload["object"])
	}
	content := payload["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if content != "Hello from ChatGPT fixture" {
		t.Fatalf("content = %#v", content)
	}
	if id := payload["id"]; id == "" || id == nil {
		t.Fatalf("missing completion id: %#v", payload)
	}

	// 响应不泄露账号 token。
	if text := rec.Body.String(); strings.Contains(text, "tok-shadow") || strings.Contains(text, "Bearer") {
		t.Fatalf("response leaked credential: %s", text)
	}
	// ledger 记录了 chat success，且不泄露 token。
	entries := ledger.All()
	if len(entries) != 1 {
		t.Fatalf("ledger entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Action != usage.ActionChat || entry.Result != usage.ResultSuccess || entry.Channel != chatgpt.ChannelID {
		t.Fatalf("ledger entry = %+v", entry)
	}
	raw, _ := json.Marshal(entry)
	if strings.Contains(string(raw), "tok-shadow") || strings.Contains(string(raw), "Bearer") {
		t.Fatalf("ledger leaked credential: %s", raw)
	}
	assertPoolIdle(t, handler.Accounts)
}

// TestChatFixtureLoopSSEOrdering 通过真实 fixture 的 sse_ok 场景冻结多帧 SSE 顺序：
// 两帧 patch delta 的空格必须保真（"Hello, " + "from the SSE fixture"），
// server_ste_metadata 被解析为内部事件但不产生下游文本，最后恰好一个 [DONE]。
func TestChatFixtureLoopSSEOrdering(t *testing.T) {
	handler := chatFixtureLoopHandler(t, "sse_ok", nil)
	rec := doChatFixture(t, handler, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"Authorization": "Bearer test-auth"})
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, ": stream-open\n\n") {
		t.Fatalf("missing stream-open: %q", body)
	}
	if !strings.Contains(body, `"content":"Hello, "`) {
		t.Fatalf("first patch delta must preserve trailing space: %q", body)
	}
	if !strings.Contains(body, `"content":"from the SSE fixture"`) {
		t.Fatalf("second patch delta missing: %q", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("stream must end with exactly one [DONE]: %q", body)
	}
	if strings.Count(body, "data: [DONE]") != 1 {
		t.Fatalf("stream must contain exactly one [DONE]: %q", body)
	}
	// server_ste_metadata 不产生文本 delta；"Hello, " 后直接是 "from the SSE fixture"。
	if idx := strings.Index(body, `"content":"Hello, "`); idx < 0 || strings.Index(body, `"content":"from the SSE fixture"`) < idx {
		t.Fatalf("delta order wrong: %q", body)
	}
	if text := rec.Body.String(); strings.Contains(text, "tok-shadow") || strings.Contains(text, "Bearer") {
		t.Fatalf("stream leaked credential: %s", text)
	}
}

// TestChatFixtureLoopMessagesStream 通过真实 fixture 的 sse_ok 场景冻结 Anthropic
// 流式投影：不出现 [DONE]，文本按顺序累加为 "Hello, from the SSE fixture"。
func TestChatFixtureLoopMessagesStream(t *testing.T) {
	handler := chatFixtureLoopHandler(t, "sse_ok", nil)
	rec := doChatFixture(t, handler, http.MethodPost, "/v1/messages",
		`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"x-api-key": "test-auth"})
	if rec.Code != http.StatusOK {
		t.Fatalf("messages stream status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, needle := range []string{"event: message_start", "event: content_block_start", "event: content_block_delta", "event: message_stop"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("missing %s in %q", needle, body)
		}
	}
	if !strings.Contains(body, `"text":"Hello, "`) || !strings.Contains(body, `"text":"from the SSE fixture"`) {
		t.Fatalf("expected two anthropic delta frames preserving whitespace, got %q", body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("anthropic stream must not send [DONE]: %q", body)
	}
}

// TestChatFixtureLoopBlocked 通过真实 fixture 的 blocked 场景证明 moderation 事件
// 被映射为 Go 侧 KindBlocked，HTTP 层返回约定 400 + 脱敏错误 envelope。
func TestChatFixtureLoopBlocked(t *testing.T) {
	handler := chatFixtureLoopHandler(t, "blocked", nil)
	rec := doChatFixture(t, handler, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-5","messages":[{"role":"user","content":"bad"}]}`,
		map[string]string{"Authorization": "Bearer test-auth"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("blocked status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "blocked by moderation") {
		t.Fatalf("blocked envelope = %s", rec.Body.String())
	}
	if text := rec.Body.String(); strings.Contains(text, "tok-shadow") || strings.Contains(text, "Bearer") {
		t.Fatalf("blocked response leaked credential: %s", text)
	}
}

// TestChatFixtureLoopUpstreamErrors 通过真实 fixture 的错误场景冻结上游状态到
// HTTP status/envelope 的映射：401→单账号池退化 503、429→429 insufficient_quota、
// 5xx→503；响应不泄露 token。
func TestChatFixtureLoopUpstreamErrors(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		wantStatus int
		wantCode   string
	}{
		{"quota", "quota_error", http.StatusTooManyRequests, "insufficient_quota"},
		{"auth", "auth_error", http.StatusServiceUnavailable, ""},
		{"temporary", "upstream_error", http.StatusServiceUnavailable, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := chatFixtureLoopHandler(t, tc.mode, nil)
			rec := doChatFixture(t, handler, http.MethodPost, "/v1/chat/completions",
				`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`,
				map[string]string{"Authorization": "Bearer test-auth"})
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("missing %s envelope: %s", tc.wantCode, rec.Body.String())
			}
			if text := rec.Body.String(); strings.Contains(text, "Bearer") || strings.Contains(text, "tok-shadow") {
				t.Fatalf("error response leaked credential: %s", text)
			}
		})
	}
}

// TestChatFixtureLoopCancel 通过真实 fixture 的 slow 场景（首帧立即、[DONE] 延迟
// 600ms）证明取消后不再收到 [DONE] 或后续 delta，handler 及时返回。
func TestChatFixtureLoopCancel(t *testing.T) {
	handler := chatFixtureLoopHandler(t, "slow", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.Handler().ServeHTTP(rec, req)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled request did not return")
	}
	body := rec.Body.String()
	// slow 场景只有一帧 delta "slow"（[DONE] 延迟 600ms）。取消后不允许写出
	// [DONE] 或 finish chunk；取消前已写出的首帧 delta 允许存在。
	if strings.Contains(body, "data: [DONE]") {
		t.Fatalf("canceled stream must not send [DONE]: %q", body)
	}
	if strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("canceled stream must not deliver the finish chunk: %q", body)
	}
}

// ---------------------------------------------------------------------------
// 完整迁移传输链：HTTPBridge -> scripts/curl_cffi_bridge.py -> fixture
// ---------------------------------------------------------------------------

// chatFixtureRewriter 把 chatgpt client 写死的 chatgpt.com URL 改写为本地 fixture
// URL（含 scenario 查询参数），委托给内层真实 HTTPBridge。
type chatFixtureRewriter struct {
	inner    transport.Transport
	baseURL  string
	scenario string
}

func (t *chatFixtureRewriter) Kind() transport.Kind { return t.inner.Kind() }

func (t *chatFixtureRewriter) Do(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Do(ctx, req)
}

func (t *chatFixtureRewriter) Stream(ctx context.Context, req transport.Request) (transport.Stream, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Stream(ctx, req)
}

func (t *chatFixtureRewriter) Upload(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Upload(ctx, req)
}

func (t *chatFixtureRewriter) Download(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Download(ctx, req)
}

func (t *chatFixtureRewriter) rewriteURL(raw string) string {
	path := raw
	if i := strings.Index(raw, "://"); i >= 0 {
		if rest := strings.Index(raw[i+3:], "/"); rest >= 0 {
			path = raw[i+3+rest:]
		}
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return t.baseURL + path + sep + "scenario=" + url.QueryEscape(t.scenario)
}

// TestChatFixtureLoopThroughRealBridge 走完整迁移传输链：HTTP handler →
// chatgpt client → HTTPBridge → 真实 scripts/curl_cffi_bridge.py 子进程 → 真实
// Python fixture。curl_cffi/python 不可用时跳过。
func TestChatFixtureLoopThroughRealBridge(t *testing.T) {
	root := chatFixtureRoot(t)
	python := chatFixturePython(t, root)
	if probe, err := exec.Command(python, "-c", "import curl_cffi").CombinedOutput(); err != nil {
		t.Skipf("curl_cffi unavailable in %s: %v", python, strings.TrimSpace(string(probe)))
	}

	f := chatStartFixture(t, "text_ok")
	bridgePort := chatFreePort(t)
	chatStartBridge(t, root, python, bridgePort)

	inner := transport.NewHTTPBridge(transport.HTTPBridgeOptions{
		Endpoint:       fmt.Sprintf("http://127.0.0.1:%d", bridgePort),
		AuthToken:      "fixture-bridge-token",
		AllowedTargets: []string{"127.0.0.1"},
	})
	provider := chatgpt.New(&chatFixtureRewriter{inner: inner, baseURL: f.baseURL, scenario: "text_ok"})
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      storage.Memory{},
		ChatProvider: provider,
		Accounts:     shadowTestPool("tok-shadow"),
	})
	rec := doChatFixture(t, handler, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-5","messages":[{"role":"user","content":"hello via bridge"}]}`,
		map[string]string{"Authorization": "Bearer test-auth"})
	if rec.Code != http.StatusOK {
		t.Fatalf("real bridge status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	content := payload["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if content != "Hello from ChatGPT fixture" {
		t.Fatalf("real bridge content = %#v", content)
	}
	if text := rec.Body.String(); strings.Contains(text, "tok-shadow") || strings.Contains(text, "Bearer") {
		t.Fatalf("real bridge response leaked credential: %s", text)
	}
}
