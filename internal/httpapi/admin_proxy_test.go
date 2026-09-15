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

// 本文件覆盖 Phase C2 Proxy 域 HTTP 写 handler（internal/httpapi/admin_proxy.go）：
// POST /api/proxy/profiles|groups upsert 与 DELETE /api/proxy/profiles/{id}|
// groups/{id}，含 admin 鉴权、owner gate（control.DomainProxy）、generation/
// idempotency、引用保护与写后注册表重建。

func proxyWriteServer(t *testing.T, body string, mgr *control.Manager, accounts []map[string]any) (http.Handler, string) {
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
		Storage: storage.Memory{Accounts: accounts},
		Control: mgr,
	})
	return h, path
}

func activeProxyManager(t *testing.T) *control.Manager {
	t.Helper()
	mgr := control.NewManager([]string{control.DomainProxy}, controlFlags{control.DomainProxy: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainProxy, "snap-c2", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainProxy)
	return mgr
}

func proxyAdminRequest(t *testing.T, handler http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestProxyProfileUpsertRequiresAdmin(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	// 无 token → 401
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/profiles", strings.NewReader(`{"name":"x"}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d %s", rec.Code, rec.Body.String())
	}

	// user key → 403
	userHandlerWithKeys := NewWithOptions(Options{
		Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
		Storage: storage.Memory{AuthKeys: userKeyStore()},
		Control: mgr,
	})
	rec = proxyAdminRequest(t, userHandlerWithKeys, http.MethodPost, "/api/proxy/profiles", "sk-user-live", `{"name":"x"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyProfileUpsertOwnerGateDisabled(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainProxy}, controlFlags{control.DomainProxy: true})
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", `{"name":"office","proxy":"http://x:8080"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("inactive owner status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("detail = %#v", detail)
	}
	if raw := readRaw(t, path); raw["proxy_profiles"] != nil {
		t.Fatalf("file must be unchanged: %#v", raw["proxy_profiles"])
	}
}

func TestProxyProfileUpsertControlNil(t *testing.T) {
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil, nil)
	rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", `{"name":"office","proxy":"http://x:8080"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("control-nil status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestProxyProfileUpsertSuccessfulWritesAndReloadsRegistry(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth",
		`{"id":"office","name":"Office","proxy":"http://alice:s3cret@10.0.0.8:8080","enabled":true,"notes":"main"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	if payload["generation"] != float64(1) || payload["previous_generation"] != float64(0) {
		t.Fatalf("generation = %#v / prev = %#v", payload["generation"], payload["previous_generation"])
	}
	if payload["idempotent"] != false {
		t.Fatalf("idempotent = %#v", payload["idempotent"])
	}
	profile, _ := payload["profile"].(map[string]any)
	if profile == nil || profile["id"] != "office" || profile["proxy"] != "http://alice:s3cret@10.0.0.8:8080" {
		t.Fatalf("profile = %#v", payload["profile"])
	}

	// 写回磁盘
	raw := readRaw(t, path)
	profiles, _ := raw["proxy_profiles"].([]any)
	if len(profiles) != 1 {
		t.Fatalf("on-disk profiles = %#v", raw["proxy_profiles"])
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup missing: %v", err)
	}

	// 写后注册表重建：/api/proxy 聚合反映新 profile（脱敏）
	agg := proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy", "test-auth", "")
	if agg.Code != http.StatusOK {
		t.Fatalf("aggregate status = %d %s", agg.Code, agg.Body.String())
	}
	var snapshot map[string]any
	if err := json.Unmarshal(agg.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	namedProfiles, _ := snapshot["named_profiles"].([]any)
	if len(namedProfiles) != 1 {
		t.Fatalf("named_profiles = %#v", snapshot["named_profiles"])
	}
	p := namedProfiles[0].(map[string]any)
	if p["id"] != "office" || p["has_proxy"] != true {
		t.Fatalf("aggregate profile = %#v", p)
	}
	if masked, _ := p["masked_url"].(string); masked == "" || strings.Contains(masked, "s3cret") {
		t.Fatalf("aggregate masked_url = %q", p["masked_url"])
	}
}

func TestProxyProfileUpsertCreateOnlyConflict(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`, mgr, nil)

	rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", `{"id":"office","proxy":"http://new:8080","create_only":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "validation_error" {
		t.Fatalf("detail = %#v", detail)
	}
	if raw := readRaw(t, path); len(raw["proxy_profiles"].([]any)) != 1 {
		t.Fatalf("file must be unchanged: %#v", raw["proxy_profiles"])
	}
}

func TestProxyProfileDeleteReferenceProtected(t *testing.T) {
	mgr := activeProxyManager(t)
	accounts := []map[string]any{{"access_token": "tok", "proxy": "profile:office"}}
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`, mgr, accounts)

	rec := proxyAdminRequest(t, handler, http.MethodDelete, "/api/proxy/profiles/office", "test-auth", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "reference_conflict" {
		t.Fatalf("detail = %#v", detail)
	}
	if raw := readRaw(t, path); len(raw["proxy_profiles"].([]any)) != 1 {
		t.Fatalf("file must be unchanged: %#v", raw["proxy_profiles"])
	}
}

func TestProxyProfileDeleteNotFound(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)
	rec := proxyAdminRequest(t, handler, http.MethodDelete, "/api/proxy/profiles/ghost", "test-auth", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "not_found" {
		t.Fatalf("detail = %#v", detail)
	}
}

func TestProxyProfileDeleteSuccessful(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`, mgr, nil)

	rec := proxyAdminRequest(t, handler, http.MethodDelete, "/api/proxy/profiles/office", "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	if payload["deleted"] != "office" {
		t.Fatalf("deleted = %#v", payload["deleted"])
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("generation = %#v", payload["generation"])
	}
	raw := readRaw(t, path)
	if profiles, _ := raw["proxy_profiles"].([]any); len(profiles) != 0 {
		t.Fatalf("on-disk profiles = %#v", raw["proxy_profiles"])
	}
}

func TestProxyGroupUpsertAndDelete(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	body := `{"id":"east","name":"East","strategy":"round_robin","rotation_interval_minutes":10,"enabled":true,"nodes":[{"id":"n1","name":"n1","url":"http://node:8080","enabled":true,"image_concurrency_limit":3}]}`
	rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/groups", "test-auth", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert status = %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeResult(t, rec)
	group, _ := payload["group"].(map[string]any)
	if group == nil || group["id"] != "east" || group["strategy"] != "round_robin" {
		t.Fatalf("group = %#v", payload["group"])
	}
	nodes, _ := group["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("group nodes = %#v", group["nodes"])
	}

	raw := readRaw(t, path)
	groups, _ := raw["proxy_groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("on-disk groups = %#v", raw["proxy_groups"])
	}

	// 删除成功
	rec = proxyAdminRequest(t, handler, http.MethodDelete, "/api/proxy/groups/east", "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d %s", rec.Code, rec.Body.String())
	}
	if groups, _ := readRaw(t, path)["proxy_groups"].([]any); len(groups) != 0 {
		t.Fatalf("on-disk groups after delete = %#v", groups)
	}
}

func TestProxyWriteGenerationConflict(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	// 第一次写入 generation=1
	rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", `{"id":"office","proxy":"http://one:8080"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("first write status = %d %s", rec.Code, rec.Body.String())
	}
	// stale expected_generation=0 → 409
	rec = proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth",
		`{"id":"office","proxy":"http://two:8080","expected_generation":0}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "generation_conflict" {
		t.Fatalf("detail = %#v", detail)
	}
	raw := readRaw(t, path)
	profiles, _ := raw["proxy_profiles"].([]any)
	if len(profiles) != 1 {
		t.Fatalf("file must be unchanged: %#v", raw["proxy_profiles"])
	}
	if p := profiles[0].(map[string]any); p["proxy"] != "http://one:8080" {
		t.Fatalf("proxy must remain first value: %#v", p["proxy"])
	}
}

func TestProxyWriteIdempotencyReplay(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	body := `{"id":"office","proxy":"http://x:8080","idempotency_key":"proxy-op-1"}`
	first := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", body)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d %s", first.Code, first.Body.String())
	}
	if p := decodeResult(t, first); p["idempotent"] != false || p["generation"] != float64(1) {
		t.Fatalf("first = %#v", p)
	}

	// 同 key 同 body 同 actor：幂等重放，generation 不前进
	second := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", body)
	if second.Code != http.StatusOK {
		t.Fatalf("replay status = %d %s", second.Code, second.Body.String())
	}
	p := decodeResult(t, second)
	if p["idempotent"] != true || p["generation"] != float64(1) {
		t.Fatalf("replay = %#v", p)
	}
	if raw := readRaw(t, path); len(raw["proxy_profiles"].([]any)) != 1 {
		t.Fatalf("replay must not duplicate: %#v", raw["proxy_profiles"])
	}
}

func TestProxyWriteMalformedBody(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)
	for _, body := range []string{"not-json", "", `{"patch":123}`} {
		rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%q status = %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

// TestProxyWriteFailsClosedAfterRestoreFailure 是回归测试：写失败且恢复也失败后
// Store 必须持久 fail-closed —— 触发写失败的请求按普通失败处理（500），后续 Proxy
// 写一律 503 proxy_unavailable。
func TestProxyWriteFailsClosedAfterRestoreFailure(t *testing.T) {
	mgr := activeProxyManager(t)
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, mgr, nil)

	// 把 config.json 换成同名目录：主写与恢复写都失败 → Store 持久 fail-closed。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	first := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", `{"id":"office","proxy":"http://x:8080","enabled":true}`)
	if first.Code != http.StatusInternalServerError {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	second := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", `{"id":"office","proxy":"http://y:8080","enabled":true}`)
	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf("subsequent status = %d body=%s", second.Code, second.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["code"] != "proxy_unavailable" {
		t.Fatalf("code = %#v body=%s", detail["code"], second.Body.String())
	}
}
