package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func TestNewServesHealthWithoutPython(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
}

func TestNewReportsUnsupportedStorageBackend(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["status"] != "degraded" || payload["healthy"] != false {
		t.Fatalf("health = %#v", payload)
	}
	storagePayload := payload["storage"].(map[string]any)
	backend := storagePayload["backend"].(map[string]any)
	health := storagePayload["health"].(map[string]any)
	if backend["type"] != "postgres" || health["ok"] != false || health["status"] != "unsupported" {
		t.Fatalf("storage = %#v", storagePayload)
	}
}

func TestNewWiresMemoryAccountPoolAndTaskManager(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	mgr := tasks.NewManager()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Accounts:   pool,
		Tasks:      mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Accounts != pool {
		t.Fatal("account pool was not injected")
	}
	if application.Tasks != mgr {
		t.Fatal("task manager was not injected")
	}
}

func TestNewWiresConfiguredCurlBridgeWithoutEnablingShadow(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "http://127.0.0.1:5073/v1/transport")
	t.Setenv(config.CurlBridgeTokenEnv, "bridge-secret")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.ChatProvider == nil {
		t.Fatal("configured bridge must inject a ChatProvider")
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("configured provider must not enable shadow: %d %s", rec.Code, rec.Body.String())
	}
}

func TestNewRejectsUnauthenticatedRemoteCurlBridge(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "https://bridge.example/v1/transport")
	_, err := New(Options{ConfigPath: t.TempDir() + "/missing.json"})
	if err == nil || !strings.Contains(err.Error(), "requires an authentication token") {
		t.Fatalf("remote bridge error = %v", err)
	}
}

func TestNewRejectsRemotePlainHTTPBridge(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "http://bridge.example/v1/transport")
	t.Setenv(config.CurlBridgeTokenEnv, "bridge-secret")
	_, err := New(Options{ConfigPath: t.TempDir() + "/missing.json"})
	if err == nil || !strings.Contains(err.Error(), "must use https") {
		t.Fatalf("plain HTTP bridge error = %v", err)
	}
}

func TestNewRejectsInvalidCurlBridgeEndpoint(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "://invalid")
	_, err := New(Options{ConfigPath: t.TempDir() + "/missing.json"})
	if err == nil || !strings.Contains(err.Error(), "must use http or https") {
		t.Fatalf("invalid bridge error = %v", err)
	}
}

func TestNewKeepsExplicitChatProviderPrecedence(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "://invalid")
	provider := appChatProviderStub{}
	application, err := New(Options{
		ConfigPath:   t.TempDir() + "/missing.json",
		ChatProvider: provider,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := application.ChatProvider.(appChatProviderStub); !ok {
		t.Fatalf("explicit provider was replaced: %T", application.ChatProvider)
	}
}

type appChatProviderStub struct{}

func (appChatProviderStub) Complete(context.Context, channels.ChatRequest) (channels.ChatResult, error) {
	return channels.ChatResult{}, nil
}

func (appChatProviderStub) Stream(context.Context, channels.ChatRequest, func(channels.ChatEvent) error) error {
	return nil
}

var _ channels.ChatProvider = appChatProviderStub{}
var _ transport.Transport = (*transport.HTTPBridge)(nil)

func TestNewLeavesChatShadowDisabledWithoutProviderOrCredentials(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.ChatProvider != nil {
		t.Fatal("production app must not inject a ChatProvider")
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("default shadow status = %d %s", rec.Code, rec.Body.String())
	}

	t.Setenv(config.GoChatCompletionsEnv, "true")
	enabled, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if enabled.ChatProvider != nil {
		t.Fatal("flag-enabled app must still omit ChatProvider")
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	enabled.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled shadow without provider status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "shadow is unavailable") {
		t.Fatalf("enabled shadow envelope = %s", rec.Body.String())
	}
}
