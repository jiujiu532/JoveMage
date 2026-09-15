package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type usageHTTPFlags map[string]bool

func (f usageHTTPFlags) DomainEnabled(domain string) bool { return f[domain] }

// usageJSONPathlessReader 是 JSON backend 但未暴露 channel_usage_path 的只读 reader 桩，
// 用于验证「路径未装配 → 503 write_not_enabled」分支（区别于非 JSON backend 的
// storage_backend_unsupported）。
type usageJSONPathlessReader struct{}

func (usageJSONPathlessReader) LoadAccounts() []map[string]any     { return nil }
func (usageJSONPathlessReader) LoadAuthKeys() []map[string]any     { return nil }
func (usageJSONPathlessReader) LoadChannelUsage() []map[string]any { return nil }
func (usageJSONPathlessReader) QueryChannelUsage(storage.UsageQuery) []map[string]any {
	return nil
}
func (usageJSONPathlessReader) Backend() storage.BackendInfo {
	return storage.BackendInfo{Type: storage.BackendJSON, OK: true, Status: "healthy"}
}

// usageWriteHTTPFixture 构造 /api/usage/append 与 /api/usage/retention 的 httptest
// fixture。active=true 时切换 usage owner 到 active+go 且 flag 开启；否则保持
// inactive/python。initial 非空时先写入 channel_usage.json 与 `.bak`。
func usageWriteHTTPFixture(t *testing.T, active bool, initial string) (http.Handler, *usage.UsageDomain, string) {
	t.Helper()
	dir := t.TempDir()
	usagePath := filepath.Join(dir, "channel_usage.json")
	if initial != "" {
		var items []map[string]any
		if err := jsonio.Unmarshal([]byte(initial), &items); err != nil {
			t.Fatal(err)
		}
		if err := jsonio.WriteJSON(context.Background(), usagePath, items, jsonio.WithBackup()); err != nil {
			t.Fatal(err)
		}
	}
	flags := usageHTTPFlags{control.DomainUsage: active}
	mgr := control.NewManager([]string{control.DomainUsage}, flags)
	if active {
		if err := control.NewController(mgr, nil).Switch(control.DomainUsage, "snap-http-c5c", "operator"); err != nil {
			t.Fatal(err)
		}
		persistOwnerAfterSwitch(t, mgr, control.DomainUsage)
	}
	domain := usage.NewUsageDomain(mgr, usagePath)
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(Options{
		Config:    store,
		Logger:    observability.NewLogger(nil),
		Storage:   storage.Memory{},
		Control:   mgr,
		UsageRepo: domain,
	})
	return server.Handler(), domain, usagePath
}

// doUsageRequest 发送 usage 写路由请求。
func doUsageRequest(t *testing.T, handler http.Handler, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestUsageAppendRoutesRequireAdminBearer(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")

	// 无认证 → 401。
	req := httptest.NewRequest(http.MethodPost, "/api/usage/append", strings.NewReader(`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := decodeLogsMap(t, rec)["detail"]; !ok {
		t.Fatalf("non-v1 envelope missing detail: %s", rec.Body.String())
	}

	// x-api-key 不能认证 admin 写路由 → 401。
	req = httptest.NewRequest(http.MethodPost, "/api/usage/append", strings.NewReader(`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`))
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
	userHandler := NewServer(Options{Config: store, Storage: userStore, Control: control.NewManager([]string{control.DomainUsage}, usageHTTPFlags{control.DomainUsage: true})}).Handler()
	rec = doUsageRequest(t, userHandler, http.MethodPost, "/api/usage/append", `{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`, "sk-user-live")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestUsageWriteRoutesMethodNotAllowed(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")
	for _, path := range []string{"/api/usage/append", "/api/usage/retention"} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
			rec := doUsageRequest(t, handler, method, path, "", "test-admin")
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d body=%s", method, path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestUsageAppendMalformedBody(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")
	cases := map[string]string{
		"bad_json":         `{not-json`,
		"non_object":       `[1,2,3]`,
		"empty_body":       ``,
		"field_wrong_type": `{"trace_id":123,"channel":"c","account_id":"a","action":"chat","result":"success"}`,
		"gen_wrong_type":   `{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success","expected_generation":"x"}`,
		"idem_wrong_type":  `{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success","idempotency_key":5}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/append", body, "test-admin")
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

func TestUsageRetentionMalformedBody(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")
	cases := map[string]string{
		"bad_json":        `{not-json`,
		"non_object":      `[1,2,3]`,
		"empty_body":      ``,
		"days_wrong_type": `{"retention_days":"x"}`,
		"gen_wrong_type":  `{"retention_days":30,"expected_generation":"x"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/retention", body, "test-admin")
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

func TestUsageAppendSuccessPersistsAndReturnsMeta(t *testing.T) {
	handler, domain, usagePath := usageWriteHTTPFixture(t, true, "")
	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"id":"app-1","trace_id":"tr-1","channel":"test","account_id":"acc1","action":"chat","result":"success","cost":{"credits":1.5,"quota":2}}`,
		"test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeLogsMap(t, rec)
	if payload["generation"] != float64(1) || payload["idempotent"] != false || payload["degraded"] != false {
		t.Fatalf("commit meta = %#v", payload)
	}
	if payload["snapshot_id"] == "" {
		t.Fatalf("snapshot_id missing: %#v", payload)
	}
	item, ok := payload["item"].(map[string]any)
	if !ok || item["id"] != "app-1" || item["action"] != "chat" || item["result"] != "success" {
		t.Fatalf("item = %#v", payload["item"])
	}
	if got := domain.Generation(); got != 1 {
		t.Fatalf("domain generation = %d", got)
	}
	// 磁盘上追加成功。
	items, err := readUsageFile(t, usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["id"] != "app-1" {
		t.Fatalf("persisted = %+v", items)
	}
	if _, err := os.Stat(usagePath + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// readUsageFile 读取 channel_usage.json 并按裸 JSON list 解码（测试辅助）。
func readUsageFile(t *testing.T, path string) ([]map[string]any, error) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var items []map[string]any
	if err := jsonio.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func TestUsageAppendValidationError(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")
	// 缺 trace_id → 域 Normalize 拒绝 → 400 validation_error。
	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"channel":"test","account_id":"acc1","action":"chat","result":"success"}`, "test-admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeLogsMap(t, rec)
	detail, ok := payload["detail"].(map[string]any)
	if !ok || detail["code"] != "validation_error" {
		t.Fatalf("envelope = %#v", payload)
	}
}

func TestUsageWriteDefaultOwnerAndUnwiredFailClosed(t *testing.T) {
	// 默认 inactive/python + flag 关 → 503 write_not_enabled。
	handler, domain, usagePath := usageWriteHTTPFixture(t, false, "")
	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("default owner status = %d body=%s", rec.Code, rec.Body.String())
	}
	// 拒绝写不创建文件。
	if _, statErr := os.Stat(usagePath); !os.IsNotExist(statErr) {
		t.Fatal("rejected write created file")
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation advanced on rejected write: %d", got)
	}

	// UsageRepo nil（路径未装配，JSON backend）→ 503 write_not_enabled，不 panic。
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := control.NewManager([]string{control.DomainUsage}, usageHTTPFlags{control.DomainUsage: true})
	if err := control.NewController(mgr, nil).Switch(control.DomainUsage, "snap-c5c-nil", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainUsage)
	nilRepoHandler := NewServer(Options{
		Config: store, Storage: usageJSONPathlessReader{}, Control: mgr,
	}).Handler()
	rec = doUsageRequest(t, nilRepoHandler, http.MethodPost, "/api/usage/append",
		`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("nil repo status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 非 JSON backend（仓库 nil）→ 503 storage_backend_unsupported，不连库。
	nonJSONHandler := NewServer(Options{
		Config:  store,
		Storage: storage.Unsupported{Kind: storage.BackendPostgres},
		Control: mgr,
	}).Handler()
	rec = doUsageRequest(t, nonJSONHandler, http.MethodPost, "/api/usage/append",
		`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "storage_backend_unsupported") {
		t.Fatalf("non-JSON backend status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestUsageAppendGenerationAndIdempotencyConflict(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")
	// 先写入一条推进 generation=1。
	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"id":"a","trace_id":"tr-a","channel":"c","account_id":"acc","action":"chat","result":"success"}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("first = %d %s", rec.Code, rec.Body.String())
	}
	// 过期 expected_generation → 409。
	rec = doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"id":"b","trace_id":"tr-b","channel":"c","account_id":"acc","action":"chat","result":"success","expected_generation":0}`, "test-admin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale generation status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeLogsMap(t, rec)
	detail := payload["detail"].(map[string]any)
	if detail["code"] != "generation_conflict" {
		t.Fatalf("stale generation envelope = %#v", payload)
	}
	// 同 idempotency_key 不同请求 → 409。
	rec = doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"id":"b","trace_id":"tr-b","channel":"c","account_id":"acc","action":"chat","result":"success","idempotency_key":"idem-1"}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("idem first = %d %s", rec.Code, rec.Body.String())
	}
	rec = doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"id":"c","trace_id":"tr-c","channel":"c","account_id":"acc","action":"chat","result":"success","idempotency_key":"idem-1"}`, "test-admin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("idem conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload = decodeLogsMap(t, rec)
	detail = payload["detail"].(map[string]any)
	if detail["code"] != "idempotency_conflict" {
		t.Fatalf("idem conflict envelope = %#v", payload)
	}
}

// TestUsageWriteResponseHasNoSecret 验证响应不携带 raw credential（note/extra/cost 脱敏）。
func TestUsageWriteResponseHasNoSecret(t *testing.T) {
	handler, _, _ := usageWriteHTTPFixture(t, true, "")
	// note 含 Bearer 裸 token；extra 的敏感键值与字符串值都含凭证；cost 的
	// access_token/password 也必须被 SanitizeValue 脱敏后才落盘与回显。
	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/append",
		`{"id":"sec-1","trace_id":"tr-sec","channel":"c","account_id":"acc","action":"chat","result":"success","note":"Bearer sk-live-secret-token-abcdefghijklm","cost":{"credits":1,"access_token":"sk-live-secret-token-abcdefghijklm","password":"super-secret-pw"},"extra":{"access_token":"sk-live-secret-token-abcdefghijklm","raw":"Bearer another-secret-token-abcdefghijklm"}}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "sk-live-secret-token") || strings.Contains(body, "another-secret-token") || strings.Contains(body, "super-secret") {
		t.Fatalf("response leaked secret: %s", body)
	}
	// 泛型 500：错误文本经脱敏，不回显内部信息。
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr := control.NewManager([]string{control.DomainUsage}, usageHTTPFlags{control.DomainUsage: true})
	if err := control.NewController(mgr, nil).Switch(control.DomainUsage, "snap-c5c-500", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainUsage)
	errServer := NewServer(Options{
		Config: store, Storage: storage.Memory{}, Control: mgr,
		UsageRepo: &usageErrRepo{},
	}).Handler()
	rec = doUsageRequest(t, errServer, http.MethodPost, "/api/usage/append",
		`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`, "test-admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("err status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "injected") || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("error leaked internal detail: %s", rec.Body.String())
	}
}

func TestUsageRetentionSuccessAggregatesAndDeletes(t *testing.T) {
	now := time.Now().UTC()
	oldDay := now.AddDate(0, 0, -40)
	recent := now.AddDate(0, 0, -2)
	initial := `[{"id":"old-1","ts":` + itoa(oldDay.Unix()) + `,"trace_id":"tr-o1","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":1,"quota":2}},` +
		`{"id":"old-2","ts":` + itoa(oldDay.Unix()) + `,"trace_id":"tr-o2","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":2,"quota":1}},` +
		`{"id":"recent","ts":` + itoa(recent.Unix()) + `,"trace_id":"tr-r","channel":"test","account_id":"acc1","action":"image","result":"success","cost":{"credits":9,"quota":9}}]`
	handler, domain, usagePath := usageWriteHTTPFixture(t, true, initial)

	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/retention", `{"retention_days":0}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeLogsMap(t, rec)
	if payload["aggregate_rows_written"] != float64(1) {
		t.Fatalf("aggregate_rows_written = %#v body=%s", payload["aggregate_rows_written"], rec.Body.String())
	}
	if payload["deleted"] != float64(2) {
		t.Fatalf("deleted = %#v body=%s", payload["deleted"], rec.Body.String())
	}
	if payload["generation"] != float64(1) || payload["idempotent"] != false || payload["degraded"] != false {
		t.Fatalf("commit meta = %#v", payload)
	}
	if got := domain.Generation(); got != 1 {
		t.Fatalf("domain generation = %d", got)
	}
	items, err := readUsageFile(t, usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("persisted = %+v", items)
	}
	dayKey := oldDay.Format("2006-01-02")
	foundAgg := false
	foundRecent := false
	for _, item := range items {
		if item["trace_id"] == "daily-agg:"+dayKey+":test:acc1:image:success" {
			foundAgg = true
			cost := item["cost"].(map[string]any)
			if cost["aggregated"] != true || cost["day"] != dayKey {
				t.Fatalf("aggregate cost = %+v", cost)
			}
		}
		if item["id"] == "recent" {
			foundRecent = true
		}
	}
	if !foundAgg || !foundRecent {
		t.Fatalf("aggregate/recent missing: %+v", items)
	}
}

func TestUsageRetentionDefaultOwnerFailClosed(t *testing.T) {
	now := time.Now().UTC()
	oldDay := now.AddDate(0, 0, -40)
	initial := `[{"id":"old","ts":` + itoa(oldDay.Unix()) + `,"trace_id":"tr-o","channel":"test","account_id":"acc1","action":"image","result":"success"}]`
	handler, domain, usagePath := usageWriteHTTPFixture(t, false, initial)
	before, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	rec := doUsageRequest(t, handler, http.MethodPost, "/api/usage/retention", `{"retention_days":0}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("default owner status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation advanced: %d", got)
	}
	after, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("rejected retention modified file")
	}
}

// usageErrRepo 注入一个总是返回内部错误的 repository，验证 500 脱敏。
type usageErrRepo struct{}

func (*usageErrRepo) Generation() uint64 { return 0 }
func (*usageErrRepo) Append(context.Context, usage.Entry, usage.WriteMeta, usage.Actor) (usage.AppendResult, error) {
	return usage.AppendResult{}, errors.New("injected internal failure with sk-live-secret")
}
func (*usageErrRepo) RunRetention(context.Context, int, usage.WriteMeta, usage.Actor) (usage.RetentionResult, error) {
	return usage.RetentionResult{}, errors.New("injected internal failure with sk-live-secret")
}
func (*usageErrRepo) Query(context.Context, storage.UsageQuery) ([]map[string]any, error) {
	return nil, nil
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
