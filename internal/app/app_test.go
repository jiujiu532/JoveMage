package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestNewSharesTaskManagerWithTasksAPI(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	mgr := tasks.NewManager()
	if _, err := mgr.Submit(tasks.SubmitOptions{Type: "account.refresh", Tier: tasks.TierHeavy}, nil); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Tasks:      mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/tasks = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, ok := payload["tasks"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("/api/tasks must read the shared task manager: %#v", payload)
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

func TestNewWiresMediaGalleryFromDataDir(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "2026", "08", "a.png"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_index.json"), []byte(`{"items":{"2026/08/a.png":{"rel":"2026/08/a.png","size":5,"created_at":"2026-08-20 10:00:00","date":"2026-08-20"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_tags.json"), []byte(`{"2026/08/a.png":["studio","keep"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Media == nil {
		t.Fatal("media gallery was not wired")
	}

	do := func(method, path string, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	// /api/images 读到 data/image_index.json。
	rec := do(http.MethodGet, "/api/images", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images = %d %s", rec.Code, rec.Body.String())
	}
	var list map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list["total"].(float64) != 1 {
		t.Fatalf("/api/images total = %v body=%s", list["total"], rec.Body.String())
	}

	// /api/images/tags 读到 data/image_tags.json。
	rec = do(http.MethodGet, "/api/images/tags", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images/tags = %d %s", rec.Code, rec.Body.String())
	}
	var tags map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &tags); err != nil {
		t.Fatal(err)
	}
	items, ok := tags["tags"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("/api/images/tags = %#v", tags)
	}

	// /api/images/storage 统计 data/images 下的文件。
	rec = do(http.MethodGet, "/api/images/storage", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images/storage = %d %s", rec.Code, rec.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats["image_count"].(float64) != 1 {
		t.Fatalf("storage image_count = %v body=%s", stats["image_count"], rec.Body.String())
	}
	if stats["image_size_bytes"].(float64) != 5 {
		t.Fatalf("storage image_size_bytes = %v", stats["image_size_bytes"])
	}
	for _, key := range []string{"disk_total_mb", "disk_used_mb", "disk_free_mb"} {
		if value, ok := stats[key].(float64); !ok || value < 0 {
			t.Fatalf("%s = %v", key, stats[key])
		}
	}
}

func TestOpenMediaGallerySkipsWebDAVOnlyMode(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-admin",
		"image_storage": map[string]any{
			"enabled": true,
			"mode":    "webdav",
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("webdav-only mode must not wire a local blob store")
	}
	if gallery.Catalog == nil || gallery.Tags == nil {
		t.Fatal("catalog/tags should still be wired in webdav mode")
	}
}

func TestOpenMediaGalleryDoesNotCreateImagesDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("missing images dir must not wire a blob store")
	}
	if _, err := os.Stat(dataDir); err == nil {
		t.Fatal("openMediaGallery must not create the data dir")
	}
	// catalog/tags 是空存储（缺文件时 OpenJSON* 返回空而非错误），blob 必须保持 nil。
	if gallery.Catalog == nil || gallery.Tags == nil {
		t.Fatal("catalog/tags should be wired as empty stores even when files are missing")
	}
}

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
