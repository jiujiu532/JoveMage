package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
)

func testStore(t *testing.T) *config.Store {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "admin-key"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestBearerTokenAndAPIKey(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer admin-key")
	if got := BearerToken(req); got != "admin-key" {
		t.Fatalf("bearer = %q", got)
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("x-api-key", "admin-key")
	if got := APIKey(req); got != "admin-key" {
		t.Fatalf("api key = %q", got)
	}
	if got := BearerToken(req); got != "" {
		t.Fatalf("bearer should be empty, got %q", got)
	}
}

func TestRequireIdentityIgnoresXAPIKey(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	req.Header.Set("x-api-key", "admin-key")
	if _, err := RequireIdentity(store, req); err == nil {
		t.Fatal("non-v1 identity must not accept x-api-key")
	}
}

func TestRequireV1IdentityAcceptsXAPIKeyOnMessages(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("x-api-key", "admin-key")
	identity, err := RequireV1Identity(store, req)
	if err != nil {
		t.Fatal(err)
	}
	if identity.Role != RoleAdmin {
		t.Fatalf("identity = %#v", identity)
	}
}

func TestRequireV1IdentityPrefersBearerOverXAPIKey(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer admin-key")
	req.Header.Set("x-api-key", "wrong")
	if _, err := RequireV1Identity(store, req); err != nil {
		t.Fatal(err)
	}
}

func TestRequireV1IdentityRejectsXAPIKeyOnChatCompletions(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("x-api-key", "admin-key")
	_, err := RequireV1Identity(store, req)
	if err == nil || err.Status != http.StatusUnauthorized {
		t.Fatalf("chat completions must reject x-api-key only, err=%#v", err)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer admin-key")
	if _, err := RequireV1Identity(store, req); err != nil {
		t.Fatal(err)
	}
}
