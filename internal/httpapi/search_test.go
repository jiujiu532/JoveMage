package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/search"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type fakeSearchProvider struct {
	fn     func(ctx context.Context, query string) (search.Result, error)
	called *bool
}

func (f fakeSearchProvider) Search(ctx context.Context, query string) (search.Result, error) {
	if f.called != nil {
		*f.called = true
	}
	if f.fn == nil {
		return search.Result{}, nil
	}
	return f.fn(ctx, query)
}

func searchShadowHandler(t *testing.T, extra map[string]any, provider search.Provider, calls *observability.CallRecorder, keys []map[string]any) http.Handler {
	t.Helper()
	raw := map[string]any{"auth-key": "test-auth"}
	for key, value := range extra {
		raw[key] = value
	}
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls == nil {
		calls = observability.NewCallRecorder()
	}
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   calls,
		Storage: storage.Memory{AuthKeys: keys},
		Search:  provider,
	})
}

func searchEnabledConfig() map[string]any {
	return map[string]any{
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"search": true},
		},
	}
}

func chatSearchEnabledConfig() map[string]any {
	return map[string]any{
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "search": true},
		},
	}
}

func searchFixture() search.Result {
	return search.Result{Raw: map[string]any{
		"conversation_id":      "conv-search",
		"status":               "finished_successfully",
		"answer":               "Go is a programming language.",
		"sources":              []any{map[string]any{"title": "Go", "url": "https://go.dev", "snippet": "The Go website", "source_type": "web"}},
		"image_groups":         []any{},
		"assistant_message_id": "msg-search",
		"create_time":          123.0,
		"_account_email":       "test@example.com",
	}}
}

func TestSearchDisabledFallsBackToPython(t *testing.T) {
	handler := searchShadowHandler(t, nil, fakeSearchProvider{}, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled search status = %d %s", rec.Code, rec.Body.String())
	}
	var openai map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	if errObj, ok := openai["error"].(map[string]any); !ok || !strings.Contains(errObj["message"].(string), "Python backend") {
		t.Fatalf("fallback envelope = %#v", openai)
	}
}

func TestSearchRequiresBearerAuth(t *testing.T) {
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{}, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /v1/search, status=%d", rec.Code)
	}
}

func TestSearchMalformedBody(t *testing.T) {
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{}, nil, nil)
	for _, body := range []string{`{`, `{}`, `{"prompt":""}`, `{"prompt":123}`} {
		req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-auth")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q status = %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestSearchSuccessAndAccountEmail(t *testing.T) {
	calls := observability.NewCallRecorder()
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return searchFixture(), nil
	}}, calls, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"what is go?"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["answer"] != "Go is a programming language." {
		t.Fatalf("answer = %#v", payload["answer"])
	}
	if payload["_account_email"] != "test@example.com" {
		t.Fatalf("_account_email = %#v", payload["_account_email"])
	}
	sources, ok := payload["sources"].([]any)
	if !ok || len(sources) != 1 {
		t.Fatalf("sources = %#v", payload["sources"])
	}
	if got := strings.Contains(rec.Body.String(), "sk-secret"); got {
		t.Fatalf("search response leaked secret")
	}
	// call 记录带端点与操作，且成功状态 200。
	snapshot := calls.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Endpoint != "/v1/search" || snapshot[0].Operation != "search" || snapshot[0].Status != http.StatusOK {
		t.Fatalf("call snapshot = %#v", snapshot)
	}
}

func TestSearchEmptyResults(t *testing.T) {
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return search.Result{Raw: map[string]any{"answer": "", "sources": []any{}}}, nil
	}}, nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"nothing"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty search status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["answer"] != "" {
		t.Fatalf("answer = %#v", payload["answer"])
	}
	if sources, ok := payload["sources"].([]any); !ok || len(sources) != 0 {
		t.Fatalf("sources = %#v", payload["sources"])
	}
}

func TestSearchQuotaErrorEnvelope(t *testing.T) {
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return search.Result{}, chatgpt.QuotaError("insufficient_quota", http.StatusTooManyRequests)
	}}, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("quota status = %d %s", rec.Code, rec.Body.String())
	}
	var openai map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	errObj := openai["error"].(map[string]any)
	if errObj["type"] != "insufficient_quota" || errObj["code"] != "insufficient_quota" {
		t.Fatalf("quota envelope = %#v", openai)
	}
}

func TestSearchUpstreamErrorRedacted(t *testing.T) {
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return search.Result{}, errors.New("fake search boom Bearer sk-secret")
	}}, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("upstream error status = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-secret") {
		t.Fatalf("error leaked secret: %s", rec.Body.String())
	}
}

func TestSearchCancellation(t *testing.T) {
	calls := observability.NewCallRecorder()
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{fn: func(ctx context.Context, _ string) (search.Result, error) {
		<-ctx.Done()
		return search.Result{}, ctx.Err()
	}}, calls, nil)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"slow"}`)).WithContext(ctx)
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
		t.Fatal("canceled search did not return")
	}
	snapshot := calls.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Status != 499 {
		t.Fatalf("cancel call snapshot = %#v", snapshot)
	}
}

func TestSearchProviderNilUnavailable(t *testing.T) {
	handler := searchShadowHandler(t, searchEnabledConfig(), nil, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil provider status = %d %s", rec.Code, rec.Body.String())
	}
}

func chatSearchShadowHandler(t *testing.T, extra map[string]any, provider search.Provider, chatProvider channels.ChatProvider) (http.Handler, *observability.CallRecorder) {
	t.Helper()
	raw := map[string]any{"auth-key": "test-auth"}
	for key, value := range extra {
		raw[key] = value
	}
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := observability.NewCallRecorder()
	return NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        calls,
		Storage:      storage.Memory{AuthKeys: nil},
		Search:       provider,
		ChatProvider: chatProvider,
		Accounts:     shadowTestPool("tok-shadow"),
	}), calls
}

func TestChatWebSearchToolNonStream(t *testing.T) {
	handler, _ := chatSearchShadowHandler(t, chatSearchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return searchFixture(), nil
	}}, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("web search chat status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "chat.completion" {
		t.Fatalf("object = %#v", payload["object"])
	}
	message := payload["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	content := message["content"].(string)
	if !strings.Contains(content, "Go is a programming language.") || !strings.Contains(content, "Sources:\n1. Go - https://go.dev") {
		t.Fatalf("content = %q", content)
	}
	annotations, ok := message["annotations"].([]any)
	if !ok || len(annotations) != 1 {
		t.Fatalf("annotations = %#v", message["annotations"])
	}
	urlCitation := annotations[0].(map[string]any)["url_citation"].(map[string]any)
	if urlCitation["url"] != "https://go.dev" {
		t.Fatalf("url_citation = %#v", urlCitation)
	}
}

func TestChatWebSearchToolStream(t *testing.T) {
	handler, _ := chatSearchShadowHandler(t, chatSearchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return searchFixture(), nil
	}}, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"tools":[{"type":"web_search_preview"}],"messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("web search stream status = %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, ": stream-open\n\n") {
		t.Fatalf("missing stream-open: %q", body)
	}
	if !strings.Contains(body, `"content":"Go is a programming language.`) {
		t.Fatalf("missing content: %q", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("missing terminal [DONE]: %q", body)
	}
}

func TestChatWebSearchSearchModelTriggers(t *testing.T) {
	called := false
	handler, _ := chatSearchShadowHandler(t, chatSearchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		called = true
		return searchFixture(), nil
	}}, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o-search-preview","messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("search model status = %d %s", rec.Code, rec.Body.String())
	}
	if !called {
		t.Fatal("search provider was not called for search-preview model")
	}
}

func TestChatWebSearchUnsupportedToolsFallsThrough(t *testing.T) {
	searchCalled := false
	chatCalled := false
	provider := fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		searchCalled = true
		return searchFixture(), nil
	}}
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		chatCalled = true
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("plain chat"), "[DONE]"})}, nil
	})
	handler, _ := chatSearchShadowHandler(t, chatSearchEnabledConfig(), provider, plugin)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"},{"type":"function"}],"messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fallthrough status = %d %s", rec.Code, rec.Body.String())
	}
	if searchCalled {
		t.Fatal("web_search + function tools must not call search provider")
	}
	if !chatCalled {
		t.Fatal("chat provider must serve the request after skipping web-search")
	}
}

func TestChatWebSearchDisabledFallsThrough(t *testing.T) {
	searchCalled := false
	provider := fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		searchCalled = true
		return searchFixture(), nil
	}}
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("plain chat"), "[DONE]"})}, nil
	})
	// 只开 chat_completions，不开 search：web-search 分支不触发，落到普通 chat。
	handler, _ := chatSearchShadowHandler(t, enabledShadowConfig(), provider, plugin)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("disabled fallthrough status = %d %s", rec.Code, rec.Body.String())
	}
	if searchCalled {
		t.Fatal("search flag off must not call search provider")
	}
}

func TestChatWebSearchProviderNilUnavailable(t *testing.T) {
	handler, _ := chatSearchShadowHandler(t, chatSearchEnabledConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil provider status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "search shadow is unavailable") {
		t.Fatalf("unavailable detail = %s", rec.Body.String())
	}
}

func TestChatWebSearchEmptyQuery(t *testing.T) {
	searchCalled := false
	provider := fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		searchCalled = true
		return searchFixture(), nil
	}}
	handler, _ := chatSearchShadowHandler(t, chatSearchEnabledConfig(), provider, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"}],"messages":[{"role":"assistant","content":"no user text"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty query status = %d %s", rec.Code, rec.Body.String())
	}
	if searchCalled {
		t.Fatal("empty query must not call search provider")
	}
}

func TestChatWebSearchCancellation(t *testing.T) {
	calls := observability.NewCallRecorder()
	provider := fakeSearchProvider{fn: func(ctx context.Context, _ string) (search.Result, error) {
		<-ctx.Done()
		return search.Result{}, ctx.Err()
	}}
	raw := map[string]any{"auth-key": "test-auth"}
	for key, value := range chatSearchEnabledConfig() {
		raw[key] = value
	}
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Calls:    calls,
		Storage:  storage.Memory{AuthKeys: nil},
		Search:   provider,
		Accounts: shadowTestPool("tok-shadow"),
	})

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"slow"}]}`)).WithContext(ctx)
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
		t.Fatal("canceled web-search chat did not return")
	}
	snapshot := calls.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Operation != "web_search" || snapshot[0].Status != 499 {
		t.Fatalf("cancel call snapshot = %#v", snapshot)
	}
}

func TestChatWebSearchNotOnAnthropicMessages(t *testing.T) {
	searchCalled := false
	provider := fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		searchCalled = true
		return searchFixture(), nil
	}}
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("anthropic chat"), "[DONE]"})}, nil
	})
	extra := map[string]any{
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "messages": true, "search": true},
		},
	}
	handler, _ := chatSearchShadowHandler(t, extra, provider, plugin)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"what is go?"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("anthropic status = %d %s", rec.Code, rec.Body.String())
	}
	if searchCalled {
		t.Fatal("web-search tool must not trigger on /v1/messages")
	}
}

func TestSearchUserKeyAuthenticates(t *testing.T) {
	keys := []map[string]any{{
		"id":       "user-1",
		"role":     "user",
		"key_hash": auth.HashKey("sk-user"),
		"enabled":  true,
	}}
	handler := searchShadowHandler(t, searchEnabledConfig(), fakeSearchProvider{fn: func(context.Context, string) (search.Result, error) {
		return searchFixture(), nil
	}}, nil, keys)
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"prompt":"hello"}`))
	req.Header.Set("Authorization", "Bearer sk-user")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("user key search status = %d %s", rec.Code, rec.Body.String())
	}
}
