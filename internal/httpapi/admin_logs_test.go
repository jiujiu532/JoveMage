package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type logsHTTPFlags map[string]bool

func (f logsHTTPFlags) DomainEnabled(domain string) bool { return f[domain] }

// logsWriteHTTPFixture 构造 POST /api/logs/delete 的 httptest fixture。active=true
// 时切换 logs owner 到 active+go 且 flag 开启；否则保持 inactive/python。
func logsWriteHTTPFixture(t *testing.T, active bool) (http.Handler, *logs.LogsDomain, string) {
	t.Helper()
	dir := t.TempDir()
	logsPath := filepath.Join(dir, "logs.jsonl")
	initial := "{\"id\":\"a\",\"type\":\"call\"}\n" +
		"{\"id\":\"b\",\"type\":\"call\",\"detail\":{\"request_text\":\"sk-live-secret\"}}\n" +
		"{\"id\":\"c\",\"type\":\"call\"}\n"
	if err := os.WriteFile(logsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logsPath+".bak", []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	flags := logsHTTPFlags{control.DomainLogs: active}
	mgr := control.NewManager([]string{control.DomainLogs}, flags)
	if active {
		if err := control.NewController(mgr, nil).Switch(control.DomainLogs, "snap-http-c5b", "operator"); err != nil {
			t.Fatal(err)
		}
		persistOwnerAfterSwitch(t, mgr, control.DomainLogs)
	}
	domain := logs.NewLogsDomain(mgr, logsPath)
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Storage:  storage.Memory{},
		Control:  mgr,
		LogsRepo: domain,
		LogsPath: logsPath,
	})
	return server.Handler(), domain, logsPath
}

// doLogsDelete 发送 POST /api/logs/delete 请求。
func doLogsDelete(t *testing.T, handler http.Handler, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(http.MethodPost, "/api/logs/delete", reader)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeLogsMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %d body=%q: %v", rec.Code, rec.Body.String(), err)
	}
	return payload
}

func TestLogsDeleteRoutesRequireAdminBearer(t *testing.T) {
	handler, _, _ := logsWriteHTTPFixture(t, true)

	// 无认证 → 401。
	req := httptest.NewRequest(http.MethodPost, "/api/logs/delete", strings.NewReader(`{"ids":["a"]}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := decodeLogsMap(t, rec)["detail"]; !ok {
		t.Fatalf("non-v1 envelope missing detail: %s", rec.Body.String())
	}

	// x-api-key 不能认证 admin 写路由 → 401。
	req = httptest.NewRequest(http.MethodPost, "/api/logs/delete", strings.NewReader(`{"ids":["a"]}`))
	req.Header.Set("x-api-key", "test-admin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate admin write route, status=%d", rec.Code)
	}

	// 已认证普通 user → 403。
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	userStore := storage.Memory{AuthKeys: []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true, "allowed_channels": []any{"chatgpt"}},
	}}
	userHandler := NewServer(Options{Config: store, Storage: userStore, Control: control.NewManager([]string{control.DomainLogs}, logsHTTPFlags{control.DomainLogs: true})}).Handler()
	rec = doLogsDelete(t, userHandler, `{"ids":["a"]}`, "sk-user-live")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLogsDeleteMethodNotAllowed(t *testing.T) {
	handler, _, _ := logsWriteHTTPFixture(t, true)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/logs/delete", nil)
		req.Header.Set("Authorization", "Bearer test-admin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d body=%s", method, rec.Code, rec.Body.String())
		}
	}
}

func TestLogsDeleteMalformedBody(t *testing.T) {
	handler, _, _ := logsWriteHTTPFixture(t, true)
	cases := map[string]string{
		"bad_json":        `{not-json`,
		"non_object":      `[1,2,3]`,
		"empty_body":      ``,
		"ids_not_array":   `{"ids":"a"}`,
		"ids_not_string":  `{"ids":[1,2]}`,
		"gen_wrong_type":  `{"ids":["a"],"expected_generation":"x"}`,
		"idem_wrong_type": `{"ids":["a"],"idempotency_key":5}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := doLogsDelete(t, handler, body, "test-admin")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d body=%s", name, rec.Code, rec.Body.String())
			}
			payload := decodeLogsMap(t, rec)
			detail, ok := payload["detail"].(map[string]any)
			if !ok || detail["code"] != "invalid_request" {
				t.Fatalf("%s envelope = %#v", name, payload)
			}
		})
	}
}

func TestLogsDeleteSuccessAndRawPreservation(t *testing.T) {
	handler, _, logsPath := logsWriteHTTPFixture(t, true)
	rec := doLogsDelete(t, handler, `{"ids":["a","b"]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeLogsMap(t, rec)
	if payload["removed"] != float64(2) {
		t.Fatalf("removed = %#v body=%s", payload["removed"], rec.Body.String())
	}
	if payload["generation"] != float64(1) || payload["idempotent"] != false || payload["degraded"] != false {
		t.Fatalf("commit meta = %#v", payload)
	}
	if payload["snapshot_id"] == "" {
		t.Fatalf("snapshot_id missing: %#v", payload)
	}
	// 只保留 c 行；a/b 行被删除，文件仍为 JSONL raw。
	got, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "{\"id\":\"c\",\"type\":\"call\"}\n" {
		t.Fatalf("persisted content = %q", got)
	}
	if _, err := os.Stat(logsPath + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

func TestLogsDeleteNoopDoesNotWriteOrAdvance(t *testing.T) {
	handler, domain, logsPath := logsWriteHTTPFixture(t, true)
	before, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	// 空 ids → removed=0，不写盘、不推进 generation。
	rec := doLogsDelete(t, handler, `{"ids":[]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty ids status = %d", rec.Code)
	}
	payload := decodeLogsMap(t, rec)
	if payload["removed"] != float64(0) || payload["generation"] != float64(0) {
		t.Fatalf("empty ids = %#v", payload)
	}
	after, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("empty ids must not rewrite the file")
	}
	// 无匹配 id → removed=0，不推进 generation。
	rec = doLogsDelete(t, handler, `{"ids":["missing"]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("no-match status = %d", rec.Code)
	}
	payload = decodeLogsMap(t, rec)
	if payload["removed"] != float64(0) || payload["generation"] != float64(0) {
		t.Fatalf("no-match = %#v", payload)
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("domain generation advanced: %d", got)
	}
}

func TestLogsDeleteDefaultOwnerAndUnwiredFailClosed(t *testing.T) {
	// 默认 inactive/python + flag 关 → 503 write_not_enabled。
	handler, _, logsPath := logsWriteHTTPFixture(t, false)
	rec := doLogsDelete(t, handler, `{"ids":["a"]}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("default owner status = %d body=%s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "\"id\":\"a\"") {
		t.Fatalf("rejected write modified file: %q", got)
	}

	// LogsRepo nil（路径未装配）→ 503 write_not_enabled，不 panic。
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := control.NewManager([]string{control.DomainLogs}, logsHTTPFlags{control.DomainLogs: true})
	if err := control.NewController(mgr, nil).Switch(control.DomainLogs, "snap-c5b-nil", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainLogs)
	nilRepoHandler := NewServer(Options{
		Config: store, Storage: storage.Memory{}, Control: mgr, LogsPath: filepath.Join(t.TempDir(), "logs.jsonl"),
	}).Handler()
	rec = doLogsDelete(t, nilRepoHandler, `{"ids":["a"]}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("nil repo status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLogsDeleteGenerationAndIdempotencyConflict(t *testing.T) {
	handler, _, logsPath := logsWriteHTTPFixture(t, true)
	// 先删一条推进 generation=1。
	rec := doLogsDelete(t, handler, `{"ids":["a"]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("first = %d %s", rec.Code, rec.Body.String())
	}
	// 过期 expected_generation → 409。
	rec = doLogsDelete(t, handler, `{"ids":["b"],"expected_generation":0}`, "test-admin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale generation status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeLogsMap(t, rec)
	detail := payload["detail"].(map[string]any)
	if detail["code"] != "generation_conflict" {
		t.Fatalf("stale generation envelope = %#v", payload)
	}
	// 同 idempotency_key 不同请求 → 409。
	rec = doLogsDelete(t, handler, `{"ids":["b"],"idempotency_key":"idem-1"}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("idem first = %d %s", rec.Code, rec.Body.String())
	}
	rec = doLogsDelete(t, handler, `{"ids":["c"],"idempotency_key":"idem-1"}`, "test-admin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("idem conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload = decodeLogsMap(t, rec)
	detail = payload["detail"].(map[string]any)
	if detail["code"] != "idempotency_conflict" {
		t.Fatalf("idem conflict envelope = %#v", payload)
	}
	if _, err := os.Stat(logsPath); err != nil {
		t.Fatal(err)
	}
}

// TestLogsDeleteResponseHasNoSecret 验证响应（含审计/错误）不携带 raw credential。
func TestLogsDeleteResponseHasNoSecret(t *testing.T) {
	handler, _, _ := logsWriteHTTPFixture(t, true)
	rec := doLogsDelete(t, handler, `{"ids":["b"]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-live-secret") {
		t.Fatalf("response leaked secret: %s", rec.Body.String())
	}
	// 泛型 500：错误文本经脱敏，不回显路径/请求体。
	// 注入一个返回内部错误的 repository。
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := control.NewManager([]string{control.DomainLogs}, logsHTTPFlags{control.DomainLogs: true})
	if err := control.NewController(mgr, nil).Switch(control.DomainLogs, "snap-c5b-500", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainLogs)
	errServer := NewServer(Options{
		Config: store, Storage: storage.Memory{}, Control: mgr,
		LogsRepo: &logsErrRepo{},
	}).Handler()
	rec = doLogsDelete(t, errServer, `{"ids":["a"]}`, "test-admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("err status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "injected") || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("error leaked internal detail: %s", rec.Body.String())
	}
}

// logsErrRepo 注入一个总是返回内部错误的 repository，验证 500 脱敏。
type logsErrRepo struct{}

func (*logsErrRepo) Generation() uint64 { return 0 }
func (*logsErrRepo) Delete(context.Context, []string, logs.WriteMeta, logs.Actor) (logs.DeleteResult, error) {
	return logs.DeleteResult{}, errors.New("injected internal failure with sk-live-secret")
}
