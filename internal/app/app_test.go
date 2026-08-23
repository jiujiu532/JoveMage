package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/tasks"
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
