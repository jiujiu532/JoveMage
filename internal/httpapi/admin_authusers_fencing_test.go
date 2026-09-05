package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

func TestAuthUsersStaleFenceReturnsSafeConflict(t *testing.T) {
	handler, dir := authUsersWriteServer(t, activeAuthUsersManager(t), nil)
	created := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"first"}`)
	if created.Code != http.StatusOK {
		t.Fatalf("create status = %d body=%s", created.Code, created.Body.String())
	}
	path := filepath.Join(dir, "auth_keys.json")
	if err := jsonio.WriteJSON(context.Background(), path, map[string]any{"items": []any{}}, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/auth/users", "test-auth", `{"name":"second"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "stale_auth_keys" {
		t.Fatalf("detail = %#v", detail)
	}
	body := rec.Body.String()
	for _, forbidden := range []string{path, "checksum", "key_hash", "sk-"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("stale response leaked internal value %q: %s", forbidden, body)
		}
	}
}
