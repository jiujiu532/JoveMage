package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func openP3TestSQLStore(t *testing.T) *storage.SQLStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "inst_httpapi_p3_test",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.SetReadyDomains(storage.AllBusinessDomains...)
	return store
}

func TestP3HTTP_IPPolicyCRUDSettingsAndMaintenanceGate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "p3-admin-secret-999"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_p3_test",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"log_levels":                []string{"info", "error"},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	ipPolicyStore := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:          sqlStore,
		Registry:       channels.Default(),
		IsAdminSecret:  cfgStore.VerifyAdminPassword,
		OnPolicyChange: func() { _ = ipPolicyStore.Reload(context.Background()) },
	})

	srv := NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		Keys:           keyRepo,
		IPPolicyStore:  ipPolicyStore,
		IPAccessPolicy: NewSQLIPAccessPolicyProvider(ipPolicyStore),
	})
	ipPolicyStore.SetOnTrustedProxiesChange(func(proxies []string) {
		_ = srv.SetTrustedProxies(proxies)
	})
	handler := srv.Handler()

	// 1. 管理员创建一把带独立 ip_allow/ip_deny 的应用密钥（要求 Cookie + CSRF + 同源）。
	createReq := httptest.NewRequest(http.MethodPost, "/api/keys", strings.NewReader(`{
		"name": "p3-ip-key",
		"ip_allow": ["203.0.113.0/24"],
		"ip_deny": ["203.0.113.99"]
	}`))
	createReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, createReq, adminPass)
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/keys = %d %s", createRec.Code, createRec.Body.String())
	}
	var createPayload struct {
		RawKey string         `json:"key"`
		Item   map[string]any `json:"item"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createPayload); err != nil {
		t.Fatalf("decode create key: %v", err)
	}
	rawKey := createPayload.RawKey
	keyID, _ := createPayload.Item["id"].(string)
	if rawKey == "" || keyID == "" {
		t.Fatalf("expected rawKey and id, got %+v", createPayload)
	}

	// 2. 通过 /api/security/ip-policy 设置全局白名单与可信反向代理（先测无 CSRF 被拒）。
	noCSRFReq := httptest.NewRequest(http.MethodPost, "/api/security/ip-policy", strings.NewReader(`{"trusted_proxies":["10.0.0.1"]}`))
	noCSRFReq.Header.Set("Content-Type", "application/json")
	cookie, _ := loginAdminTestSession(t, handler, adminPass)
	noCSRFReq.AddCookie(cookie)
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/security/ip-policy without CSRF = %d, want 403", noCSRFRec.Code)
	}

	// 正常保存全局白名单 + 可信代理。
	savePolicyReq := httptest.NewRequest(http.MethodPost, "/api/security/ip-policy", strings.NewReader(`{
		"ip_access": {"allow": ["203.0.113.0/24"], "deny": ["203.0.113.77"]},
		"trusted_proxies": ["10.0.0.1"]
	}`))
	savePolicyReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, savePolicyReq, adminPass)
	savePolicyRec := httptest.NewRecorder()
	handler.ServeHTTP(savePolicyRec, savePolicyReq)
	if savePolicyRec.Code != http.StatusOK {
		t.Fatalf("POST /api/security/ip-policy = %d %s", savePolicyRec.Code, savePolicyRec.Body.String())
	}

	// 非法 CIDR 必须返回 400 且保留旧策略不被覆盖。
	badPolicyReq := httptest.NewRequest(http.MethodPost, "/api/security/ip-policy", strings.NewReader(`{
		"ip_allow": ["not-a-valid-ip"],
		"trusted_proxies": ["10.0.0.2"]
	}`))
	badPolicyReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, badPolicyReq, adminPass)
	badPolicyRec := httptest.NewRecorder()
	handler.ServeHTTP(badPolicyRec, badPolicyReq)
	if badPolicyRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid policy POST = %d %s, want 400", badPolicyRec.Code, badPolicyRec.Body.String())
	}

	// 3. 真实入站 /v1/models 经过可信代理 10.0.0.1 验证：允许 203.0.113.10，拒绝全局黑名单 .77 与密钥黑名单 .99。
	callModels := func(remoteAddr, xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("Authorization", "Bearer "+rawKey)
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := callModels("10.0.0.1:4321", "203.0.113.10"); rec.Code != http.StatusOK {
		t.Fatalf("allowed client via trusted proxy = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := callModels("10.0.0.1:4321", "203.0.113.77"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "ip_not_allowed") {
		t.Fatalf("global denied IP = %d %s, want 403 ip_not_allowed", rec.Code, rec.Body.String())
	}
	if rec := callModels("10.0.0.1:4321", "203.0.113.99"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "ip_not_allowed") {
		t.Fatalf("key denied IP = %d %s, want 403 ip_not_allowed", rec.Code, rec.Body.String())
	}
	// 非可信代理直连伪造 XFF 必须忽略 XFF，按 198.51.100.5 拒绝。
	if rec := callModels("198.51.100.5:4321", "203.0.113.10"); rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted proxy spoofed XFF = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 4. 复用 GET/POST /api/settings 可回读并清空全局名单与可信代理，以及 PATCH /api/keys/:id 清空密钥名单。
	getSettingsReq := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	attachAdminSession(t, handler, getSettingsReq, adminPass)
	getSettingsRec := httptest.NewRecorder()
	handler.ServeHTTP(getSettingsRec, getSettingsReq)
	if getSettingsRec.Code != http.StatusOK || !strings.Contains(getSettingsRec.Body.String(), "203.0.113.77") || !strings.Contains(getSettingsRec.Body.String(), "10.0.0.1") {
		t.Fatalf("GET /api/settings missing persisted IP policy: %d %s", getSettingsRec.Code, getSettingsRec.Body.String())
	}

	clearSettingsReq := httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewBufferString(`{
		"ip_access": {"allow": [], "deny": []},
		"trusted_proxies": []
	}`))
	clearSettingsReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, clearSettingsReq, adminPass)
	clearSettingsRec := httptest.NewRecorder()
	handler.ServeHTTP(clearSettingsRec, clearSettingsReq)
	if clearSettingsRec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings clear ip policy = %d %s", clearSettingsRec.Code, clearSettingsRec.Body.String())
	}

	clearKeyReq := httptest.NewRequest(http.MethodPatch, "/api/keys/"+keyID, strings.NewReader(`{"ip_allow":[],"ip_deny":[]}`))
	clearKeyReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, clearKeyReq, adminPass)
	clearKeyRec := httptest.NewRecorder()
	handler.ServeHTTP(clearKeyRec, clearKeyReq)
	if clearKeyRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/keys/%s clear ip policy = %d %s", keyID, clearKeyRec.Code, clearKeyRec.Body.String())
	}
	if rec := callModels("198.51.100.5:4321", ""); rec.Code != http.StatusOK {
		t.Fatalf("after clearing all IP policies, /v1/models = %d %s, want 200", rec.Code, rec.Body.String())
	}

	// 5. 维护模式门禁：开启维护态后 /health 返回 503，/v1/models 返回 503 maintenance_mode，/api/accounts 返回 503，
	//    但 /auth/status、/api/storage/info、/api/backups 必须保持可达以供管理员核查与恢复安全快照。
	sqlStore.SetMaintenance(true, "restore_in_progress")
	defer sqlStore.SetMaintenance(false, "")

	healthReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	healthRec := httptest.NewRecorder()
	handler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /health during maintenance = %d %s, want 503", healthRec.Code, healthRec.Body.String())
	}

	if rec := callModels("198.51.100.5:4321", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "maintenance_mode") {
		t.Fatalf("GET /v1/models during maintenance = %d %s, want 503 maintenance_mode", rec.Code, rec.Body.String())
	}

	accReq := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	attachAdminSession(t, handler, accReq, adminPass)
	accRec := httptest.NewRecorder()
	handler.ServeHTTP(accRec, accReq)
	if accRec.Code != http.StatusServiceUnavailable || !strings.Contains(accRec.Body.String(), "maintenance_mode") {
		t.Fatalf("GET /api/accounts during maintenance = %d %s, want 503 maintenance_mode", accRec.Code, accRec.Body.String())
	}

	infoReq := httptest.NewRequest(http.MethodGet, "/api/storage/info", nil)
	attachAdminSession(t, handler, infoReq, adminPass)
	infoRec := httptest.NewRecorder()
	handler.ServeHTTP(infoRec, infoReq)
	if infoRec.Code != http.StatusOK || !strings.Contains(infoRec.Body.String(), `"maintenance":true`) {
		t.Fatalf("GET /api/storage/info during maintenance = %d %s, want 200 with maintenance=true", infoRec.Code, infoRec.Body.String())
	}

	// C3-HTTP：维护模式下必须拒绝 POST /api/backups（创建新备份），仅放行查看/预检/恢复安全快照。
	createBackupReq := httptest.NewRequest(http.MethodPost, "/api/backups", strings.NewReader(`{}`))
	createBackupReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, createBackupReq, adminPass)
	createBackupRec := httptest.NewRecorder()
	handler.ServeHTTP(createBackupRec, createBackupReq)
	if createBackupRec.Code != http.StatusServiceUnavailable || !strings.Contains(createBackupRec.Body.String(), "maintenance_mode") {
		t.Fatalf("POST /api/backups during maintenance = %d %s, want 503 maintenance_mode", createBackupRec.Code, createBackupRec.Body.String())
	}

	// W11：维护模式下访问不匹配的 HTTP Method 也必须返回 503 maintenance_mode，而非泄漏 405。
	badMethodReq := httptest.NewRequest(http.MethodDelete, "/api/accounts", nil)
	attachAdminSession(t, handler, badMethodReq, adminPass)
	badMethodRec := httptest.NewRecorder()
	handler.ServeHTTP(badMethodRec, badMethodReq)
	if badMethodRec.Code != http.StatusServiceUnavailable || !strings.Contains(badMethodRec.Body.String(), "maintenance_mode") {
		t.Fatalf("DELETE /api/accounts during maintenance = %d %s, want 503 maintenance_mode", badMethodRec.Code, badMethodRec.Body.String())
	}
}

func TestP3HTTP_IPPolicyAtomicTxRepairAndProxyDeleteSQLRefCheck(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "p3-admin-secret-w5-w6"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_p3_test",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"proxy_profiles": []any{
			map[string]any{"id": "prof_ref_sql", "name": "SQL Referenced Profile", "url": "http://127.0.0.1:7890"},
		},
		"proxy_groups": []any{
			map[string]any{"id": "pg_ref_sql", "name": "SQL Referenced Group", "nodes": []any{map[string]any{"url": "http://127.0.0.1:7891"}}},
		},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	ipPolicyStore := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:          sqlStore,
		Registry:       channels.Default(),
		IsAdminSecret:  cfgStore.VerifyAdminPassword,
		OnPolicyChange: func() { _ = ipPolicyStore.Reload(context.Background()) },
	})
	proxyReg := proxy.NewGroupRegistry()
	proxyReg.ReloadFromConfig(cfgStore.Raw())
	accDomain := accounts.NewSQLAccountsDomain(sqlStore, proxyReg, nil)
	accDomain.SetConfigStore(cfgStore)
	accRepo := accounts.NewSQLAccountsRepository(accDomain)
	grpRepo := accounts.NewSQLAccountGroupsRepository(accDomain)
	// W5：写入两条 SQL 账号组，分别引用 proxy_profile 和 proxy_group。
	if _, err := grpRepo.Upsert(ctx, accounts.AccountGroupUpsert{
		ID:      "grp_uses_prof",
		Name:    "Uses Profile",
		Proxy:   "profile:prof_ref_sql",
		Enabled: true,
	}, accounts.WriteMeta{}, accounts.Actor{ID: "admin"}); err != nil {
		t.Fatalf("upsert grp_uses_prof: %v", err)
	}
	if _, err := grpRepo.Upsert(ctx, accounts.AccountGroupUpsert{
		ID:           "grp_uses_pg",
		Name:         "Uses ProxyGroup",
		ProxyGroupID: "pg_ref_sql",
		Enabled:      true,
	}, accounts.WriteMeta{}, accounts.Actor{ID: "admin"}); err != nil {
		t.Fatalf("upsert grp_uses_pg: %v", err)
	}

	srv := NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		Keys:           keyRepo,
		AccountsRepo:   accRepo,
		AccountGroups:  grpRepo,
		IPPolicyStore:  ipPolicyStore,
		IPAccessPolicy: NewSQLIPAccessPolicyProvider(ipPolicyStore),
	})
	ipPolicyStore.SetOnTrustedProxiesChange(func(proxies []string) {
		_ = srv.SetTrustedProxies(proxies)
	})
	handler := srv.Handler()

	// W5：删除被 SQL jm_account_groups 引用的 proxy profile 和 proxy group 必须被 409 拒绝。
	delProfReq := httptest.NewRequest(http.MethodDelete, "/api/proxy/profiles/prof_ref_sql", nil)
	attachAdminSession(t, handler, delProfReq, adminPass)
	delProfRec := httptest.NewRecorder()
	handler.ServeHTTP(delProfRec, delProfReq)
	if delProfRec.Code != http.StatusConflict {
		t.Fatalf("DELETE referenced proxy profile = %d %s, want 409", delProfRec.Code, delProfRec.Body.String())
	}

	delGrpReq := httptest.NewRequest(http.MethodDelete, "/api/proxy/groups/pg_ref_sql", nil)
	attachAdminSession(t, handler, delGrpReq, adminPass)
	delGrpRec := httptest.NewRecorder()
	handler.ServeHTTP(delGrpRec, delGrpReq)
	if delGrpRec.Code != http.StatusConflict {
		t.Fatalf("DELETE referenced proxy group = %d %s, want 409", delGrpRec.Code, delGrpRec.Body.String())
	}

	// W6：同时保存全局规则与可信代理时，若 trusted_proxies generation 冲突，必须整体回滚（全局规则不得部分提交）。
	initReq := httptest.NewRequest(http.MethodPost, "/api/security/ip-policy", strings.NewReader(`{
		"ip_access": {"allow": ["198.51.100.0/24"], "deny": []},
		"trusted_proxies": ["10.0.0.1"]
	}`))
	initReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, initReq, adminPass)
	initRec := httptest.NewRecorder()
	handler.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("init ip-policy = %d %s", initRec.Code, initRec.Body.String())
	}

	conflictReq := httptest.NewRequest(http.MethodPost, "/api/security/ip-policy", strings.NewReader(`{
		"ip_access": {"allow": ["203.0.113.0/24"], "deny": []},
		"trusted_proxies": ["10.0.0.2"],
		"expected_global_generation": 1,
		"expected_trusted_proxies_generation": 999
	}`))
	conflictReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, conflictReq, adminPass)
	conflictRec := httptest.NewRecorder()
	handler.ServeHTTP(conflictRec, conflictReq)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("conflicting batch ip-policy = %d %s, want 409", conflictRec.Code, conflictRec.Body.String())
	}
	gotRule, gotGen, err := ipPolicyStore.GetGlobalPolicy(ctx)
	if err != nil || gotGen != 1 || len(gotRule.Allow) != 1 || gotRule.Allow[0] != "198.51.100.0/24" {
		t.Fatalf("expected global policy rolled back on proxy conflict, got rule=%+v gen=%d err=%v", gotRule, gotGen, err)
	}

	// W6：人工损坏 jm_system_policies 的 ip_access_global 行后，/v1/models fail-closed 503，
	// 但管理员全量提交 ip_access:{allow,deny} 可直接修复并立即恢复服务。
	createdKey, err := keyRepo.Create(ctx, auth.APIKeyCreate{Name: "repair-key"}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	rawKey := createdKey.RawKey
	if err := sqlStore.DB().Model(&storage.SystemPolicyRow{}).
		Where("policy_key = ?", auth.SystemPolicyKeyIPAccessGlobal).
		Update("payload_json", "{corrupt-json").Error; err != nil {
		t.Fatalf("corrupt policy row: %v", err)
	}
	_ = ipPolicyStore.Reload(ctx)

	failReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	failReq.RemoteAddr = "198.51.100.5:1234"
	failReq.Header.Set("Authorization", "Bearer "+rawKey)
	failRec := httptest.NewRecorder()
	handler.ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusServiceUnavailable || !strings.Contains(failRec.Body.String(), "access_policy_unavailable") {
		t.Fatalf("corrupt policy /v1/models = %d %s, want 503 access_policy_unavailable", failRec.Code, failRec.Body.String())
	}

	repairReq := httptest.NewRequest(http.MethodPost, "/api/security/ip-policy", strings.NewReader(`{
		"ip_access": {"allow": [], "deny": []}
	}`))
	repairReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, repairReq, adminPass)
	repairRec := httptest.NewRecorder()
	handler.ServeHTTP(repairRec, repairReq)
	if repairRec.Code != http.StatusOK {
		t.Fatalf("repair corrupt ip-policy = %d %s, want 200", repairRec.Code, repairRec.Body.String())
	}

	okReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	okReq.RemoteAddr = "198.51.100.5:1234"
	okReq.Header.Set("Authorization", "Bearer "+rawKey)
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("repaired /v1/models = %d %s, want 200", okRec.Code, okRec.Body.String())
	}
}

func TestP3HTTP_GalleryAndTagsPropagateSQLReadErrorsAs503(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "p3-admin-secret-w2"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_p3_test",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	sqlCat, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	sqlTags, err := media.NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLTagStore: %v", err)
	}
	gallery := media.Gallery{
		Catalog: sqlCat,
		Tags:    sqlTags,
	}
	srv := NewServer(Options{
		Config:  cfgStore,
		Storage: sqlStore,
		Media:   &gallery,
	})
	handler := srv.Handler()

	// 先验证正常数据库下返回 200。
	okImgReq := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	attachAdminSession(t, handler, okImgReq, adminPass)
	okImgRec := httptest.NewRecorder()
	handler.ServeHTTP(okImgRec, okImgReq)
	if okImgRec.Code != http.StatusOK {
		t.Fatalf("GET /api/images before close = %d %s, want 200", okImgRec.Code, okImgRec.Body.String())
	}

	// 关闭底层 SQL 连接后，GET /api/images 与 GET /api/images/tags 必须返回 503，严禁返回 200 空列表掩盖数据库故障。
	if err := sqlStore.Close(); err != nil {
		t.Fatalf("close sqlStore: %v", err)
	}

	errImgReq := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	attachAdminSession(t, handler, errImgReq, adminPass)
	errImgRec := httptest.NewRecorder()
	handler.ServeHTTP(errImgRec, errImgReq)
	if errImgRec.Code != http.StatusServiceUnavailable || !strings.Contains(errImgRec.Body.String(), "gallery_read_failed") {
		t.Fatalf("GET /api/images after DB close = %d %s, want 503 gallery_read_failed", errImgRec.Code, errImgRec.Body.String())
	}

	errTagReq := httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	attachAdminSession(t, handler, errTagReq, adminPass)
	errTagRec := httptest.NewRecorder()
	handler.ServeHTTP(errTagRec, errTagReq)
	if errTagRec.Code != http.StatusServiceUnavailable || !strings.Contains(errTagRec.Body.String(), "gallery_tags_read_failed") {
		t.Fatalf("GET /api/images/tags after DB close = %d %s, want 503 gallery_tags_read_failed", errTagRec.Code, errTagRec.Body.String())
	}
}

func TestP3HTTP_AccountGroupExistsDBErrorReturns503Sanitized(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "p3-admin-secret-r2-w1"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_p3_test",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	accDomain := accounts.NewSQLAccountsDomain(sqlStore, proxy.NewGroupRegistry(), nil)
	accDomain.SetConfigStore(cfgStore)
	srv := NewServer(Options{
		Config:        cfgStore,
		Storage:       sqlStore,
		AccountsRepo:  accounts.NewSQLAccountsRepository(accDomain),
		AccountGroups: accounts.NewSQLAccountGroupsRepository(accDomain),
	})
	handler := srv.Handler()

	// 关闭底层 SQL 连接，使 accountGroupExists 查询 jm_account_groups 失败。
	if err := sqlStore.Close(); err != nil {
		t.Fatalf("close sqlStore: %v", err)
	}

	// POST /api/accounts 与 POST /api/accounts/update 必须经 writeAccountsUpdateError 返回 503 accounts_unavailable，
	// 严禁返回 400 validation_error 或泄漏底层数据库错误细节。
	createReq := httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(`{
		"accounts": [{"access_token": "tok_r2_w1", "source_type": "chatgpt", "group_id": "grp_any"}]
	}`))
	createReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, createReq, adminPass)
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusServiceUnavailable || !strings.Contains(createRec.Body.String(), "accounts_unavailable") {
		t.Fatalf("POST /api/accounts with closed DB = %d %s, want 503 accounts_unavailable", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), "sql:") || strings.Contains(createRec.Body.String(), "database is closed") {
		t.Fatalf("POST /api/accounts leaked raw SQL error: %s", createRec.Body.String())
	}

	updateReq := httptest.NewRequest(http.MethodPost, "/api/accounts/update", strings.NewReader(`{
		"id": "acc_any",
		"group_id": "grp_any"
	}`))
	updateReq.Header.Set("Content-Type", "application/json")
	attachAdminSession(t, handler, updateReq, adminPass)
	updateRec := httptest.NewRecorder()
	handler.ServeHTTP(updateRec, updateReq)
	if updateRec.Code != http.StatusServiceUnavailable || !strings.Contains(updateRec.Body.String(), "accounts_unavailable") {
		t.Fatalf("POST /api/accounts/update with closed DB = %d %s, want 503 accounts_unavailable", updateRec.Code, updateRec.Body.String())
	}
	if strings.Contains(updateRec.Body.String(), "sql:") || strings.Contains(updateRec.Body.String(), "database is closed") {
		t.Fatalf("POST /api/accounts/update leaked raw SQL error: %s", updateRec.Body.String())
	}
}
