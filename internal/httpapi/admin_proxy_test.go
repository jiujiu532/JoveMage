package httpapi

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// 本文件覆盖 Proxy 域 HTTP 写 handler（internal/httpapi/admin_proxy.go）：
// POST /api/proxy/profiles|groups upsert 与 DELETE /api/proxy/profiles/{id}|
// groups/{id}，含 admin 鉴权、generation/idempotency、引用保护与写后注册表重建。

func proxyWriteServer(t *testing.T, body string, accounts []map[string]any) (http.Handler, string) {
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
	})
	return h, path
}

func proxyAdminRequest(t *testing.T, handler http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := newAdminAuthedRequest(t, handler, token, method, path, reader)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestProxyProfileUpsertRequiresAdmin(t *testing.T) {
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

	// 无凭据 → 401
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/proxy/profiles", strings.NewReader(`{"name":"x"}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d %s", rec.Code, rec.Body.String())
	}

	// 应用 API Key → 401
	userHandlerWithKeys := NewWithOptions(Options{
		Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
		Storage: storage.Memory{AuthKeys: userKeyStore()},
	})
	rec = proxyAdminRequest(t, userHandlerWithKeys, http.MethodPost, "/api/proxy/profiles", "sk-user-live", `{"name":"x"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api key status = %d %s", rec.Code, rec.Body.String())
	}

	// 有效会话但缺 CSRF → 403
	cookie, _ := loginAdminTestSession(t, handler, "test-auth")
	noCSRFReq := httptest.NewRequest(http.MethodPost, "/api/proxy/profiles", strings.NewReader(`{"name":"x"}`))
	noCSRFReq.AddCookie(cookie)
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status = %d %s", noCSRFRec.Code, noCSRFRec.Body.String())
	}
}

func TestProxyProfileUpsertSuccessfulWritesAndReloadsRegistry(t *testing.T) {
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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
	if profile == nil || profile["id"] != "office" || profile["proxy"] != "http://[REDACTED]@10.0.0.8:8080" {
		t.Fatalf("profile = %#v", payload["profile"])
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("POST /api/proxy/profiles leaked proxy password: %s", rec.Body.String())
	}

	// 写回磁盘保留原始未脱敏凭据；随后以脱敏 [REDACTED]@ URL 二次编辑名称时，磁盘原始凭据不丢失（round-trip）
	raw := readRaw(t, path)
	profiles, _ := raw["proxy_profiles"].([]any)
	if len(profiles) != 1 || profiles[0].(map[string]any)["proxy"] != "http://alice:s3cret@10.0.0.8:8080" {
		t.Fatalf("on-disk profiles = %#v", raw["proxy_profiles"])
	}
	roundTripRec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth",
		`{"id":"office","name":"Office Renamed","proxy":"http://[REDACTED]@10.0.0.8:8080","enabled":true,"notes":"updated"}`)
	if roundTripRec.Code != http.StatusOK {
		t.Fatalf("masked round-trip status = %d %s", roundTripRec.Code, roundTripRec.Body.String())
	}
	rawAfter := readRaw(t, path)
	if rawAfter["proxy_profiles"].([]any)[0].(map[string]any)["proxy"] != "http://alice:s3cret@10.0.0.8:8080" {
		t.Fatalf("masked round-trip overwrote raw proxy credential: %#v", rawAfter["proxy_profiles"])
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
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`, nil)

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
	accounts := []map[string]any{{"access_token": "tok", "proxy": "profile:office"}}
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`, accounts)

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
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)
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
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://old:8080","enabled":true,"notes":""}]}`, nil)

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
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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
	handler, _ := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)
	for _, body := range []string{"not-json", "", `{"patch":123}`} {
		rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", "test-auth", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body=%q status = %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

// TestProxyWriteFailsClosedAfterRestoreFailure 验证写失败且恢复也失败后
// Store 持久 fail-closed：触发写失败的请求按普通失败处理（500），后续 Proxy
// 写一律 503 proxy_unavailable。
func TestProxyWriteFailsClosedAfterRestoreFailure(t *testing.T) {
	handler, path := proxyWriteServer(t, `{"auth-key":"test-auth"}`, nil)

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

func TestProxyTestEndpoint_AuthValidationReachabilityAndSanitization(t *testing.T) {
	proxyUser := "probe-admin-user"
	proxyPass := "pr0be-top-s3cret-999"
	mockProxy := testkit.NewMockProxy(t, proxyUser, proxyPass)

	// 本地模拟探测目标，绝不访问外网。
	upstreamHits := 0
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer targetSrv.Close()

	// 申请一个立即关闭的本地端口，确保代理不可达且不触发直连回退。
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dead port: %v", err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()
	deadProxyURL := fmt.Sprintf("http://%s:%s@%s", proxyUser, proxyPass, deadAddr)

	cfgJSON := fmt.Sprintf(`{
		"auth-key": "test-auth",
		"proxy": "profile:office",
		"proxy_profiles": [
			{"id":"office","name":"Office","proxy":%q,"enabled":true,"notes":""}
		],
		"proxy_groups": [
			{
				"id":"edge",
				"name":"Edge",
				"strategy":"round_robin",
				"enabled":true,
				"nodes":[
					{"id":"n-disabled","name":"Disabled","url":%q,"enabled":false},
					{"id":"n-live","name":"Live","url":%q,"enabled":true},
					{"id":"n-dead","name":"Dead","url":%q,"enabled":true}
				]
			},
			{
				"id":"empty-grp",
				"name":"Empty Group",
				"strategy":"round_robin",
				"enabled":true,
				"nodes":[
					{"id":"n-off","name":"Off","url":%q,"enabled":false}
				]
			}
		]
	}`, mockProxy.ProxyURL(), deadProxyURL, mockProxy.ProxyURL(), deadProxyURL, mockProxy.ProxyURL())

	handler, cfgPath := proxyWriteServer(t, cfgJSON, nil)
	beforeCfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 鉴权与 CSRF 防护：无凭据 401、API Key 401、无 CSRF 403。
	noAuthRec := httptest.NewRecorder()
	handler.ServeHTTP(noAuthRec, httptest.NewRequest(http.MethodPost, "/api/proxy/test", strings.NewReader(`{"egress":"default"}`)))
	if noAuthRec.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth status = %d %s, want 401", noAuthRec.Code, noAuthRec.Body.String())
	}
	if cc := noAuthRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}

	keyHandler := NewWithOptions(Options{
		Config:  mustLoadFromMap(t, map[string]any{"auth-key": "test-auth"}),
		Storage: storage.Memory{AuthKeys: userKeyStore()},
	})
	apiKeyRec := proxyAdminRequest(t, keyHandler, http.MethodPost, "/api/proxy/test", "sk-user-live", `{"egress":"default"}`)
	if apiKeyRec.Code != http.StatusUnauthorized {
		t.Fatalf("api key status = %d %s, want 401", apiKeyRec.Code, apiKeyRec.Body.String())
	}

	cookie, _ := loginAdminTestSession(t, handler, "test-auth")
	noCSRFReq := httptest.NewRequest(http.MethodPost, "/api/proxy/test", strings.NewReader(`{"egress":"default"}`))
	noCSRFReq.AddCookie(cookie)
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status = %d %s, want 403", noCSRFRec.Code, noCSRFRec.Body.String())
	}

	// 2. 非法请求、含 [REDACTED]@、互斥参数、非法 target_url / timeout_ms → 400。
	badBodies := []string{
		``,
		`{}`,
		`{"proxy_url":"http://[REDACTED]@127.0.0.1:8080"}`,
		`{"proxy_url":"http://127.0.0.1:8080","profile_id":"office"}`,
		`{"node_id":"n-live"}`,
		`{"egress":"fallback"}`,
		`{"profile_id":"office","target_url":"ftp://example.com"}`,
		`{"profile_id":"office","timeout_ms":500}`,
		`{"profile_id":"office","timeout_ms":20000}`,
		`{"group_id":"empty-grp"}`,
	}
	for _, body := range badBodies {
		rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/test", "test-auth", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad body %q status = %d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
	}

	// 3. 不存在的 profile_id / group_id / node_id → 404。
	for _, body := range []string{
		`{"profile_id":"ghost"}`,
		`{"group_id":"ghost"}`,
		`{"group_id":"edge","node_id":"ghost-node"}`,
	} {
		rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/test", "test-auth", body)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("not-found body %q status = %d body=%s, want 404", body, rec.Code, rec.Body.String())
		}
	}

	// 4. 代理可达（覆盖 proxy_url、profile_id、group_id 首启用节点、group_id+node_id、egress:default），响应脱敏且走本地代理。
	reachableBodies := []string{
		fmt.Sprintf(`{"proxy_url":%q,"target_url":%q,"timeout_ms":3000}`, mockProxy.ProxyURL(), targetSrv.URL),
		fmt.Sprintf(`{"profile_id":"office","target_url":%q,"timeout_ms":3000}`, targetSrv.URL),
		fmt.Sprintf(`{"group_id":"edge","target_url":%q,"timeout_ms":3000}`, targetSrv.URL),
		fmt.Sprintf(`{"group_id":"edge","node_id":"n-live","target_url":%q,"timeout_ms":3000}`, targetSrv.URL),
		fmt.Sprintf(`{"egress":"default","target_url":%q,"timeout_ms":3000}`, targetSrv.URL),
	}
	for _, body := range reachableBodies {
		beforeHits := upstreamHits
		rec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/test", "test-auth", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("reachable body %s status=%d resp=%s", body, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		testkit.AssertNoSecrets(t, "proxy test reachable response", rec.Body.String(), proxyUser, proxyPass)
		var resp proxyTestResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal resp: %v", err)
		}
		if !resp.Reachable || resp.Status != http.StatusNoContent || resp.CheckedAt == "" {
			t.Fatalf("unexpected reachable resp for %s: %+v", body, resp)
		}
		if !strings.Contains(resp.MaskedProxy, "[REDACTED]@") {
			t.Fatalf("expected masked proxy with [REDACTED]@, got %q", resp.MaskedProxy)
		}
		if upstreamHits != beforeHits+1 {
			t.Fatalf("expected +1 proxied upstream hit for %s, before=%d after=%d", body, beforeHits, upstreamHits)
		}
	}

	// 5. 不可达代理：返回 200 reachable=false、0 直连泄露、密码完全脱敏。
	beforeDeadHits := upstreamHits
	deadRec := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/test", "test-auth",
		fmt.Sprintf(`{"group_id":"edge","node_id":"n-dead","target_url":%q,"timeout_ms":2000}`, targetSrv.URL))
	if deadRec.Code != http.StatusOK {
		t.Fatalf("dead proxy status=%d body=%s", deadRec.Code, deadRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "proxy test unreachable response", deadRec.Body.String(), proxyUser, proxyPass)
	var deadResp proxyTestResponse
	if err := json.Unmarshal(deadRec.Body.Bytes(), &deadResp); err != nil {
		t.Fatalf("unmarshal dead resp: %v", err)
	}
	if deadResp.Reachable || deadResp.Reason == "" || !strings.Contains(deadResp.MaskedProxy, "[REDACTED]@") {
		t.Fatalf("unexpected unreachable resp: %+v", deadResp)
	}
	if upstreamHits != beforeDeadHits {
		t.Fatalf("unreachable proxy must NEVER fall back direct! upstreamHits=%d want=%d", upstreamHits, beforeDeadHits)
	}

	// 6. 默认出口为直连时返回 200 reachable=false, masked_proxy="direct" 且不发起任何出站请求。
	directHandler, _ := proxyWriteServer(t, `{"auth-key":"test-auth","proxy":"direct"}`, nil)
	directRec := proxyAdminRequest(t, directHandler, http.MethodPost, "/api/proxy/test", "test-auth",
		fmt.Sprintf(`{"egress":"default","target_url":%q}`, targetSrv.URL))
	if directRec.Code != http.StatusOK {
		t.Fatalf("direct egress test status=%d body=%s", directRec.Code, directRec.Body.String())
	}
	var directResp proxyTestResponse
	if err := json.Unmarshal(directRec.Body.Bytes(), &directResp); err != nil {
		t.Fatalf("unmarshal direct resp: %v", err)
	}
	if directResp.Reachable || directResp.MaskedProxy != "direct" || directResp.Reason == "" || directResp.CheckedAt == "" {
		t.Fatalf("unexpected direct egress resp: %+v", directResp)
	}
	if upstreamHits != beforeDeadHits {
		t.Fatalf("direct egress test must not hit upstream! upstreamHits=%d want=%d", upstreamHits, beforeDeadHits)
	}

	// 7. 严格只读验证：配置文件字节未发生任何变更。
	afterCfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeCfgBytes) != string(afterCfgBytes) {
		t.Fatalf("POST /api/proxy/test mutated config file!")
	}
}
