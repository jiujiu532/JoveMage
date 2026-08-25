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

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func chatShadowHandler(t *testing.T, extra map[string]any, env map[string]string, provider chatgpt.Plugin, keys []map[string]any) http.Handler {
	t.Helper()
	raw := map[string]any{"auth-key": "test-auth"}
	for key, value := range extra {
		raw[key] = value
	}
	lookup := func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}
	if env == nil {
		lookup = nil
	}
	store, err := config.LoadFromMap(raw, lookup)
	if err != nil {
		t.Fatal(err)
	}
	return NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      storage.Memory{AuthKeys: keys},
		ChatProvider: provider,
		Accounts:     shadowTestPool("tok-shadow"),
	})
}

func shadowTestPool(token string) *accounts.Pool {
	if strings.TrimSpace(token) == "" {
		return accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	}
	return accounts.NewPoolFromRaw([]map[string]any{{
		"access_token": token,
		"status":       "正常",
		"source_type":  "web",
	}}, accounts.PoolConfig{})
}

func fixtureChatPool(items ...map[string]any) *accounts.Pool {
	return accounts.NewPoolFromRaw(items, accounts.PoolConfig{})
}

func assertPoolIdle(t *testing.T, pool *accounts.Pool) {
	t.Helper()
	if pool == nil {
		return
	}
	for _, slot := range pool.Slots() {
		if slot.InFlight != 0 {
			t.Fatalf("reservation still in flight: %+v", slot)
		}
	}
}

func enabledShadowConfig() map[string]any {
	return map[string]any{
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{
				"chat_completions": true,
				"messages":         true,
			},
		},
	}
}

func fakeChatPlugin(handler transport.RoundTripFunc) chatgpt.Plugin {
	return chatgpt.New(transport.NewFakeTransport(handler))
}

func assistantPayload(text string) string {
	raw, _ := json.Marshal(map[string]any{
		"conversation_id": "conv-shadow",
		"message": map[string]any{
			"author":  map[string]any{"role": "assistant"},
			"content": map[string]any{"content_type": "text", "parts": []any{text}},
		},
	})
	return string(raw)
}

func TestChatShadowDisabledFallsBackToPython(t *testing.T) {
	handler := chatShadowHandler(t, nil, nil, fakeChatPlugin(nil), nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled chat status = %d %s", rec.Code, rec.Body.String())
	}
	var openai map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	errObj := openai["error"].(map[string]any)
	if !strings.Contains(errObj["message"].(string), "Python backend") {
		t.Fatalf("fallback envelope = %#v", openai)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled messages status = %d %s", rec.Code, rec.Body.String())
	}
	var anthropic map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &anthropic); err != nil {
		t.Fatal(err)
	}
	if anthropic["type"] != "error" {
		t.Fatalf("anthropic fallback envelope = %#v", anthropic)
	}
}

func TestChatCompletionsAuthAndXAPIKey(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate chat completions, status=%d %s", rec.Code, rec.Body.String())
	}
}

func TestMessagesAcceptsXAPIKey(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("hello"), "[DONE]"})}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("messages x-api-key = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["type"] != "message" || payload["role"] != "assistant" {
		t.Fatalf("anthropic json = %#v", payload)
	}
}

func TestChatCompletionsNonStreamAndStream(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("hello world"), "[DONE]"})}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("non-stream = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "chat.completion" {
		t.Fatalf("object = %#v", payload["object"])
	}
	content := payload["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
	if content != "hello world" {
		t.Fatalf("content = %#v", content)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, ": stream-open\n\n") {
		t.Fatalf("missing stream-open: %q", body)
	}
	if !strings.Contains(body, `"content":"hello world"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("stream body = %q", body)
	}
}

func TestMessagesStreamEvents(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("hi"), "[DONE]"})}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, needle := range []string{"event: message_start", "event: content_block_delta", "event: message_stop"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("missing %s in %q", needle, body)
		}
	}
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("anthropic stream must not send [DONE]: %q", body)
	}
}

func TestChatShadowUpstreamErrorAndMidstreamOmitsDone(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{}, errors.New("fake upstream boom Bearer sk-secret")
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("upstream error status = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-secret") {
		t.Fatalf("error leaked secret: %s", rec.Body.String())
	}

	plugin = fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewFailingStream(errors.New("mid-stream"), assistantPayload("partial"))}, nil
	})
	handler = chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("mid-stream error must not send [DONE]: %q", body)
	}
	if !strings.Contains(body, `"error"`) {
		t.Fatalf("missing error frame: %q", body)
	}
}

func TestChatShadowEmptyResponseAndCancel(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{"[DONE]"})}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `"content":""`) || !strings.Contains(body, "[DONE]") {
		t.Fatalf("empty stream = %q", body)
	}

	plugin = fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStreamWithDelay(time.Second, []string{assistantPayload("slow"), "[DONE]"})}, nil
	})
	handler = chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	ctx, cancel := context.WithCancel(context.Background())
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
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
	if strings.Contains(rec.Body.String(), "[DONE]") {
		t.Fatalf("canceled stream must not send [DONE]: %q", rec.Body.String())
	}
}

func TestChatShadowRejectsImageAndBypassChannel(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("image/bypass must not call transport")
		return transport.Response{}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-image-2","messages":[{"role":"user","content":"draw"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("image status = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"firefly-nano-banana","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("bypass channel status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatShadowRejectsImageContentParts(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("image content part must not call transport")
		return transport.Response{}, nil
	})
	recorder := observability.NewCallRecorder()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "messages": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config: store,
		Logger: observability.NewLogger(nil),
		Calls:  recorder,
		Storage: storage.Memory{AuthKeys: []map[string]any{{
			"id":       "user-1",
			"role":     "user",
			"key_hash": auth.HashKey("sk-user-live"),
			"enabled":  true,
		}}},
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok-shadow"),
	})
	bodies := []string{
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"text","text":"what is this?"},{"type":"image_url","image_url":{"url":"https://secret.example.com/a.png"}}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="}}]}]}`,
	}
	for _, raw := range bodies {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer sk-user-live")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("image content status = %d body=%s payload=%s", rec.Code, rec.Body.String(), raw)
		}
		response := rec.Body.String()
		if strings.Contains(response, "secret.example.com") || strings.Contains(response, "iVBORw0KGgo") {
			t.Fatalf("image data leaked into response: %s", response)
		}
	}
	for _, item := range recorder.Snapshot() {
		raw, _ := json.Marshal(item)
		if strings.Contains(string(raw), "secret.example.com") || strings.Contains(string(raw), "iVBORw0KGgo") {
			t.Fatalf("image data leaked into trace: %s", raw)
		}
	}
	if len(recorder.Snapshot()) != 0 {
		t.Fatalf("image content must not start a call, got %d", len(recorder.Snapshot()))
	}
}

func TestChatShadowRejectsUnprefixedVideoModel(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("unprefixed video model must not call transport")
		return transport.Response{}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	for _, model := range []string{"sora2", "veo31", "kling-o3", "sora2-4s-16x9", "veo31-ref"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer test-auth")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("video model %s status = %d %s", model, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Python backend") {
			t.Fatalf("video model %s must use python fallback detail: %s", model, rec.Body.String())
		}
	}
}

func TestChatShadowChannelScope(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("scoped-out key must not call transport")
		return transport.Response{}, nil
	})
	keys := []map[string]any{{
		"id":               "user-1",
		"name":             "Studio",
		"role":             "user",
		"key_hash":         auth.HashKey("sk-user-live"),
		"enabled":          true,
		"allowed_channels": []any{"firefly"},
	}}
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, keys)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("scope status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatShadowEnvFlagEnablesRoute(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("env"), "[DONE]"})}, nil
	})
	handler := chatShadowHandler(t, nil, map[string]string{
		config.GoChatCompletionsEnv: "true",
	}, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","prompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("env-enabled chat = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatShadowInvalidJSON(t *testing.T) {
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, fakeChatPlugin(nil), nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatShadowDoesNotWriteStorage(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	})
	mem := storage.Memory{AuthKeys: []map[string]any{{
		"id":       "user-1",
		"role":     "user",
		"key_hash": auth.HashKey("sk-user-live"),
		"enabled":  true,
	}}}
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
		Storage:      mem,
		ChatProvider: plugin,
		Accounts:     shadowTestPool("tok"),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","prompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if len(mem.LoadAuthKeys()) != 1 {
		t.Fatal("auth keys mutated")
	}
}

func TestChatShadowRejectsMissingProvider(t *testing.T) {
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
		Config: store,
		Logger: observability.NewLogger(nil),
		Calls:  observability.NewCallRecorder(),
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing provider status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "shadow is unavailable") {
		t.Fatalf("missing provider envelope = %s", rec.Body.String())
	}
}

func TestChatShadowRejectsMissingCredential(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("missing credential must not call transport")
		return transport.Response{}, nil
	})
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-auth",
		"go_migrate": map[string]any{
			"chatgpt": map[string]any{"chat_completions": true, "messages": true},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		ChatProvider: plugin,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing credential status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no account credential") {
		t.Fatalf("missing credential envelope = %s", rec.Body.String())
	}
}

func TestChatShadowRejectsPictureHintAndImageTool(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("image hint/tool must not call transport")
		return transport.Response{}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	bodies := []string{
		`{"model":"gpt-5","system_hints":["picture_v2"],"messages":[{"role":"user","content":"draw"}]}`,
		`{"model":"gpt-5","tools":[{"type":"image_generation"}],"messages":[{"role":"user","content":"draw"}]}`,
		`{"model":"plus-codex-gpt-image-2","messages":[{"role":"user","content":"draw"}]}`,
	}
	for _, raw := range bodies {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer test-auth")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("image path status = %d body=%s payload=%s", rec.Code, rec.Body.String(), raw)
		}
		if strings.Contains(rec.Body.String(), "Python backend") {
			t.Fatalf("image path must not look like disabled fallback: %s", rec.Body.String())
		}
	}
}

func TestMessagesMidstreamErrorOmitsDone(t *testing.T) {
	plugin := fakeChatPlugin(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewFailingStream(errors.New("mid-stream"), assistantPayload("partial"))}, nil
	})
	handler := chatShadowHandler(t, enabledShadowConfig(), nil, plugin, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("anthropic mid-stream error must not send [DONE]: %q", body)
	}
	idxStop := strings.Index(body, "event: message_stop")
	idxErr := strings.Index(body, "event: error")
	if idxStop < 0 || idxErr < 0 || idxErr < idxStop {
		t.Fatalf("error must follow message_stop: %q", body)
	}
}
