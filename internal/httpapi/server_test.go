package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/solver"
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
