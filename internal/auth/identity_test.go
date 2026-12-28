package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type memoryKeys struct {
	items []map[string]any
}

func (m memoryKeys) LoadAuthKeys() []map[string]any {
	return m.items
}

func TestBearerTokenOnlyAcceptsBearerHeader(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-app-test-123456")
	if got := BearerToken(req); got != "sk-app-test-123456" {
		t.Fatalf("bearer = %q", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "sk-app-test-123456")
	if got := BearerToken(req); got != "" {
		t.Fatalf("x-api-key must not be treated as Bearer, got %q", got)
	}
}

func TestRequireAPIKeyIsolationAndRolelessContract(t *testing.T) {
	t.Parallel()

	mgr := NewSessionManager(SessionOptions{})
	sess, err := mgr.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	keys := memoryKeys{items: []map[string]any{
		{
			"id":               "key-app-1",
			"name":             "Vivify App",
			"key_hash":         HashKey("sk-roleless-vivify-1111"),
			"enabled":          true,
			"allowed_channels": []any{"Vivify", "vivify"},
		},
		{
			"id":               "key-legacy-user",
			"name":             "Legacy User Scoped",
			"role":             "user",
			"key_hash":         HashKey("sk-legacy-user-2222"),
			"enabled":          true,
			"allowed_channels": []string{"chatgpt"},
		},
		{
			"id":       "key-disabled",
			"name":     "Disabled App",
			"key_hash": HashKey("sk-disabled-3333"),
			"enabled":  false,
		},
		{
			"id":       "key-legacy-admin",
			"name":     "Stored Admin",
			"role":     "admin",
			"key_hash": HashKey("sk-stored-admin-4444"),
			"enabled":  true,
		},
	}}

	// 1. 无 role 字段的新契约应用密钥正常通过。
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-roleless-vivify-1111")
	id1, authErr := RequireAPIKey(req, keys)
	if authErr != nil {
		t.Fatalf("roleless key rejected: %v", authErr)
	}
	if id1.ID != "key-app-1" || id1.Name != "Vivify App" || len(id1.AllowedChannels) != 1 || id1.AllowedChannels[0] != "vivify" {
		t.Fatalf("unexpected identity: %+v", id1)
	}

	// 2. 兼容非 admin 的旧调用记录。
	reqLegacy := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqLegacy.Header.Set("Authorization", "Bearer sk-legacy-user-2222")
	if id2, err2 := RequireAPIKey(reqLegacy, keys); err2 != nil || id2.ID != "key-legacy-user" {
		t.Fatalf("legacy non-admin key failed: id=%+v err=%v", id2, err2)
	}

	// 3. 已停用密钥、role=admin 记录、x-api-key 一律 401。
	for _, badToken := range []string{"sk-disabled-3333", "sk-stored-admin-4444", "sk-unknown-9999"} {
		badReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		badReq.Header.Set("Authorization", "Bearer "+badToken)
		if _, badErr := RequireAPIKey(badReq, keys); badErr == nil || badErr.Status != http.StatusUnauthorized {
			t.Fatalf("token %q must be 401 rejected, got %+v", badToken, badErr)
		}
	}

	xKeyReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	xKeyReq.Header.Set("x-api-key", "sk-roleless-vivify-1111")
	if _, xErr := RequireAPIKey(xKeyReq, keys); xErr == nil || xErr.Status != http.StatusUnauthorized {
		t.Fatalf("x-api-key must be 401 rejected, got %+v", xErr)
	}

	// 4. 同时携带有效管理员会话 Cookie 但无有效 Bearer（或带无效 Bearer）→ 绝不互补，必须返回 401！
	cookieOnlyReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	cookieOnlyReq.AddCookie(&http.Cookie{Name: mgr.CookieName(), Value: sess.ID})
	if _, cErr := RequireAPIKey(cookieOnlyReq, keys); cErr == nil || cErr.Status != http.StatusUnauthorized {
		t.Fatalf("admin session cookie must not substitute API key on /v1, got %+v", cErr)
	}

	cookiePlusBadBearer := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	cookiePlusBadBearer.AddCookie(&http.Cookie{Name: mgr.CookieName(), Value: sess.ID})
	cookiePlusBadBearer.Header.Set("Authorization", "Bearer admin-password-plain")
	if _, cbErr := RequireAPIKey(cookiePlusBadBearer, keys); cbErr == nil || cbErr.Status != http.StatusUnauthorized {
		t.Fatalf("admin session cookie + admin password bearer must return 401 on /v1, got %+v", cbErr)
	}
}

func TestRequireChannelAccessStrictRetainedScope(t *testing.T) {
	t.Parallel()

	unrestricted := &Identity{ID: "k-all", Name: "All Retained"}
	for _, cid := range []string{"chatgpt", "vivify", "igly"} {
		if err := RequireChannelAccess(unrestricted, cid, cid); err != nil {
			t.Fatalf("unrestricted key denied retained channel %s: %v", cid, err)
		}
	}
	// 已删除渠道即使对 unrestricted key 也一律拒绝。
	for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub", "unknown"} {
		if err := RequireChannelAccess(unrestricted, deleted, deleted); err == nil || err.Status != http.StatusForbidden {
			t.Fatalf("deleted channel %s must be forbidden, got %+v", deleted, err)
		}
	}

	vivifyOnly := &Identity{ID: "k-vivify", Name: "Vivify", AllowedChannels: []string{"vivify"}}
	if err := RequireChannelAccess(vivifyOnly, "vivify", "Vivify"); err != nil {
		t.Fatalf("vivifyOnly denied vivify: %v", err)
	}
	if err := RequireChannelAccess(vivifyOnly, "chatgpt", "ChatGPT"); err == nil || err.Status != http.StatusForbidden {
		t.Fatalf("vivifyOnly allowed chatgpt: %+v", err)
	}

	// 仅带已删除渠道的历史脏记录绝不能因过滤变空而扩大为全部渠道。
	dirtyFirefly := &Identity{ID: "k-dirty", Name: "Dirty", AllowedChannels: []string{"firefly"}}
	if err := RequireChannelAccess(dirtyFirefly, "chatgpt", "ChatGPT"); err == nil || err.Status != http.StatusForbidden {
		t.Fatalf("dirty firefly scope escalated to chatgpt: %+v", err)
	}

	if err := RequireChannelAccess(nil, "chatgpt", "ChatGPT"); err == nil || err.Status != http.StatusUnauthorized {
		t.Fatalf("nil identity expected 401, got %+v", err)
	}
}

func TestPasswordHashWrappersAndShortKeyHashSafety(t *testing.T) {
	t.Parallel()

	h, err := HashPassword("my-admin-pass-2026")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(h, "my-admin-pass-2026") || VerifyPassword(h, "wrong") {
		t.Fatal("HashPassword/VerifyPassword mismatch")
	}

	for _, short := range []string{"", "a", "abc", "1234567890a"} {
		if got := keyIDFromStoredHash(short); got != short {
			t.Fatalf("keyIDFromStoredHash(%q) = %q", short, got)
		}
	}
	keys := memoryKeys{items: []map[string]any{
		{"id": "", "key_hash": "abc"},
	}}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	if id, err := RequireAPIKey(req, keys); err == nil {
		t.Fatalf("short key_hash must not authenticate: %+v", id)
	}
}

func TestAllowedRoutesIdentityAndBackwardCompat(t *testing.T) {
	t.Parallel()

	keys := memoryKeys{items: []map[string]any{
		{
			"id":       "legacy-no-routes",
			"name":     "Legacy Key",
			"key_hash": HashKey("sk-legacy-no-routes-1111"),
			"enabled":  true,
		},
		{
			"id":             "codex-only",
			"name":           "Codex Only",
			"key_hash":       HashKey("sk-codex-only-2222"),
			"enabled":        true,
			"allowed_routes": []any{"CODEX", "codex"},
		},
	}}

	// 旧密钥缺失 allowed_routes：读取后 AllowedRoutes == nil，100% 向后兼容
	reqLegacy := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqLegacy.Header.Set("Authorization", "Bearer sk-legacy-no-routes-1111")
	idLegacy, authErr := RequireAPIKey(reqLegacy, keys)
	if authErr != nil {
		t.Fatalf("legacy key rejected: %v", authErr)
	}
	if idLegacy.AllowedRoutes != nil {
		t.Fatalf("legacy key AllowedRoutes = %#v, want nil", idLegacy.AllowedRoutes)
	}

	// 新密钥指定 allowed_routes：小写去重返回
	reqCodex := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqCodex.Header.Set("Authorization", "Bearer sk-codex-only-2222")
	idCodex, authErr := RequireAPIKey(reqCodex, keys)
	if authErr != nil {
		t.Fatalf("codex key rejected: %v", authErr)
	}
	if len(idCodex.AllowedRoutes) != 1 || idCodex.AllowedRoutes[0] != "codex" {
		t.Fatalf("codex key AllowedRoutes = %#v, want [codex]", idCodex.AllowedRoutes)
	}
}
