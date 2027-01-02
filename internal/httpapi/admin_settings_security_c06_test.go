package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// c06TestFixture 装配完整的离线 SQLite + config.json + C03 审计 + SQL IP 策略后端，
// 用于 C06（A22 系统设置域隔离/协议/审计 与 A23 全局/单密钥 IP 策略与可信代理）全维度回归验证。
type c06TestFixture struct {
	t          *testing.T
	adminPass  string
	cfgPath    string
	cfgStore   *config.Store
	sqlStore   *storage.SQLStore
	opsStore   *ops.Store
	ipStore    *auth.SQLIPPolicyStore
	keyRepo    *auth.SQLKeyRepository
	srv        *Server
	handler    http.Handler
	adminDoc   map[string]any
	secrets    []string
	cookie     *http.Cookie
	csrfToken  string
}

func newC06TestFixture(t *testing.T, initialConfig map[string]any, secrets []string) *c06TestFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "C06-Admin-Init-Pass!987"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}

	seed := map[string]any{
		config.InstanceIDKey:        "inst_c06_settings_security",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"log_levels":                []string{"info", "warning", "error"},
	}
	for k, v := range initialConfig {
		seed[k] = v
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, seed); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{
		Path:    cfgPath,
		Version: "0.9.1",
		Env:     func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	opsStore := ops.NewStore(sqlStore)
	ipStore := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:          sqlStore,
		Registry:       channels.Default(),
		IsAdminSecret:  cfgStore.VerifyAdminPassword,
		OnPolicyChange: func() { _ = ipStore.Reload(context.Background()) },
	})
	proxyReg := proxy.NewGroupRegistry()
	proxyReg.ReloadFromConfig(cfgStore.Raw())

	srv := NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		Logger:         observability.NewLogger(nil),
		Calls:          observability.NewCallRecorder(),
		Keys:           keyRepo,
		Proxy:          proxyReg,
		IPPolicyStore:  ipStore,
		IPAccessPolicy: NewSQLIPAccessPolicyProvider(ipStore),
		OpsStore:       opsStore,
	})
	ipStore.SetOnTrustedProxiesChange(func(proxies []string) {
		_ = srv.SetTrustedProxies(proxies)
	})
	handler := srv.Handler()

	adminPath := filepath.Join("..", "..", "frontend", "openapi", "admin.json")
	adminRaw, err := os.ReadFile(adminPath)
	if err != nil {
		t.Fatalf("read admin.json: %v", err)
	}
	adminDoc := mustUnmarshalMap(t, adminRaw)

	cookie, csrf := loginAdminTestSession(t, handler, adminPass)
	allSecrets := append([]string{adminPass}, secrets...)

	return &c06TestFixture{
		t:         t,
		adminPass: adminPass,
		cfgPath:   cfgPath,
		cfgStore:  cfgStore,
		sqlStore:  sqlStore,
		opsStore:  opsStore,
		ipStore:   ipStore,
		keyRepo:   keyRepo,
		srv:       srv,
		handler:   handler,
		adminDoc:  adminDoc,
		secrets:   allSecrets,
		cookie:    cookie,
		csrfToken: csrf,
	}
}

func (f *c06TestFixture) doAdmin(method, path, body string, remoteAddr string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, reader)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if f.cookie != nil {
		req.AddCookie(f.cookie)
	}
	if method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut || method == http.MethodDelete {
		req.Header.Set("Origin", "http://127.0.0.1")
		req.Header.Set("X-CSRF-Token", f.csrfToken)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *c06TestFixture) listOps(module string) ops.ListOperationsResult {
	f.t.Helper()
	res, err := f.opsStore.ListOperations(context.Background(), ops.ListOperationsFilter{
		Module:   module,
		Page:     1,
		PageSize: 100,
	})
	if err != nil {
		f.t.Fatalf("ListOperations(%s): %v", module, err)
	}
	return res
}

// c06FailingIPPolicyStore 包装真实 *auth.SQLIPPolicyStore，在 SavePolicies 时按需注入故障，
// 用于模拟复合写入中 config.json 已落盘但 SQL IP 策略失败的真实部分失败边界。
type c06FailingIPPolicyStore struct {
	IPPolicyAdminStore
	saveErr error
}

func (w *c06FailingIPPolicyStore) SavePolicies(ctx context.Context, req auth.PolicyBatchUpdate) (auth.PolicyBatchResult, error) {
	if w.saveErr != nil {
		return auth.PolicyBatchResult{}, w.saveErr
	}
	return w.IPPolicyAdminStore.SavePolicies(ctx, req)
}

// TestC06A22_SettingsDomainIsolationApplyModeConflictsValidationAndAudit 完整覆盖 A22：
//   - 基础/三渠道（含 channels.igly 三态 null/true/false）/11 键图片错误文案增量更新；
//   - 其他域（proxy/fallback_proxy/proxy_runtime/image_storage 节点与密码/backup 秘密/SQL IP 策略）零破坏保留；
//   - apply_mode 真实区分 hot 与 restart_required；
//   - 过期 expected_generation 返回 409 generation_conflict 且同时包含 detail.generation 与 detail.current_generation；
//   - 同 idempotency_key 同参重放、异参返回 409 idempotency_conflict；
//   - 拒绝已删除四渠道（firefly/gptimage2/elss/tokshub）与禁用 image_model_name 前缀且零落盘；
//   - POST /api/settings 与 POST /api/auth/password 写入 C03 审计记录且全链路零秘密泄露。
func TestC06A22_SettingsDomainIsolationApplyModeConflictsValidationAndAudit(t *testing.T) {
	const (
		proxySecret      = "C06_PROXY_SECRET_001"
		fallbackSecret   = "C06_FALLBACK_SECRET_002"
		runtimeSecret    = "C06_RUNTIME_SECRET_003"
		cfCookieSecret   = "C06_CF_COOKIE_SECRET_004"
		cfClearanceSec   = "C06_CF_CLEARANCE_SECRET_005"
		webdavPassword   = "C06_WEBDAV_NODE_PASS_006"
		backupR2Secret   = "C06_BACKUP_R2_SECRET_007"
		backupPassphrase = "C06_BACKUP_PASSPHRASE_008"
		newAdminPass     = "C06-Admin-Rotated-Pass!456"
	)

	initialCfg := map[string]any{
		"base_url":       "https://old-gateway.example",
		"proxy":          "http://puser:" + proxySecret + "@127.0.0.1:18080",
		"fallback_proxy": "http://fbuser:" + fallbackSecret + "@127.0.0.1:18081",
		"proxy_runtime": map[string]any{
			"enabled":            true,
			"egress_mode":        "single_proxy",
			"proxy_url":          "http://rtuser:" + runtimeSecret + "@127.0.0.1:18082",
			"resource_proxy_url": "http://rtres:" + runtimeSecret + "@127.0.0.1:18083",
			"skip_ssl_verify":    true,
			"clearance": map[string]any{
				"enabled":      true,
				"mode":         "manual",
				"cf_cookies":   cfCookieSecret,
				"cf_clearance": cfClearanceSec,
			},
		},
		"image_storage": map[string]any{
			"enabled":                  true,
			"mode":                     "both",
			"default_node_id":          "dav-main",
			"local_retention_days":     14,
			"webdav_retention_days":    45,
			"thumbnail_retention_days": 14,
			"webdav_auto_cleanup":      true,
			"public_base_url":          "https://cdn.example.test",
			"nodes": []any{
				map[string]any{
					"id":        "dav-main",
					"name":      "主 WebDAV 节点",
					"url":       "https://dav.example.test/remote.php/dav/files/jm",
					"root_path": "/jovemage",
					"username":  "dav-user",
					"password":  webdavPassword,
					"enabled":   true,
				},
			},
		},
		"backup": map[string]any{
			"enabled":           true,
			"provider":          "cloudflare_r2",
			"account_id":        "acc-r2-c06",
			"access_key_id":     "ak-r2-c06",
			"secret_access_key": backupR2Secret,
			"bucket":            "jm-backups-c06",
			"prefix":            "prod-backups",
			"interval_minutes":  120,
			"rotation_keep":     7,
			"encrypt":           true,
			"passphrase":        backupPassphrase,
		},
	}

	secrets := []string{
		proxySecret, fallbackSecret, runtimeSecret,
		cfCookieSecret, cfClearanceSec,
		webdavPassword, backupR2Secret, backupPassphrase,
		newAdminPass,
	}
	f := newC06TestFixture(t, initialCfg, secrets)

	// 预先在 SQL 写入独立的全局 IP 策略与可信代理，验证后续 /api/settings 增量更新绝不破坏 SQL 策略与版本号。
	if _, _, err := f.ipStore.SaveGlobalPolicy(context.Background(), auth.IPListRule{
		Allow: []string{"203.0.113.0/24"},
		Deny:  []string{"203.0.113.99"},
	}, nil); err != nil {
		t.Fatalf("seed global IP policy: %v", err)
	}
	if _, _, err := f.ipStore.SaveTrustedProxies(context.Background(), []string{"10.0.0.1/32"}, nil); err != nil {
		t.Fatalf("seed trusted proxies: %v", err)
	}

	// 1. GET /api/settings 校验 OpenAPI Schema 与脱敏边界（零秘密泄露）。
	getRec := f.doAdmin(http.MethodGet, "/api/settings", "", "127.0.0.1:41001", nil)
	assertStatusAndJSONContentType(t, getRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/settings", getRec.Body.String(), f.secrets...)
	getBody := decodeJSONObject(t, getRec)
	validateAgainstOpenAPISchema(t, f.adminDoc, "AdminSettingsGetResponse", getBody, "GET /api/settings")
	assertNumberField(t, getBody, "generation", 0)

	// 2. 增量更新基础配置（hot 字段集合）：验证 apply_mode=hot 与 generation 0 -> 1。
	basicPatch := `{
		"patch": {
			"base_url": "https://api-c06.example.test",
			"image_account_concurrency": 6,
			"image_parallel_generation": false,
			"image_upscale_enabled": true,
			"image_upscale_engine": "pillow_lanczos",
			"unreachable_threshold": 5,
			"log_levels": ["info", "error"],
			"global_system_prompt": "严格遵守构图与画质规范",
			"sensitive_words": ["违禁词A", "违禁词B"]
		},
		"expected_generation": 0,
		"idempotency_key": "c06-a22-basic-1"
	}`
	rec1 := f.doAdmin(http.MethodPost, "/api/settings", basicPatch, "127.0.0.1:41002", nil)
	assertStatusAndJSONContentType(t, rec1, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/settings basic", rec1.Body.String(), f.secrets...)
	body1 := decodeJSONObject(t, rec1)
	validateAgainstOpenAPISchema(t, f.adminDoc, "AdminSettingsUpdateResponse", body1, "POST /api/settings basic")
	assertNumberField(t, body1, "generation", 1)
	assertNumberField(t, body1, "previous_generation", 0)
	assertStringField(t, body1, "apply_mode", config.ApplyModeHot)
	assertBoolField(t, body1, "idempotent", false)
	cfg1 := assertObjectField(t, body1, "config")
	assertStringField(t, cfg1, "base_url", "https://api-c06.example.test")
	assertNumberField(t, cfg1, "image_account_concurrency", 6)
	assertBoolField(t, cfg1, "image_parallel_generation", false)
	assertBoolField(t, cfg1, "image_upscale_enabled", true)
	assertStringField(t, cfg1, "image_upscale_engine", "pillow_lanczos")
	assertNumberField(t, cfg1, "unreachable_threshold", 5)
	assertStringField(t, cfg1, "global_system_prompt", "严格遵守构图与画质规范")

	// 3. 增量更新三渠道配置：ChatGPT 热配置/Codex/轮询 + Vivify + Igly 三态（先 true/false，再切换为 null）。
	chatgptPatch := `{
		"patch": {
			"image_model_name": "gpt-image-c06",
			"default_upstream_model_name": "gpt-5-image",
			"image_codex_model": "gpt-6-luna-c06",
			"image_codex_image_model": "gpt-image-c06",
			"image_codex_timeout_secs": 900,
			"image_account_daily_limit": 25,
			"image_poll_initial_wait_secs": 8,
			"image_poll_interval_secs": 4,
			"image_poll_timeout_secs": 240,
			"image_stream_timeout_secs": 260,
			"image_timeout_retry_secs": 15,
			"image_settle_enabled": true,
			"image_settle_secs": 2.5,
			"image_remove_conversation_after_result": true,
			"channels": {
				"chatgpt": {
					"probe_interval_minutes": 15,
					"auto_remove_invalid": true,
					"auto_remove_exhausted": false
				}
			}
		},
		"expected_generation": 1,
		"idempotency_key": "c06-a22-chatgpt-1"
	}`
	rec2 := f.doAdmin(http.MethodPost, "/api/settings", chatgptPatch, "127.0.0.1:41003", nil)
	assertStatusAndJSONContentType(t, rec2, http.StatusOK)
	body2 := decodeJSONObject(t, rec2)
	assertNumberField(t, body2, "generation", 2)
	assertStringField(t, body2, "apply_mode", config.ApplyModeHot)
	cfg2 := assertObjectField(t, body2, "config")
	assertStringField(t, cfg2, "image_model_name", "gpt-image-c06")
	assertStringField(t, cfg2, "default_upstream_model_name", "gpt-5-image")
	assertStringField(t, cfg2, "image_codex_model", "gpt-6-luna-c06")
	assertStringField(t, cfg2, "image_codex_image_model", "gpt-image-c06")
	assertNumberField(t, cfg2, "image_codex_timeout_secs", 900)
	assertNumberField(t, cfg2, "image_account_daily_limit", 25)

	vivifyPatch := `{
		"patch": {
			"channels": {
				"vivify": {
					"enabled": true,
					"poll_interval_sec": 3,
					"gen_timeout_sec": 210,
					"retry_max_attempts": 4,
					"default_model": "vivify-gpt-image-2",
					"base_url": "https://vivify.example.test",
					"credits_ttl_minutes": 45,
					"probe_interval_minutes": 20,
					"auto_remove_invalid": false,
					"auto_remove_exhausted": true
				}
			}
		},
		"expected_generation": 2,
		"idempotency_key": "c06-a22-vivify-1"
	}`
	rec3 := f.doAdmin(http.MethodPost, "/api/settings", vivifyPatch, "127.0.0.1:41004", nil)
	assertStatusAndJSONContentType(t, rec3, http.StatusOK)
	body3 := decodeJSONObject(t, rec3)
	assertNumberField(t, body3, "generation", 3)
	assertStringField(t, body3, "apply_mode", config.ApplyModeHot)
	cfg3 := assertObjectField(t, body3, "config")
	assertBoolField(t, cfg3, "vivify_enabled", true)
	assertNumberField(t, cfg3, "vivify_poll_interval_sec", 3)
	assertNumberField(t, cfg3, "vivify_gen_timeout_sec", 210)
	assertNumberField(t, cfg3, "vivify_retry_max_attempts", 4)
	assertStringField(t, cfg3, "vivify_base_url", "https://vivify.example.test")

	// channels.igly 三态：依次验证 true/false -> false/true -> null/null，确认 chatgpt/vivify 子项同时保留。
	iglyPatch1 := `{
		"patch": {
			"channels": {
				"igly": {
					"enabled": true,
					"poll_interval_sec": 4,
					"gen_timeout_sec": 240,
					"retry_max_attempts": 5,
					"default_model": "igly-flux-pro",
					"base_url": "https://igly.example.test",
					"credits_ttl_minutes": 60,
					"probe_interval_minutes": 25,
					"auto_remove_invalid": true,
					"auto_remove_exhausted": false
				}
			}
		},
		"expected_generation": 3
	}`
	rec4 := f.doAdmin(http.MethodPost, "/api/settings", iglyPatch1, "127.0.0.1:41005", nil)
	assertStatusAndJSONContentType(t, rec4, http.StatusOK)
	body4 := decodeJSONObject(t, rec4)
	assertNumberField(t, body4, "generation", 4)
	assertStringField(t, body4, "apply_mode", config.ApplyModeHot)
	channels4 := assertObjectField(t, assertObjectField(t, body4, "config"), "channels")
	igly4 := assertObjectField(t, channels4, "igly")
	assertBoolField(t, igly4, "auto_remove_invalid", true)
	assertBoolField(t, igly4, "auto_remove_exhausted", false)

	// 切换为三态 null（跟随全局）并验证 GET /api/settings 与磁盘原样保留 null 且 vivify/chatgpt 未丢失。
	iglyPatchNull := `{
		"patch": {
			"channels": {
				"igly": {
					"auto_remove_invalid": null,
					"auto_remove_exhausted": null
				}
			}
		},
		"expected_generation": 4
	}`
	rec5 := f.doAdmin(http.MethodPost, "/api/settings", iglyPatchNull, "127.0.0.1:41006", nil)
	assertStatusAndJSONContentType(t, rec5, http.StatusOK)
	body5 := decodeJSONObject(t, rec5)
	assertNumberField(t, body5, "generation", 5)
	assertStringField(t, body5, "apply_mode", config.ApplyModeHot)
	channels5 := assertObjectField(t, assertObjectField(t, body5, "config"), "channels")
	igly5 := assertObjectField(t, channels5, "igly")
	if v, exists := igly5["auto_remove_invalid"]; !exists || v != nil {
		t.Fatalf("channels.igly.auto_remove_invalid = %#v (exists=%v), want explicit null", v, exists)
	}
	if v, exists := igly5["auto_remove_exhausted"]; !exists || v != nil {
		t.Fatalf("channels.igly.auto_remove_exhausted = %#v (exists=%v), want explicit null", v, exists)
	}
	if assertObjectField(t, channels5, "vivify")["base_url"] != "https://vivify.example.test" {
		t.Fatalf("channels.vivify was lost after igly patch: %#v", channels5["vivify"])
	}
	if assertObjectField(t, channels5, "chatgpt")["codex_model"] != "gpt-6-luna-c06" {
		t.Fatalf("channels.chatgpt was lost after igly patch: %#v", channels5["chatgpt"])
	}
	// 重读 GET /api/settings 与磁盘 config.json，验证三态 null 完整落盘与透出，不被误转为 false 或删键。
	getAfterIglyNull := f.doAdmin(http.MethodGet, "/api/settings", "", "127.0.0.1:41006", nil)
	assertStatusAndJSONContentType(t, getAfterIglyNull, http.StatusOK)
	rereadIgly := assertObjectField(t, assertObjectField(t, assertObjectField(t, decodeJSONObject(t, getAfterIglyNull), "config"), "channels"), "igly")
	if v, exists := rereadIgly["auto_remove_invalid"]; !exists || v != nil {
		t.Fatalf("GET /api/settings channels.igly.auto_remove_invalid = %#v (exists=%v), want null", v, exists)
	}
	diskIgly, _ := (readRaw(t, f.cfgPath)["channels"].(map[string]any))["igly"].(map[string]any)
	if v, exists := diskIgly["auto_remove_exhausted"]; !exists || v != nil {
		t.Fatalf("disk channels.igly.auto_remove_exhausted = %#v (exists=%v), want null", v, exists)
	}

	// 4. 增量更新 11 键图片错误文案（含 token_invalid，绝不被敏感键误脱敏），验证 apply_mode=hot。
	errorMessagesPatch := `{
		"patch": {
			"image_error_friendly_enabled": true,
			"image_error_messages": {
				"fallback": "C06-fallback",
				"quota": "C06-quota",
				"no_account": "C06-no_account",
				"local_busy": "C06-local_busy",
				"unsupported_model": "C06-unsupported_model",
				"poll_timeout": "C06-poll_timeout",
				"stream_interrupted": "C06-stream_interrupted",
				"connection_failed": "C06-connection_failed",
				"connection_timeout": "C06-connection_timeout",
				"token_invalid": "C06-token_invalid-visible",
				"text_reply": "C06-text_reply"
			}
		},
		"expected_generation": 5
	}`
	rec6 := f.doAdmin(http.MethodPost, "/api/settings", errorMessagesPatch, "127.0.0.1:41007", nil)
	assertStatusAndJSONContentType(t, rec6, http.StatusOK)
	body6 := decodeJSONObject(t, rec6)
	assertNumberField(t, body6, "generation", 6)
	assertStringField(t, body6, "apply_mode", config.ApplyModeHot)
	errMsgs6 := assertObjectField(t, assertObjectField(t, body6, "config"), "image_error_messages")
	for _, key := range []string{
		"fallback", "quota", "no_account", "local_busy", "unsupported_model",
		"poll_timeout", "stream_interrupted", "connection_failed", "connection_timeout",
		"text_reply",
	} {
		assertStringField(t, errMsgs6, key, "C06-"+key)
	}
	assertStringField(t, errMsgs6, "token_invalid", "C06-token_invalid-visible")

	// 5. 逐项验证其他域在磁盘 config.json 与 SQL 中 100% 原样保留且零破坏！
	diskRaw := readRaw(t, f.cfgPath)
	if diskRaw["proxy"] != "http://puser:"+proxySecret+"@127.0.0.1:18080" {
		t.Fatalf("proxy domain corrupted on disk: %#v", diskRaw["proxy"])
	}
	if diskRaw["fallback_proxy"] != "http://fbuser:"+fallbackSecret+"@127.0.0.1:18081" {
		t.Fatalf("fallback_proxy domain corrupted on disk: %#v", diskRaw["fallback_proxy"])
	}
	diskRuntime, _ := diskRaw["proxy_runtime"].(map[string]any)
	diskClearance, _ := diskRuntime["clearance"].(map[string]any)
	if diskRuntime["proxy_url"] != "http://rtuser:"+runtimeSecret+"@127.0.0.1:18082" ||
		diskClearance["cf_cookies"] != cfCookieSecret ||
		diskClearance["cf_clearance"] != cfClearanceSec {
		t.Fatalf("proxy_runtime domain corrupted on disk: %#v", diskRuntime)
	}
	diskStorage, _ := diskRaw["image_storage"].(map[string]any)
	diskNodes, _ := diskStorage["nodes"].([]any)
	if len(diskNodes) != 1 {
		t.Fatalf("image_storage nodes lost on disk: %#v", diskStorage)
	}
	diskNode0, _ := diskNodes[0].(map[string]any)
	if diskNode0["id"] != "dav-main" || diskNode0["password"] != webdavPassword || diskStorage["default_node_id"] != "dav-main" {
		t.Fatalf("image_storage node or password corrupted on disk: %#v", diskStorage)
	}
	diskBackup, _ := diskRaw["backup"].(map[string]any)
	if diskBackup["secret_access_key"] != backupR2Secret || diskBackup["passphrase"] != backupPassphrase || diskBackup["bucket"] != "jm-backups-c06" {
		t.Fatalf("backup secrets corrupted on disk: %#v", diskBackup)
	}
	sqlRule, sqlGlobalGen, err := f.ipStore.GetGlobalPolicy(context.Background())
	if err != nil || sqlGlobalGen != 1 || len(sqlRule.Allow) != 1 || sqlRule.Allow[0] != "203.0.113.0/24" || len(sqlRule.Deny) != 1 || sqlRule.Deny[0] != "203.0.113.99" {
		t.Fatalf("SQL ip_access mutated unexpectedly: rule=%+v gen=%d err=%v", sqlRule, sqlGlobalGen, err)
	}
	sqlProxies, sqlProxyGen, err := f.ipStore.GetTrustedProxies(context.Background())
	if err != nil || sqlProxyGen != 1 || len(sqlProxies) != 1 || sqlProxies[0] != "10.0.0.1/32" {
		t.Fatalf("SQL trusted_proxies mutated unexpectedly: proxies=%+v gen=%d err=%v", sqlProxies, sqlProxyGen, err)
	}

	// 6. 校验 restart_required 类字段真实返回 apply_mode=restart_required。
	restartCases := []struct {
		name  string
		patch string
		gen   int
	}{
		{name: "log_retention_days", patch: `{"patch":{"log_retention_days":60},"expected_generation":6}`, gen: 7},
		{name: "refresh_account_interval_minute", patch: `{"patch":{"refresh_account_interval_minute":12},"expected_generation":7}`, gen: 8},
		{name: "auto_remove_invalid_accounts", patch: `{"patch":{"auto_remove_invalid_accounts":true},"expected_generation":8}`, gen: 9},
		{name: "auto_remove_rate_limited_accounts", patch: `{"patch":{"auto_remove_rate_limited_accounts":true},"expected_generation":9}`, gen: 10},
	}
	for _, tc := range restartCases {
		rec := f.doAdmin(http.MethodPost, "/api/settings", tc.patch, "127.0.0.1:41008", nil)
		assertStatusAndJSONContentType(t, rec, http.StatusOK)
		body := decodeJSONObject(t, rec)
		assertNumberField(t, body, "generation", float64(tc.gen))
		assertStringField(t, body, "apply_mode", config.ApplyModeRestartRequired)
	}

	// 7. 过期 expected_generation → 409 generation_conflict，必须精确携带 detail.generation 与 detail.current_generation 且零落盘。
	beforeConflictBytes, err := os.ReadFile(f.cfgPath)
	if err != nil {
		t.Fatalf("read config before conflict: %v", err)
	}
	conflictRec := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {"base_url": "https://should-not-commit.example"},
		"expected_generation": 3
	}`, "127.0.0.1:41009", nil)
	assertDetailError(t, conflictRec, http.StatusConflict, "generation_conflict")
	conflictDetail := assertObjectField(t, decodeJSONObject(t, conflictRec), "detail")
	assertNumberField(t, conflictDetail, "generation", 10)
	assertNumberField(t, conflictDetail, "current_generation", 10)
	afterConflictBytes, err := os.ReadFile(f.cfgPath)
	if err != nil {
		t.Fatalf("read config after conflict: %v", err)
	}
	if string(beforeConflictBytes) != string(afterConflictBytes) {
		t.Fatal("stale expected_generation must NOT modify config.json")
	}

	// 8. 幂等重放与异参幂等冲突：
	//    - 同 idempotency_key + 同 patch → 200 idempotent=true，generation 不前进；
	//    - 同 idempotency_key + 异 patch → 409 idempotency_conflict，原配置不变。
	idemPatch := `{"patch":{"base_url":"https://idem-c06.example"},"expected_generation":10,"idempotency_key":"c06-idem-key-1"}`
	idemRec1 := f.doAdmin(http.MethodPost, "/api/settings", idemPatch, "127.0.0.1:41010", nil)
	assertStatusAndJSONContentType(t, idemRec1, http.StatusOK)
	idemBody1 := decodeJSONObject(t, idemRec1)
	assertNumberField(t, idemBody1, "generation", 11)
	assertBoolField(t, idemBody1, "idempotent", false)

	idemReplayRec := f.doAdmin(http.MethodPost, "/api/settings", idemPatch, "127.0.0.1:41011", nil)
	assertStatusAndJSONContentType(t, idemReplayRec, http.StatusOK)
	idemReplayBody := decodeJSONObject(t, idemReplayRec)
	assertNumberField(t, idemReplayBody, "generation", 11)
	assertBoolField(t, idemReplayBody, "idempotent", true)

	idemConflictRec := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {"base_url": "https://idem-c06-different.example"},
		"expected_generation": 11,
		"idempotency_key": "c06-idem-key-1"
	}`, "127.0.0.1:41012", nil)
	assertDetailError(t, idemConflictRec, http.StatusConflict, "idempotency_conflict")
	if readRaw(t, f.cfgPath)["base_url"] != "https://idem-c06.example" {
		t.Fatalf("idempotency_conflict mutated base_url on disk: %#v", readRaw(t, f.cfgPath)["base_url"])
	}

	// 9. 拒绝已删除四渠道（firefly/gptimage2/elss/tokshub）与禁用 image_model_name 前缀：400 且零落盘。
	beforeBadBytes, _ := os.ReadFile(f.cfgPath)
	rejectedPatches := []struct {
		name string
		body string
	}{
		{"flat_firefly", `{"patch":{"firefly_enabled":true},"expected_generation":11}`},
		{"flat_gptimage2", `{"patch":{"gptimage2_enabled":true},"expected_generation":11}`},
		{"flat_elss", `{"patch":{"elss_enabled":true},"expected_generation":11}`},
		{"flat_tokshub", `{"patch":{"tokshub_enabled":true},"expected_generation":11}`},
		{"nested_firefly", `{"patch":{"channels":{"firefly":{"enabled":true}}},"expected_generation":11}`},
		{"nested_gptimage2", `{"patch":{"channels":{"gptimage2":{"enabled":true}}},"expected_generation":11}`},
		{"nested_elss", `{"patch":{"channels":{"elss":{"enabled":true}}},"expected_generation":11}`},
		{"nested_tokshub", `{"patch":{"channels":{"tokshub":{"enabled":true}}},"expected_generation":11}`},
		{"nested_unknown", `{"patch":{"channels":{"midjourney":{"enabled":true}}},"expected_generation":11}`},
		{"prefix_firefly", `{"patch":{"image_model_name":"firefly-v3"},"expected_generation":11}`},
		{"prefix_gptimage2", `{"patch":{"image_model_name":"gptimage2-pro"},"expected_generation":11}`},
		{"prefix_elss", `{"patch":{"image_model_name":"elss-hd"},"expected_generation":11}`},
		{"prefix_tokshub", `{"patch":{"image_model_name":"tokshub-1"},"expected_generation":11}`},
		{"prefix_vivify", `{"patch":{"image_model_name":"vivify-fake"},"expected_generation":11}`},
		{"prefix_igly_nested", `{"patch":{"channels":{"chatgpt":{"image_model_name":"IGLY-fake"}}},"expected_generation":11}`},
	}
	for _, tc := range rejectedPatches {
		rec := f.doAdmin(http.MethodPost, "/api/settings", tc.body, "127.0.0.1:41013", nil)
		assertDetailError(t, rec, http.StatusBadRequest, "validation_error")
	}
	afterBadBytes, _ := os.ReadFile(f.cfgPath)
	if string(beforeBadBytes) != string(afterBadBytes) {
		t.Fatal("rejected channel/prefix patches must NOT write config.json")
	}
	if f.cfgStore.SettingsGeneration() != 11 {
		t.Fatalf("generation advanced on rejected patches: got %d, want 11", f.cfgStore.SettingsGeneration())
	}

	// 9b. 服务端 C06 参数硬校验（W5）与遮罩/空秘密回写沿用原秘密（A22）：
	invalidC06Bounds := []struct {
		name string
		body string
	}{
		{"base_url_userinfo", `{"patch":{"base_url":"https://user:pass@example.test"},"expected_generation":11}`},
		{"settle_secs_too_small", `{"patch":{"image_settle_secs":0.1},"expected_generation":11}`},
		{"timeout_retry_zero", `{"patch":{"image_timeout_retry_secs":0},"expected_generation":11}`},
		{"igly_auto_remove_bad_type", `{"patch":{"channels":{"igly":{"auto_remove_invalid":"yes"}}},"expected_generation":11}`},
		{"vivify_base_url_userinfo", `{"patch":{"channels":{"vivify":{"base_url":"https://u:p@vivify.example"}}},"expected_generation":11}`},
		{"chatgpt_probe_zero", `{"patch":{"channels":{"chatgpt":{"probe_interval_minutes":0}}},"expected_generation":11}`},
	}
	for _, tc := range invalidC06Bounds {
		rec := f.doAdmin(http.MethodPost, "/api/settings", tc.body, "127.0.0.1:41013", nil)
		assertDetailError(t, rec, http.StatusBadRequest, "validation_error")
	}
	// 回传空秘密/哨兵掩码/代理掩码绝不覆盖磁盘真实秘密：
	maskedReplayRec := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {
			"proxy": "http://puser:[REDACTED]@127.0.0.1:18080",
			"backup": {"secret_access_key": "", "has_secret_access_key": true, "passphrase": "********", "has_passphrase": true}
		},
		"expected_generation": 11
	}`, "127.0.0.1:41013", nil)
	assertStatusAndJSONContentType(t, maskedReplayRec, http.StatusOK)
	afterMaskedDisk := readRaw(t, f.cfgPath)
	if afterMaskedDisk["proxy"] != "http://puser:"+proxySecret+"@127.0.0.1:18080" {
		t.Fatalf("masked proxy overwrote real secret on disk: %#v", afterMaskedDisk["proxy"])
	}
	afterMaskedBackup, _ := afterMaskedDisk["backup"].(map[string]any)
	if afterMaskedBackup["secret_access_key"] != backupR2Secret || afterMaskedBackup["passphrase"] != backupPassphrase {
		t.Fatalf("empty/sentinel backup secret overwrote real secret on disk: %#v", afterMaskedBackup)
	}

	// 10. 修改管理员密码 POST /api/auth/password，并核对 C03 审计记录完整且零秘密泄露。
	pwdRec := f.doAdmin(http.MethodPost, "/api/auth/password", fmt.Sprintf(
		`{"current_password":%q,"new_password":%q}`, f.adminPass, newAdminPass,
	), "127.0.0.1:41014", nil)
	assertStatusAndJSONContentType(t, pwdRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/auth/password", pwdRec.Body.String(), f.secrets...)

	settingsOps := f.listOps("settings")
	if settingsOps.Total == 0 {
		t.Fatal("expected C03 audit records for module=settings, got 0")
	}
	hasSettingsSuccess := false
	hasSettingsRejected := false
	for _, op := range settingsOps.Items {
		if op.Action == "settings_update" && op.Status == ops.OpStatusSucceeded {
			hasSettingsSuccess = true
		}
		if op.Action == "settings_update" && op.Status == ops.OpStatusRejected {
			hasSettingsRejected = true
		}
		rawOp, _ := json.Marshal(op)
		testkit.AssertNoSecrets(t, "settings audit row "+op.OperationID, string(rawOp), f.secrets...)
	}
	if !hasSettingsSuccess || !hasSettingsRejected {
		t.Fatalf("expected both succeeded and rejected settings_update audit rows, got succeeded=%v rejected=%v", hasSettingsSuccess, hasSettingsRejected)
	}

	authOps := f.listOps("auth")
	foundPwdAudit := false
	for _, op := range authOps.Items {
		rawOp, _ := json.Marshal(op)
		testkit.AssertNoSecrets(t, "auth audit row "+op.OperationID, string(rawOp), f.secrets...)
		if op.Action == "password_change" && op.Status == ops.OpStatusSucceeded {
			foundPwdAudit = true
			if !strings.Contains(string(rawOp), `"changed":true`) {
				t.Fatalf("password_change audit diff missing changed:true: %s", rawOp)
			}
		}
	}
	if !foundPwdAudit {
		t.Fatalf("expected succeeded auth.password_change C03 audit record, got items=%+v", authOps.Items)
	}
}

// TestC06A23_IPPolicyValidationConflictSpoofingDualLayerIsolationPartialWriteAndAudit 完整覆盖 A23：
//   - GET/HEAD/POST /api/security/ip-policy 全路径返回 Cache-Control: no-store，HEAD 零响应体；
//   - 严格拒绝非法 IPv4/IPv6/CIDR、带首尾空白条目、含 %zone IPv6、空对象 {}、空体与未知字段（400 且原策略不变）；
//   - expected_global_generation 或 expected_trusted_proxies_generation 任一过期时单事务原子回滚，
//     返回 409 generation_conflict 含 detail.generation 与 detail.current_generation；
//   - 伪造 X-Forwarded-For / Forwarded 场景：trusted_proxies 为空或直连对端不可信一律忽略，仅按 RemoteAddr 判定；
//     配置受控 trusted_proxies 后严格按可信链右向左解析真实客户端 IP；
//   - 全局黑名单优先于白名单；全局允许名单与单密钥允许名单双层同时生效于 /v1/*；
//     管理员后台 /api/* 与 /auth/* 绝不受业务 IP 规则误锁；
//   - 复合写部分失败如实返回错误、记录 partial 审计且状态可重读核对，绝不谎称整体回滚；
//   - 独立 POST /api/security/ip-policy 写入记录 C03 审计（module="security", action="ip_policy_update"）。
func TestC06A23_IPPolicyValidationConflictSpoofingDualLayerIsolationPartialWriteAndAudit(t *testing.T) {
	f := newC06TestFixture(t, map[string]any{
		"base_url": "https://a23-init.example",
	}, nil)

	// 1. 未认证 GET/HEAD/POST /api/security/ip-policy 均必须返回 Cache-Control: no-store，HEAD 零响应体。
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		req := httptest.NewRequest(method, "http://127.0.0.1/api/security/ip-policy", nil)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s /api/security/ip-policy = %d, want 401", method, rec.Code)
		}
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
		if method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("unauth HEAD /api/security/ip-policy bodyLen = %d, want 0", rec.Body.Len())
		}
	}

	// 缺 CSRF 的管理员 POST 也必须返回 403 且带 Cache-Control: no-store。
	noCSRFReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/security/ip-policy", strings.NewReader(`{"ip_allow":["203.0.113.10"]}`))
	noCSRFReq.Header.Set("Content-Type", "application/json")
	noCSRFReq.Header.Set("Origin", "http://127.0.0.1")
	noCSRFReq.AddCookie(f.cookie)
	noCSRFRec := httptest.NewRecorder()
	f.handler.ServeHTTP(noCSRFRec, noCSRFReq)
	assertDetailError(t, noCSRFRec, http.StatusForbidden, "csrf_missing")
	assertHeaderEquals(t, noCSRFRec, "Cache-Control", "no-store")

	// 已认证 GET / HEAD 校验 200 + Cache-Control: no-store + OpenAPI Schema + HEAD 空体。
	getInitRec := f.doAdmin(http.MethodGet, "/api/security/ip-policy", "", "127.0.0.1:42001", nil)
	assertStatusAndJSONContentType(t, getInitRec, http.StatusOK)
	assertHeaderEquals(t, getInitRec, "Cache-Control", "no-store")
	initBody := decodeJSONObject(t, getInitRec)
	validateAgainstOpenAPISchema(t, f.adminDoc, "SecurityIPPolicyResponse", initBody, "GET /api/security/ip-policy")
	assertNumberField(t, initBody, "global_generation", 0)
	assertNumberField(t, initBody, "trusted_proxies_generation", 0)

	headInitRec := f.doAdmin(http.MethodHead, "/api/security/ip-policy", "", "127.0.0.1:42002", nil)
	if headInitRec.Code != http.StatusOK || headInitRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/security/ip-policy = %d bodyLen=%d, want 200 empty", headInitRec.Code, headInitRec.Body.Len())
	}
	assertHeaderEquals(t, headInitRec, "Cache-Control", "no-store")

	// 2. 初始化一组有效全局策略（含 IPv4 CIDR + IPv6 CIDR）与可信代理，验证 POST 返回 OpenAPI Schema 与 no-store。
	saveInitRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", `{
		"ip_access": {
			"allow": ["203.0.113.0/24", "2001:db8:abcd::/48"],
			"deny": ["203.0.113.50"]
		},
		"trusted_proxies": ["10.0.0.1/32", "10.0.0.2/32"],
		"expected_global_generation": 0,
		"expected_trusted_proxies_generation": 0
	}`, "127.0.0.1:42003", nil)
	assertStatusAndJSONContentType(t, saveInitRec, http.StatusOK)
	assertHeaderEquals(t, saveInitRec, "Cache-Control", "no-store")
	saveInitBody := decodeJSONObject(t, saveInitRec)
	validateAgainstOpenAPISchema(t, f.adminDoc, "SecurityIPPolicyUpdateResponse", saveInitBody, "POST /api/security/ip-policy")
	assertBoolField(t, saveInitBody, "ok", true)
	assertNumberField(t, saveInitBody, "global_generation", 1)
	assertNumberField(t, saveInitBody, "trusted_proxies_generation", 1)

	// 3. 严格拒绝非法输入（均返回 400 + Cache-Control: no-store，且原策略与版本号零变化）。
	invalidCases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{"invalid_ipv4", `{"ip_allow":["999.1.1.1"]}`, "validation_error"},
		{"invalid_ipv6", `{"ip_allow":["2001:db8:::1"]}`, "validation_error"},
		{"invalid_ipv4_cidr", `{"ip_deny":["192.168.1.0/33"]}`, "validation_error"},
		{"invalid_ipv6_cidr", `{"trusted_proxies":["2001:db8::/129"]}`, "validation_error"},
		{"non_ip_string", `{"ip_allow":["not-an-ip"]}`, "validation_error"},
		{"leading_space", `{"ip_allow":[" 203.0.113.10"]}`, "validation_error"},
		{"trailing_space", `{"ip_deny":["203.0.113.10 "]}`, "validation_error"},
		{"both_spaces_proxy", `{"trusted_proxies":[" 10.0.0.1/32 "]}`, "validation_error"},
		{"ipv6_zone_allow", `{"ip_allow":["fe80::1%eth0"]}`, "validation_error"},
		{"ipv6_zone_cidr", `{"ip_deny":["fe80::1%eth0/64"]}`, "validation_error"},
		{"ipv6_zone_proxy", `{"trusted_proxies":["fe80::1%eth0"]}`, "validation_error"},
		{"empty_object", `{}`, "validation_error"},
		{"empty_ip_access_object", `{"ip_access":{}}`, "validation_error"},
		{"empty_body", ``, "invalid_request"},
		{"unknown_top_level_field", `{"ip_allow":["203.0.113.10"],"unknown_field":true}`, "validation_error"},
		{"unknown_nested_field", `{"ip_access":{"allow":["203.0.113.10"],"extra":[]}}`, "validation_error"},
		{"non_string_element", `{"ip_allow":[123]}`, "validation_error"},
		{"only_control_meta_no_policy", `{"expected_global_generation":1}`, "validation_error"},
		{"negative_expected_gen", `{"ip_allow":["203.0.113.10"],"expected_global_generation":-1}`, "invalid_request"},
		{"null_expected_global_gen", `{"ip_allow":["203.0.113.10"],"expected_global_generation":null}`, "invalid_request"},
		{"null_expected_proxy_gen", `{"trusted_proxies":["10.0.0.1/32"],"expected_trusted_proxies_generation":null}`, "invalid_request"},
		{"mixed_ip_access_and_ip_allow", `{"ip_access":{"allow":["INVALID_IP_XXX"]},"ip_allow":["203.0.113.10"]}`, "validation_error"},
		{"mixed_ip_access_and_ip_deny", `{"ip_access":{"deny":["203.0.113.50"]},"ip_deny":["203.0.113.51"]}`, "validation_error"},
	}
	for _, tc := range invalidCases {
		rec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", tc.body, "127.0.0.1:42004", nil)
		assertDetailError(t, rec, http.StatusBadRequest, tc.wantCode)
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}
	// 超大请求体（> 1 MiB）拒绝且原策略不变。
	oversizedBody := `{"ip_allow":["` + strings.Repeat("a", (1<<20)+16) + `"]}`
	oversizedRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", oversizedBody, "127.0.0.1:42004", nil)
	assertDetailError(t, oversizedRec, http.StatusBadRequest, "invalid_request")
	assertHeaderEquals(t, oversizedRec, "Cache-Control", "no-store")
	// 确认所有非法请求后策略与版本号原封不动。
	checkUnchanged := func(wantGlobalGen, wantProxyGen uint64, wantAllow0 string, wantProxyLen int) {
		t.Helper()
		rule, gGen, err := f.ipStore.GetGlobalPolicy(context.Background())
		if err != nil || gGen != wantGlobalGen || len(rule.Allow) == 0 || rule.Allow[0] != wantAllow0 {
			t.Fatalf("global policy drifted: rule=%+v gen=%d (want gen=%d allow[0]=%q) err=%v", rule, gGen, wantGlobalGen, wantAllow0, err)
		}
		proxies, pGen, err := f.ipStore.GetTrustedProxies(context.Background())
		if err != nil || pGen != wantProxyGen || len(proxies) != wantProxyLen {
			t.Fatalf("trusted proxies drifted: proxies=%+v gen=%d (want gen=%d len=%d) err=%v", proxies, pGen, wantProxyGen, wantProxyLen, err)
		}
	}
	checkUnchanged(1, 1, "203.0.113.0/24", 2)

	// 4. 并发版本号冲突单事务原子回滚（分别测试 expected_global_generation 过期与 expected_trusted_proxies_generation 过期）。
	// 先把 global_generation 推进到 2，trusted_proxies_generation 保持在 1，便于精确核对返回的版本号！
	bumpGlobalRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", `{
		"ip_access": {
			"allow": ["203.0.113.0/24", "2001:db8:abcd::/48"],
			"deny": ["203.0.113.50"]
		},
		"expected_global_generation": 1
	}`, "127.0.0.1:42005", nil)
	assertStatusAndJSONContentType(t, bumpGlobalRec, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, bumpGlobalRec), "global_generation", 2)
	assertNumberField(t, decodeJSONObject(t, bumpGlobalRec), "trusted_proxies_generation", 1)

	// 4a. expected_global_generation 过期（传 1，实际 2），同时尝试修改 trusted_proxies → 必须整体回滚！
	staleGlobalRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", `{
		"ip_access": {"allow": ["198.51.100.0/24"], "deny": []},
		"trusted_proxies": ["10.9.9.9/32"],
		"expected_global_generation": 1,
		"expected_trusted_proxies_generation": 1
	}`, "127.0.0.1:42006", nil)
	assertDetailError(t, staleGlobalRec, http.StatusConflict, "generation_conflict")
	assertHeaderEquals(t, staleGlobalRec, "Cache-Control", "no-store")
	staleGlobalDetail := assertObjectField(t, decodeJSONObject(t, staleGlobalRec), "detail")
	assertNumberField(t, staleGlobalDetail, "generation", 2)
	assertNumberField(t, staleGlobalDetail, "current_generation", 2)
	assertStringField(t, staleGlobalDetail, "domain", "ip_access_global")
	checkUnchanged(2, 1, "203.0.113.0/24", 2)

	// 4b. expected_trusted_proxies_generation 过期（传 0，实际 1），同时尝试修改 ip_access → 必须整体回滚！
	staleProxyRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", `{
		"ip_access": {"allow": ["198.51.100.0/24"], "deny": []},
		"trusted_proxies": ["10.9.9.9/32"],
		"expected_global_generation": 2,
		"expected_trusted_proxies_generation": 0
	}`, "127.0.0.1:42007", nil)
	assertDetailError(t, staleProxyRec, http.StatusConflict, "generation_conflict")
	assertHeaderEquals(t, staleProxyRec, "Cache-Control", "no-store")
	staleProxyDetail := assertObjectField(t, decodeJSONObject(t, staleProxyRec), "detail")
	assertNumberField(t, staleProxyDetail, "generation", 1)
	assertNumberField(t, staleProxyDetail, "current_generation", 1)
	assertStringField(t, staleProxyDetail, "domain", "trusted_proxies")
	checkUnchanged(2, 1, "203.0.113.0/24", 2)

	// 5. 创建两把应用 API Key（一把无单密钥 IP 限制、一把带单密钥允许名单）并验证伪造转发头、双层规则与角色隔离。
	createdPlainKey, err := f.keyRepo.Create(context.Background(), auth.APIKeyCreate{
		Name: "c06-global-only-key",
	}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("create plain key: %v", err)
	}
	createdScopedKey, err := f.keyRepo.Create(context.Background(), auth.APIKeyCreate{
		Name:    "c06-scoped-key",
		IPAllow: []string{"203.0.113.10", "198.51.100.10"},
	}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("create scoped key: %v", err)
	}

	callV1 := func(rawKey, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/v1/models", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("Authorization", "Bearer "+rawKey)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	// 5a. 场景一：受控 trusted_proxies=["10.0.0.1/32", "10.0.0.2/32"] 下测试可信链与伪造头。
	//   - 直连对端不在可信列表中（198.51.100.5）伪造 X-Forwarded-For / X-Real-IP / Forwarded → 一律忽略，按 RemoteAddr 拒绝（403）！
	if rec := callV1(createdPlainKey.RawKey, "198.51.100.5:50001", map[string]string{
		"X-Forwarded-For": "203.0.113.10",
		"X-Real-IP":       "203.0.113.10",
		"Forwarded":       "for=203.0.113.10",
	}); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "ip_not_allowed") {
		t.Fatalf("untrusted peer with spoofed XFF/X-Real-IP/Forwarded = %d %s, want 403 ip_not_allowed", rec.Code, rec.Body.String())
	}
	//   - 可信对端 10.0.0.1 + 多跳可信链 X-Forwarded-For: 198.51.100.9, 203.0.113.10, 10.0.0.2
	//     从右向左跳过可信代理 10.0.0.2，取首个非可信跳 203.0.113.10 → 放行（200）！
	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50002", map[string]string{
		"X-Forwarded-For": "198.51.100.9, 203.0.113.10, 10.0.0.2",
	}); rec.Code != http.StatusOK {
		t.Fatalf("trusted chain resolving to 203.0.113.10 = %d %s, want 200", rec.Code, rec.Body.String())
	}
	//   - 可信对端 10.0.0.1 但客户端左侧伪造 X-Forwarded-For: 203.0.113.10, 198.51.100.9
	//     从右向左取首个非可信跳 198.51.100.9 → 拒绝（403）！
	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50003", map[string]string{
		"X-Forwarded-For": "203.0.113.10, 198.51.100.9",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed leftmost XFF hop via trusted proxy = %d %s, want 403", rec.Code, rec.Body.String())
	}
	//   - 可信对端仅发送 RFC 7239 Forwarded（不含 XFF/X-Real-IP）→ 不采信 Forwarded，回退对端 10.0.0.1 → 403！
	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50004", map[string]string{
		"Forwarded": "for=203.0.113.10",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("Forwarded header without XFF via trusted proxy = %d %s, want 403", rec.Code, rec.Body.String())
	}
	//   - 可信对端仅发送单个合法 X-Real-IP → 正确回退解析（200）；含逗号多值 X-Real-IP → fail-closed 拒绝（403）！
	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50004", map[string]string{
		"X-Real-IP": "203.0.113.10",
	}); rec.Code != http.StatusOK {
		t.Fatalf("single valid X-Real-IP via trusted proxy = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50004", map[string]string{
		"X-Real-IP": "203.0.113.10, 198.51.100.9",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("comma-separated X-Real-IP via trusted proxy = %d %s, want 403", rec.Code, rec.Body.String())
	}
	//   - 可信对端发送含空跳/逗号脏头的 X-Forwarded-For → fail-closed 拒绝（403）！
	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50004", map[string]string{
		"X-Forwarded-For": "203.0.113.10, , 10.0.0.2",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("malformed empty hop in XFF via trusted proxy = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 5b. 全局黑名单优先于白名单：203.0.113.50 命中 allow 203.0.113.0/24 且命中 deny 203.0.113.50 → 必须 403！
	if rec := callV1(createdPlainKey.RawKey, "203.0.113.50:50005", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("global deny over allow = %d %s, want 403", rec.Code, rec.Body.String())
	}
	//     IPv6 允许名单 2001:db8:abcd::/48 放行。
	if rec := callV1(createdPlainKey.RawKey, "[2001:db8:abcd::1]:50006", nil); rec.Code != http.StatusOK {
		t.Fatalf("global IPv6 allow = %d %s, want 200", rec.Code, rec.Body.String())
	}

	// 5c. 全局允许名单 + 单密钥允许名单双层同时生效：
	//     - 203.0.113.10 同时命中全局与单密钥 allow → 200；
	//     - 203.0.113.20 命中全局 allow 但不在单密钥 allow → 403；
	//     - 198.51.100.10 命中单密钥 allow 但不在全局 allow → 403（单密钥无法突破全局限制）。
	if rec := callV1(createdScopedKey.RawKey, "203.0.113.10:50007", nil); rec.Code != http.StatusOK {
		t.Fatalf("dual-layer both allowed = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := callV1(createdScopedKey.RawKey, "203.0.113.20:50008", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("blocked by key allow layer = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := callV1(createdScopedKey.RawKey, "198.51.100.10:50009", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("blocked by global allow layer despite key allow = %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 5d. 角色隔离：管理端 /api/* 与 /auth/* 来自业务黑名单 IP（203.0.113.50）与非白名单 IP（198.51.100.99）绝不被误锁！
	for _, remote := range []string{"203.0.113.50:50010", "198.51.100.99:50011"} {
		if rec := f.doAdmin(http.MethodGet, "/api/settings", "", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("admin GET /api/settings from business-blocked IP %s = %d, want 200", remote, rec.Code)
		}
		if rec := f.doAdmin(http.MethodGet, "/api/security/ip-policy", "", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("admin GET /api/security/ip-policy from business-blocked IP %s = %d, want 200", remote, rec.Code)
		}
		if rec := f.doAdmin(http.MethodGet, "/auth/status", "", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("admin GET /auth/status from business-blocked IP %s = %d, want 200", remote, rec.Code)
		}
	}

	// 5e. 场景二：清空 trusted_proxies 后，即使直连来自原先可信的 10.0.0.1，伪造 X-Forwarded-For / Forwarded 也必须一律忽略！
	clearProxyRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", `{
		"trusted_proxies": [],
		"expected_trusted_proxies_generation": 1
	}`, "127.0.0.1:42008", nil)
	assertStatusAndJSONContentType(t, clearProxyRec, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, clearProxyRec), "trusted_proxies_generation", 2)

	if rec := callV1(createdPlainKey.RawKey, "10.0.0.1:50012", map[string]string{
		"X-Forwarded-For": "203.0.113.10",
		"Forwarded":       "for=203.0.113.10",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("empty trusted_proxies must ignore spoofed headers from 10.0.0.1: got %d %s, want 403", rec.Code, rec.Body.String())
	}

	// 6. 复合写入（经 POST /api/settings 同时提交配置与 IP 策略）：
	//    6a. 非法 IP 语法前置拦截（400），config.json 与 SQL 均不变。
	badCompoundRec := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {
			"base_url": "https://should-not-write-on-bad-ip.example",
			"ip_allow": [" 203.0.113.10 "]
		},
		"expected_generation": 0
	}`, "127.0.0.1:42009", nil)
	assertDetailError(t, badCompoundRec, http.StatusBadRequest, "validation_error")
	if readRaw(t, f.cfgPath)["base_url"] != "https://a23-init.example" {
		t.Fatalf("base_url mutated despite invalid IP pre-check: %#v", readRaw(t, f.cfgPath)["base_url"])
	}

	//    6b. 真实部分失败：config.json 提交成功，但 SQL IP 策略写失败 → 如实返回错误、记 partial 审计，
	//        不谎称整体回滚，后续重读可准确核对两侧真实状态。
	f.srv.runtimeMu.Lock()
	origIPStore := f.srv.IPPolicyStore
	f.srv.IPPolicyStore = &c06FailingIPPolicyStore{
		IPPolicyAdminStore: origIPStore,
		saveErr:            errors.New("simulated sql write failure during compound settings update"),
	}
	f.srv.runtimeMu.Unlock()

	partialRec := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {
			"base_url": "https://partial-committed.example",
			"ip_allow": ["198.51.100.0/24"]
		},
		"expected_generation": 0
	}`, "127.0.0.1:42010", nil)
	assertDetailError(t, partialRec, http.StatusServiceUnavailable, "access_policy_unavailable")

	// 恢复真实 IPPolicyStore 后分别重读两侧状态：base_url 已真实提交，IP 策略保持原值（无谎报回滚）。
	f.srv.runtimeMu.Lock()
	f.srv.IPPolicyStore = origIPStore
	f.srv.runtimeMu.Unlock()

	rereadSettings := f.doAdmin(http.MethodGet, "/api/settings", "", "127.0.0.1:42011", nil)
	assertStatusAndJSONContentType(t, rereadSettings, http.StatusOK)
	rereadCfg := assertObjectField(t, decodeJSONObject(t, rereadSettings), "config")
	assertStringField(t, rereadCfg, "base_url", "https://partial-committed.example")

	rereadIP := f.doAdmin(http.MethodGet, "/api/security/ip-policy", "", "127.0.0.1:42012", nil)
	assertStatusAndJSONContentType(t, rereadIP, http.StatusOK)
	assertHeaderEquals(t, rereadIP, "Cache-Control", "no-store")
	rereadIPAllow := assertArrayField(t, decodeJSONObject(t, rereadIP), "ip_allow")
	if len(rereadIPAllow) < 1 || rereadIPAllow[0] != "203.0.113.0/24" {
		t.Fatalf("expected original IP allow preserved on partial failure, got %#v", rereadIPAllow)
	}

	// 6c. 模拟仓储未装配时 GET/HEAD /api/security/ip-policy 返回 503 仍必须携带 Cache-Control: no-store，HEAD 空体。
	f.srv.runtimeMu.Lock()
	f.srv.IPPolicyStore = nil
	f.srv.runtimeMu.Unlock()
	unavailGet := f.doAdmin(http.MethodGet, "/api/security/ip-policy", "", "127.0.0.1:42013", nil)
	assertDetailError(t, unavailGet, http.StatusServiceUnavailable, "write_not_enabled")
	assertHeaderEquals(t, unavailGet, "Cache-Control", "no-store")
	unavailHead := f.doAdmin(http.MethodHead, "/api/security/ip-policy", "", "127.0.0.1:42014", nil)
	if unavailHead.Code != http.StatusServiceUnavailable || unavailHead.Body.Len() != 0 {
		t.Fatalf("503 HEAD /api/security/ip-policy = %d bodyLen=%d, want 503 empty", unavailHead.Code, unavailHead.Body.Len())
	}
	assertHeaderEquals(t, unavailHead, "Cache-Control", "no-store")
	f.srv.runtimeMu.Lock()
	f.srv.IPPolicyStore = origIPStore
	f.srv.runtimeMu.Unlock()

	// 核对复合写部分失败的 C03 审计如实记录为 partial（reason_code=partial_ip_policy_failed）。
	settingsOps := f.listOps("settings")
	foundPartialAudit := false
	for _, op := range settingsOps.Items {
		if op.Action == "settings_update" && op.Status == ops.OpStatusPartial && op.ReasonCode == "partial_ip_policy_failed" {
			foundPartialAudit = true
			break
		}
	}
	if !foundPartialAudit {
		t.Fatalf("expected partial_ip_policy_failed audit row in module=settings, got %+v", settingsOps.Items)
	}

	// 7. 核对独立 POST /api/security/ip-policy 写入的 C03 审计记录（module="security", action="ip_policy_update"）。
	secOps := f.listOps("security")
	succeededCount := 0
	rejectedCount := 0
	for _, op := range secOps.Items {
		if op.Module != "security" || op.Action != "ip_policy_update" {
			continue
		}
		switch op.Status {
		case ops.OpStatusSucceeded:
			succeededCount++
		case ops.OpStatusRejected:
			rejectedCount++
		}
	}
	if succeededCount < 3 {
		t.Fatalf("expected >=3 succeeded security.ip_policy_update audit records, got %d", succeededCount)
	}
	if rejectedCount < 3 {
		t.Fatalf("expected >=3 rejected security.ip_policy_update audit records (validation + conflicts), got %d", rejectedCount)
	}

	// 8. 复合写边界（W4）：仅含已删四渠道键 + IP 策略键时，前置拦截已删渠道（400）且不写 SQL；
	//    IP-only 经 /api/settings 提交过期 expected_generation 时返回 409 generation_conflict。
	deletedAndIPRec := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {"firefly_enabled": true, "ip_allow": ["198.51.100.10"]},
		"expected_generation": 99999
	}`, "127.0.0.1:42015", nil)
	assertDetailError(t, deletedAndIPRec, http.StatusBadRequest, "validation_error")

	staleIPOnlyViaSettings := f.doAdmin(http.MethodPost, "/api/settings", `{
		"patch": {"ip_allow": ["198.51.100.10"]},
		"expected_generation": 99999
	}`, "127.0.0.1:42016", nil)
	assertDetailError(t, staleIPOnlyViaSettings, http.StatusConflict, "generation_conflict")

	// 9. 重复 IP/CIDR 去重与规范化回显（CIDR 掩码归零 + IPv4-mapped IPv6 规范化）。
	normRec := f.doAdmin(http.MethodPost, "/api/security/ip-policy", `{
		"ip_access": {
			"allow": ["203.0.113.5/24", "203.0.113.0/24", "::ffff:198.51.100.5"],
			"deny": []
		},
		"expected_global_generation": 2
	}`, "127.0.0.1:42017", nil)
	assertStatusAndJSONContentType(t, normRec, http.StatusOK)
	normAllow := assertArrayField(t, decodeJSONObject(t, normRec), "ip_allow")
	if len(normAllow) != 2 || normAllow[0] != "203.0.113.0/24" || normAllow[1] != "198.51.100.5" {
		t.Fatalf("expected deduplicated & canonicalized ip_allow, got %#v", normAllow)
	}
}
