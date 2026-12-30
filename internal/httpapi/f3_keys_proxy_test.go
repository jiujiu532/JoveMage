package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func f3DecodeJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode json body=%q: %v", rec.Body.String(), err)
	}
	return out
}

func f3AssertCacheControlNoStore(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s Cache-Control = %q, want %q (status=%d body=%s)", label, got, "no-store", rec.Code, rec.Body.String())
	}
}

// TestF3ProxyEditReadGenerationMaskHEADAndNilConfig 验证：
//   - GET /api/proxy/profiles 与 GET /api/proxy/groups 返回同快照 proxy 域 generation（初始 0 合法，写后同步递增）；
//   - 代理密码统一脱敏为 [REDACTED]@，不泄露凭据明文；
//   - HEAD 返回 200 且响应体为空；
//   - cfg == nil 时绝不伪造 generation: 0。
func TestF3ProxyEditReadGenerationMaskHEADAndNilConfig(t *testing.T) {
	const (
		adminPass     = "f3-proxy-admin-pass"
		profileSecret = "profile-secret-pw-111"
		groupSecret   = "group-secret-pw-222"
	)
	initial := `{
		"auth-key":"` + adminPass + `",
		"proxy_profiles":[
			{"id":"office","name":"Office","proxy":"socks5://alice:` + profileSecret + `@127.0.0.1:1080","enabled":true,"notes":"main"}
		],
		"proxy_groups":[
			{
				"id":"east",
				"name":"East",
				"strategy":"round_robin",
				"rotation_interval_minutes":10,
				"enabled":true,
				"nodes":[
					{"id":"n1","name":"n1","url":"http://bob:` + groupSecret + `@10.0.0.8:8080","enabled":true,"image_concurrency_limit":30}
				]
			}
		]
	}`
	handler, _ := proxyWriteServer(t, initial, nil)

	// 1. 初始读取：generation 显式返回合法值 0，且密码严格脱敏为 [REDACTED]@。
	profRec := proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/profiles", adminPass, "")
	if profRec.Code != http.StatusOK {
		t.Fatalf("GET /api/proxy/profiles = %d %s", profRec.Code, profRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "GET /api/proxy/profiles", profRec.Body.String(), profileSecret, "alice:")
	profPayload := f3DecodeJSONMap(t, profRec)
	rawGen, hasGen := profPayload["generation"]
	if !hasGen || rawGen != float64(0) {
		t.Fatalf("profiles initial generation = (%#v, has=%v), want 0", rawGen, hasGen)
	}
	profiles, _ := profPayload["profiles"].([]any)
	if len(profiles) != 1 || profiles[0].(map[string]any)["proxy"] != "socks5://[REDACTED]@127.0.0.1:1080" {
		t.Fatalf("profiles masked payload = %#v", profPayload["profiles"])
	}

	grpRec := proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/groups", adminPass, "")
	if grpRec.Code != http.StatusOK {
		t.Fatalf("GET /api/proxy/groups = %d %s", grpRec.Code, grpRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "GET /api/proxy/groups", grpRec.Body.String(), groupSecret, "bob:")
	grpPayload := f3DecodeJSONMap(t, grpRec)
	rawGen, hasGen = grpPayload["generation"]
	if !hasGen || rawGen != float64(0) {
		t.Fatalf("groups initial generation = (%#v, has=%v), want 0", rawGen, hasGen)
	}
	groups, _ := grpPayload["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("groups payload = %#v", grpPayload["groups"])
	}
	nodes, _ := groups[0].(map[string]any)["nodes"].([]any)
	if len(nodes) != 1 || nodes[0].(map[string]any)["url"] != "http://[REDACTED]@10.0.0.8:8080" {
		t.Fatalf("groups masked nodes = %#v", nodes)
	}

	// 2. HEAD 请求必须返回 200、application/json 且响应体严格为空。
	for _, path := range []string{"/api/proxy/profiles", "/api/proxy/groups"} {
		headRec := proxyAdminRequest(t, handler, http.MethodHead, path, adminPass, "")
		if headRec.Code != http.StatusOK {
			t.Fatalf("HEAD %s = %d %s", path, headRec.Code, headRec.Body.String())
		}
		if headRec.Body.Len() != 0 {
			t.Fatalf("HEAD %s must have empty body, got %q", path, headRec.Body.String())
		}
		if !strings.Contains(headRec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("HEAD %s Content-Type = %q", path, headRec.Header().Get("Content-Type"))
		}
	}

	// 3. 写入 profile 后，profiles 与 groups 同属 proxy 域，generation 均递增至 1。
	upsertProf := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", adminPass,
		`{"id":"west-p","name":"West","proxy":"http://carol:west-pw-333@10.0.0.10:8080","enabled":true,"expected_generation":0}`)
	if upsertProf.Code != http.StatusOK {
		t.Fatalf("POST /api/proxy/profiles = %d %s", upsertProf.Code, upsertProf.Body.String())
	}
	profAfter1 := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/profiles", adminPass, ""))
	grpAfter1 := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/groups", adminPass, ""))
	if profAfter1["generation"] != float64(1) || grpAfter1["generation"] != float64(1) {
		t.Fatalf("generations after profile upsert = (%#v, %#v), want (1, 1)", profAfter1["generation"], grpAfter1["generation"])
	}

	// 4. 写入 group 后，generation 均递增至 2，且新节点密码仍脱敏。
	upsertGrp := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/groups", adminPass,
		`{"id":"west","name":"West","strategy":"request_random","enabled":true,"expected_generation":1,"nodes":[{"id":"wn1","name":"wn1","url":"http://dave:west-node-444@10.0.0.11:8080","enabled":true,"image_concurrency_limit":30}]}`)
	if upsertGrp.Code != http.StatusOK {
		t.Fatalf("POST /api/proxy/groups = %d %s", upsertGrp.Code, upsertGrp.Body.String())
	}
	grpAfter2Rec := proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/groups", adminPass, "")
	testkit.AssertNoSecrets(t, "GET /api/proxy/groups after write", grpAfter2Rec.Body.String(), groupSecret, "west-node-444", "dave:")
	grpAfter2 := f3DecodeJSONMap(t, grpAfter2Rec)
	profAfter2 := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/profiles", adminPass, ""))
	if grpAfter2["generation"] != float64(2) || profAfter2["generation"] != float64(2) {
		t.Fatalf("generations after group upsert = (%#v, %#v), want (2, 2)", grpAfter2["generation"], profAfter2["generation"])
	}

	// 5. cfg == nil 时，GET /api/proxy/profiles 与 GET /api/proxy/groups 绝不伪造 generation: 0。
	sessions := auth.NewSessionManager(auth.SessionOptions{})
	sess, err := sessions.CreateSession()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	nilCfgHandler := NewWithOptions(Options{
		Config:   nil,
		Sessions: sessions,
		Logger:   observability.NewLogger(nil),
	})
	for _, tc := range []struct {
		path string
		key  string
	}{
		{path: "/api/proxy/profiles", key: "profiles"},
		{path: "/api/proxy/groups", key: "groups"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://console.test"+tc.path, nil)
		req.Host = "console.test"
		req.AddCookie(&http.Cookie{Name: sessions.CookieName(), Value: sess.ID})
		rec := httptest.NewRecorder()
		nilCfgHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("nil cfg GET %s = %d %s", tc.path, rec.Code, rec.Body.String())
		}
		body := f3DecodeJSONMap(t, rec)
		if _, exists := body["generation"]; exists {
			t.Fatalf("nil cfg GET %s must not fabricate generation, got %#v", tc.path, body)
		}
		list, ok := body[tc.key].([]any)
		if !ok || len(list) != 0 {
			t.Fatalf("nil cfg GET %s %q = %#v, want []", tc.path, tc.key, body[tc.key])
		}
	}
}

// TestF3ProxyTwoWindowGenerationConflictPreservesFirstWrite 验证两窗口并发编辑防覆盖：
// 两窗口读取同一 generation 后，窗口 A 保存成功，窗口 B 携带旧 expected_generation 提交
// 返回 409 generation_conflict，且绝不覆盖窗口 A 的修改。
func TestF3ProxyTwoWindowGenerationConflictPreservesFirstWrite(t *testing.T) {
	const adminPass = "f3-two-window-admin-pass"
	initial := `{
		"auth-key":"` + adminPass + `",
		"proxy_profiles":[
			{"id":"office","name":"Office Init","proxy":"http://init-p:8080","enabled":true,"notes":"v0"}
		],
		"proxy_groups":[
			{
				"id":"east",
				"name":"East Init",
				"strategy":"request_random",
				"rotation_interval_minutes":0,
				"enabled":true,
				"notes":"v0",
				"nodes":[
					{"id":"n1","name":"n1","url":"http://init-node:8080","enabled":true,"image_concurrency_limit":30}
				]
			}
		]
	}`
	handler, path := proxyWriteServer(t, initial, nil)

	// --- 场景 A：代理组两窗口并发编辑 ---
	winARead := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/groups", adminPass, ""))
	winBRead := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/groups", adminPass, ""))
	if winARead["generation"] != float64(0) || winBRead["generation"] != float64(0) {
		t.Fatalf("both windows should read initial generation 0, got A=%#v B=%#v", winARead["generation"], winBRead["generation"])
	}

	// 窗口 A 带 expected_generation=0 保存成功，推进 generation -> 1。
	winASave := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/groups", adminPass, `{
		"id":"east",
		"name":"East Window A",
		"strategy":"round_robin",
		"rotation_interval_minutes":15,
		"enabled":true,
		"notes":"saved-by-A",
		"expected_generation":0,
		"nodes":[{"id":"n1","name":"n1","url":"http://win-a-node:8080","enabled":true,"image_concurrency_limit":12}]
	}`)
	if winASave.Code != http.StatusOK {
		t.Fatalf("window A group save = %d %s", winASave.Code, winASave.Body.String())
	}
	if payload := f3DecodeJSONMap(t, winASave); payload["generation"] != float64(1) {
		t.Fatalf("window A generation = %#v, want 1", payload["generation"])
	}

	// 窗口 B 带旧 expected_generation=0 提交必须被 409 generation_conflict 拒绝。
	winBSave := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/groups", adminPass, `{
		"id":"east",
		"name":"East Window B",
		"strategy":"time_window",
		"rotation_interval_minutes":5,
		"enabled":false,
		"notes":"saved-by-B",
		"expected_generation":0,
		"nodes":[{"id":"n1","name":"n1","url":"http://win-b-node:8080","enabled":true,"image_concurrency_limit":99}]
	}`)
	if winBSave.Code != http.StatusConflict {
		t.Fatalf("window B stale group save = %d %s, want 409", winBSave.Code, winBSave.Body.String())
	}
	conflictDetail, _ := f3DecodeJSONMap(t, winBSave)["detail"].(map[string]any)
	if conflictDetail["code"] != "generation_conflict" || conflictDetail["generation"] != float64(1) {
		t.Fatalf("window B conflict detail = %#v, want code=generation_conflict generation=1", conflictDetail)
	}

	// 回读列表与磁盘文件：窗口 A 的修改完好保留，未被窗口 B 覆盖。
	afterGroupConflict := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/groups", adminPass, ""))
	if afterGroupConflict["generation"] != float64(1) {
		t.Fatalf("generation after conflict = %#v, want 1", afterGroupConflict["generation"])
	}
	groupAfter := afterGroupConflict["groups"].([]any)[0].(map[string]any)
	if groupAfter["name"] != "East Window A" || groupAfter["strategy"] != "round_robin" || groupAfter["notes"] != "saved-by-A" {
		t.Fatalf("window A group modification overwritten: %#v", groupAfter)
	}

	// --- 场景 B：命名 profile 两窗口并发编辑 ---
	profWinA := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/profiles", adminPass, ""))
	profWinB := f3DecodeJSONMap(t, proxyAdminRequest(t, handler, http.MethodGet, "/api/proxy/profiles", adminPass, ""))
	if profWinA["generation"] != float64(1) || profWinB["generation"] != float64(1) {
		t.Fatalf("both windows should read generation 1, got A=%#v B=%#v", profWinA["generation"], profWinB["generation"])
	}

	profSaveA := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", adminPass, `{
		"id":"office","name":"Office Window A","proxy":"http://win-a-p:8080","enabled":true,"notes":"A","expected_generation":1
	}`)
	if profSaveA.Code != http.StatusOK {
		t.Fatalf("window A profile save = %d %s", profSaveA.Code, profSaveA.Body.String())
	}
	profSaveB := proxyAdminRequest(t, handler, http.MethodPost, "/api/proxy/profiles", adminPass, `{
		"id":"office","name":"Office Window B","proxy":"http://win-b-p:8080","enabled":false,"notes":"B","expected_generation":1
	}`)
	if profSaveB.Code != http.StatusConflict {
		t.Fatalf("window B stale profile save = %d %s, want 409", profSaveB.Code, profSaveB.Body.String())
	}
	profConflict, _ := f3DecodeJSONMap(t, profSaveB)["detail"].(map[string]any)
	if profConflict["code"] != "generation_conflict" || profConflict["generation"] != float64(2) {
		t.Fatalf("window B profile conflict detail = %#v, want code=generation_conflict generation=2", profConflict)
	}

	// 过期 generation 的 DELETE 也必须被 409 拒绝且保留原对象。
	staleDel := proxyAdminRequest(t, handler, http.MethodDelete, "/api/proxy/groups/east", adminPass, `{"expected_generation":1}`)
	if staleDel.Code != http.StatusConflict {
		t.Fatalf("stale delete group = %d %s, want 409", staleDel.Code, staleDel.Body.String())
	}

	raw := readRaw(t, path)
	diskProfiles, _ := raw["proxy_profiles"].([]any)
	diskGroups, _ := raw["proxy_groups"].([]any)
	if len(diskProfiles) != 1 || diskProfiles[0].(map[string]any)["name"] != "Office Window A" {
		t.Fatalf("on-disk profile must remain Window A: %#v", diskProfiles)
	}
	if len(diskGroups) != 1 || diskGroups[0].(map[string]any)["name"] != "East Window A" {
		t.Fatalf("on-disk group must remain Window A: %#v", diskGroups)
	}
}

// TestF3APIKeysCreateAndRotateCacheControlNoStore 验证 POST /api/keys 与 POST /api/keys/{id}/rotate
// 在成功及各类错误分支（400/401/403/404/409/503）均强制返回 Cache-Control: no-store。
func TestF3APIKeysCreateAndRotateCacheControlNoStore(t *testing.T) {
	ctx := context.Background()
	adminPass := "f3-keys-nostore-admin-pass"
	cfgStore, err := config.LoadFromMap(map[string]any{"auth-key": adminPass}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	sqlStore := openP3TestSQLStore(t)
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      channels.Default(),
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	if err := keyRepo.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(Options{
		Config:   cfgStore,
		Channels: channels.Default(),
		Keys:     keyRepo,
		Logger:   observability.NewLogger(nil),
	})

	cookie, csrf := loginAdminTestSession(t, handler, adminPass)
	authedPost := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://console.test"+path, strings.NewReader(body))
		req.Host = "console.test"
		req.AddCookie(cookie)
		req.Header.Set(auth.CSRFHeaderName, csrf)
		req.Header.Set("Origin", "http://console.test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. POST /api/keys 401（未认证）
	unauthCreate := httptest.NewRecorder()
	handler.ServeHTTP(unauthCreate, httptest.NewRequest(http.MethodPost, "http://console.test/api/keys", strings.NewReader(`{"name":"NoAuth"}`)))
	if unauthCreate.Code != http.StatusUnauthorized {
		t.Fatalf("unauth create status = %d", unauthCreate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 401", unauthCreate)

	// 2. POST /api/keys 403（有效会话但缺 CSRF）
	noCSRFCreateReq := httptest.NewRequest(http.MethodPost, "http://console.test/api/keys", strings.NewReader(`{"name":"NoCSRF"}`))
	noCSRFCreateReq.Host = "console.test"
	noCSRFCreateReq.AddCookie(cookie)
	noCSRFCreateReq.Header.Set("Origin", "http://console.test")
	noCSRFCreate := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFCreate, noCSRFCreateReq)
	if noCSRFCreate.Code != http.StatusForbidden {
		t.Fatalf("no-csrf create status = %d", noCSRFCreate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 403", noCSRFCreate)

	// 3. POST /api/keys 400（畸形 JSON 与业务校验失败）
	badJSONCreate := authedPost("/api/keys", `{bad-json`)
	if badJSONCreate.Code != http.StatusBadRequest {
		t.Fatalf("bad-json create status = %d", badJSONCreate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 400 invalid_request", badJSONCreate)

	badChannelCreate := authedPost("/api/keys", `{"name":"BadChan","allowed_channels":["firefly"]}`)
	if badChannelCreate.Code != http.StatusBadRequest {
		t.Fatalf("bad-channel create status = %d", badChannelCreate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 400 validation_error", badChannelCreate)

	// 4. POST /api/keys 200（成功创建，仅当次返回明文 key）
	okCreate := authedPost("/api/keys", `{"name":"NoStore App","allowed_channels":["vivify"],"idempotency_key":"f3-idem-create-1"}`)
	if okCreate.Code != http.StatusOK {
		t.Fatalf("create status = %d body=%s", okCreate.Code, okCreate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 200", okCreate)
	createPayload := f3DecodeJSONMap(t, okCreate)
	keyID, _ := createPayload["item"].(map[string]any)["id"].(string)
	rawKey, _ := createPayload["key"].(string)
	if keyID == "" || !strings.HasPrefix(rawKey, "sk-") {
		t.Fatalf("unexpected create payload: id=%q keyLen=%d", keyID, len(rawKey))
	}

	// 5. POST /api/keys 409（secret_replay_unavailable 与 generation_conflict）
	replayCreate := authedPost("/api/keys", `{"name":"NoStore App","allowed_channels":["vivify"],"idempotency_key":"f3-idem-create-1"}`)
	if replayCreate.Code != http.StatusConflict {
		t.Fatalf("replay create status = %d body=%s", replayCreate.Code, replayCreate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 409 replay", replayCreate)
	testkit.AssertNoSecrets(t, "POST /api/keys 409 replay", replayCreate.Body.String(), rawKey)

	genConflictCreate := authedPost("/api/keys", `{"name":"StaleCreate","expected_generation":0}`)
	if genConflictCreate.Code != http.StatusConflict {
		t.Fatalf("gen-conflict create status = %d body=%s", genConflictCreate.Code, genConflictCreate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys 409 generation_conflict", genConflictCreate)

	// 6. POST /api/keys/{id}/rotate 401 / 403 / 400 / 404
	unauthRotate := httptest.NewRecorder()
	handler.ServeHTTP(unauthRotate, httptest.NewRequest(http.MethodPost, "http://console.test/api/keys/"+keyID+"/rotate", strings.NewReader(`{}`)))
	if unauthRotate.Code != http.StatusUnauthorized {
		t.Fatalf("unauth rotate status = %d", unauthRotate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 401", unauthRotate)

	noCSRFRotateReq := httptest.NewRequest(http.MethodPost, "http://console.test/api/keys/"+keyID+"/rotate", strings.NewReader(`{}`))
	noCSRFRotateReq.Host = "console.test"
	noCSRFRotateReq.AddCookie(cookie)
	noCSRFRotateReq.Header.Set("Origin", "http://console.test")
	noCSRFRotate := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRotate, noCSRFRotateReq)
	if noCSRFRotate.Code != http.StatusForbidden {
		t.Fatalf("no-csrf rotate status = %d", noCSRFRotate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 403", noCSRFRotate)

	badBodyRotate := authedPost("/api/keys/"+keyID+"/rotate", `{invalid`)
	if badBodyRotate.Code != http.StatusBadRequest {
		t.Fatalf("bad-body rotate status = %d", badBodyRotate.Code)
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 400", badBodyRotate)

	notFoundRotate := authedPost("/api/keys/nonexistent-key-id/rotate", `{}`)
	if notFoundRotate.Code != http.StatusNotFound {
		t.Fatalf("not-found rotate status = %d body=%s", notFoundRotate.Code, notFoundRotate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 404", notFoundRotate)

	// 7. POST /api/keys/{id}/rotate 200 与 409（secret_replay_unavailable + generation_conflict）
	okRotate := authedPost("/api/keys/"+keyID+"/rotate", `{"idempotency_key":"f3-idem-rotate-1"}`)
	if okRotate.Code != http.StatusOK {
		t.Fatalf("rotate status = %d body=%s", okRotate.Code, okRotate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 200", okRotate)
	rotatedKey, _ := f3DecodeJSONMap(t, okRotate)["key"].(string)
	if !strings.HasPrefix(rotatedKey, "sk-") || rotatedKey == rawKey {
		t.Fatalf("rotate did not return distinct secret")
	}

	replayRotate := authedPost("/api/keys/"+keyID+"/rotate", `{"idempotency_key":"f3-idem-rotate-1"}`)
	if replayRotate.Code != http.StatusConflict {
		t.Fatalf("replay rotate status = %d body=%s", replayRotate.Code, replayRotate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 409 replay", replayRotate)
	testkit.AssertNoSecrets(t, "POST /api/keys/{id}/rotate 409 replay", replayRotate.Body.String(), rawKey, rotatedKey)

	genConflictRotate := authedPost("/api/keys/"+keyID+"/rotate", `{"expected_generation":0}`)
	if genConflictRotate.Code != http.StatusConflict {
		t.Fatalf("gen-conflict rotate status = %d body=%s", genConflictRotate.Code, genConflictRotate.Body.String())
	}
	f3AssertCacheControlNoStore(t, "POST /api/keys/{id}/rotate 409 generation_conflict", genConflictRotate)

	// 8. 503 分支（Keys 仓库未装配）同样必须携带 Cache-Control: no-store。
	unwiredHandler := NewWithOptions(Options{
		Config:   cfgStore,
		Channels: channels.Default(),
		Keys:     nil,
		Logger:   observability.NewLogger(nil),
	})
	unwiredCookie, unwiredCSRF := loginAdminTestSession(t, unwiredHandler, adminPass)
	for _, tc := range []struct {
		label string
		path  string
		body  string
	}{
		{label: "POST /api/keys 503", path: "/api/keys", body: `{"name":"Unwired"}`},
		{label: "POST /api/keys/{id}/rotate 503", path: "/api/keys/k1/rotate", body: `{}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://console.test"+tc.path, strings.NewReader(tc.body))
		req.Host = "console.test"
		req.AddCookie(unwiredCookie)
		req.Header.Set(auth.CSRFHeaderName, unwiredCSRF)
		req.Header.Set("Origin", "http://console.test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		unwiredHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status = %d, want 503", tc.label, rec.Code)
		}
		f3AssertCacheControlNoStore(t, tc.label, rec)
	}
}

// TestF3A2KeyRotationOwnershipAndDeleteReCreateEndToEnd 执行 A2 完整端到端本地联测（全用 internal/testkit 本地模拟上游，0 外部网络）：
//  1. 应用密钥 A 调用 /v1/images/generations 经本地 MockUpstream 生成图片并保存私有原图与按需缩略图；
//  2. 管理员轮换 A 得到新密钥 A'；
//  3. 验证新 A' 可正常读取原 /images/*、/image-thumbnails/* 且 GET /api/keys 中累计 usage_summary 保留不变；
//  4. 验证旧 A 立即 401 失效（媒体与 /v1 均拒绝且 0 新增出站）；
//  5. 验证另一把应用密钥 B 访问 A 的原图与缩略图均被隔离拒绝（404）；
//  6. 管理员删除 A 后再以同名创建新密钥 A2，验证 A2 无法读取已删 A 的历史图片/缩略图且 usage_summary 从 0 开始不继承。
func TestF3A2KeyRotationOwnershipAndDeleteReCreateEndToEnd(t *testing.T) {
	ctx := context.Background()
	sb := testkit.NewSandbox(t)
	adminSecret := "f3-a2-admin-secret-9988"
	accountSessionSecret := "f3-a2-vivify-session-token-secret"

	// 本地 127.0.0.1 模拟上游（0 外部网络）。
	upstreamPNG := mustMakeTestPNG(t, 32, 32, color.RGBA{R: 25, G: 135, B: 215, A: 255})
	mockUpstream := testkit.NewMockUpstream(t)
	mockUpstream.Handle(http.MethodPost, "/mock-vivify/generate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(upstreamPNG)
	})

	cfgStore, err := config.LoadFromMap(map[string]any{
		"auth-key": adminSecret,
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
		},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("LoadFromMap: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	reg := channels.Default()

	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      reg,
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	if err := keyRepo.Reload(ctx); err != nil {
		t.Fatalf("keyRepo.Reload: %v", err)
	}
	usageRepo, err := usage.NewSQLUsageDomain(ctx, sqlStore)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain: %v", err)
	}
	logsRepo, err := logs.NewSQLLogsDomain(ctx, sqlStore, logs.SQLLogsConfig{})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain: %v", err)
	}
	t.Cleanup(func() { _ = logsRepo.Close(context.Background()) })

	sqlCatalog, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	sqlExecStore, err := media.NewSQLExecutionStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore: %v", err)
	}
	blobs, err := media.NewLocalBlobStore(filepath.Join(sb.DataDir, "images"))
	if err != nil {
		t.Fatalf("NewLocalBlobStore(images): %v", err)
	}
	staging, err := media.NewLocalBlobStore(filepath.Join(sb.DataDir, "image_staging"))
	if err != nil {
		t.Fatalf("NewLocalBlobStore(staging): %v", err)
	}
	thumbs, err := media.NewThumbnailCache(filepath.Join(sb.DataDir, "image_thumbnails"), media.ThumbnailCacheOptions{
		MaxEdge:        128,
		MaxConcurrency: 2,
	})
	if err != nil {
		t.Fatalf("NewThumbnailCache: %v", err)
	}
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:   sqlStore,
		Catalog:    sqlCatalog,
		Blobs:      blobs,
		Staging:    staging,
		Thumbnails: thumbs,
	})
	if err != nil {
		t.Fatalf("NewReplicaManager: %v", err)
	}
	gallery := &media.Gallery{
		Blobs:    blobs,
		Catalog:  sqlCatalog,
		Replicas: replicaMgr,
	}

	rawAccounts := []map[string]any{
		{
			"id":                "acc-f3-vivify-1",
			"source_type":       "vivify",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     accountSessionSecret,
		},
	}
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{})

	// 执行器只向本地 testkit.MockUpstream 发起回环请求，零外部网络。
	localClient := &http.Client{}
	imgSvc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionLedger: sqlExecStore,
		ReplicaManager:  replicaMgr,
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModel(modelID)
			if !ok {
				return media.ResolvedModel{}, false
			}
			live, liveOK := reg.Live(cfgStore, spec.ChannelID)
			return media.ResolvedModel{
				ID:             spec.ID,
				ChannelID:      spec.ChannelID,
				LineID:         spec.LineID,
				OwnedBy:        spec.OwnedBy,
				SupportsImage:  spec.SupportsImage,
				SupportsEdit:   spec.SupportsEdit,
				ChannelEnabled: liveOK && live.Enabled,
				ProviderWired:  true,
			}, true
		},
		Executor: media.ChannelExecutorFunc(func(callCtx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
			upReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, mockUpstream.BaseURL()+"/mock-vivify/generate", strings.NewReader(req.Prompt))
			if err != nil {
				return media.ProviderOutput{}, err
			}
			upReq.Header.Set("Content-Type", "text/plain")
			resp, err := localClient.Do(upReq)
			if err != nil {
				return media.ProviderOutput{}, err
			}
			defer resp.Body.Close()
			imgBytes, err := io.ReadAll(resp.Body)
			if err != nil {
				return media.ProviderOutput{}, err
			}
			return media.ProviderOutput{
				Images: []media.ProviderImageOutput{{
					Bytes:         imgBytes,
					ContentType:   "image/png",
					RevisedPrompt: req.Prompt + " [mock]",
				}},
				UpstreamID:    "mock-up-" + req.TaskID,
				OutboundCount: 1,
			}, nil
		}),
		Pool:      pool,
		Gallery:   *gallery,
		UsageRepo: usageRepo,
		CallLogs:  logsRepo,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	handler := NewWithOptions(Options{
		Config:       cfgStore,
		Storage:      sqlStore,
		Channels:     reg,
		Accounts:     pool,
		Media:        gallery,
		Keys:         keyRepo,
		UsageRepo:    usageRepo,
		LogsRepo:     logsRepo,
		ImageService: imgSvc,
		DataDir:      sb.DataDir,
		WebRoot:      sb.WebRoot,
		Logger:       observability.NewLogger(nil),
	})

	adminCookie, adminCSRF := loginAdminTestSession(t, handler, adminSecret)
	adminCall := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://gateway.test"+path, strings.NewReader(body))
		req.Host = "gateway.test"
		req.AddCookie(adminCookie)
		if auth.IsMutatingMethod(method) {
			req.Header.Set(auth.CSRFHeaderName, adminCSRF)
			req.Header.Set("Origin", "http://gateway.test")
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	getKeyByID := func(id string) map[string]any {
		t.Helper()
		rec := adminCall(http.MethodGet, "/api/keys", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/keys = %d %s", rec.Code, rec.Body.String())
		}
		items, _ := f3DecodeJSONMap(t, rec)["items"].([]any)
		for _, raw := range items {
			item := raw.(map[string]any)
			if item["id"] == id {
				return item
			}
		}
		return nil
	}

	getMediaAsKey := func(path, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://gateway.test"+path, nil)
		req.Host = "gateway.test"
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. 管理员创建应用密钥 A（含单密钥 IP 允许/拒绝名单）与应用密钥 B。
	createARec := adminCall(http.MethodPost, "/api/keys", `{"name":"Studio App A","allowed_channels":["vivify"],"ip_allow":["127.0.0.1"],"ip_deny":["198.51.100.0/24"]}`)
	if createARec.Code != http.StatusOK {
		t.Fatalf("create Key A = %d %s", createARec.Code, createARec.Body.String())
	}
	f3AssertCacheControlNoStore(t, "create Key A", createARec)
	createAPayload := f3DecodeJSONMap(t, createARec)
	rawKeyA, _ := createAPayload["key"].(string)
	keyAID, _ := createAPayload["item"].(map[string]any)["id"].(string)
	if keyAID == "" || !strings.HasPrefix(rawKeyA, "sk-") {
		t.Fatalf("invalid Key A creation: id=%q keyLen=%d", keyAID, len(rawKeyA))
	}
	assertKeyAPermissionsIntact := func(stage string, item map[string]any) {
		t.Helper()
		if item == nil {
			t.Fatalf("%s: Key A item is nil", stage)
		}
		if item["enabled"] != true {
			t.Fatalf("%s: enabled = %#v, want true", stage, item["enabled"])
		}
		assertStringSlice := func(field string, want []string) {
			t.Helper()
			rawList, ok := item[field].([]any)
			if !ok || len(rawList) != len(want) {
				t.Fatalf("%s: %s = %#v, want %v", stage, field, item[field], want)
			}
			for i, w := range want {
				if rawList[i] != w {
					t.Fatalf("%s: %s[%d] = %#v, want %q", stage, field, i, rawList[i], w)
				}
			}
		}
		assertStringSlice("allowed_channels", []string{"vivify"})
		assertStringSlice("ip_allow", []string{"127.0.0.1"})
		assertStringSlice("ip_deny", []string{"198.51.100.0/24"})
	}

	createBRec := adminCall(http.MethodPost, "/api/keys", `{"name":"Studio App B","allowed_channels":["vivify"]}`)
	if createBRec.Code != http.StatusOK {
		t.Fatalf("create Key B = %d %s", createBRec.Code, createBRec.Body.String())
	}
	createBPayload := f3DecodeJSONMap(t, createBRec)
	rawKeyB, _ := createBPayload["key"].(string)
	keyBID, _ := createBPayload["item"].(map[string]any)["id"].(string)
	if keyBID == "" || keyBID == keyAID || !strings.HasPrefix(rawKeyB, "sk-") {
		t.Fatalf("invalid Key B creation: id=%q", keyBID)
	}

	// 2. 应用密钥 A 调用 POST /v1/images/generations 经本地 MockUpstream 生成并保存私有图片。
	genReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"f3 a2 lighthouse","response_format":"url"}`))
	genReq.Host = "gateway.test"
	genReq.Header.Set("Authorization", "Bearer "+rawKeyA)
	genReq.Header.Set("Content-Type", "application/json")
	genRec := httptest.NewRecorder()
	handler.ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusOK {
		t.Fatalf("Key A generate = %d %s", genRec.Code, genRec.Body.String())
	}
	if mockUpstream.Count() != 1 {
		t.Fatalf("mockUpstream count = %d, want 1", mockUpstream.Count())
	}
	genPayload := f3DecodeJSONMap(t, genRec)
	dataItems, _ := genPayload["data"].([]any)
	if len(dataItems) != 1 {
		t.Fatalf("generate data = %#v", genPayload["data"])
	}
	imageURL, _ := dataItems[0].(map[string]any)["url"].(string)
	if !strings.HasPrefix(imageURL, "http://gateway.test/images/") {
		t.Fatalf("unexpected image URL = %q", imageURL)
	}
	rel := strings.TrimPrefix(imageURL, "http://gateway.test/images/")
	imagePath := "/images/" + rel
	thumbPath := "/image-thumbnails/" + rel

	// 验证轮换前：Key A 可读取原图与缩略图（触发按需生成并落盘缩略图缓存），且 usage_summary 为 1/1/0。
	origBefore := getMediaAsKey(imagePath, rawKeyA)
	if origBefore.Code != http.StatusOK || !bytes.Equal(origBefore.Body.Bytes(), upstreamPNG) {
		t.Fatalf("Key A read original before rotate: code=%d len=%d", origBefore.Code, origBefore.Body.Len())
	}
	thumbBefore := getMediaAsKey(thumbPath, rawKeyA)
	if thumbBefore.Code != http.StatusOK || !bytes.HasPrefix(thumbBefore.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("Key A read thumbnail before rotate: code=%d ct=%q len=%d",
			thumbBefore.Code, thumbBefore.Header().Get("Content-Type"), thumbBefore.Body.Len())
	}
	keyABefore := getKeyByID(keyAID)
	assertKeyAPermissionsIntact("before rotate", keyABefore)
	usageBefore, _ := keyABefore["usage_summary"].(map[string]any)
	if usageBefore["total_calls"] != float64(1) || usageBefore["success_calls"] != float64(1) || usageBefore["failed_calls"] != float64(0) {
		t.Fatalf("Key A usage_summary before rotate = %#v, want 1/1/0", usageBefore)
	}

	// 3. 管理员轮换 Key A 得到新密钥 A'。
	rotateRec := adminCall(http.MethodPost, "/api/keys/"+keyAID+"/rotate", `{}`)
	if rotateRec.Code != http.StatusOK {
		t.Fatalf("rotate Key A = %d %s", rotateRec.Code, rotateRec.Body.String())
	}
	f3AssertCacheControlNoStore(t, "rotate Key A", rotateRec)
	rotatePayload := f3DecodeJSONMap(t, rotateRec)
	rotatedKeyA, _ := rotatePayload["key"].(string)
	rotatedItem, _ := rotatePayload["item"].(map[string]any)
	if rotatedKeyA == "" || rotatedKeyA == rawKeyA {
		t.Fatalf("rotate must issue a distinct secret")
	}
	if rotatedItem["id"] != keyAID {
		t.Fatalf("rotate changed stable id: got %#v want %q", rotatedItem["id"], keyAID)
	}
	assertKeyAPermissionsIntact("rotate response", rotatedItem)
	rotUsage, _ := rotatedItem["usage_summary"].(map[string]any)
	if rotUsage["total_calls"] != float64(1) || rotUsage["success_calls"] != float64(1) || rotUsage["failed_calls"] != float64(0) {
		t.Fatalf("rotate response usage_summary = %#v, want 1/1/0", rotUsage)
	}

	// 4. 新密钥 A' 可正常读取原 /images/*、/image-thumbnails/* 且 GET /api/keys 中累计 usage_summary 保留不变。
	origAfter := getMediaAsKey(imagePath, rotatedKeyA)
	if origAfter.Code != http.StatusOK || !bytes.Equal(origAfter.Body.Bytes(), upstreamPNG) {
		t.Fatalf("rotated Key A' read original: code=%d len=%d", origAfter.Code, origAfter.Body.Len())
	}
	thumbAfter := getMediaAsKey(thumbPath, rotatedKeyA)
	if thumbAfter.Code != http.StatusOK || !bytes.HasPrefix(thumbAfter.Body.Bytes(), []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("rotated Key A' read thumbnail: code=%d ct=%q len=%d",
			thumbAfter.Code, thumbAfter.Header().Get("Content-Type"), thumbAfter.Body.Len())
	}
	modelsAfterReq := httptest.NewRequest(http.MethodGet, "http://gateway.test/v1/models", nil)
	modelsAfterReq.Header.Set("Authorization", "Bearer "+rotatedKeyA)
	modelsAfterRec := httptest.NewRecorder()
	handler.ServeHTTP(modelsAfterRec, modelsAfterReq)
	if modelsAfterRec.Code != http.StatusOK {
		t.Fatalf("rotated Key A' GET /v1/models = %d %s", modelsAfterRec.Code, modelsAfterRec.Body.String())
	}

	keyAAfter := getKeyByID(keyAID)
	assertKeyAPermissionsIntact("after rotate GET /api/keys", keyAAfter)
	usageAfter, _ := keyAAfter["usage_summary"].(map[string]any)
	if usageAfter["total_calls"] != float64(1) || usageAfter["success_calls"] != float64(1) || usageAfter["failed_calls"] != float64(0) {
		t.Fatalf("Key A usage_summary after rotate = %#v, want preserved 1/1/0", usageAfter)
	}

	// 5. 旧密钥 A 立即 401 失效（原图、缩略图、/v1/models 与 /v1/images/generations 均 401 且 0 新增出站）。
	if got := getMediaAsKey(imagePath, rawKeyA).Code; got != http.StatusUnauthorized {
		t.Fatalf("old Key A read original = %d, want 401", got)
	}
	if got := getMediaAsKey(thumbPath, rawKeyA).Code; got != http.StatusUnauthorized {
		t.Fatalf("old Key A read thumbnail = %d, want 401", got)
	}
	oldModelsReq := httptest.NewRequest(http.MethodGet, "http://gateway.test/v1/models", nil)
	oldModelsReq.Header.Set("Authorization", "Bearer "+rawKeyA)
	oldModelsRec := httptest.NewRecorder()
	handler.ServeHTTP(oldModelsRec, oldModelsReq)
	if oldModelsRec.Code != http.StatusUnauthorized {
		t.Fatalf("old Key A GET /v1/models = %d, want 401", oldModelsRec.Code)
	}
	oldGenReq := httptest.NewRequest(http.MethodPost, "http://gateway.test/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"should fail"}`))
	oldGenReq.Header.Set("Authorization", "Bearer "+rawKeyA)
	oldGenReq.Header.Set("Content-Type", "application/json")
	oldGenRec := httptest.NewRecorder()
	handler.ServeHTTP(oldGenRec, oldGenReq)
	if oldGenRec.Code != http.StatusUnauthorized || mockUpstream.Count() != 1 {
		t.Fatalf("old Key A generate = %d upstreamCount=%d, want 401 and 1", oldGenRec.Code, mockUpstream.Count())
	}

	// 6. 另一把应用密钥 B 访问 A 的原图与缩略图均被隔离拒绝（404）。
	if got := getMediaAsKey(imagePath, rawKeyB).Code; got != http.StatusNotFound && got != http.StatusForbidden {
		t.Fatalf("Key B read Key A original = %d, want 403/404", got)
	}
	if got := getMediaAsKey(thumbPath, rawKeyB).Code; got != http.StatusNotFound && got != http.StatusForbidden {
		t.Fatalf("Key B read Key A thumbnail = %d, want 403/404", got)
	}

	// 7. 管理员删除 Key A 后，A' 立即 401 失效。
	delARec := adminCall(http.MethodDelete, "/api/keys/"+keyAID, "")
	if delARec.Code != http.StatusOK {
		t.Fatalf("DELETE Key A = %d %s", delARec.Code, delARec.Body.String())
	}
	if got := getMediaAsKey(imagePath, rotatedKeyA).Code; got != http.StatusUnauthorized {
		t.Fatalf("deleted Key A' read original = %d, want 401", got)
	}
	if got := getMediaAsKey(thumbPath, rotatedKeyA).Code; got != http.StatusUnauthorized {
		t.Fatalf("deleted Key A' read thumbnail = %d, want 401", got)
	}

	// 8. 管理员以完全相同的名称 "Studio App A" 创建新密钥 A2：
	//    新 ID 与旧 A 不同，A2 无法读取已删 A 的历史原图/缩略图，且 usage_summary 从 0 开始不继承。
	createA2Rec := adminCall(http.MethodPost, "/api/keys", `{"name":"Studio App A","allowed_channels":["vivify"]}`)
	if createA2Rec.Code != http.StatusOK {
		t.Fatalf("recreate Key A2 = %d %s", createA2Rec.Code, createA2Rec.Body.String())
	}
	f3AssertCacheControlNoStore(t, "create Key A2", createA2Rec)
	createA2Payload := f3DecodeJSONMap(t, createA2Rec)
	rawKeyA2, _ := createA2Payload["key"].(string)
	keyA2ID, _ := createA2Payload["item"].(map[string]any)["id"].(string)
	if keyA2ID == "" || keyA2ID == keyAID {
		t.Fatalf("recreated same-name key must receive a new id: old=%q new=%q", keyAID, keyA2ID)
	}
	// 确认 A2 本身是活跃有效密钥（可访问授权渠道 /v1/models），排除因无效密钥导致的误判。
	a2ModelsReq := httptest.NewRequest(http.MethodGet, "http://gateway.test/v1/models", nil)
	a2ModelsReq.Header.Set("Authorization", "Bearer "+rawKeyA2)
	a2ModelsRec := httptest.NewRecorder()
	handler.ServeHTTP(a2ModelsRec, a2ModelsReq)
	if a2ModelsRec.Code != http.StatusOK {
		t.Fatalf("Key A2 GET /v1/models = %d %s, want 200", a2ModelsRec.Code, a2ModelsRec.Body.String())
	}

	if got := getMediaAsKey(imagePath, rawKeyA2).Code; got != http.StatusNotFound && got != http.StatusForbidden {
		t.Fatalf("recreated same-name Key A2 read deleted A original = %d, want 403/404", got)
	}
	if got := getMediaAsKey(thumbPath, rawKeyA2).Code; got != http.StatusNotFound && got != http.StatusForbidden {
		t.Fatalf("recreated same-name Key A2 read deleted A thumbnail = %d, want 403/404", got)
	}

	// 管理员同源会话仍可读取历史原图与缩略图，确认文件存在且 A2 的拒绝纯属归属隔离。
	if got := adminCall(http.MethodGet, imagePath, "").Code; got != http.StatusOK {
		t.Fatalf("admin read historical original = %d, want 200", got)
	}
	if got := adminCall(http.MethodGet, thumbPath, "").Code; got != http.StatusOK {
		t.Fatalf("admin read historical thumbnail = %d, want 200", got)
	}

	listFinalRec := adminCall(http.MethodGet, "/api/keys", "")
	if listFinalRec.Code != http.StatusOK {
		t.Fatalf("final GET /api/keys = %d %s", listFinalRec.Code, listFinalRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "final GET /api/keys", listFinalRec.Body.String(),
		adminSecret, rawKeyA, rotatedKeyA, rawKeyB, rawKeyA2, accountSessionSecret)

	keyA2Item := getKeyByID(keyA2ID)
	if keyA2Item == nil {
		t.Fatalf("Key A2 (%s) missing from GET /api/keys", keyA2ID)
	}
	if keyA2Item["name"] != "Studio App A" {
		t.Fatalf("Key A2 name = %#v, want %q", keyA2Item["name"], "Studio App A")
	}
	usageA2, _ := keyA2Item["usage_summary"].(map[string]any)
	if usageA2["total_calls"] != float64(0) || usageA2["success_calls"] != float64(0) || usageA2["failed_calls"] != float64(0) {
		t.Fatalf("recreated same-name Key A2 must start with 0 usage_summary, got %#v", usageA2)
	}
}

type f3StubSetupController struct {
	status SetupStatus
}

func (c f3StubSetupController) Status() SetupStatus {
	return c.status
}

func (c f3StubSetupController) Complete(context.Context, SetupSubmitRequest) error {
	return nil
}

// TestF3APIKeysSetupAndMaintenanceGateCacheControlNoStore 验证在首装门禁（setup_required）
// 与维护模式门禁（maintenance_mode）拦截下，POST /api/keys 与 POST /api/keys/{id}/rotate
// 返回 503 且强制携带 Cache-Control: no-store，与 OpenAPI admin.json 头契约严格一致。
func TestF3APIKeysSetupAndMaintenanceGateCacheControlNoStore(t *testing.T) {
	ctx := context.Background()
	adminPass := "f3-gate-nostore-admin-pass"
	cfgStore, err := config.LoadFromMap(map[string]any{"auth-key": adminPass}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}

	// 1. 首装门禁（setupModeGateMiddleware）：返回 503 setup_required 且带 Cache-Control: no-store
	setupHandler := NewWithOptions(Options{
		Config:   cfgStore,
		Channels: channels.Default(),
		Logger:   observability.NewLogger(nil),
		Setup: f3StubSetupController{
			status: SetupStatus{
				Installed:  false,
				NeedsSetup: true,
			},
		},
	})
	for _, tc := range []struct {
		label string
		path  string
		body  string
	}{
		{label: "setup gate POST /api/keys", path: "/api/keys", body: `{"name":"Blocked"}`},
		{label: "setup gate POST /api/keys/{id}/rotate", path: "/api/keys/k1/rotate", body: `{}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://console.test"+tc.path, strings.NewReader(tc.body))
		req.Host = "console.test"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		setupHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status = %d, want 503 body=%s", tc.label, rec.Code, rec.Body.String())
		}
		f3AssertCacheControlNoStore(t, tc.label, rec)
		detail, _ := f3DecodeJSONMap(t, rec)["detail"].(map[string]any)
		if detail["code"] != "setup_required" {
			t.Fatalf("%s code = %#v, want setup_required", tc.label, detail["code"])
		}
	}

	// 2. 维护模式门禁（maintenanceModeGateMiddleware）：返回 503 maintenance_mode 且带 Cache-Control: no-store
	sqlStore := openP3TestSQLStore(t)
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      channels.Default(),
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	if err := keyRepo.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	maintHandler := NewWithOptions(Options{
		Config:   cfgStore,
		Storage:  sqlStore,
		Channels: channels.Default(),
		Keys:     keyRepo,
		Logger:   observability.NewLogger(nil),
	})
	cookie, csrf := loginAdminTestSession(t, maintHandler, adminPass)
	sqlStore.SetMaintenance(true, "backup restore in progress")
	t.Cleanup(func() {
		sqlStore.SetMaintenance(false, "")
	})

	for _, tc := range []struct {
		label string
		path  string
		body  string
	}{
		{label: "maintenance gate POST /api/keys", path: "/api/keys", body: `{"name":"Blocked"}`},
		{label: "maintenance gate POST /api/keys/{id}/rotate", path: "/api/keys/k1/rotate", body: `{}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://console.test"+tc.path, strings.NewReader(tc.body))
		req.Host = "console.test"
		req.AddCookie(cookie)
		req.Header.Set(auth.CSRFHeaderName, csrf)
		req.Header.Set("Origin", "http://console.test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		maintHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status = %d, want 503 body=%s", tc.label, rec.Code, rec.Body.String())
		}
		f3AssertCacheControlNoStore(t, tc.label, rec)
		detail, _ := f3DecodeJSONMap(t, rec)["detail"].(map[string]any)
		if detail["code"] != "maintenance_mode" {
			t.Fatalf("%s code = %#v, want maintenance_mode", tc.label, detail["code"])
		}
	}
}
