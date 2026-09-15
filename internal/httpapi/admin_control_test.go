package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// controlStatusFlags 是 control status 测试用的 flag provider。
type controlStatusFlags map[string]bool

func (f controlStatusFlags) DomainEnabled(domain string) bool { return f[domain] }

// controlStatusHandler 构造带指定 control.Manager 的完整 handler。
func controlStatusHandler(t *testing.T, store *config.Store, mgr *control.Manager) http.Handler {
	t.Helper()
	return NewServer(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{},
		Control: mgr,
	}).Handler()
}

func controlStatusStore(t *testing.T) *config.Store {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func controlStatusRequest(handler http.Handler, method, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/admin/control/status", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestControlStatusRequiresAdmin(t *testing.T) {
	store := controlStatusStore(t)
	handler := controlStatusHandler(t, store, control.NewManager(control.DefaultDomains, nil))

	// 缺失凭据 → 401，detail envelope 带 code。
	rec := controlStatusRequest(handler, http.MethodGet, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "authentication_error" || detail["error"] == "" {
		t.Fatalf("missing auth envelope = %#v", payload)
	}

	// 无效凭据 → 401。
	rec = controlStatusRequest(handler, http.MethodGet, "sk-wrong")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid auth status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()
	if !strings.Contains(string(body), "authentication_error") {
		t.Fatalf("invalid auth envelope = %s", body)
	}

	// x-api-key 不兼容该管理端点 → 401。
	req := httptest.NewRequest(http.MethodGet, "/api/admin/control/status", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key status = %d body=%s", rec.Code, rec.Body.String())
	}

	// admin Bearer → 200。
	rec = controlStatusRequest(handler, http.MethodGet, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestControlStatusRejectsRegularUser(t *testing.T) {
	store := controlStatusStore(t)
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth_keys.json")
	raw := `{"items":[{"id":"user-1","name":"Studio","role":"user","key_hash":"` +
		auth.HashKey("sk-user-live") + `","enabled":true,"allowed_channels":[]}]}`
	if err := os.WriteFile(authPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{AuthKeysPath: authPath})
	handler := NewServer(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: reader,
		Control: control.NewManager(control.DefaultDomains, nil),
	}).Handler()

	rec := controlStatusRequest(handler, http.MethodGet, "sk-user-live")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("regular user status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "permission_error") || !strings.Contains(body, "需要管理员权限") {
		t.Fatalf("regular user envelope = %s", body)
	}
}

func TestControlStatusMethodNotAllowed(t *testing.T) {
	store := controlStatusStore(t)
	handler := controlStatusHandler(t, store, control.NewManager(control.DefaultDomains, nil))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodHead} {
		rec := controlStatusRequest(handler, method, "test-auth")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d body=%s", method, rec.Code, rec.Body.String())
		}
		if method == http.MethodHead {
			// HEAD 语义下响应体为空，只校验状态码。
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
			}
			continue
		}
		body := rec.Body.String()
		if !strings.Contains(body, "method_not_allowed") || !strings.Contains(body, "Method Not Allowed") {
			t.Fatalf("%s envelope = %s", method, body)
		}
	}
}

func TestControlStatusNilControlUnavailable(t *testing.T) {
	store := controlStatusStore(t)
	handler := NewServer(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{},
	}).Handler()
	rec := controlStatusRequest(handler, http.MethodGet, "test-auth")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil control status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "control_unavailable") {
		t.Fatalf("nil control envelope = %s", rec.Body.String())
	}
}

// TestControlStatusShapeAndReadOnlyNoSideEffects 验证成功响应形状、默认域覆盖，
// 以及 status 是严格只读：不创建文件、不推进 generation、不续租、不改变回滚窗口。
func TestControlStatusShapeAndReadOnlyNoSideEffects(t *testing.T) {
	store := controlStatusStore(t)
	ownerDir := t.TempDir()
	mgr := control.NewManager(control.DefaultDomains, controlStatusFlags{control.DomainSettings: true})
	mgr.SetDir(ownerDir)
	if err := control.NewController(mgr, nil).Switch(control.DomainSettings, "snap-status", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainSettings)
	before := mgr.DomainStatus(control.DomainSettings)
	if !before.CanWrite || before.Generation != 1 {
		t.Fatalf("precondition: active+go settings must be writable, got %+v", before)
	}
	// 严格只读：status GET 前后 owner 目录文件集合必须一致（不新增、不删除、不改写）。
	// owner/data 原子切换要求 active+go 已落盘，因此目录在 GET 前已有 owner 文件；
	// 断言的是 GET 本身不产生任何目录副作用。
	beforeEntries, err := os.ReadDir(ownerDir)
	if err != nil {
		t.Fatal(err)
	}
	handler := controlStatusHandler(t, store, mgr)

	rec := controlStatusRequest(handler, http.MethodGet, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Domains []map[string]any `json:"domains"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Domains) != len(control.DefaultDomains) {
		t.Fatalf("domains = %d, want %d", len(payload.Domains), len(control.DefaultDomains))
	}
	byDomain := map[string]map[string]any{}
	for _, item := range payload.Domains {
		domain, _ := item["domain"].(string)
		byDomain[domain] = item
	}

	// active+go settings：flag 开、可写、stop proof permissive 视为 valid、租约与
	// 回滚截止存在。
	settings := byDomain[control.DomainSettings]
	for _, key := range []string{"domain", "state", "owner", "generation", "flag_enabled",
		"can_write", "stop_proof", "stop_proof_valid", "lease_ttl_seconds", "lease_expired",
		"degraded", "updated_at"} {
		if _, ok := settings[key]; !ok {
			t.Fatalf("settings missing %s: %#v", key, settings)
		}
	}
	if settings["state"] != "active" || settings["owner"] != "go" {
		t.Fatalf("settings owner/state = %#v", settings)
	}
	if settings["flag_enabled"] != true || settings["can_write"] != true {
		t.Fatalf("settings flag/can_write = %#v", settings)
	}
	if settings["stop_proof"] != "permissive" || settings["stop_proof_valid"] != true {
		t.Fatalf("settings stop proof = %#v", settings)
	}
	if settings["generation"] != float64(1) {
		t.Fatalf("settings generation = %#v", settings)
	}
	if settings["lease_ttl_seconds"] != float64(300) || settings["lease_expired"] != false {
		t.Fatalf("settings lease = %#v", settings)
	}
	if _, ok := settings["lease_expires_at"]; !ok {
		t.Fatalf("active settings must expose lease_expires_at: %#v", settings)
	}
	if _, ok := settings["rollback_deadline"]; !ok {
		t.Fatalf("active settings must expose rollback_deadline: %#v", settings)
	}

	// 默认 inactive/python 域：flag 关、拒写、无租约/回滚字段。
	logs := byDomain[control.DomainLogs]
	if logs["state"] != "inactive" || logs["owner"] != "python" || logs["can_write"] != false ||
		logs["flag_enabled"] != false || logs["generation"] != float64(0) || logs["degraded"] != false {
		t.Fatalf("default logs domain = %#v", logs)
	}
	if _, ok := logs["lease_expires_at"]; ok {
		t.Fatalf("inactive domain must not expose lease_expires_at: %#v", logs)
	}
	if _, ok := logs["rollback_deadline"]; ok {
		t.Fatalf("inactive domain must not expose rollback_deadline: %#v", logs)
	}

	// 严格只读：status GET 不新增/删除/改写 owner 目录中的任何文件。
	afterEntries, err := os.ReadDir(ownerDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterEntries) != len(beforeEntries) {
		t.Fatalf("status GET mutated owner dir: before=%v after=%v", beforeEntries, afterEntries)
	}
	for i := range beforeEntries {
		if beforeEntries[i].Name() != afterEntries[i].Name() || beforeEntries[i].IsDir() != afterEntries[i].IsDir() {
			t.Fatalf("status GET mutated owner dir: before=%v after=%v", beforeEntries, afterEntries)
		}
	}

	// 第二次 GET：generation / lease / rollback deadline 不变（不续租、不推进）。
	rec = controlStatusRequest(handler, http.MethodGet, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d body=%s", rec.Code, rec.Body.String())
	}
	var second struct {
		Domains []map[string]any `json:"domains"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	var settingsAfter map[string]any
	for _, item := range second.Domains {
		if item["domain"] == control.DomainSettings {
			settingsAfter = item
		}
	}
	if settingsAfter["generation"] != settings["generation"] ||
		settingsAfter["lease_expires_at"] != settings["lease_expires_at"] ||
		settingsAfter["rollback_deadline"] != settings["rollback_deadline"] {
		t.Fatalf("status GET mutated owner state: before=%#v after=%#v", settings, settingsAfter)
	}
	after := mgr.DomainStatus(control.DomainSettings)
	if after.Generation != before.Generation || !after.LeaseExpiresAt.Equal(before.LeaseExpiresAt) {
		t.Fatalf("manager state changed after status GET: %+v -> %+v", before, after)
	}
}

// TestControlStatusDegradedOmitsPathAndSecrets 验证损坏 owner 状态只投影 degraded
// 布尔，响应绝不携带 owner 文件路径或 credential 类关键字。
func TestControlStatusDegradedOmitsPathAndSecrets(t *testing.T) {
	store := controlStatusStore(t)
	ownerDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ownerDir, control.DomainSettings+".json"), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := control.NewManager([]string{control.DomainSettings, control.DomainLogs}, nil)
	mgr.SetDir(ownerDir)
	if err := mgr.LoadDir(ownerDir); err == nil {
		t.Fatal("corrupt owner file must surface a load error")
	}
	if ds := mgr.DomainStatus(control.DomainSettings); ds.Degraded == "" {
		t.Fatal("corrupt owner must be degraded")
	}
	handler := controlStatusHandler(t, store, mgr)

	rec := controlStatusRequest(handler, http.MethodGet, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	var payload struct {
		Domains []map[string]any `json:"domains"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	for _, item := range payload.Domains {
		if item["domain"] == control.DomainSettings {
			settings = item
		}
	}
	if settings["degraded"] != true || settings["state"] != "inactive" || settings["owner"] != "python" {
		t.Fatalf("degraded settings = %#v", settings)
	}
	// 底层错误文本可能携带路径，禁止进入响应。
	if _, ok := settings["degraded_error"]; ok {
		t.Fatalf("degraded error text leaked: %#v", settings)
	}
	for _, forbidden := range []string{ownerDir, "settings.json", "access_token", "key_hash", "password", "refresh_token", "cookie", "Bearer"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("control status leaked %q: %s", forbidden, body)
		}
	}
}
