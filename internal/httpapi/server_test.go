package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/solver"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func testHandler(t *testing.T, solverHTTP *http.Client) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":  "test-auth",
		"turnstile": map[string]any{"solver_urls": []string{"http://127.0.0.1:5072"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return New(store, observability.NewLogger(nil), observability.NewCallRecorder(), solver.NewClient(solverHTTP), "")
}

func TestHealthAndVersion(t *testing.T) {
	handler := testHandler(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
	if rec.Header().Get(observability.RequestIDHeader) == "" || rec.Header().Get(observability.TraceIDHeader) == "" {
		t.Fatalf("missing request/trace headers: %v", rec.Header())
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health["status"] != "ok" || health["version"] != "0.9.1" {
		t.Fatalf("health = %#v", health)
	}

	req = httptest.NewRequest(http.MethodGet, "/version", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var version map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &version); err != nil {
		t.Fatal(err)
	}
	if version["version"] != "0.9.1" {
		t.Fatalf("version = %#v", version)
	}
}

func TestMiddlewareSanitizesRequestAndTraceIDs(t *testing.T) {
	handler := testHandler(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	req.Header.Set(observability.RequestIDHeader, "Bearer sk-injected-secret")
	req.Header.Set(observability.TraceIDHeader, "eyJhbGciOiJIUzI1NiJ9.aaa.bbb\r\nX-Injected: 1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	gotRequestID := rec.Header().Get(observability.RequestIDHeader)
	gotTraceID := rec.Header().Get(observability.TraceIDHeader)
	if gotRequestID == "" || strings.Contains(gotRequestID, "sk-injected-secret") || strings.Contains(gotRequestID, " ") {
		t.Fatalf("request id was not sanitized: %q", gotRequestID)
	}
	if gotTraceID == "" || strings.Contains(gotTraceID, "eyJ") || strings.ContainsAny(gotTraceID, "\r\n") {
		t.Fatalf("trace id was not sanitized: %q", gotTraceID)
	}
	if gotTraceID != gotRequestID {
		t.Fatalf("invalid trace id must fall back to request id: %q != %q", gotTraceID, gotRequestID)
	}

	// 合法 opaque 值应原样保留。
	req = httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	req.Header.Set(observability.RequestIDHeader, "req-abc-123")
	req.Header.Set(observability.TraceIDHeader, "trace_456")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if got := rec.Header().Get(observability.RequestIDHeader); got != "req-abc-123" {
		t.Fatalf("valid request id not preserved: %q", got)
	}
	if got := rec.Header().Get(observability.TraceIDHeader); got != "trace_456" {
		t.Fatalf("valid trace id not preserved: %q", got)
	}
}

func TestHealthJSONFormatIsExactAndHEADHasNoBody(t *testing.T) {
	handler := testHandler(t, nil)

	req := httptest.NewRequest(http.MethodGet, "/health?format=JSON", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("uppercase format must stay HTML, got %q %s", rec.Header().Get("Content-Type"), rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodHead, "/health?format=json", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("head status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("head content-type = %q", rec.Header().Get("Content-Type"))
	}

	req = httptest.NewRequest(http.MethodHead, "/health", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD html must not write body, got %q", rec.Body.String())
	}
}

func TestHealthDefaultIsHTMLEvenWithJSONAccept(t *testing.T) {
	handler := testHandler(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	contentType := rec.Header().Get("Content-Type")
	if !strings.Contains(contentType, "text/html") {
		t.Fatalf("content-type = %q", contentType)
	}
	if !strings.Contains(rec.Body.String(), "/health?format=json") {
		t.Fatalf("html body = %s", rec.Body.String())
	}
}

func TestAuthStatusUnauthenticatedIsHTTP200(t *testing.T) {
	handler := testHandler(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ok"] != false || payload["authenticated"] != false || payload["version"] != "0.9.1" {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestAuthStatusAndLoginWithAdminKey(t *testing.T) {
	handler := testHandler(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/status", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["authenticated"] != true || payload["role"] != "admin" || payload["subject_id"] != "admin" {
		t.Fatalf("payload = %#v", payload)
	}

	req = httptest.NewRequest(http.MethodPost, "/auth/login", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("login without key status = %d", rec.Code)
	}
	var failed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &failed); err != nil {
		t.Fatal(err)
	}
	detail := failed["detail"].(map[string]any)
	if !strings.Contains(detail["error"].(string), "密钥无效") {
		t.Fatalf("login error envelope = %#v", failed)
	}
}

func TestSolverHealthRequiresAdminAndUsesClient(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/health/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success_rate": 1, "total": 1, "successes": 1, "failures": 0})
	})
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)

	store, err := config.LoadFromMap(map[string]any{
		"auth-key":  "test-auth",
		"turnstile": map[string]any{"solver_urls": []string{upstream.URL}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(store, nil, nil, solver.NewClient(upstream.Client()), "")

	req := httptest.NewRequest(http.MethodGet, "/api/solver/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth solver health = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/solver/health", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("solver health = %d %s", rec.Code, rec.Body.String())
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("solver health body = %s", body)
	}
}

func TestSolverTestSolvePollsTaskID(t *testing.T) {
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/turnstile", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"taskId": "task-api"})
	})
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "solved-from-poll"})
	})
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)

	store, err := config.LoadFromMap(map[string]any{
		"auth-key":  "test-auth",
		"turnstile": map[string]any{"solver_urls": []string{upstream.URL}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := solver.NewClient(upstream.Client())
	client.PollInterval = time.Millisecond
	handler := New(store, nil, nil, client, "")

	req := httptest.NewRequest(http.MethodPost, "/api/solver/test-solve", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth test-solve = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/solver/test-solve", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("test-solve = %d %s", rec.Code, rec.Body.String())
	}
	var result solver.TestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.TokenLen != len("solved-from-poll") {
		t.Fatalf("result = %#v polls=%d", result, polls.Load())
	}
}

func TestProtocolErrorHelperMatchesContracts(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	protocol.WriteError(rec, req, http.StatusUnauthorized, "密钥无效或已失效，请重新登录")
	var openai map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	if _, ok := openai["error"]; !ok {
		t.Fatalf("openai envelope missing: %#v", openai)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	protocol.WriteError(rec, req, http.StatusUnauthorized, "密钥无效或已失效，请重新登录")
	var anthropic map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &anthropic); err != nil {
		t.Fatal(err)
	}
	if anthropic["type"] != "error" {
		t.Fatalf("anthropic envelope missing: %#v", anthropic)
	}
}

func slice1Handler(t *testing.T, extra map[string]any, accounts []map[string]any) http.Handler {
	t.Helper()
	raw := map[string]any{
		"auth-key": "test-auth",
		"channels": map[string]any{
			"firefly": map[string]any{"enabled": true, "video_enabled": false},
		},
	}
	for key, value := range extra {
		raw[key] = value
	}
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{Accounts: accounts},
	})
}

func TestV1ModelsRequiresBearerAndKeepsLegacyFields(t *testing.T) {
	handler := slice1Handler(t, nil, []map[string]any{
		{"source_type": "firefly", "status": "正常"},
		{"source_type": "web", "status": "正常"},
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth models status = %d %s", rec.Code, rec.Body.String())
	}
	var openai map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	errObj, _ := openai["error"].(map[string]any)
	if errObj == nil || errObj["type"] != "authentication_error" || errObj["code"] != "invalid_api_key" {
		t.Fatalf("openai envelope = %#v", openai)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /v1/models, status=%d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("models status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["object"] != "list" {
		t.Fatalf("object = %#v", payload["object"])
	}
	data, _ := payload["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("empty models: %#v", payload)
	}
	seen := map[string]int{}
	owners := map[string]string{}
	for _, item := range data {
		row, _ := item.(map[string]any)
		id, _ := row["id"].(string)
		seen[id]++
		owners[id], _ = row["owned_by"].(string)
		if row["object"] != "model" || row["root"] != id || row["parent"] != nil {
			t.Fatalf("legacy fields = %#v", row)
		}
		if _, ok := row["permission"].([]any); !ok {
			t.Fatalf("permission missing: %#v", row)
		}
	}
	if seen["gpt-5"] != 1 || seen["gpt-image-2"] != 1 || seen["auto"] != 1 {
		t.Fatalf("base chatgpt models missing/dup = %#v", seen)
	}
	if seen["firefly-nano-banana"] != 1 || owners["firefly-nano-banana"] != "adobe-firefly" {
		t.Fatalf("runtime firefly models = %#v %#v", seen, owners)
	}
	if seen["vivify-gpt-image-2"] != 0 {
		t.Fatalf("disabled/unaccounted channel leaked: %#v", seen)
	}
}

func TestAPIChannelsRequiresBearerAndReturnsRegistry(t *testing.T) {
	handler := slice1Handler(t, nil, []map[string]any{
		{"source_type": "web", "status": "正常", "last_remote_checked_at": "2026-08-01T12:00:00Z"},
		{"source_type": "firefly", "status": "正常", "credits": map[string]any{"available": 12}},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth channels status = %d %s", rec.Code, rec.Body.String())
	}
	var fastapi map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
		t.Fatal(err)
	}
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 envelope = %#v", fastapi)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /api/channels, status=%d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("channels status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	listed, _ := payload["channels"].([]any)
	if len(listed) != 7 {
		t.Fatalf("channels = %#v", payload)
	}
	byID := map[string]map[string]any{}
	for _, item := range listed {
		row, _ := item.(map[string]any)
		byID[row["id"].(string)] = row
	}
	if byID["chatgpt"]["is_default"] != true || byID["chatgpt"]["config_ns"] != "" {
		t.Fatalf("chatgpt descriptor = %#v", byID["chatgpt"])
	}
	if byID["firefly"]["enabled"] != true || byID["firefly"]["config_ns"] != "channels.firefly" {
		t.Fatalf("firefly descriptor = %#v", byID["firefly"])
	}
	if byID["firefly"]["account_count"] != float64(1) || byID["chatgpt"]["account_count"] != float64(1) {
		t.Fatalf("account counts = %#v %#v", byID["chatgpt"], byID["firefly"])
	}
	caps, _ := byID["firefly"]["capabilities"].([]any)
	for _, cap := range caps {
		if cap == "video" {
			t.Fatalf("firefly video capability should be gated: %#v", caps)
		}
	}
}

func TestUserKeyAuthenticatesV1ModelsWithoutWritingAuthKeys(t *testing.T) {
	dir := t.TempDir()
	authPath := dir + "/auth_keys.json"
	raw := `{
		"items": [
			{"id":"user-1","name":"Studio","role":"user","key_hash":"` + auth.HashKey("sk-user-live") + `","enabled":true,"allowed_channels":["chatgpt"],"last_used_at":"2026-01-01T00:00:00Z"}
		]
	}`
	if err := os.WriteFile(authPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:  store,
		Storage: storage.NewJSONReader(storage.JSONOptions{AuthKeysPath: authPath, DataDir: dir}),
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("user key models = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/channels", nil)
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("user key channels = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-api-key", "sk-user-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /v1/models, status=%d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer sk-wrong")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad key should 401, status=%d %s", rec.Code, rec.Body.String())
	}

	after, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("auth_keys.json must not be written; before=%s after=%s", before, after)
	}
}

func TestHealthReportsUnsupportedStorageBackend(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	reader, info := storage.Open(storage.OpenOptions{Kind: "postgres"})
	if info.OK || info.Status != "unsupported" {
		t.Fatalf("info = %#v", info)
	}
	handler := NewWithOptions(Options{Config: store, Storage: reader})
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d %s", rec.Code, rec.Body.String())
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
		t.Fatalf("storage payload = %#v", storagePayload)
	}
}
