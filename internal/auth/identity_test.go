package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
)

type memoryKeys struct {
	items []map[string]any
}

func (m memoryKeys) LoadAuthKeys() []map[string]any {
	return m.items
}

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
	if _, err := RequireIdentity(store, req, nil); err == nil {
		t.Fatal("non-v1 identity must not accept x-api-key")
	}
}

func TestRequireV1IdentityAcceptsXAPIKeyOnMessages(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("x-api-key", "admin-key")
	identity, err := RequireV1Identity(store, req, nil)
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
	if _, err := RequireV1Identity(store, req, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRequireV1IdentityRejectsXAPIKeyOnChatCompletions(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("x-api-key", "admin-key")
	_, err := RequireV1Identity(store, req, nil)
	if err == nil || err.Status != http.StatusUnauthorized {
		t.Fatalf("chat completions must reject x-api-key only, err=%#v", err)
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer admin-key")
	if _, err := RequireV1Identity(store, req, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticatePrefersGlobalAuthKeyThenSHA256UserKey(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	keys := memoryKeys{items: []map[string]any{
		{
			"id":               "user-1",
			"name":             "Studio",
			"role":             "user",
			"key_hash":         HashKey("sk-user-live"),
			"enabled":          true,
			"allowed_channels": []any{"chatgpt", "firefly", "chatgpt"},
			"last_used_at":     "2026-01-01T00:00:00Z",
		},
		{
			"id":       "disabled-1",
			"name":     "off",
			"role":     "user",
			"key_hash": HashKey("sk-disabled"),
			"enabled":  false,
		},
	}}

	admin, err := Authenticate(store, "admin-key", keys)
	if err != nil || admin.Role != RoleAdmin || admin.ID != "admin" {
		t.Fatalf("admin = %#v err=%v", admin, err)
	}

	user, err := Authenticate(store, "sk-user-live", keys)
	if err != nil {
		t.Fatal(err)
	}
	if user.ID != "user-1" || user.Role != RoleUser || user.Name != "Studio" {
		t.Fatalf("user = %#v", user)
	}
	if len(user.AllowedChannels) != 2 || user.AllowedChannels[0] != "chatgpt" || user.AllowedChannels[1] != "firefly" {
		t.Fatalf("allowed_channels = %#v", user.AllowedChannels)
	}

	if _, err := Authenticate(store, "sk-disabled", keys); err == nil {
		t.Fatal("disabled key must not authenticate")
	}
	if _, err := Authenticate(store, "sk-missing", keys); err == nil {
		t.Fatal("unknown key must 401")
	}
}

func TestAuthenticateMissingEnabledDefaultsTrue(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	keys := memoryKeys{items: []map[string]any{
		{"id": "u2", "role": "user", "key_hash": HashKey("sk-default-on")},
	}}
	identity, err := Authenticate(store, "sk-default-on", keys)
	if err != nil || identity.ID != "u2" {
		t.Fatalf("missing enabled should default on: %#v %v", identity, err)
	}
}

func TestRequireChannelAccess(t *testing.T) {
	t.Parallel()
	admin := &Identity{ID: "admin", Role: RoleAdmin}
	if err := RequireChannelAccess(admin, "chatgpt", "ChatGPT"); err != nil {
		t.Fatal(err)
	}
	openUser := &Identity{ID: "u", Role: RoleUser}
	if err := RequireChannelAccess(openUser, "chatgpt", "ChatGPT"); err != nil {
		t.Fatal(err)
	}
	scoped := &Identity{ID: "u", Role: RoleUser, AllowedChannels: []string{"firefly"}}
	err := RequireChannelAccess(scoped, "chatgpt", "ChatGPT")
	if err == nil || err.Status != http.StatusForbidden {
		t.Fatalf("expected 403, got %#v", err)
	}
	if err := RequireChannelAccess(nil, "chatgpt", "ChatGPT"); err == nil || err.Status != http.StatusUnauthorized {
		t.Fatalf("nil identity = %#v", err)
	}
}
