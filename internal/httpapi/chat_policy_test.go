package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func TestChatShadowDefaultFlagStill501WithPolicy(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("disabled flag must not call provider")
		return transport.Response{}, nil
	})
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-a"),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 1}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 1, Capacity: 1}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("default flag status = %d %s", rec.Code, rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("provider calls = %d", calls)
	}
}

func TestChatShadowOpenCircuitDoesNotCallProvider(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("open circuit must not call provider")
		return transport.Response{}, nil
	})
	breaker := policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute})
	breaker.RecordFailure("chatgpt", "chat")
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-secret-never-log"),
		Circuit:      breaker,
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("open circuit status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "circuit is open") {
		t.Fatalf("open circuit envelope = %s", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("provider calls = %d", calls)
	}
}

func TestChatShadowBudgetExhaustedReturns429AndReleases(t *testing.T) {
	calls := 0
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		calls++
		t.Fatal("exhausted budget must not call provider")
		return transport.Response{}, nil
	})
	budget := policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 0.0001, Capacity: 1})
	held, ok := budget.TryAcquire("chatgpt", "chat")
	if !ok {
		t.Fatal("expected to hold the only token")
	}
	t.Cleanup(held.Release)
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-a"),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 3}),
		Budget:       budget,
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("budget status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "rate budget is exhausted") {
		t.Fatalf("budget envelope = %s", rec.Body.String())
	}
	if calls != 0 {
		t.Fatalf("provider calls = %d", calls)
	}
	if budget.InUse("chatgpt", "chat") != 1 {
		t.Fatalf("rejected request must not keep a lease, inUse=%d", budget.InUse("chatgpt", "chat"))
	}
	held.Release()
	if budget.InUse("chatgpt", "chat") != 0 {
		t.Fatalf("held lease must release, inUse=%d", budget.InUse("chatgpt", "chat"))
	}
}

func TestChatShadowSuccessAndFailureWriteMemoryLedgerWithoutToken(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	ledger := usage.NewLedger()
	calls := observability.NewCallRecorder()
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        calls,
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-secret-never-log"),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       ledger,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("success status = %d %s", rec.Code, rec.Body.String())
	}
	entries := ledger.Query(usage.Query{Channel: "chatgpt", Limit: 10})
	if len(entries) != 1 || entries[0].Action != usage.ActionChat || entries[0].Result != usage.ResultSuccess {
		t.Fatalf("success ledger = %+v", entries)
	}
	if entries[0].AccountID == "" || entries[0].TraceID == "" {
		t.Fatalf("ledger missing identity: %+v", entries[0])
	}

	failPlugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{}, chatgpt.TemporaryError("upstream 503 Bearer tok-secret-never-log", 503)
	})
	handler = NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        calls,
		ChatProvider: failPlugin,
		Accounts:     shadowTestPool("tok-secret-never-log"),
		Circuit:      policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 5}),
		Budget:       policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5}),
		Ledger:       ledger,
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("failure status = %d %s", rec.Code, rec.Body.String())
	}
	entries = ledger.Query(usage.Query{Channel: "chatgpt", Limit: 10})
	if len(entries) != 2 {
		t.Fatalf("expected success+failed ledger, got %+v", entries)
	}
	sawFailed := false
	for _, entry := range entries {
		raw, _ := json.Marshal(entry)
		if strings.Contains(string(raw), "tok-secret-never-log") {
			t.Fatalf("ledger leaked token: %s", raw)
		}
		if entry.Result == usage.ResultFailed && entry.Action == usage.ActionChat {
			sawFailed = true
		}
	}
	if !sawFailed {
		t.Fatalf("missing failed ledger row: %+v", entries)
	}
	for _, item := range calls.Snapshot() {
		raw, _ := json.Marshal(item)
		if strings.Contains(string(raw), "tok-secret-never-log") {
			t.Fatalf("call trace leaked token: %s", raw)
		}
	}
}

func TestChatShadowCancelReleasesProbeAndBudget(t *testing.T) {
	entered := make(chan struct{})
	plugin := fakeChatPlugin(func(ctx context.Context, _ transport.Request) (transport.Response, error) {
		close(entered)
		<-ctx.Done()
		return transport.Response{}, ctx.Err()
	})
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	breaker := policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute, Now: func() time.Time { return now }})
	breaker.RecordFailure("chatgpt", "chat")
	now = now.Add(time.Minute)
	if got := breaker.Status("chatgpt", "chat"); got.State != policy.StateHalfOpen {
		t.Fatalf("expected half-open, got %+v", got)
	}
	budget := policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 5})
	ledger := usage.NewLedger()
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-a"),
		Circuit:      breaker,
		Budget:       budget,
		Ledger:       ledger,
	})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(rec, req)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider was not entered")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled request did not return")
	}
	if breaker.Status("chatgpt", "chat").ProbeHeld {
		t.Fatal("cancel must ReleaseProbe")
	}
	if budget.InUse("chatgpt", "chat") != 0 {
		t.Fatalf("cancel must release budget, inUse=%d", budget.InUse("chatgpt", "chat"))
	}
	if strings.Contains(rec.Body.String(), "[DONE]") {
		t.Fatalf("canceled stream must not send [DONE]: %q", rec.Body.String())
	}
	for _, entry := range ledger.All() {
		if entry.Result == usage.ResultSuccess {
			t.Fatalf("cancel must not record success: %+v", entry)
		}
	}
}

func TestChatShadowNilPolicyBypassKeepsOldPath(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-a"),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("nil policy status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatShadowBudgetInUseReturnsToZeroAfterSuccess(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	budget := policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 5, Capacity: 1})
	pool := shadowTestPool("tok-a")
	handler := NewWithOptions(Options{
		Config:       enabledShadowStore(t),
		ChatProvider: plugin,
		Accounts:     pool,
		Budget:       budget,
		Ledger:       usage.NewLedger(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if budget.InUse("chatgpt", "chat") != 0 {
		t.Fatalf("success must release budget, inUse=%d", budget.InUse("chatgpt", "chat"))
	}
	assertPoolIdle(t, pool)
}
