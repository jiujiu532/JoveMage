package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// 本文件是 Track A「ChatGPT 对话垂直闭环」的离线端到端回归：通过真实的
// transport.HTTPBridge（迁移期 curl_cffi bridge client）走完整 NDJSON 桥协议，
// 再接到一个进程内 fake upstream（模拟本地 Python fixture 的 ChatGPT SSE 输出）。
// 全链路不访问真实外网、不依赖 Python 进程、不运行 Docker/数据库。
//
// 链路：
//
//	/v1/chat/completions 或 /v1/messages
//	  → RequireV1Identity / channel scope / model resolution
//	  → chatAttemptCoordinator + AccountPool（fake account）
//	  → chatgpt.Plugin.Complete/Stream
//	  → transport.HTTPBridge（bridge 协议客户端）
//	  → fake bridge helper（NDJSON，模拟 scripts/curl_cffi_bridge.py）
//	  → fake upstream SSE（模拟 scripts/chatgpt_upstream_fixture.py）
//	  → conversation parser → OpenAI/Anthropic 投影 → 最终响应/SSE/取消/错误

// bridge 协议 DTO 镜像 internal/transport 的 JSON 形状（该测试位于 httpapi
// 包，无法引用 transport 未导出的类型，因此按协议契约本地镜像）。
type loopBridgeRequest struct {
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	BodyB64   string            `json:"body_b64,omitempty"`
	Proxy     string            `json:"proxy,omitempty"`
	TimeoutMS int64             `json:"timeout_ms,omitempty"`
	Stream    bool              `json:"stream,omitempty"`
}

type loopBridgeResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	BodyB64 string            `json:"body_b64,omitempty"`
	Error   string            `json:"error,omitempty"`
}

type loopBridgeFrame struct {
	Status   int               `json:"status,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	ChunkB64 string            `json:"chunk_b64,omitempty"`
	Done     bool              `json:"done,omitempty"`
	Error    string            `json:"error,omitempty"`
}

func loopHeaderMap(header http.Header) map[string]string {
	out := make(map[string]string, len(header))
	for key := range header {
		out[key] = header.Get(key)
	}
	return out
}

// fakeChatUpstream 模拟 scripts/chatgpt_upstream_fixture.py：ChatGPT
// /backend-api/conversation 的 SSE 输出。mode 语义与 Python fixture 对齐。
func fakeChatUpstream(mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if headerMode := strings.TrimSpace(r.Header.Get("X-Fixture-Mode")); headerMode != "" {
			mode = headerMode
		}
		switch mode {
		case "error_429":
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "insufficient_quota"})
			return
		case "error_401":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "invalid token"})
			return
		case "error_5xx":
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "upstream boom"})
			return
		}
		writeSSE := func(w http.ResponseWriter, data string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		if mode == "slow" {
			writeSSE(w, assistantPayload("Hello"))
			time.Sleep(300 * time.Millisecond)
			writeSSE(w, assistantPayload("Hello world"))
			writeSSE(w, "[DONE]")
			return
		}
		// multi：两帧完整 assistant 消息 → parser 产出 >=2 个 delta。
		writeSSE(w, assistantPayload("Hello"))
		writeSSE(w, assistantPayload("Hello world"))
		writeSSE(w, "[DONE]")
	}
}

// fakeBridgeHelper 模拟 scripts/curl_cffi_bridge.py 的 NDJSON 流式协议：
// 接收 Go HTTPBridge 的请求，把目标 URL 重写到本地 fake upstream，逐块转发
// SSE payload（chunk_b64 帧），最后发 done 帧。
func fakeBridgeHelper(upstream, token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-JoveMage-Bridge-Token") != token {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(loopBridgeResponse{Error: "bridge auth failed"})
			return
		}
		var req loopBridgeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(loopBridgeResponse{Error: "invalid request"})
			return
		}
		body, _ := base64.StdEncoding.DecodeString(req.BodyB64)
		parsed, err := url.Parse(req.URL)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(loopBridgeResponse{Error: "invalid target URL"})
			return
		}
		target := strings.TrimRight(upstream, "/") + parsed.Path
		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(loopBridgeResponse{Error: "bad upstream request"})
			return
		}
		for key, value := range req.Headers {
			upReq.Header.Set(key, value)
		}
		upResp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(loopBridgeResponse{Error: "upstream unreachable"})
			return
		}
		defer upResp.Body.Close()

		if !req.Stream {
			raw, _ := io.ReadAll(upResp.Body)
			_ = json.NewEncoder(w).Encode(loopBridgeResponse{
				Status:  upResp.StatusCode,
				Headers: loopHeaderMap(upResp.Header),
				BodyB64: base64.StdEncoding.EncodeToString(raw),
			})
			return
		}

		enc := json.NewEncoder(w)
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-cache")
		_ = enc.Encode(loopBridgeFrame{Status: upResp.StatusCode, Headers: loopHeaderMap(upResp.Header)})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
			_ = enc.Encode(loopBridgeFrame{Done: true})
			return
		}
		// 逐块转发 SSE data payload，模拟 bridge 的 _iter_sse_payloads。
		scanner := bufio.NewScanner(upResp.Body)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		var data []string
		flush := func() {
			if len(data) == 0 {
				return
			}
			payload := strings.Join(data, "\n")
			data = data[:0]
			_ = enc.Encode(loopBridgeFrame{ChunkB64: base64.StdEncoding.EncodeToString([]byte(payload))})
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		for scanner.Scan() {
			line := strings.TrimRight(scanner.Text(), "\r")
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				data = append(data, strings.TrimPrefix(rest, " "))
			}
		}
		flush()
		_ = enc.Encode(loopBridgeFrame{Done: true})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
}

// chatBridgeLoopHandler 装配完整闭环 handler：真实 HTTPBridge + fake bridge
// helper + fake upstream。upstreamMode 传给 fake upstream 与 fake helper。
func chatBridgeLoopHandler(t *testing.T, upstreamMode string) http.Handler {
	t.Helper()
	upstream := httptest.NewServer(fakeChatUpstream(upstreamMode))
	t.Cleanup(upstream.Close)
	bridge := httptest.NewServer(fakeBridgeHelper(upstream.URL, "bridge-secret"))
	t.Cleanup(bridge.Close)
	provider := chatgpt.New(transport.NewHTTPBridge(transport.HTTPBridgeOptions{
		Endpoint:       bridge.URL,
		AuthToken:      "bridge-secret",
		AllowedTargets: []string{"chatgpt.com"},
	}))
	return chatShadowHandler(t, enabledShadowConfig(), nil, provider, nil)
}

func TestChatBridgeLoopNonStream(t *testing.T) {
	handler := chatBridgeLoopHandler(t, "multi")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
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
	if content != "Hello world" {
		t.Fatalf("content = %#v", content)
	}
}

func TestChatBridgeLoopStream(t *testing.T) {
	handler := chatBridgeLoopHandler(t, "multi")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, ": stream-open\n\n") {
		t.Fatalf("missing stream-open: %q", body)
	}
	// multi 模式产生两帧 delta："Hello" 与 " world"。
	if !strings.Contains(body, `"content":"Hello"`) || !strings.Contains(body, `"content":" world"`) {
		t.Fatalf("expected two delta frames, got %q", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("stream must end with exactly one [DONE]: %q", body)
	}
	if strings.Count(body, "data: [DONE]") != 1 {
		t.Fatalf("stream must contain exactly one [DONE]: %q", body)
	}
}

func TestChatBridgeLoopMessagesStream(t *testing.T) {
	handler := chatBridgeLoopHandler(t, "multi")
	req := httptest.NewRequest(http.MethodPost, "/v1/messages",
		strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("messages stream status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, needle := range []string{"event: message_start", "event: content_block_start", "event: content_block_delta", "event: message_stop"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("missing %s in %q", needle, body)
		}
	}
	if !strings.Contains(body, `"text":"Hello"`) || !strings.Contains(body, `"text":" world"`) {
		t.Fatalf("expected two anthropic delta frames, got %q", body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("anthropic stream must not send [DONE]: %q", body)
	}
}

func TestChatBridgeLoopUpstreamErrors(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		wantStatus int
		wantCode   string
	}{
		{"quota", "error_429", http.StatusTooManyRequests, "insufficient_quota"},
		// 单账号池里 401 使该账号被标 invalid 并轮换；无第二账号后按设计退化为
		// 503 no-selectable-account（多账号轮换见 TestChatBridgeLoopAuthRotation）。
		{"auth", "error_401", http.StatusServiceUnavailable, ""},
		{"temporary", "error_5xx", http.StatusServiceUnavailable, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := chatBridgeLoopHandler(t, tc.mode)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Authorization", "Bearer test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("missing %s envelope: %s", tc.wantCode, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "Bearer") || strings.Contains(rec.Body.String(), "tok-") {
				t.Fatalf("response leaked credential: %s", rec.Body.String())
			}
		})
	}
}

// TestChatBridgeLoopAuthRotation 验证 401 上游错误被 bridge 保留为 invalid 账号，
// AttemptRunner 轮换到下一个账号后闭环成功返回 200。这是「账号不可用→换号」的
// 本地端到端证明，单账号池退化 503 由 TestChatBridgeLoopUpstreamErrors 覆盖。
func TestChatBridgeLoopAuthRotation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "tok-invalid") {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "invalid token"})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE := func(data string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		writeSSE(assistantPayload("rotated ok"))
		writeSSE("[DONE]")
	}))
	t.Cleanup(upstream.Close)
	bridge := httptest.NewServer(fakeBridgeHelper(upstream.URL, "bridge-secret"))
	t.Cleanup(bridge.Close)
	provider := chatgpt.New(transport.NewHTTPBridge(transport.HTTPBridgeOptions{
		Endpoint:       bridge.URL,
		AuthToken:      "bridge-secret",
		AllowedTargets: []string{"chatgpt.com"},
	}))
	pool := fixtureChatPool(
		map[string]any{"access_token": "tok-invalid", "status": "正常", "source_type": "web"},
		map[string]any{"access_token": "tok-good", "status": "正常", "source_type": "web"},
	)
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: provider,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotation status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	content := payload["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if content != "rotated ok" {
		t.Fatalf("content = %#v", content)
	}
}

func TestChatBridgeLoopCancelStopsFurtherFrames(t *testing.T) {
	handler := chatBridgeLoopHandler(t, "slow")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(rec, req)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled request did not return")
	}
	body := rec.Body.String()
	if strings.Contains(body, "data: [DONE]") {
		t.Fatalf("canceled stream must not send [DONE]: %q", body)
	}
	// 取消前已收到的第一帧允许存在；第二帧 " world" 与 [DONE] 必须被截断。
	if strings.Contains(body, `"content":" world"`) {
		t.Fatalf("canceled stream must not deliver later delta: %q", body)
	}
}
