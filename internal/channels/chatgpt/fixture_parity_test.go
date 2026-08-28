package chatgpt

// Track D — ChatGPT upstream golden fixture parity test（Go 侧）。
//
// 本文件证明 `scripts/chatgpt_upstream_fixture.py`（本地 Python HTTP fixture）可以被
// Go ChatGPT client 端到端消费，并冻结下游 ChatEvent/错误/取消的 parity 期望。
//
// 用法（在主仓库 Go module 内，例如 internal/channels/chatgpt/）：
//
//     go test ./internal/channels/chatgpt/ -run TestChatGPTClient.*AgainstFixture -v
//
// 约束：只使用 loopback Python HTTP fixture（子进程）+ 真实 loopback HTTP；不访问
// 真实外网；不运行 Docker/数据库；不打开任何 Go flag；不修改产品代码。
//
// 找不到 python 或 curl_cffi 时相关用例会 `t.Skip`，不影响其它离线用例。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// ---------------------------------------------------------------------------
// repo / python discovery
// ---------------------------------------------------------------------------

func repoRoot(t *testing.T) string {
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

func findPython(t *testing.T, root string) string {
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
	t.Skip("python executable not found; skipping ChatGPT upstream fixture parity test")
	return ""
}

// ---------------------------------------------------------------------------
// fixture subprocess
// ---------------------------------------------------------------------------

type fixtureProc struct {
	baseURL string
	cmd     *exec.Cmd
}

// startFixture 启动 scripts/chatgpt_upstream_fixture.py，读取 stdout 中的
// `{"host":...,"port":...}` 行，返回可访问的 base URL。
func startFixture(t *testing.T, scenario string) *fixtureProc {
	t.Helper()
	root := repoRoot(t)
	python := findPython(t, root)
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
	return &fixtureProc{
		baseURL: fmt.Sprintf("http://%s:%d", info.Host, info.Port),
		cmd:     cmd,
	}
}

// ---------------------------------------------------------------------------
// loopback transport：把客户端写死的 chatgpt.com URL 改写为本地 fixture
// ---------------------------------------------------------------------------

type fixtureTransport struct {
	baseURL  string
	scenario string
	client   *http.Client
}

func newFixtureTransport(f *fixtureProc, scenario string) *fixtureTransport {
	return &fixtureTransport{
		baseURL:  f.baseURL,
		scenario: scenario,
		client:   &http.Client{Timeout: 10 * time.Second},
	}
}

func (t *fixtureTransport) Kind() transport.Kind { return transport.KindGoTLS }

func (t *fixtureTransport) Do(ctx context.Context, req transport.Request) (transport.Response, error) {
	if req.Method == "" {
		req.Method = http.MethodPost
	}
	target := t.rewriteURL(req.URL)
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, target, bytes.NewReader(req.Body))
	if err != nil {
		return transport.Response{}, err
	}
	for key, value := range req.Headers {
		httpReq.Header.Set(key, value)
	}
	resp, err := t.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return transport.Response{}, ctx.Err()
		}
		return transport.Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		if ctx.Err() != nil {
			return transport.Response{}, ctx.Err()
		}
		return transport.Response{}, readErr
	}
	headers := map[string]string{}
	for key := range resp.Header {
		headers[key] = resp.Header.Get(key)
	}
	return transport.Response{Status: resp.StatusCode, Headers: headers, Body: body}, nil
}

func (t *fixtureTransport) Stream(ctx context.Context, req transport.Request) (transport.Stream, error) {
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	resp, err := t.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		// 与 HTTPBridge 一致：把上游状态保留为类型化错误，供 ChatGPT client
		// 按 401/429/5xx 做相同分类。
		return nil, &transport.StatusError{Status: resp.Status, Message: "fixture upstream error"}
	}
	return transport.NewSSEStream(string(resp.Body)), nil
}

func (t *fixtureTransport) Upload(ctx context.Context, req transport.Request) (transport.Response, error) {
	if req.Method == "" {
		req.Method = http.MethodPost
	}
	return t.Do(ctx, req)
}

func (t *fixtureTransport) Download(ctx context.Context, req transport.Request) (transport.Response, error) {
	if req.Method == "" {
		req.Method = http.MethodGet
	}
	return t.Do(ctx, req)
}

// rewriteURL 把 `https://chatgpt.com/backend-api/conversation` 改写为
// `http://127.0.0.1:PORT/backend-api/conversation?scenario=...`。
func (t *fixtureTransport) rewriteURL(raw string) string {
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

// urlRewriteTransport 包装内层 transport（如 HTTPBridge），先改写 URL 再委托。
type urlRewriteTransport struct {
	inner    transport.Transport
	baseURL  string
	scenario string
}

func (t *urlRewriteTransport) Kind() transport.Kind { return t.inner.Kind() }

func (t *urlRewriteTransport) Do(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Do(ctx, req)
}

func (t *urlRewriteTransport) Stream(ctx context.Context, req transport.Request) (transport.Stream, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Stream(ctx, req)
}

func (t *urlRewriteTransport) Upload(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Upload(ctx, req)
}

func (t *urlRewriteTransport) Download(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Download(ctx, req)
}

func (t *urlRewriteTransport) rewriteURL(raw string) string {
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

// ---------------------------------------------------------------------------
// tests：直接 loopback HTTP transport
// ---------------------------------------------------------------------------

func TestChatGPTClientTextNonStreamAgainstFixture(t *testing.T) {
	f := startFixture(t, "text_ok")
	client := Client{Transport: newFixtureTransport(f, "text_ok")}
	result, err := client.Complete(context.Background(), channels.ChatRequest{
		AccessToken: "fixture-token",
		Prompt:      "hello",
		Model:       "gpt-5",
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if result.Text != "Hello from ChatGPT fixture" {
		t.Fatalf("text = %q", result.Text)
	}
	if result.ConversationID != "conv-fixture-text" {
		t.Fatalf("conversation id = %q", result.ConversationID)
	}
	if result.Blocked {
		t.Fatal("must not be blocked")
	}
}

func TestChatGPTClientSSEOrderingAgainstFixture(t *testing.T) {
	f := startFixture(t, "sse_ok")
	client := Client{Transport: newFixtureTransport(f, "sse_ok")}
	var types []string
	var deltas []string
	result, err := client.StreamConversation(context.Background(), channels.ChatRequest{
		AccessToken: "fixture-token",
		Prompt:      "hi",
		Timeout:     5 * time.Second,
	}, func(event channels.ChatEvent) error {
		types = append(types, event.Type)
		if event.Type == EventDelta {
			deltas = append(deltas, event.Delta)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if result.Text != "Hello, from the SSE fixture" {
		t.Fatalf("text = %q", result.Text)
	}
	if result.ConversationID != "conv-fixture-sse" {
		t.Fatalf("conversation id = %q", result.ConversationID)
	}
	if result.TurnUseCase != "code_generation" {
		t.Fatalf("turn use case = %q", result.TurnUseCase)
	}
	if result.ToolInvoked == nil || *result.ToolInvoked {
		t.Fatalf("tool invoked = %v, want false", result.ToolInvoked)
	}
	// 两帧 patch delta 顺序固定，metadata 产生 EventEvent，最后 EventDone。
	// patch value 的前导空格属于输出内容，必须与 Python baseline 保持一致。
	if len(deltas) != 2 || deltas[0] != "Hello, " || deltas[1] != "from the SSE fixture" {
		t.Fatalf("deltas = %#v", deltas)
	}
	if len(types) < 4 || types[len(types)-1] != EventDone {
		t.Fatalf("types = %#v", types)
	}
	if !containsString(types, EventDelta) || !containsString(types, EventEvent) {
		t.Fatalf("types = %#v", types)
	}
}

func TestChatGPTClientBlockedAgainstFixture(t *testing.T) {
	f := startFixture(t, "blocked")
	client := Client{Transport: newFixtureTransport(f, "blocked")}
	_, err := client.Complete(context.Background(), channels.ChatRequest{
		AccessToken: "fixture-token",
		Prompt:      "bad",
		Timeout:     5 * time.Second,
	})
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Kind != KindBlocked {
		t.Fatalf("expected KindBlocked, got %T %v", err, err)
	}
}

func TestChatGPTClientCancelAgainstFixture(t *testing.T) {
	f := startFixture(t, "slow")
	client := Client{Transport: newFixtureTransport(f, "slow")}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := client.Complete(ctx, channels.ChatRequest{
		AccessToken: "fixture-token",
		Prompt:      "slow",
		Timeout:     5 * time.Second,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel = %v", err)
	}
}

func TestChatGPTClientMalformedAgainstFixture(t *testing.T) {
	// 当前 Go parser 对非 JSON 载荷按 EventRaw 放行，不产生错误也不累积文本
	// （已知分歧：Python baseline 会报错）。Track A 需决定是否把 malformed 当作
	// 错误；本用例冻结当前行为。
	f := startFixture(t, "malformed")
	client := Client{Transport: newFixtureTransport(f, "malformed")}
	result, err := client.Complete(context.Background(), channels.ChatRequest{
		AccessToken: "fixture-token",
		Prompt:      "boom",
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if result.Text != "" || result.RawText != "" {
		t.Fatalf("text = %q, raw text = %q; want empty", result.Text, result.RawText)
	}
	found := false
	for _, event := range result.Events {
		if event.Type == EventRaw && event.Raw == "{not-valid-json" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("events = %#v; want an EventRaw carrying the raw payload", result.Events)
	}
}

func TestChatGPTClientUpstreamErrorsAgainstFixture(t *testing.T) {
	cases := []struct {
		name       string
		scenario   string
		wantKind   Kind
		wantStatus int
	}{
		{name: "auth_error", scenario: "auth_error", wantKind: KindAuth, wantStatus: http.StatusUnauthorized},
		{name: "quota_error", scenario: "quota_error", wantKind: KindQuota, wantStatus: http.StatusTooManyRequests},
		{name: "upstream_error", scenario: "upstream_error", wantKind: KindTemporary, wantStatus: http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := startFixture(t, tc.scenario)
			client := Client{Transport: newFixtureTransport(f, tc.scenario)}
			_, err := client.Complete(context.Background(), channels.ChatRequest{
				AccessToken: "fixture-token",
				Prompt:      "hi",
				Timeout:     5 * time.Second,
			})
			if err == nil {
				t.Fatal("expected upstream error")
			}
			// Python golden fixture 与 Go client 都按上游 HTTP status 分类：401→auth、
			// 429→quota、5xx→temporary。
			var cerr *Error
			if !errors.As(err, &cerr) || cerr.Kind != tc.wantKind {
				t.Fatalf("expected %s, got %T %v", tc.wantKind, err, err)
			}
			if HTTPStatus(err) != tc.wantStatus {
				t.Fatalf("status = %d, want %d", HTTPStatus(err), tc.wantStatus)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// bridge path：HTTPBridge -> curl_cffi_bridge.py -> fixture（完整迁移传输链）
// ---------------------------------------------------------------------------

func TestChatGPTClientBridgeToFixture(t *testing.T) {
	root := repoRoot(t)
	python := findPython(t, root)
	if probe, err := exec.Command(python, "-c", "import curl_cffi").CombinedOutput(); err != nil {
		t.Skipf("curl_cffi unavailable in %s: %v", python, strings.TrimSpace(string(probe)))
	}

	f := startFixture(t, "text_ok")
	bridgePort := freePort(t)
	startBridge(t, root, python, bridgePort)

	inner := transport.NewHTTPBridge(transport.HTTPBridgeOptions{
		Endpoint:       fmt.Sprintf("http://127.0.0.1:%d", bridgePort),
		AuthToken:      "fixture-bridge-token",
		AllowedTargets: []string{"127.0.0.1"},
	})
	rewriter := &urlRewriteTransport{inner: inner, baseURL: f.baseURL, scenario: "text_ok"}
	client := Client{Transport: rewriter}

	result, err := client.Complete(context.Background(), channels.ChatRequest{
		AccessToken: "fixture-token",
		Prompt:      "hello via bridge",
		Model:       "gpt-5",
		Timeout:     10 * time.Second,
	})
	if err != nil {
		t.Fatalf("bridge complete: %v", err)
	}
	if result.Text != "Hello from ChatGPT fixture" {
		t.Fatalf("bridge text = %q", result.Text)
	}
	if result.ConversationID != "conv-fixture-text" {
		t.Fatalf("bridge conversation id = %q", result.ConversationID)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func waitForTCP(t *testing.T, host string, port int, timeout time.Duration) {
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

type bridgeProc struct {
	Process *os.Process
}

func startBridge(t *testing.T, root, python string, port int) *bridgeProc {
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
	waitForTCP(t, "127.0.0.1", port, 5*time.Second)
	return &bridgeProc{Process: cmd.Process}
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
