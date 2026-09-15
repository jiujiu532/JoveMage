package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// controlFlags 是 C1 HTTP 测试的 control flag provider。
type controlFlags map[string]bool

func (f controlFlags) DomainEnabled(domain string) bool { return f[domain] }

// settingsServer 构造一个带真实 config.json 路径的 Server，可选装配 Control。
func settingsServer(t *testing.T, body string, mgr *control.Manager) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: path, Version: "0.9.1", Env: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	h := NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{},
		Control: mgr,
	})
	return h, path
}

func settingsPost(t *testing.T, handler http.Handler, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func readRaw(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func decodeResult(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body not JSON: %s", rec.Body.String())
	}
	return payload
}

func TestSettingsPostRequiresAdmin(t *testing.T) {
	handler, _ := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, nil)

	// 无 token → 401
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d body=%s", rec.Code, rec.Body.String())
	}

	// user key → 403
	userHandler := NewWithOptions(Options{
		Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
		Storage: storage.Memory{AuthKeys: userKeyStore()},
	})
	rec = settingsPost(t, userHandler, "sk-user-live", `{}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSettingsPostEmptyPatchNoOwnerGate(t *testing.T) {
	// Control 为 nil（未装配控制面）时，空 patch 也应返回当前 config。
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, nil)
	before, _ := os.ReadFile(path)

	rec := settingsPost(t, handler, "test-auth", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	cfg, _ := payload["config"].(map[string]any)
	if cfg == nil {
		t.Fatalf("config missing: %#v", payload)
	}
	if payload["generation"] != float64(0) {
		t.Fatalf("generation = %#v", payload["generation"])
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("empty patch must not write config.json")
	}
}

func TestSettingsPostOwnerGateDisabled(t *testing.T) {
	// owner inactive + flag on → WithWrite 拒写 → 503。
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)

	rec := settingsPost(t, handler, "test-auth", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("inactive owner status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("detail = %#v", detail)
	}
	raw := readRaw(t, path)
	if raw["base_url"] != "http://old" {
		t.Fatalf("file must be unchanged: %#v", raw["base_url"])
	}
}

func TestSettingsPostControlNil(t *testing.T) {
	// Control 为 nil → 503。
	handler, _ := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, nil)
	rec := settingsPost(t, handler, "test-auth", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSettingsPostSuccessfulWriteWithOwnerActive(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)

	rec := settingsPost(t, handler, "test-auth", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	if payload["generation"] != float64(1) || payload["previous_generation"] != float64(0) {
		t.Fatalf("generation = %#v / prev = %#v", payload["generation"], payload["previous_generation"])
	}
	if payload["apply_mode"] != "hot" {
		t.Fatalf("apply_mode = %#v", payload["apply_mode"])
	}
	raw := readRaw(t, path)
	if raw["base_url"] != "http://new" {
		t.Fatalf("base_url on disk = %#v", raw["base_url"])
	}
	if _, ok := readRaw(t, path+".bak")["base_url"]; !ok {
		t.Fatal("backup missing after write")
	}
}

func TestSettingsPostProxyPatchRefreshesRegistry(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, _ := settingsServer(t, `{"auth-key":"test-auth","proxy":"http://old:8080","proxy_runtime":{"enabled":true,"egress_mode":"single_proxy","proxy_url":"http://old-runtime:8080"}}`, mgr)

	rec := settingsPost(t, handler, "test-auth", `{"proxy":"http://alice:new-secret@new:8080","proxy_runtime":{"enabled":true,"egress_mode":"single_proxy","proxy_url":"http://bob:runtime-secret@runtime:8080"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings write status = %d %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/proxy/runtime", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	proxyRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyRec, req)
	if proxyRec.Code != http.StatusOK {
		t.Fatalf("proxy runtime status = %d %s", proxyRec.Code, proxyRec.Body.String())
	}
	body := proxyRec.Body.String()
	if strings.Contains(body, "new-secret") || strings.Contains(body, "runtime-secret") {
		t.Fatalf("runtime projection leaked secret: %s", body)
	}
	if !strings.Contains(body, "runtime:8080") || !strings.Contains(body, "[REDACTED]@") {
		t.Fatalf("runtime projection was not refreshed/masked: %s", body)
	}
}

func TestSettingsPostFlatAndPatchWrapperDTO(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)

	// 新 DTO：patch 包装 + expected_generation + idempotency_key。
	rec := settingsPost(t, handler, "test-auth", `{"patch":{"base_url":"http://dto"},"expected_generation":0,"idempotency_key":"dto-op"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("DTO status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	if payload["generation"] != float64(1) || payload["idempotent"] != false {
		t.Fatalf("payload = %#v", payload)
	}

	// 幂等重放：同 key 同 patch → Idempotent=true，generation 不前进。
	rec = settingsPost(t, handler, "test-auth", `{"patch":{"base_url":"http://dto"},"expected_generation":1,"idempotency_key":"dto-op"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("replay status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload = decodeResult(t, rec)
	if payload["generation"] != float64(1) || payload["idempotent"] != true {
		t.Fatalf("replay payload = %#v", payload)
	}
	if raw := readRaw(t, path); raw["base_url"] != "http://dto" {
		t.Fatalf("base_url on disk = %#v", raw["base_url"])
	}
}

func TestSettingsPostGenerationConflict(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)

	// 第一次写入使 generation=1。
	if rec := settingsPost(t, handler, "test-auth", `{"base_url":"http://one"}`); rec.Code != http.StatusOK {
		t.Fatalf("first write status = %d body=%s", rec.Code, rec.Body.String())
	}
	// 用 stale expected_generation=0 再写 → 409。
	rec := settingsPost(t, handler, "test-auth", `{"patch":{"base_url":"http://two"},"expected_generation":0}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "generation_conflict" {
		t.Fatalf("detail = %#v", detail)
	}
	if raw := readRaw(t, path); raw["base_url"] != "http://one" {
		t.Fatalf("file must be unchanged: %#v", raw["base_url"])
	}
}

func TestSettingsPostValidationError(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","image_storage":{"enabled":false,"mode":"local"}}`, mgr)

	rec := settingsPost(t, handler, "test-auth", `{"image_storage":{"enabled":true,"mode":"webdav"}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("detail = %#v", detail)
	}
	storageMap, _ := readRaw(t, path)["image_storage"].(map[string]any)
	if enabled, _ := storageMap["enabled"].(bool); enabled {
		t.Fatal("file must be unchanged on validation error")
	}
}

func TestSettingsPostMalformedBody(t *testing.T) {
	handler, _ := settingsServer(t, `{"auth-key":"test-auth"}`, nil)
	for _, body := range []string{"not-json", `{"patch":123}`, `{"patch":{},"expected_generation":-1}`} {
		rec := settingsPost(t, handler, "test-auth", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%q status = %d body=%s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestParseSettingsUpdatePreservesBigInt(t *testing.T) {
	// jsonio.Unmarshal（UseNumber）契约：patch 中的 >2^53 数值必须保留字面量，
	// 不能被 encoding/json 的 float64 降精度。
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(
		`{"patch":{"unreachable_threshold":9007199254740993},"expected_generation":0}`))
	parsed, err := parseSettingsUpdate(req)
	if err != nil {
		t.Fatal(err)
	}
	num, ok := parsed.Patch["unreachable_threshold"].(json.Number)
	if !ok {
		t.Fatalf("unreachable_threshold type = %T, want json.Number", parsed.Patch["unreachable_threshold"])
	}
	if num.String() != "9007199254740993" {
		t.Fatalf("unreachable_threshold = %s, want exact literal 9007199254740993", num.String())
	}
	if parsed.ExpectedGeneration == nil || *parsed.ExpectedGeneration != 0 {
		t.Fatalf("expected_generation = %v, want 0", parsed.ExpectedGeneration)
	}
}

func TestSettingsPostRestartRequiredApplyMode(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, _ := settingsServer(t, `{"auth-key":"test-auth"}`, mgr)
	rec := settingsPost(t, handler, "test-auth", `{"firefly_enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	if payload["apply_mode"] != "restart_required" {
		t.Fatalf("apply_mode = %#v", payload["apply_mode"])
	}
}

func TestSettingsGetReturnsGeneration(t *testing.T) {
	handler, _ := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	gen, ok := payload["generation"]
	if !ok {
		t.Fatalf("generation missing: %#v", payload)
	}
	if gen != float64(0) {
		t.Fatalf("generation = %#v, want 0", gen)
	}
	cfg, _ := payload["config"].(map[string]any)
	if cfg == nil || cfg["base_url"] != "http://old" {
		t.Fatalf("config = %#v", cfg)
	}
}

func TestSettingsHeadReturnsEmptyBody(t *testing.T) {
	handler, _ := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, nil)

	req := httptest.NewRequest(http.MethodHead, "/api/settings", nil)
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
}

func TestSettingsPostEmptyPatchBypassesOwnerGate(t *testing.T) {
	// owner active 时空 patch 也不写盘、不前进 generation（handler 在 WithWrite 前短路）。
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)
	before, _ := os.ReadFile(path)

	rec := settingsPost(t, handler, "test-auth", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	if payload["generation"] != float64(0) {
		t.Fatalf("generation = %#v, want 0", payload["generation"])
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("empty patch must not write config.json")
	}
}

func TestSettingsPost500DoesNotEchoPath(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)

	// 破坏写目标：把 config.json 换成同名目录，使原子替换必然失败（ReplaceError → 500）。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := settingsPost(t, handler, "test-auth", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "config.json") || strings.Contains(body, filepath.Base(path)) || strings.Contains(body, "\\") {
		t.Fatalf("500 must not echo internal path, body=%s", body)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body not JSON: %s", body)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "settings_write_failed" {
		t.Fatalf("detail = %#v", detail)
	}
}

// TestSettingsPostFailsClosedAfterRestoreFailure 是回归测试：写失败且恢复也失败后
// Store 必须持久 fail-closed —— 触发写失败的请求按普通失败处理（500，不回显路径），
// 后续 Settings 写一律 503 settings_unavailable。
func TestSettingsPostFailsClosedAfterRestoreFailure(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainSettings}, controlFlags{control.DomainSettings: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	handler, path := settingsServer(t, `{"auth-key":"test-auth","base_url":"http://old"}`, mgr)

	// 把 config.json 换成同名目录：主写与恢复写都失败 → Store 持久 fail-closed。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	first := settingsPost(t, handler, "test-auth", `{"base_url":"http://new"}`)
	if first.Code != http.StatusInternalServerError {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	// Store 已 fail-closed：后续写 → 503 settings_unavailable。
	second := settingsPost(t, handler, "test-auth", `{"base_url":"http://other"}`)
	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf("subsequent status = %d body=%s", second.Code, second.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "settings_unavailable" {
		t.Fatalf("code = %#v body=%s", detail["code"], second.Body.String())
	}
}

func mustLoadFromMap(t *testing.T, raw map[string]any) *config.Store {
	t.Helper()
	store, err := config.LoadFromMap(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}
