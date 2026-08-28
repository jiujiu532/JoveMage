package httpapi

import (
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
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func opsReadHandler(t *testing.T, logger *observability.Logger, calls *observability.CallRecorder, ledger *usage.Ledger, reader storage.Reader) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:  store,
		Logger:  logger,
		Calls:   calls,
		Storage: reader,
		Ledger:  ledger,
	})
}

func opsReadHandlerWithLogsPath(t *testing.T, calls *observability.CallRecorder, logsPath string) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:   store,
		Calls:    calls,
		LogsPath: logsPath,
	})
}

func opsUserKeyStore() []map[string]any {
	return []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true, "allowed_channels": []any{"chatgpt"}},
	}
}

func opsReadRoutes() []string {
	// 列表型只读端点；detail 路由 /api/monitor/realtime/{call_id} 单独测（admin 命中 404）。
	return []string{"/api/runtime-logs", "/api/logs", "/api/monitor/realtime", "/api/usage", "/api/channel-usage"}
}

func opsReadDetailRoutes() []string {
	return []string{"/api/monitor/realtime/call-1"}
}

func opsGet(t *testing.T, handler http.Handler, path, token string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec, payload
}

func TestOpsReadRoutesRequireAdminBearer(t *testing.T) {
	handler := opsReadHandler(t, nil, nil, nil, nil)

	for _, path := range append(append([]string{}, opsReadRoutes()...), opsReadDetailRoutes()...) {
		t.Run(path+"_no_auth", func(t *testing.T) {
			rec, payload := opsGet(t, handler, path, "")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 envelope missing detail: %#v", payload)
			}
		})
	}

	for _, path := range append(append([]string{}, opsReadRoutes()...), opsReadDetailRoutes()...) {
		t.Run(path+"_x_api_key_bypass", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("x-api-key", "test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("x-api-key must not authenticate admin route, status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}

	for _, path := range append(append([]string{}, opsReadRoutes()...), opsReadDetailRoutes()...) {
		t.Run(path+"_user_forbidden", func(t *testing.T) {
			store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := NewWithOptions(Options{Config: store, Storage: storage.Memory{AuthKeys: opsUserKeyStore()}})
			rec, payload := opsGet(t, h, path, "sk-user-live")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("user key should be forbidden, status=%d body=%s", rec.Code, rec.Body.String())
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 envelope missing detail: %#v", payload)
			}
		})
	}

	// admin 访问列表端点应 200；detail 端点 call-1 不存在应 404（证明 admin 鉴权已通过）。
	for _, path := range opsReadRoutes() {
		t.Run(path+"_admin_ok", func(t *testing.T) {
			rec, _ := opsGet(t, handler, path, "test-auth")
			if rec.Code != http.StatusOK {
				t.Fatalf("admin status = %d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
	for _, path := range opsReadDetailRoutes() {
		t.Run(path+"_admin_404", func(t *testing.T) {
			rec, payload := opsGet(t, handler, path, "test-auth")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("missing detail status = %d body=%s", rec.Code, rec.Body.String())
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 404 must keep detail envelope: %#v", payload)
			}
		})
	}
}

func TestOpsReadRoutesHEADAndMethodNotAllowed(t *testing.T) {
	handler := opsReadHandler(t, nil, nil, nil, nil)
	for _, path := range opsReadRoutes() {
		t.Run(path+"_head", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodHead, path, nil)
			req.Header.Set("Authorization", "Bearer test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("HEAD status = %d body=%s", rec.Code, rec.Body.String())
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
			}
			if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("HEAD content-type = %q", rec.Header().Get("Content-Type"))
			}
		})
	}
	// detail 路由 HEAD：call-1 不存在 -> 404 且无响应体。
	t.Run("/api/monitor/realtime/call-1_head", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodHead, "/api/monitor/realtime/call-1", nil)
		req.Header.Set("Authorization", "Bearer test-auth")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("HEAD missing detail status = %d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
		}
	})

	for _, path := range append(append([]string{}, opsReadRoutes()...), opsReadDetailRoutes()...) {
		t.Run(path+"_post_405", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer test-auth")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("POST status = %d body=%s", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if _, ok := payload["detail"]; !ok {
				t.Fatalf("non-v1 envelope missing detail: %#v", payload)
			}
		})
	}
}

func TestOpsRuntimeLogsFilterAndRedact(t *testing.T) {
	logger := observability.NewLogger(nil)
	logger.Warning(map[string]any{"event": "upstream_failed", "token": "sk-live-secret-abcdefghij"})
	logger.Info(map[string]any{"event": "refresh_done", "channel": "chatgpt"})
	logger.Error(map[string]any{"event": "boom", "authorization": "Bearer sk-bearer-value"})
	handler := opsReadHandler(t, logger, nil, nil, nil)

	rec, payload := opsGet(t, handler, "/api/runtime-logs?level=error", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("level filter items = %#v", payload)
	}
	if payload["total"] != float64(1) {
		t.Fatalf("total = %#v", payload)
	}

	// 敏感字段不应完整泄漏
	rec, payload = opsGet(t, handler, "/api/runtime-logs", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	items, _ = payload["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("all items = %#v", payload)
	}
	body := rec.Body.String()
	for _, secret := range []string{"sk-live-secret-abcdefghij", "sk-bearer-value"} {
		if strings.Contains(body, secret) {
			t.Fatalf("runtime log leaked %q: %s", secret, body)
		}
	}
	if !strings.Contains(body, "[REDACTED]") && !strings.Contains(body, "sk-live-se") {
		t.Fatalf("expected masked token marker in body: %s", body)
	}

	// search 筛选 + 空结果
	rec, payload = opsGet(t, handler, "/api/runtime-logs?search=chatgpt", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(1) {
		t.Fatalf("search filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/runtime-logs?level=debug", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(0) {
		t.Fatalf("unknown level filter = %#v", payload)
	}

	// limit 上限被截断到 2000（内存 logger 上限 1000）
	rec, payload = opsGet(t, handler, "/api/runtime-logs?limit=999999", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if payload["limit"] != float64(2000) {
		t.Fatalf("limit cap = %#v", payload["limit"])
	}
}

func TestOpsMonitorRealtimeSummaryFilterAndPagination(t *testing.T) {
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-1", TraceID: "trace-1", RequestID: "req-1",
		Endpoint: "/v1/chat/completions", Model: "gpt-5", ChannelID: "chatgpt", Operation: "chat", IdentityID: "admin",
	})
	started.Complete(http.StatusOK, nil)
	started, _ = calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-2", TraceID: "trace-2", RequestID: "req-2",
		Endpoint: "/v1/messages", Model: "gpt-5", ChannelID: "chatgpt", Operation: "chat",
	})
	started.Complete(http.StatusBadGateway, nil)
	started, _ = calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-3", TraceID: "trace-3", RequestID: "req-3",
		Endpoint: "/v1/images/generations", Model: "gpt-image-2", ChannelID: "firefly", Operation: "image",
	})
	started.Complete(http.StatusOK, nil)
	handler := opsReadHandler(t, nil, calls, nil, nil)

	rec, payload := opsGet(t, handler, "/api/monitor/realtime", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if payload["total"] != float64(3) {
		t.Fatalf("total = %#v", payload)
	}
	window, _ := payload["window"].(map[string]any)
	if window["completed"] != float64(3) || window["completed_capacity"] != float64(1000) {
		t.Fatalf("window = %#v", window)
	}
	summary, _ := payload["summary"].(map[string]any)
	byChannel, _ := summary["by_channel"].(map[string]any)
	if byChannel["chatgpt"] != float64(2) || byChannel["firefly"] != float64(1) {
		t.Fatalf("summary by_channel = %#v", summary)
	}
	byStatus, _ := summary["by_status"].(map[string]any)
	if byStatus["200"] != float64(2) || byStatus["502"] != float64(1) {
		t.Fatalf("summary by_status = %#v", summary)
	}
	recent, _ := payload["recent"].([]any)
	if len(recent) != 3 {
		t.Fatalf("recent len = %#v", recent)
	}
	first := recent[0].(map[string]any)
	if first["call_id"] != "call-3" {
		t.Fatalf("recent must be newest-first, first = %#v", first)
	}

	// channel/operation/trace 筛选
	rec, payload = opsGet(t, handler, "/api/monitor/realtime?channel=firefly", "test-auth")
	if payload["total"] != float64(1) || payload["summary"].(map[string]any)["total"] != float64(1) {
		t.Fatalf("channel filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/monitor/realtime?operation=chat", "test-auth")
	if payload["total"] != float64(2) {
		t.Fatalf("operation filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/monitor/realtime?trace_id=trace-2", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("trace filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/monitor/realtime?status=502", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("status filter = %#v", payload)
	}

	// 分页：offset=2 limit=1 -> 只剩 call-1
	rec, payload = opsGet(t, handler, "/api/monitor/realtime?offset=2&limit=1", "test-auth")
	if payload["total"] != float64(3) || payload["limit"] != float64(1) || payload["offset"] != float64(2) {
		t.Fatalf("pagination = %#v", payload)
	}
	recent, _ = payload["recent"].([]any)
	if len(recent) != 1 {
		t.Fatalf("paged recent = %#v", recent)
	}
	if recent[0].(map[string]any)["call_id"] != "call-1" {
		t.Fatalf("paged first = %#v", recent[0])
	}

	// limit 上限 1000
	rec, payload = opsGet(t, handler, "/api/monitor/realtime?limit=99999", "test-auth")
	if payload["limit"] != float64(1000) {
		t.Fatalf("limit cap = %#v", payload["limit"])
	}
}

func TestOpsMonitorRealtimeDetail(t *testing.T) {
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-abc", TraceID: "trace-abc", Endpoint: "/v1/chat/completions", Model: "gpt-5", ChannelID: "chatgpt", Operation: "chat",
	})
	started.Complete(http.StatusOK, nil)
	handler := opsReadHandler(t, nil, calls, nil, nil)

	rec, payload := opsGet(t, handler, "/api/monitor/realtime/call-abc", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail == nil || detail["call_id"] != "call-abc" {
		t.Fatalf("detail = %#v", payload)
	}

	rec, payload = opsGet(t, handler, "/api/monitor/realtime/does-not-exist", "test-auth")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing detail status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := payload["detail"]; !ok {
		t.Fatalf("404 must keep detail envelope: %#v", payload)
	}
}

func TestOpsUsageFilterAndProjection(t *testing.T) {
	ledger := usage.NewLedger()
	appendUsage := func(trace, channel, account, action, result string, ts float64) {
		t.Helper()
		if _, ok := ledger.Append(usage.Entry{
			TS: ts, TraceID: trace, Channel: channel, AccountID: account,
			Action: action, Result: result,
			Model: "gpt-5",
			Cost:  usage.Cost{Credits: 1},
			Note:  "Authorization: Bearer sk-secret-token",
			Extra: map[string]any{"token": "sk-extra-token-abcdefghijklmnopq"},
		}); !ok {
			t.Fatal("append usage")
		}
	}
	appendUsage("t1", "chatgpt", "acc-a", "chat", "success", 10)
	appendUsage("t2", "firefly", "acc-b", "image", "success", 20)
	appendUsage("t3", "firefly", "acc-b", "edit", "failed", 30)
	handler := opsReadHandler(t, nil, nil, ledger, nil)

	rec, payload := opsGet(t, handler, "/api/usage", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if payload["total"] != float64(3) {
		t.Fatalf("total = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("items = %#v", payload)
	}
	// 最新在前
	if items[0].(map[string]any)["trace_id"] != "t3" {
		t.Fatalf("newest-first = %#v", items[0])
	}

	// channel / operation / trace / account 筛选
	rec, payload = opsGet(t, handler, "/api/usage?channel=firefly", "test-auth")
	if payload["total"] != float64(2) {
		t.Fatalf("channel filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/usage?operation=chat", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("operation filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/usage?operation=image", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("operation=image filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/usage?trace_id=t2", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("trace filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/usage?account_id=acc-a", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("account filter = %#v", payload)
	}

	// 敏感字段不泄漏：note 已脱敏、extra token 已脱敏
	body := rec.Body.String()
	if strings.Contains(body, "sk-secret-token") || strings.Contains(body, "sk-extra-token-abcdefghijklmnopq") {
		t.Fatalf("usage response leaked secret: %s", body)
	}
	item0 := items[0].(map[string]any)
	if strings.Contains(item0["note"].(string), "sk-secret-token") {
		t.Fatalf("note leaked: %#v", item0["note"])
	}

	// from/to 时间窗
	rec, payload = opsGet(t, handler, "/api/usage?from=15&to=35", "test-auth")
	if payload["total"] != float64(2) {
		t.Fatalf("from/to filter = %#v", payload)
	}

	// limit 上限 1000
	rec, payload = opsGet(t, handler, "/api/usage?limit=99999", "test-auth")
	if payload["limit"] != float64(1000) {
		t.Fatalf("limit cap = %#v", payload["limit"])
	}
}

func TestOpsChannelUsageReadOnlyAndProjection(t *testing.T) {
	dir := t.TempDir()
	usageRaw := `[
		{"id":"u1","ts":10,"trace_id":"t1","channel":"chatgpt","account_id":"acc-a","action":"chat","result":"success","cost":{"quota":1},"note":"n1","extra":{"access_token":"sk-nested-secret"}},
		{"id":"u2","ts":20,"trace_id":"t2","channel":"firefly","account_id":"acc-b","action":"image","result":"success","cost":{"credits":1},"extra":{"keep":"me"}}
	]`
	usagePath := dir + "/channel_usage.json"
	if err := os.WriteFile(usagePath, []byte(usageRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(usagePath)
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	handler := opsReadHandler(t, nil, nil, nil, reader)

	rec, payload := opsGet(t, handler, "/api/channel-usage", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if payload["total"] != float64(2) {
		t.Fatalf("total = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %#v", payload)
	}
	// QueryChannelUsage 按 ts 最新在前：u2(ts=20) 在前，u1(ts=10) 在后。
	first := items[0].(map[string]any)
	extra, _ := first["extra"].(map[string]any)
	if extra["keep"] != "me" {
		t.Fatalf("non-secret extra lost: %#v", first)
	}
	second := items[1].(map[string]any)
	extra2, _ := second["extra"].(map[string]any)
	if extra2 != nil && extra2["access_token"] == "sk-nested-secret" {
		t.Fatalf("nested access_token leaked: %#v", second)
	}
	if extra2 != nil && extra2["access_token"] != "[REDACTED]" {
		t.Fatalf("nested access_token must be projected: %#v", second)
	}

	// channel / operation / trace 筛选
	rec, payload = opsGet(t, handler, "/api/channel-usage?channel=firefly", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("channel filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/channel-usage?operation=chat", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("operation filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/channel-usage?trace_id=t2", "test-auth")
	if payload["total"] != float64(1) {
		t.Fatalf("trace filter = %#v", payload)
	}

	after, _ := os.ReadFile(usagePath)
	if string(after) != string(before) {
		t.Fatalf("channel_usage.json was modified; before=%s after=%s", before, after)
	}
}

func TestOpsLogsProjectionFilterStatsAndRedaction(t *testing.T) {
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-1", TraceID: "trace-1", RequestID: "req-1", Time: "2026-08-26 10:00:00",
		Endpoint: "/v1/chat/completions", Model: "gpt-5", ChannelID: "chatgpt", Operation: "chat", IdentityID: "admin",
	})
	started.Complete(http.StatusOK, nil)
	started, _ = calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-2", TraceID: "trace-2", RequestID: "req-2", Time: "2026-08-26 11:00:00",
		Endpoint: "/v1/messages", Model: "gpt-5", ChannelID: "chatgpt", Operation: "chat",
	})
	started.Complete(http.StatusBadGateway, errors.New("upstream Authorization: Bearer sk-call2-secret-token"))
	started, _ = calls.Start(context.Background(), observability.CallInfo{
		CallID: "call-3", TraceID: "trace-3", RequestID: "req-3", Time: "2026-08-27 09:00:00",
		Endpoint: "/v1/images/generations", Model: "gpt-image-2", ChannelID: "firefly", Operation: "image", IdentityID: "acc-firefly",
	})
	started.Complete(http.StatusTooManyRequests, errors.New("quota exhausted"))

	handler := opsReadHandler(t, nil, calls, nil, nil)

	rec, payload := opsGet(t, handler, "/api/logs", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if payload["total"] != float64(3) {
		t.Fatalf("total = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("items len = %#v", payload)
	}
	first := items[0].(map[string]any)
	if first["id"] != "call-3" {
		t.Fatalf("newest-first first = %#v", first)
	}
	if first["type"] != "call" || first["time"] != "2026-08-27 09:00:00" || !strings.Contains(first["summary"].(string), "/v1/images/generations") {
		t.Fatalf("item fields = %#v", first)
	}
	detail, _ := first["detail"].(map[string]any)
	if detail["endpoint"] != "/v1/images/generations" || detail["model"] != "gpt-image-2" {
		t.Fatalf("detail = %#v", detail)
	}
	if detail["status"] != "limited" || detail["status_code"] != float64(429) {
		t.Fatalf("limited projection = %#v", detail)
	}
	if detail["channel"] != "firefly" || detail["conversation_id"] != "trace-3" {
		t.Fatalf("detail trace/channel = %#v", detail)
	}

	facets, _ := payload["facets"].(map[string]any)
	statuses, _ := facets["statuses"].(map[string]any)
	if statuses["success"] != float64(1) || statuses["failed"] != float64(1) || statuses["limited"] != float64(1) {
		t.Fatalf("statuses = %#v", statuses)
	}
	endpoints, _ := facets["endpoints"].(map[string]any)
	if endpoints["/v1/chat/completions"] != float64(1) || endpoints["/v1/images/generations"] != float64(1) {
		t.Fatalf("endpoints = %#v", endpoints)
	}
	accounts, _ := facets["accounts"].(map[string]any)
	if accounts["admin"] != float64(1) || accounts["acc-firefly"] != float64(1) {
		t.Fatalf("accounts = %#v", accounts)
	}
	stats, _ := payload["stats"].(map[string]any)
	if stats["total"] != float64(3) || stats["success"] != float64(1) || stats["failed"] != float64(1) || stats["limited"] != float64(1) || stats["image"] != float64(1) {
		t.Fatalf("stats = %#v", stats)
	}
	if payload["has_more"] != false || payload["facets_scope"] != "window" || payload["stats_scope"] != "window" {
		t.Fatalf("scopes = %#v", payload)
	}

	// 脱敏：call-2 的错误含 Bearer/sk token，响应不得泄漏原文。
	body := rec.Body.String()
	if strings.Contains(body, "sk-call2-secret-token") {
		t.Fatalf("/api/logs leaked token: %s", body)
	}

	// 查询参数筛选（对齐 Python list_page 语义）。
	for _, tc := range []struct {
		query string
		want  float64
	}{
		{"status=success", 1},
		{"status=failed", 1},
		{"status=limited", 1},
		{"endpoint=/v1/messages", 1},
		{"model=gpt-image-2", 1},
		{"account=admin", 1},
		{"account=acc-firefly", 1},
		{"conversation_id=trace-2", 1},
		{"search=gpt-5", 2},
		{"search=/v1/messages", 1},
		{"type=call", 3},
		{"type=login", 0},
		{"start_date=2026-08-27&end_date=2026-08-27", 1},
		{"start_date=2026-08-28", 0},
	} {
		rec, payload = opsGet(t, handler, "/api/logs?"+tc.query, "test-auth")
		if rec.Code != http.StatusOK {
			t.Fatalf("query %s status=%d body=%s", tc.query, rec.Code, rec.Body.String())
		}
		if payload["total"] != tc.want {
			t.Fatalf("query %s total = %#v (want %v)", tc.query, payload["total"], tc.want)
		}
	}

	// 分页：offset=1&limit=1 -> 只剩 call-2。
	rec, payload = opsGet(t, handler, "/api/logs?offset=1&limit=1", "test-auth")
	if payload["total"] != float64(3) || payload["offset"] != float64(1) || payload["limit"] != float64(1) || payload["has_more"] != true {
		t.Fatalf("pagination = %#v", payload)
	}
	items, _ = payload["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "call-2" {
		t.Fatalf("paged items = %#v", payload)
	}

	// limit 上限 20000。
	rec, payload = opsGet(t, handler, "/api/logs?limit=999999", "test-auth")
	if payload["limit"] != float64(20000) {
		t.Fatalf("limit cap = %#v", payload["limit"])
	}
}

func TestOpsLogsFilePriorityProjectionAndNoWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.jsonl")
	content := strings.Join([]string{
		`{"id":"old","time":"2026-08-26 10:00:00","type":"call","summary":"old summary","detail":{"endpoint":"/v1/old","model":"gpt-4","status":"success","account_email":"old@example.invalid","conversation_id":"conv-old"}}`,
		`not-json`,
		`{"id":"new","time":"2026-08-27 11:00:00","type":"call","summary":"new secret sk-file-secret-abcdefghijklmnop","detail":{"endpoint":"/v1/images/generations","model":"gpt-image-2","status":"429","account_email":"new@example.invalid","conversation_id":"conv-new","error":"Authorization: Bearer sk-file-secret-abcdefghijklmnop","cookie":"session-cookie-secret"}}`,
		`{"id":"partial","summary":"must be ignored"}`,
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{CallID: "memory-only", Endpoint: "/memory", Model: "memory"})
	started.Complete(http.StatusOK, nil)
	handler := opsReadHandlerWithLogsPath(t, calls, path)

	rec, payload := opsGet(t, handler, "/api/logs", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if payload["total"] != float64(2) {
		t.Fatalf("file total = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["id"] != "new" || items[1].(map[string]any)["id"] != "old" {
		t.Fatalf("file must be newest-first and exclude incomplete/malformed lines: %#v", payload)
	}
	body := rec.Body.String()
	for _, secret := range []string{"sk-file-secret-abcdefghijklmnop", "session-cookie-secret", "memory-only"} {
		if strings.Contains(body, secret) {
			t.Fatalf("file logs leaked or fell back to memory value %q: %s", secret, body)
		}
	}

	rec, payload = opsGet(t, handler, "/api/logs?account=new%40example.invalid&conversation_id=conv-new&status=limited", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(1) {
		t.Fatalf("detail/status filters = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/logs?search=gpt-image-2", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(1) {
		t.Fatalf("search filter = %#v", payload)
	}
	rec, payload = opsGet(t, handler, "/api/logs?offset=1&limit=1", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(2) || payload["has_more"] != false {
		t.Fatalf("pagination = %#v", payload)
	}
	items, _ = payload["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "old" {
		t.Fatalf("paged items = %#v", payload)
	}
	stats, _ := payload["stats"].(map[string]any)
	if stats["success"] != float64(1) || stats["limited"] != float64(1) || stats["image"] != float64(1) {
		t.Fatalf("file stats = %#v", stats)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("/api/logs must not modify JSONL file")
	}
}

func TestOpsLogsFileEmptyTakesPriorityOverMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{CallID: "memory-only", Endpoint: "/memory"})
	started.Complete(http.StatusOK, nil)
	handler := opsReadHandlerWithLogsPath(t, calls, path)

	rec, payload := opsGet(t, handler, "/api/logs", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(0) {
		t.Fatalf("empty file must win over memory fallback: status=%d payload=%#v", rec.Code, payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 0 || strings.Contains(rec.Body.String(), "memory-only") {
		t.Fatalf("empty file response = %#v body=%s", payload, rec.Body.String())
	}
}

func TestOpsLogsMissingFileFallsBackToMemory(t *testing.T) {
	calls := observability.NewCallRecorder()
	started, _ := calls.Start(context.Background(), observability.CallInfo{CallID: "memory-only", Endpoint: "/memory", Model: "memory"})
	started.Complete(http.StatusOK, nil)
	handler := opsReadHandlerWithLogsPath(t, calls, filepath.Join(t.TempDir(), "missing.jsonl"))

	rec, payload := opsGet(t, handler, "/api/logs", "test-auth")
	if rec.Code != http.StatusOK || payload["total"] != float64(1) {
		t.Fatalf("missing file should fall back to memory: status=%d payload=%#v", rec.Code, payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "memory-only" {
		t.Fatalf("memory fallback = %#v", payload)
	}
}

func TestOpsLogsReadOnlyDoesNotCreateFiles(t *testing.T) {
	dir := t.TempDir()
	handler := opsReadHandler(t, nil, nil, nil, storage.NewJSONReader(storage.JSONOptions{DataDir: dir}))

	rec, payload := opsGet(t, handler, "/api/logs", "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	items, _ := payload["items"].([]any)
	if len(items) != 0 {
		t.Fatalf("empty data must return empty items array, got %#v", payload["items"])
	}
	if payload["total"] != float64(0) {
		t.Fatalf("empty total = %#v", payload["total"])
	}
	stats, _ := payload["stats"].(map[string]any)
	if stats["total"] != float64(0) || stats["success"] != float64(0) || stats["failed"] != float64(0) || stats["limited"] != float64(0) || stats["image"] != float64(0) {
		t.Fatalf("empty stats = %#v", stats)
	}
	// 只读：请求后目录仍为空，不创建 data/logs.jsonl 或任何文件。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("read-only /api/logs must not create files, dir has %v", names)
	}
}
