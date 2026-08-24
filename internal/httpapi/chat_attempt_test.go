package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type recordingChatProvider struct {
	mu     sync.Mutex
	tokens []string
	fail   map[string]error
	inner  channels.ChatProvider
}

func (p *recordingChatProvider) record(token string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tokens = append(p.tokens, token)
	if p.fail == nil {
		return nil
	}
	return p.fail[token]
}

func (p *recordingChatProvider) Tokens() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.tokens...)
}

func (p *recordingChatProvider) Complete(ctx context.Context, req channels.ChatRequest) (channels.ChatResult, error) {
	if err := p.record(req.AccessToken); err != nil {
		return channels.ChatResult{}, err
	}
	return p.inner.Complete(ctx, req)
}

func (p *recordingChatProvider) Stream(ctx context.Context, req channels.ChatRequest, sink func(channels.ChatEvent) error) error {
	if err := p.record(req.AccessToken); err != nil {
		return err
	}
	return p.inner.Stream(ctx, req, sink)
}

func twoAccountPool() *accounts.Pool {
	return fixtureChatPool(
		map[string]any{"id": "a", "access_token": "tok-a", "status": "正常", "source_type": "web"},
		map[string]any{"id": "b", "access_token": "tok-b", "status": "正常", "source_type": "web"},
	)
}

func enabledShadowStore(t *testing.T) *config.Store {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "messages": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestChatShadowRotatesTemporaryThenSucceeds(t *testing.T) {
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("second"), "[DONE]"})}, nil
	})
	pool := twoAccountPool()
	provider := &recordingChatProvider{
		fail:  map[string]error{"tok-a": chatgpt.TemporaryError("upstream 503", 503)},
		inner: chatgpt.New(ft),
	}
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: provider,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "second") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if got := provider.Tokens(); len(got) != 2 || got[0] != "tok-a" || got[1] != "tok-b" {
		t.Fatalf("tokens = %#v", got)
	}
	if len(ft.Snapshot()) != 1 {
		t.Fatalf("transport calls = %d", len(ft.Snapshot()))
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowRotatesQuotaThenSucceeds(t *testing.T) {
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	pool := twoAccountPool()
	provider := &recordingChatProvider{
		fail:  map[string]error{"tok-a": chatgpt.QuotaError("insufficient_quota", 429)},
		inner: chatgpt.New(ft),
	}
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: provider,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("quota rotate status = %d %s", rec.Code, rec.Body.String())
	}
	if got := provider.Tokens(); len(got) != 2 || got[0] != "tok-a" || got[1] != "tok-b" {
		t.Fatalf("tokens = %#v", got)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowBlockedDoesNotRotate(t *testing.T) {
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("blocked request must not call transport after first classified error")
		return transport.Response{}, nil
	})
	pool := twoAccountPool()
	provider := &recordingChatProvider{
		fail:  map[string]error{"tok-a": chatgpt.BlockedError("conversation blocked by moderation")},
		inner: chatgpt.New(ft),
	}
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: provider,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("blocked status = %d %s", rec.Code, rec.Body.String())
	}
	if got := provider.Tokens(); len(got) != 1 || got[0] != "tok-a" {
		t.Fatalf("blocked must not rotate: %#v", got)
	}
	if len(ft.Snapshot()) != 0 {
		t.Fatalf("transport calls = %d", len(ft.Snapshot()))
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowEmptyPoolDoesNotCallTransport(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("empty pool must not call transport")
		return transport.Response{}, nil
	})
	pool := shadowTestPool("")
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: plugin,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty pool status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no account credential") {
		t.Fatalf("empty pool envelope = %s", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("transport calls = %d", calls)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowDoesNotUseStorageAccountsAsCredential(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("storage accounts must not become shadow credentials")
		return transport.Response{}, nil
	})
	handler := NewWithOptions(Options{
		Config: enabledShadowStore(t),
		Logger: observability.NewLogger(nil),
		Calls:  observability.NewCallRecorder(),
		Storage: storage.Memory{Accounts: []map[string]any{{
			"access_token": "tok-from-storage",
			"status":       "正常",
			"source_type":  "web",
		}}},
		ChatProvider: plugin,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage credential status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no account credential") {
		t.Fatalf("storage credential envelope = %s", rec.Body.String())
	}
}

func TestChatShadowCallTraceOmitsCredential(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	calls := observability.NewCallRecorder()
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        calls,
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-secret-never-log"),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "tok-secret-never-log") {
		t.Fatalf("response leaked credential: %s", rec.Body.String())
	}
	for _, item := range calls.Snapshot() {
		raw, _ := json.Marshal(item)
		if strings.Contains(string(raw), "tok-secret-never-log") {
			t.Fatalf("call trace leaked credential: %s", raw)
		}
		if item.Endpoint != "/v1/chat/completions" || item.ChannelID != chatgpt.ChannelID || item.Operation != "chat" {
			t.Fatalf("trace fields = %#v", item)
		}
	}
}

func TestChatShadowStreamRetriesBeforeFirstDelta(t *testing.T) {
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("after-rotate"), "[DONE]"})}, nil
	})
	pool := twoAccountPool()
	provider := &recordingChatProvider{
		fail:  map[string]error{"tok-a": chatgpt.TemporaryError("pre-stream 503", 503)},
		inner: chatgpt.New(ft),
	}
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: provider,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream rotate status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, ": stream-open\n\n") || !strings.Contains(body, "after-rotate") || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("stream body = %q", body)
	}
	if strings.Count(body, ": stream-open") != 1 {
		t.Fatalf("must not reopen SSE after rotate: %q", body)
	}
	if got := provider.Tokens(); len(got) != 2 {
		t.Fatalf("tokens = %#v", got)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowStreamDoesNotRotateAfterCommit(t *testing.T) {
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewFailingStream(chatgpt.TemporaryError("mid-stream 503", 503), assistantPayload("partial"))}, nil
	})
	pool := twoAccountPool()
	provider := chatgpt.New(ft)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: provider,
		Accounts:     pool,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("committed stream must not send [DONE]: %q", body)
	}
	if strings.Count(body, ": stream-open") != 1 {
		t.Fatalf("must not reopen response: %q", body)
	}
	if len(ft.Snapshot()) != 1 {
		t.Fatalf("committed stream must not start second account, transport=%d", len(ft.Snapshot()))
	}
	assertPoolIdle(t, pool)
}
