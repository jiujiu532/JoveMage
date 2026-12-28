package chatgpt

// ChatGPT 上游确定性 golden fixture 闭环测试（纯 Go 标准库实现，零 Python / 零外部进程依赖）。
//
// 本文件使用 net/http/httptest 在本地 loopback 端口完整承载原 golden fixture 的全部场景：
//   - POST /backend-api/conversation（text_ok / sse_ok / blocked / slow / malformed / 401 / 429 / 500）
//   - POST /backend-{api,anon}/sentinel/chat-requirements/{prepare,finalize}
//     （req_ok / req_proof 独立 SHA3-512 hashcash 校验 / req_turnstile / req_arkose / req_missing_token / 各类错误）
// 确保在完全无 Python 的纯净环境中 100% 独立运行通过（R5 / AC2）。

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type goFixtureServer struct {
	server          *httptest.Server
	defaultScenario string
}

// startFixture 启动纯 Go 本地 HTTP golden fixture 服务器，测试结束时自动关闭。
func startFixture(t *testing.T, defaultScenario string) *goFixtureServer {
	t.Helper()
	f := &goFixtureServer{defaultScenario: defaultScenario}
	f.server = httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(func() {
		f.server.Close()
	})
	return f
}

func (f *goFixtureServer) baseURL() string {
	return f.server.URL
}

func (f *goFixtureServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/healthz":
		writeFixtureJSON(w, http.StatusOK, map[string]any{"ok": true})
	case r.Method == http.MethodPost && r.URL.Path == ConversationPath:
		f.handleConversation(w, r)
	case r.Method == http.MethodPost && isFixtureRequirementsPath(r.URL.Path):
		f.handleRequirements(w, r)
	default:
		writeFixtureJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

func isFixtureRequirementsPath(p string) bool {
	switch p {
	case "/backend-api/sentinel/chat-requirements/prepare",
		"/backend-api/sentinel/chat-requirements/finalize",
		"/backend-anon/sentinel/chat-requirements/prepare",
		"/backend-anon/sentinel/chat-requirements/finalize":
		return true
	default:
		return false
	}
}

func (f *goFixtureServer) handleConversation(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "read body failed"})
		return
	}
	var body map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if json.Unmarshal(raw, &body) != nil || body == nil {
			writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
	}

	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")) == "" {
		writeFixtureJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	}

	scenario := r.URL.Query().Get("scenario")
	if scenario == "" {
		scenario = f.defaultScenario
	}

	switch scenario {
	case "auth_error":
		writeFixtureJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	case "quota_error":
		writeFixtureJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": map[string]any{
				"type":    "insufficient_quota",
				"code":    "insufficient_quota",
				"message": "quota exhausted",
			},
		})
		return
	case "upstream_error":
		writeFixtureJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal server error"})
		return
	}

	frames, delayBeforeDone, ok := goldenConversationFrames(scenario)
	if !ok {
		writeFixtureJSON(w, http.StatusNotFound, map[string]any{"error": "unknown scenario"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	for idx, frame := range frames {
		_, _ = io.WriteString(w, "data: "+frame+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		if delayBeforeDone > 0 && idx < len(frames)-1 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(delayBeforeDone):
			}
		}
	}
}

func goldenConversationFrames(scenario string) ([]string, time.Duration, bool) {
	switch scenario {
	case "text_ok":
		return []string{
			mustFixtureJSON(map[string]any{
				"conversation_id": "conv-fixture-text",
				"message": map[string]any{
					"author":  map[string]any{"role": "assistant"},
					"content": map[string]any{"content_type": "text", "parts": []any{"Hello from ChatGPT fixture"}},
				},
			}),
			"[DONE]",
		}, 0, true

	case "sse_ok":
		return []string{
			mustFixtureJSON(map[string]any{
				"conversation_id": "conv-fixture-sse",
				"o":               "patch",
				"v":               []any{map[string]any{"p": "/message/content/parts/0", "o": "append", "v": "Hello, "}},
			}),
			mustFixtureJSON(map[string]any{
				"conversation_id": "conv-fixture-sse",
				"o":               "patch",
				"v":               []any{map[string]any{"p": "/message/content/parts/0", "o": "append", "v": "from the SSE fixture"}},
			}),
			mustFixtureJSON(map[string]any{
				"conversation_id": "conv-fixture-sse",
				"type":            "server_ste_metadata",
				"metadata":        map[string]any{"tool_invoked": false, "turn_use_case": "code_generation"},
			}),
			"[DONE]",
		}, 0, true

	case "blocked":
		return []string{
			mustFixtureJSON(map[string]any{
				"conversation_id":     "conv-fixture-blocked",
				"type":                "moderation",
				"moderation_response": map[string]any{"blocked": true, "flagged": true},
			}),
			"[DONE]",
		}, 0, true

	case "slow":
		return []string{
			mustFixtureJSON(map[string]any{
				"conversation_id": "conv-fixture-slow",
				"o":               "patch",
				"v":               []any{map[string]any{"p": "/message/content/parts/0", "o": "append", "v": "slow"}},
			}),
			"[DONE]",
		}, 600 * time.Millisecond, true

	case "malformed":
		return []string{
			"{not-valid-json",
			"[DONE]",
		}, 0, true

	default:
		return nil, 0, false
	}
}

func (f *goFixtureServer) handleRequirements(w http.ResponseWriter, r *http.Request) {
	scenario := r.URL.Query().Get("scenario")
	if scenario == "" {
		scenario = "req_ok"
	}
	isFinalize := strings.HasSuffix(r.URL.Path, "/finalize")

	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "read body failed"})
		return
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil || body == nil {
		writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}

	// 错误场景注入
	switch {
	case !isFinalize && scenario == "req_prepare_401":
		writeFixtureJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	case !isFinalize && scenario == "req_prepare_429":
		writeFixtureJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": map[string]any{"type": "insufficient_quota", "code": "insufficient_quota", "message": "quota exhausted"},
		})
		return
	case !isFinalize && scenario == "req_prepare_500":
		writeFixtureJSON(w, http.StatusInternalServerError, map[string]any{"error": "boom"})
		return
	case isFinalize && scenario == "req_finalize_500":
		writeFixtureJSON(w, http.StatusInternalServerError, map[string]any{"error": "boom"})
		return
	case !isFinalize && scenario == "req_malformed":
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-valid-json"))
		return
	}

	prepSpec, finSpec := goldenRequirementsSpec(scenario)
	if isFinalize {
		if strings.TrimSpace(asString(body["prepare_token"])) == "" {
			writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "missing prepare_token"})
			return
		}
		if pw, ok := prepSpec["proofofwork"].(map[string]any); ok && asBool(pw["required"]) {
			proofToken := asString(body["proof_token"])
			if !verifyFixtureProofToken(proofToken, asString(pw["seed"]), asString(pw["difficulty"])) {
				writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid proof_token"})
				return
			}
		}
		if ts, ok := prepSpec["turnstile"].(map[string]any); ok && asBool(ts["required"]) {
			if strings.TrimSpace(asString(body["turnstile_token"])) == "" {
				writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "missing turnstile_token"})
				return
			}
		}
		writeFixtureJSON(w, http.StatusOK, finSpec)
		return
	}

	pToken := asString(body["p"])
	if !strings.HasPrefix(pToken, requirementsTokenPrefix) {
		writeFixtureJSON(w, http.StatusBadRequest, map[string]any{"error": "missing requirements p token"})
		return
	}
	writeFixtureJSON(w, http.StatusOK, prepSpec)
}

func goldenRequirementsSpec(scenario string) (prepare map[string]any, finalize map[string]any) {
	makePrep := func(arkose, pow bool, seed, diff string, turnstile bool, dx, prepTok, uuid string) map[string]any {
		return map[string]any{
			"arkose":        map[string]any{"required": arkose},
			"proofofwork":   map[string]any{"required": pow, "seed": seed, "difficulty": diff},
			"turnstile":     map[string]any{"required": turnstile, "dx": dx},
			"prepare_token": prepTok,
			"uuid":          uuid,
		}
	}
	makeFin := func(token, uuid string) map[string]any {
		return map[string]any{
			"token":    token,
			"so_token": "",
			"uuid":     uuid,
		}
	}

	switch scenario {
	case "req_proof":
		return makePrep(false, true, "fixture-pow-seed", "00ff", false, "", "fixture-prepare-proof", "fixture-uuid-proof"),
			makeFin("fixture-sentinel-token-proof", "fixture-uuid-proof")
	case "req_turnstile":
		return makePrep(false, false, "", "", true, "fixture-dx", "fixture-prepare-turnstile", "fixture-uuid-turnstile"),
			makeFin("fixture-sentinel-token-turnstile", "fixture-uuid-turnstile")
	case "req_arkose":
		return makePrep(true, false, "", "", false, "", "fixture-prepare-arkose", "fixture-uuid-arkose"),
			makeFin("fixture-sentinel-token", "fixture-uuid-arkose")
	case "req_missing_token":
		return makePrep(false, false, "", "", false, "", "fixture-prepare-missing", "fixture-uuid-missing"),
			makeFin("", "fixture-uuid-missing")
	default:
		return makePrep(false, false, "", "", false, "", "fixture-prepare-token", "fixture-requirements-uuid"),
			makeFin("fixture-sentinel-token", "fixture-requirements-uuid")
	}
}

// verifyFixtureProofToken 使用纯 Go SHA3-512 独立校验客户端提交的 proof_token 是否满足难度阈值。
func verifyFixtureProofToken(proofToken, seed, difficulty string) bool {
	if !strings.HasPrefix(proofToken, proofTokenPrefix) {
		return false
	}
	encoded := proofToken[len(proofTokenPrefix):]
	if encoded == "" {
		return false
	}
	target, err := hex.DecodeString(strings.TrimSpace(difficulty))
	if err != nil || len(target) == 0 {
		return false
	}
	h := sha3.New512()
	_, _ = h.Write([]byte(seed))
	_, _ = h.Write([]byte(encoded))
	digest := h.Sum(nil)
	return len(digest) >= len(target) && bytes.Compare(digest[:len(target)], target) <= 0
}

func writeFixtureJSON(w http.ResponseWriter, status int, payload map[string]any) {
	raw, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func mustFixtureJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// ---------------------------------------------------------------------------
// loopback transport：把默认 chatgpt.com URL 导向纯 Go 本地 httptest fixture
// ---------------------------------------------------------------------------

type fixtureTransport struct {
	baseURL  string
	scenario string
	inner    *transport.GoTransport
}

func newFixtureTransport(f *goFixtureServer, scenario string) *fixtureTransport {
	return &fixtureTransport{
		baseURL:  f.baseURL(),
		scenario: scenario,
		inner:    transport.NewGoTransport(),
	}
}

func (t *fixtureTransport) Kind() transport.Kind { return transport.KindGoTLS }

func (t *fixtureTransport) Do(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Do(ctx, req)
}

func (t *fixtureTransport) Stream(ctx context.Context, req transport.Request) (transport.Stream, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Stream(ctx, req)
}

func (t *fixtureTransport) Upload(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Upload(ctx, req)
}

func (t *fixtureTransport) Download(ctx context.Context, req transport.Request) (transport.Response, error) {
	req.URL = t.rewriteURL(req.URL)
	return t.inner.Download(ctx, req)
}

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

// ---------------------------------------------------------------------------
// tests：纯 Go GoTransport + 本地 httptest golden fixture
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

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
