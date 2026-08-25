package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// 这些测试验证 ChatGPT QuotaMeter 已接入 shadow AttemptRunner policy：
// 已知成本 + quota=0 必须在 invoke provider 前被拒绝，且返回兼容 429/insufficient_quota。

func TestChatShadowQuotaMeterRejectsZeroQuotaWithoutTransport(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("zero-quota account must not reach transport")
		return transport.Response{}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "web", "access_token": "tok-zero", "status": "正常", "source_type": "web", "quota": 0},
	)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("quota meter status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "insufficient_quota") {
		t.Fatalf("quota envelope = %s", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("transport calls = %d", calls)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowQuotaMeterRejectsZeroQuotaAnthropic(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("zero-quota account must not reach transport")
		return transport.Response{}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "web", "access_token": "tok-zero", "status": "正常", "source_type": "web", "quota": 0},
	)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("anthropic quota status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "quota exhausted") {
		t.Fatalf("anthropic quota envelope = %s", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("transport calls = %d", calls)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowQuotaMeterAllowsUnknownQuota(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "web", "access_token": "tok-unknown", "status": "正常", "source_type": "web", "image_quota_unknown": true},
	)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unknown quota status = %d %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1", calls)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowQuotaMeterRotatesPastZeroQuota(t *testing.T) {
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "a", "access_token": "tok-a", "status": "正常", "source_type": "web", "quota": 0},
		map[string]any{"id": "b", "access_token": "tok-b", "status": "正常", "source_type": "web", "quota": 3},
	)
	provider := &recordingChatProvider{inner: chatgpt.New(ft)}
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: provider,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate status = %d %s", rec.Code, rec.Body.String())
	}
	if got := provider.Tokens(); len(got) != 1 || got[0] != "tok-b" {
		t.Fatalf("tokens = %#v, want [tok-b]", got)
	}
	if len(ft.Snapshot()) != 1 {
		t.Fatalf("transport calls = %d, want 1", len(ft.Snapshot()))
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowQuotaMeterAllExhaustedReturns429WithoutTransport(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("all-exhausted pool must not reach transport")
		return transport.Response{}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "a", "access_token": "tok-a", "status": "正常", "source_type": "web", "quota": 0},
		map[string]any{"id": "b", "access_token": "tok-b", "status": "正常", "source_type": "web", "quota": 0},
	)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("all-exhausted status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "insufficient_quota") {
		t.Fatalf("all-exhausted envelope = %s", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("transport calls = %d", calls)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowQuotaMeterStreamZeroQuotaClosesBeforeOpen(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("zero-quota stream must not reach transport")
		return transport.Response{}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "web", "access_token": "tok-zero", "status": "正常", "source_type": "web", "quota": 0},
	)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("stream quota status = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), ": stream-open") {
		t.Fatalf("stream must not open SSE on quota rejection: %q", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("transport calls = %d", calls)
	}
	assertPoolIdle(t, pool)
}

func TestChatShadowQuotaMeterDisabledFlagStill501(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("disabled flag must not call provider")
		return transport.Response{}, nil
	})
	pool := fixtureChatPool(
		map[string]any{"id": "web", "access_token": "tok-a", "status": "正常", "source_type": "web", "quota": 0},
	)
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     pool,
		Meter:        chatgpt.NewQuotaMeter(),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled flag status = %d %s", rec.Code, rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("transport calls = %d", calls)
	}
	assertPoolIdle(t, pool)
}
