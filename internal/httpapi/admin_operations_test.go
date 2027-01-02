package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func newAdminOpsTestConfig(t *testing.T, adminPass string) *config.Store {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(context.Background(), cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_c02_ops_test",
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
	return cfgStore
}

func adminOpsJSONRequest(t *testing.T, handler http.Handler, adminPass, method, path, body string, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, bodyReader)
	req.Host = "127.0.0.1"
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	attachAdminSession(t, handler, req, adminPass)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func waitHTTPOperationTerminal(t *testing.T, handler http.Handler, adminPass, opID string, timeout time.Duration) ops.OperationHeader {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rec := adminOpsJSONRequest(t, handler, adminPass, http.MethodGet, "/api/admin-operations/"+opID, "", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/admin-operations/%s = %d %s", opID, rec.Code, rec.Body.String())
		}
		var payload struct {
			Operation ops.OperationHeader `json:"operation"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if !payload.Operation.Counts.Conserved() {
			t.Fatalf("operation %s counts not conserved: %+v", opID, payload.Operation.Counts)
		}
		if ops.IsTerminalOpStatus(payload.Operation.Status) {
			return payload.Operation
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("operation %s did not reach terminal status within %v", opID, timeout)
	return ops.OperationHeader{}
}

func TestAdminOperationsHTTP_AuthCSRFMaintenanceAndUnavailable(t *testing.T) {
	adminPass := "c02-admin-auth-secret-123"
	cfgStore := newAdminOpsTestConfig(t, adminPass)
	sqlStore := openP3TestSQLStore(t)

	// 1. 未装配 OpsStore / AccountJobs 时校验认证、CSRF 与 503 fail-closed。
	srvNoOps := NewServer(Options{
		Config:  cfgStore,
		Storage: sqlStore,
	})
	hNoOps := srvNoOps.Handler()

	// 匿名与 API Key Bearer 均必须被 401 拒绝。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/account-jobs/preview"},
		{http.MethodPost, "/api/account-jobs"},
		{http.MethodGet, "/api/admin-operations"},
		{http.MethodHead, "/api/admin-operations"},
		{http.MethodGet, "/api/admin-operations/op_123"},
		{http.MethodHead, "/api/admin-operations/op_123"},
		{http.MethodGet, "/api/admin-operations/op_123/items"},
		{http.MethodHead, "/api/admin-operations/op_123/items"},
		{http.MethodPost, "/api/admin-operations/op_123/cancel"},
	} {
		anonReq := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, strings.NewReader(`{}`))
		anonReq.Header.Set("Authorization", "Bearer sk-app-key-must-be-rejected")
		anonRec := httptest.NewRecorder()
		hNoOps.ServeHTTP(anonRec, anonReq)
		if anonRec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous/bearer %s %s = %d, want 401", tc.method, tc.path, anonRec.Code)
		}
		if tc.method == http.MethodHead && anonRec.Body.Len() != 0 {
			t.Fatalf("HEAD %s returned non-empty body: %q", tc.path, anonRec.Body.String())
		}
	}

	// 已登录但缺 CSRF 或跨源 Origin 的 POST 必须返回 403。
	cookie, csrf := loginAdminTestSession(t, hNoOps, adminPass)
	for _, path := range []string{
		"/api/account-jobs/preview",
		"/api/account-jobs",
		"/api/admin-operations/op_123/cancel",
	} {
		noCSRFReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(`{}`))
		noCSRFReq.Host = "127.0.0.1"
		noCSRFReq.Header.Set("Origin", "http://127.0.0.1")
		noCSRFReq.AddCookie(cookie)
		noCSRFRec := httptest.NewRecorder()
		hNoOps.ServeHTTP(noCSRFRec, noCSRFReq)
		if noCSRFRec.Code != http.StatusForbidden {
			t.Fatalf("POST %s without CSRF = %d, want 403", path, noCSRFRec.Code)
		}

		crossOriginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(`{}`))
		crossOriginReq.Host = "127.0.0.1"
		crossOriginReq.Header.Set("Origin", "https://evil.example")
		crossOriginReq.Header.Set("X-CSRF-Token", csrf)
		crossOriginReq.AddCookie(cookie)
		crossOriginRec := httptest.NewRecorder()
		hNoOps.ServeHTTP(crossOriginRec, crossOriginReq)
		if crossOriginRec.Code != http.StatusForbidden {
			t.Fatalf("POST %s with cross-origin = %d, want 403", path, crossOriginRec.Code)
		}
	}

	// 已认证但未装配时返回 503 account_jobs_unavailable / admin_operations_unavailable。
	unavailPreview := adminOpsJSONRequest(t, hNoOps, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"single","account_id":"acc-1"}}`, "", nil)
	if unavailPreview.Code != http.StatusServiceUnavailable || !strings.Contains(unavailPreview.Body.String(), `"account_jobs_unavailable"`) {
		t.Fatalf("preview without engine = %d %s, want 503 account_jobs_unavailable", unavailPreview.Code, unavailPreview.Body.String())
	}
	unavailList := adminOpsJSONRequest(t, hNoOps, adminPass, http.MethodGet, "/api/admin-operations", "", "", nil)
	if unavailList.Code != http.StatusServiceUnavailable || !strings.Contains(unavailList.Body.String(), `"admin_operations_unavailable"`) {
		t.Fatalf("list without store = %d %s, want 503 admin_operations_unavailable", unavailList.Code, unavailList.Body.String())
	}

	// 2. 维护模式下 POST/GET 均应返回 503 maintenance_mode。
	opsStore := ops.NewStore(sqlStore)
	engine := ops.NewAccountJobEngine(ops.AccountJobEngineConfig{
		Store: opsStore,
		ResolveScope: func(context.Context, ops.AccountScope) (ops.ResolvedScope, error) {
			return ops.ResolvedScope{AccountsGeneration: 1}, nil
		},
	})
	t.Cleanup(func() { _ = engine.Close() })

	srv := NewServer(Options{
		Config:      cfgStore,
		Storage:     sqlStore,
		OpsStore:    opsStore,
		AccountJobs: engine,
	})
	sqlStore.SetMaintenance(true, "restore_in_progress")
	defer sqlStore.SetMaintenance(false, "")

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/account-jobs/preview", `{"action":"probe","scope":{"kind":"single","account_id":"acc-1"}}`},
		{http.MethodPost, "/api/account-jobs", `{"action":"probe","scope":{"kind":"single","account_id":"acc-1"},"preview_digest":"abc"}`},
		{http.MethodPost, "/api/admin-operations/op_1/cancel", `{}`},
		{http.MethodGet, "/api/admin-operations", ""},
	} {
		rec := adminOpsJSONRequest(t, srv.Handler(), adminPass, tc.method, tc.path, tc.body, "", nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"maintenance_mode"`) {
			t.Fatalf("maintenance %s %s = %d %s, want 503 maintenance_mode", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminOperationsHTTP_PreviewSubmitReplayConflictsCancelTrustedIPAndHEAD(t *testing.T) {
	ctx := context.Background()
	adminPass := "c02-admin-ops-full-secret"
	cfgStore := newAdminOpsTestConfig(t, adminPass)
	sqlStore := openP3TestSQLStore(t)

	proxyReg := proxy.NewGroupRegistry()
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	accDomain := accounts.NewSQLAccountsDomain(sqlStore, proxyReg, pool)
	accDomain.SetChannelRegistry(channels.Default())
	accDomain.SetConfigStore(cfgStore)
	accRepo := accounts.NewSQLAccountsRepository(accDomain)
	grpRepo := accounts.FromSQLAccountDomain(accDomain)

	// 创建 group-a / group-b 分组与混合状态测试账号（包含冷却限流、禁用、未分组与不同渠道）。
	for _, gid := range []string{"group-a", "group-b"} {
		if _, err := grpRepo.Upsert(ctx, accounts.AccountGroupUpsert{ID: gid, Name: gid, Enabled: true}, accounts.WriteMeta{}, accounts.Actor{ID: "admin"}); err != nil {
			t.Fatalf("upsert group %s: %v", gid, err)
		}
	}
	createRes, err := accRepo.Create(ctx, accounts.AccountCreateInput{
		Accounts: []map[string]any{
			{"account_id": "acc-cg-a1", "access_token": "tok_cg_a1_secret", "refresh_token": "rt_cg_a1", "email": "a1@example.test", "source_type": "web", "status": "正常", "group_id": "group-a", "quota": 10},
			{"account_id": "acc-cg-a2", "access_token": "tok_cg_a2_secret", "refresh_token": "rt_cg_a2", "email": "a2@example.test", "source_type": "web", "status": "正常", "group_id": "group-a", "quota": 10},
			{"account_id": "acc-cg-dis", "access_token": "tok_cg_dis_secret", "refresh_token": "rt_cg_dis", "email": "dis@example.test", "source_type": "web", "status": "禁用", "group_id": "group-a", "quota": 10},
			{"account_id": "acc-viv-ungroup", "session_token": "sess_viv_secret_1", "email": "viv@example.test", "source_type": "vivify", "status": "正常", "group_id": "", "remaining_credits": 50},
		},
		Refresh:     false,
		ReturnItems: true,
	}, accounts.WriteMeta{}, accounts.Actor{ID: "admin"})
	if err != nil || createRes.Added != 4 {
		t.Fatalf("seed accounts failed: added=%d err=%v", createRes.Added, err)
	}
	// 让 acc-cg-a2 进入运行态生图冷却，使 effective_status == limited，验证 filter 与 GET /api/accounts 同口径！
	if _, ok := pool.RecordImageCooldown("acc-cg-a2", 10*time.Minute, "test_cooldown"); !ok {
		t.Fatal("RecordImageCooldown failed for acc-cg-a2")
	}

	opsStore := ops.NewStore(sqlStore)

	var (
		probeMu      sync.Mutex
		probedIDs    []string
		gateEnabled  atomic.Bool
		gateEntered  = make(chan string, 10)
		gateRelease  = make(chan struct{})
	)
	var srv *Server
	engine := ops.NewAccountJobEngine(ops.AccountJobEngineConfig{
		Store:       opsStore,
		MaxWorkers:  2,
		MaxQueueOps: 2,
		ResolveScope: func(c context.Context, scope ops.AccountScope) (ops.ResolvedScope, error) {
			return srv.ResolveAccountScope(c, scope)
		},
		ValidateGroup: func(c context.Context, groupID string) error {
			if groupID == "" || groupID == "__ungrouped__" {
				return nil
			}
			ok, err := srv.accountGroupExists(c, groupID)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("group %q not found", groupID)
			}
			return nil
		},
		ProbeAccount: func(c context.Context, accountID string) (accounts.SingleProbeOutcome, error) {
			probeMu.Lock()
			probedIDs = append(probedIDs, accountID)
			probeMu.Unlock()
			if gateEnabled.Load() {
				select {
				case gateEntered <- accountID:
				default:
				}
				select {
				case <-gateRelease:
				case <-c.Done():
					return accounts.SingleProbeOutcome{}, c.Err()
				}
			}
			q := 8
			return accounts.SingleProbeOutcome{Identity: accountID, Status: "succeeded", Result: "ok", Quota: &q}, nil
		},
		SetAccountEnabled: func(c context.Context, accountID string, enabled bool) (ops.AccountActionOutcome, error) {
			act := "disable"
			if enabled {
				act = "enable"
			}
			res, err := accRepo.BatchUpdate(c, accounts.AccountBatchUpdateInput{
				AccountIDs: []string{accountID}, HasAccountIDs: true, Action: act,
			}, accounts.WriteMeta{}, accounts.Actor{ID: "admin-job"})
			if err != nil {
				return ops.AccountActionOutcome{Status: ops.ItemStatusFailed, ReasonCode: "err", Message: err.Error()}, nil
			}
			if res.Updated == 0 {
				return ops.AccountActionOutcome{Status: ops.ItemStatusSkipped, ReasonCode: "already"}, nil
			}
			return ops.AccountActionOutcome{Status: ops.ItemStatusSucceeded}, nil
		},
		DeleteAccount: func(c context.Context, accountID string) (ops.AccountActionOutcome, error) {
			res, err := accRepo.Delete(c, accounts.AccountDeleteInput{AccountIDs: []string{accountID}, HasAccountIDs: true}, accounts.WriteMeta{}, accounts.Actor{ID: "admin-job"})
			if err != nil {
				return ops.AccountActionOutcome{Status: ops.ItemStatusFailed, ReasonCode: "err", Message: err.Error()}, nil
			}
			if res.Removed == 0 {
				return ops.AccountActionOutcome{Status: ops.ItemStatusSkipped, ReasonCode: "account_not_found"}, nil
			}
			return ops.AccountActionOutcome{Status: ops.ItemStatusSucceeded}, nil
		},
	})
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	srv = NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		Accounts:       pool,
		AccountsRepo:   accRepo,
		AccountGroups:  grpRepo,
		OpsStore:       opsStore,
		AccountJobs:    engine,
		TrustedProxies: []string{"10.0.0.1"},
	})
	h := srv.Handler()

	// 1. 核对 ResolveAccountScope 与 GET /api/accounts?status_mode=effective 筛选完全一致（limited / __ungrouped__ / group-a）。
	limitedPrev := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"filter","filter":{"status":"limited","status_mode":"effective"}}}`, "", nil)
	if limitedPrev.Code != http.StatusOK {
		t.Fatalf("preview limited = %d %s", limitedPrev.Code, limitedPrev.Body.String())
	}
	if cc := limitedPrev.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("preview Cache-Control = %q, want no-store", cc)
	}
	var limitedPreview ops.AccountJobPreviewResult
	_ = json.Unmarshal(limitedPrev.Body.Bytes(), &limitedPreview)
	if limitedPreview.MatchedCount != 1 || limitedPreview.EligibleCount != 1 || len(limitedPreview.SampleTargets) != 1 || limitedPreview.SampleTargets[0].AccountID != "acc-cg-a2" {
		t.Fatalf("limited preview mismatch: %+v", limitedPreview)
	}

	ungroupedPrev := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"filter","filter":{"group_id":"__ungrouped__"}}}`, "", nil)
	var ungroupedPreview ops.AccountJobPreviewResult
	_ = json.Unmarshal(ungroupedPrev.Body.Bytes(), &ungroupedPreview)
	if ungroupedPreview.MatchedCount != 1 || ungroupedPreview.SampleTargets[0].AccountID != "acc-viv-ungroup" {
		t.Fatalf("ungrouped preview mismatch: %+v", ungroupedPreview)
	}

	// 2. 伪造筛选、删除历史渠道与明文凭据 IDs 均必须拒绝。
	for _, badBody := range []string{
		`{"action":"probe","scope":{"kind":"filter","filter":{"bogus_key":"1"}}}`,
		`{"action":"probe","scope":{"kind":"filter","filter":{"channel":"firefly"}}}`,
		`{"action":"probe","scope":{"kind":"filter","filter":{"status":"not_a_status"}}}`,
		`{"action":"probe","scope":{"kind":"filter","filter":{"keyword":123}}}`,
		`{"action":"probe","scope":{"kind":"filter","filter":{"status_mode":"invalid"}}}`,
		`{"action":"group","scope":{"kind":"single","account_id":"acc-cg-a1"},"params":{}}`,
		`{"action":"probe","scope":{"kind":"single","account_id":"acc-cg-a1"},"unknown_top":true}`,
	} {
		rec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview", badBody, "", nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("bad preview body %s => %d %s, want 400 invalid_request", badBody, rec.Code, rec.Body.String())
		}
	}

	// 用明文 access_token 作为 scope.ids 绝不可匹配账号，提交返回 400 empty_target。
	rawTokPrev := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"ids","ids":["tok_cg_a1_secret"]}}`, "", nil)
	var rawTokRes ops.AccountJobPreviewResult
	_ = json.Unmarshal(rawTokPrev.Body.Bytes(), &rawTokRes)
	if rawTokRes.MatchedCount != 0 {
		t.Fatalf("plaintext token must not match scope.ids: %+v", rawTokRes)
	}
	rawTokSub := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"probe","scope":{"kind":"ids","ids":["tok_cg_a1_secret"]},"preview_digest":%q}`, rawTokRes.PreviewDigest), "", nil)
	if rawTokSub.Code != http.StatusBadRequest || !strings.Contains(rawTokSub.Body.String(), `"empty_target"`) {
		t.Fatalf("empty target submit = %d %s, want 400 empty_target", rawTokSub.Code, rawTokSub.Body.String())
	}

	// 3. 删除预览与无确认/缺短语拒绝（400 confirmation_required，零写入）。
	delChanPrevRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"delete","scope":{"kind":"filter","filter":{"channel":"chatgpt","status_mode":"effective"}}}`, "", nil)
	var delChanPrev ops.AccountJobPreviewResult
	_ = json.Unmarshal(delChanPrevRec.Body.Bytes(), &delChanPrev)
	if !delChanPrev.RequiresConfirmDelete || !delChanPrev.RequiresConfirmPhrase || delChanPrev.MatchedCount != 3 {
		t.Fatalf("channel-only delete preview flags mismatch: %+v", delChanPrev)
	}
	noConfirmRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"delete","scope":{"kind":"filter","filter":{"channel":"chatgpt","status_mode":"effective"}},"expected_generation":%d,"preview_digest":%q}`,
			delChanPrev.AccountsGeneration, delChanPrev.PreviewDigest), "", nil)
	if noConfirmRec.Code != http.StatusBadRequest || !strings.Contains(noConfirmRec.Body.String(), `"confirmation_required"`) {
		t.Fatalf("delete without confirm_delete = %d %s, want 400 confirmation_required", noConfirmRec.Code, noConfirmRec.Body.String())
	}
	noPhraseRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"delete","scope":{"kind":"filter","filter":{"channel":"chatgpt","status_mode":"effective"}},"params":{"confirm_delete":true},"expected_generation":%d,"preview_digest":%q}`,
			delChanPrev.AccountsGeneration, delChanPrev.PreviewDigest), "", nil)
	if noPhraseRec.Code != http.StatusBadRequest || !strings.Contains(noPhraseRec.Body.String(), `"confirmation_required"`) {
		t.Fatalf("channel-only delete without DELETE phrase = %d %s, want 400 confirmation_required", noPhraseRec.Code, noPhraseRec.Body.String())
	}

	// 4. 预览 group-a（2 eligible + 1 disabled skipped）-> 错摘要 409 scope_changed -> 合法提交 202 + 200 重放 + 409 幂等冲突 + 受信 IP 校验。
	grpPrevRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"filter","filter":{"group_id":"group-a"}}}`, "", nil)
	var grpPrev ops.AccountJobPreviewResult
	_ = json.Unmarshal(grpPrevRec.Body.Bytes(), &grpPrev)
	if grpPrev.MatchedCount != 3 || grpPrev.EligibleCount != 2 || grpPrev.SkippedCount != 1 {
		t.Fatalf("group-a preview counts mismatch: %+v", grpPrev)
	}

	badDigestRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"probe","scope":{"kind":"filter","filter":{"group_id":"group-a"}},"expected_generation":%d,"preview_digest":"stale-digest"}`, grpPrev.AccountsGeneration),
		"", nil)
	if badDigestRec.Code != http.StatusConflict || !strings.Contains(badDigestRec.Body.String(), `"scope_changed"`) {
		t.Fatalf("stale digest submit = %d %s, want 409 scope_changed", badDigestRec.Code, badDigestRec.Body.String())
	}

	// 从非可信对端伪造 X-Forwarded-For，source_ip 必须记录对端 IP 198.51.100.20 而非 1.2.3.4。
	submitBody := fmt.Sprintf(`{"action":"probe","scope":{"kind":"filter","filter":{"group_id":"group-a"}},"expected_generation":%d,"preview_digest":%q,"idempotency_key":"idem-grp-a-probe"}`,
		grpPrev.AccountsGeneration, grpPrev.PreviewDigest)
	subRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		submitBody, "198.51.100.20:54321", map[string]string{"X-Forwarded-For": "1.2.3.4"})
	if subRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/account-jobs = %d %s, want 202", subRec.Code, subRec.Body.String())
	}
	var subPayload struct {
		Operation        ops.OperationHeader `json:"operation"`
		IdempotentReplay bool                `json:"idempotent_replay"`
	}
	if err := json.Unmarshal(subRec.Body.Bytes(), &subPayload); err != nil {
		t.Fatalf("decode submit response: %v", err)
	}
	if subPayload.IdempotentReplay || subPayload.Operation.OperationID == "" {
		t.Fatalf("unexpected submit payload: %+v", subPayload)
	}
	if subPayload.Operation.SourceIP != "198.51.100.20" {
		t.Fatalf("untrusted XFF spoofed source_ip: got %q, want 198.51.100.20", subPayload.Operation.SourceIP)
	}
	op1ID := subPayload.Operation.OperationID

	term1 := waitHTTPOperationTerminal(t, h, adminPass, op1ID, 5*time.Second)
	if term1.Status != ops.OpStatusSucceeded || term1.Counts.Succeeded != 2 || term1.Counts.Skipped != 1 {
		t.Fatalf("op1 terminal mismatch: %+v", term1)
	}
	probeMu.Lock()
	gotProbed := append([]string(nil), probedIDs...)
	probeMu.Unlock()
	sort.Strings(gotProbed)
	if strings.Join(gotProbed, ",") != "acc-cg-a1,acc-cg-a2" {
		t.Fatalf("exact probed set = %v, want [acc-cg-a1 acc-cg-a2]", gotProbed)
	}

	// 同幂等键同载荷重放（即使已完成）返回 200 OK 且 idempotent_replay=true，返回同一 operation_id。
	replayRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs", submitBody, "", nil)
	if replayRec.Code != http.StatusOK {
		t.Fatalf("idempotent replay = %d %s, want 200", replayRec.Code, replayRec.Body.String())
	}
	var replayPayload struct {
		Operation        ops.OperationHeader `json:"operation"`
		IdempotentReplay bool                `json:"idempotent_replay"`
	}
	_ = json.Unmarshal(replayRec.Body.Bytes(), &replayPayload)
	if !replayPayload.IdempotentReplay || replayPayload.Operation.OperationID != op1ID {
		t.Fatalf("replay payload mismatch: %+v", replayPayload)
	}

	// 同幂等键不同载荷返回 409 idempotency_conflict。
	conflictBody := fmt.Sprintf(`{"action":"probe","scope":{"kind":"single","account_id":"acc-cg-a1"},"expected_generation":%d,"preview_digest":%q,"idempotency_key":"idem-grp-a-probe"}`,
		grpPrev.AccountsGeneration, grpPrev.PreviewDigest)
	conflictRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs", conflictBody, "", nil)
	if conflictRec.Code != http.StatusConflict || !strings.Contains(conflictRec.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("idempotency conflict = %d %s, want 409 idempotency_conflict", conflictRec.Code, conflictRec.Body.String())
	}

	// 5. 验证来自可信代理 10.0.0.1 的 X-Forwarded-For 正确记录为 source_ip。
	singlePrevRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"single","account_id":"acc-viv-ungroup"}}`, "", nil)
	var singlePrev ops.AccountJobPreviewResult
	_ = json.Unmarshal(singlePrevRec.Body.Bytes(), &singlePrev)
	trustedSubRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"probe","scope":{"kind":"single","account_id":"acc-viv-ungroup"},"expected_generation":%d,"preview_digest":%q}`,
			singlePrev.AccountsGeneration, singlePrev.PreviewDigest),
		"10.0.0.1:44321", map[string]string{"X-Forwarded-For": "203.0.113.77"})
	if trustedSubRec.Code != http.StatusAccepted {
		t.Fatalf("trusted proxy submit = %d %s", trustedSubRec.Code, trustedSubRec.Body.String())
	}
	var trustedSub struct {
		Operation ops.OperationHeader `json:"operation"`
	}
	_ = json.Unmarshal(trustedSubRec.Body.Bytes(), &trustedSub)
	if trustedSub.Operation.SourceIP != "203.0.113.77" {
		t.Fatalf("trusted proxy source_ip = %q, want 203.0.113.77", trustedSub.Operation.SourceIP)
	}
	waitHTTPOperationTerminal(t, h, adminPass, trustedSub.Operation.OperationID, 5*time.Second)

	// 6. 查询列表、详情、分项（含 only_abnormal）与全部 HEAD 无体校验。
	listRec := adminOpsJSONRequest(t, h, adminPass, http.MethodGet, "/api/admin-operations?module=accounts&action=probe&page=1&page_size=10", "", "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/admin-operations = %d %s", listRec.Code, listRec.Body.String())
	}
	var listRes ops.ListOperationsResult
	_ = json.Unmarshal(listRec.Body.Bytes(), &listRes)
	if listRes.Total != 2 || len(listRes.Items) != 2 || listRes.Summary.Succeeded != 2 {
		t.Fatalf("operations list mismatch: %+v", listRes)
	}

	detailRec := adminOpsJSONRequest(t, h, adminPass, http.MethodGet, "/api/admin-operations/"+op1ID, "", "", nil)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET detail = %d %s", detailRec.Code, detailRec.Body.String())
	}
	var detailRes struct {
		Operation ops.OperationHeader  `json:"operation"`
		Events    []ops.OperationEvent `json:"events"`
	}
	_ = json.Unmarshal(detailRec.Body.Bytes(), &detailRes)
	if detailRes.Operation.OperationID != op1ID || len(detailRes.Events) == 0 {
		t.Fatalf("detail response mismatch: %+v", detailRes)
	}

	abnItemsRec := adminOpsJSONRequest(t, h, adminPass, http.MethodGet, "/api/admin-operations/"+op1ID+"/items?only_abnormal=true&page=1&page_size=5", "", "", nil)
	if abnItemsRec.Code != http.StatusOK {
		t.Fatalf("GET items only_abnormal = %d %s", abnItemsRec.Code, abnItemsRec.Body.String())
	}
	var abnItems ops.ListItemsResult
	_ = json.Unmarshal(abnItemsRec.Body.Bytes(), &abnItems)
	if abnItems.Total != 1 || len(abnItems.Items) != 1 || abnItems.Items[0].TargetID != "acc-cg-dis" || abnItems.Items[0].Status != ops.ItemStatusSkipped {
		t.Fatalf("only_abnormal items mismatch: %+v", abnItems)
	}

	for _, headPath := range []string{
		"/api/admin-operations",
		"/api/admin-operations/" + op1ID,
		"/api/admin-operations/" + op1ID + "/items?only_abnormal=true",
	} {
		hRec := adminOpsJSONRequest(t, h, adminPass, http.MethodHead, headPath, "", "", nil)
		if hRec.Code != http.StatusOK {
			t.Fatalf("HEAD %s = %d", headPath, hRec.Code)
		}
		if hRec.Body.Len() != 0 {
			t.Fatalf("HEAD %s wrote %d bytes, want 0", headPath, hRec.Body.Len())
		}
		if hRec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("HEAD %s missing Cache-Control: no-store", headPath)
		}
	}

	// 404 与 400 查询参数校验。
	notFoundRec := adminOpsJSONRequest(t, h, adminPass, http.MethodGet, "/api/admin-operations/op_does_not_exist", "", "", nil)
	if notFoundRec.Code != http.StatusNotFound || !strings.Contains(notFoundRec.Body.String(), `"operation_not_found"`) {
		t.Fatalf("404 detail = %d %s", notFoundRec.Code, notFoundRec.Body.String())
	}
	badQueryRec := adminOpsJSONRequest(t, h, adminPass, http.MethodGet, "/api/admin-operations?start_ms=200&end_ms=100", "", "", nil)
	if badQueryRec.Code != http.StatusBadRequest || !strings.Contains(badQueryRec.Body.String(), `"invalid_request"`) {
		t.Fatalf("bad query = %d %s", badQueryRec.Code, badQueryRec.Body.String())
	}

	// 7. 不可取消同步操作返回 409 not_cancellable；活跃批次取消返回 200 且队列饱和返回 429 queue_saturated。
	syncHeader, err := opsStore.RecordSyncOperation(ctx, ops.SyncOperationInput{
		Module: "keys", Action: "create", Kind: ops.OpKindSync, Status: ops.OpStatusSucceeded,
		ActorID: "admin", Summary: "created key",
	})
	if err != nil {
		t.Fatalf("RecordSyncOperation: %v", err)
	}
	nonCancelRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/admin-operations/"+syncHeader.OperationID+"/cancel", `{}`, "", nil)
	if nonCancelRec.Code != http.StatusConflict || !strings.Contains(nonCancelRec.Body.String(), `"not_cancellable"`) {
		t.Fatalf("cancel sync op = %d %s, want 409 not_cancellable", nonCancelRec.Code, nonCancelRec.Body.String())
	}

	// 阻塞两个批作业占满 MaxQueueOps=2，第 3 个返回 429 queue_saturated，然后取消其中一个。
	gateEnabled.Store(true)
	subBlock1 := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"probe","scope":{"kind":"filter","filter":{"group_id":"group-a"}},"expected_generation":%d,"preview_digest":%q}`,
			grpPrev.AccountsGeneration, grpPrev.PreviewDigest), "", nil)
	subBlock2 := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"probe","scope":{"kind":"single","account_id":"acc-viv-ungroup"},"expected_generation":%d,"preview_digest":%q}`,
			singlePrev.AccountsGeneration, singlePrev.PreviewDigest), "", nil)
	if subBlock1.Code != http.StatusAccepted || subBlock2.Code != http.StatusAccepted {
		t.Fatalf("blocked submits = %d, %d", subBlock1.Code, subBlock2.Code)
	}
	var b1, b2 struct {
		Operation ops.OperationHeader `json:"operation"`
	}
	_ = json.Unmarshal(subBlock1.Body.Bytes(), &b1)
	_ = json.Unmarshal(subBlock2.Body.Bytes(), &b2)
	select {
	case <-gateEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for worker to enter probe gate")
	}

	satRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"probe","scope":{"kind":"single","account_id":"acc-viv-ungroup"},"expected_generation":%d,"preview_digest":%q}`,
			singlePrev.AccountsGeneration, singlePrev.PreviewDigest), "", nil)
	if satRec.Code != http.StatusTooManyRequests || !strings.Contains(satRec.Body.String(), `"queue_saturated"`) {
		t.Fatalf("saturated submit = %d %s, want 429 queue_saturated", satRec.Code, satRec.Body.String())
	}

	cancelRec := adminOpsJSONRequest(t, h, adminPass, http.MethodPost, "/api/admin-operations/"+b1.Operation.OperationID+"/cancel", `{}`, "", nil)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("POST cancel = %d %s", cancelRec.Code, cancelRec.Body.String())
	}
	gateEnabled.Store(false)
	close(gateRelease)

	b1Term := waitHTTPOperationTerminal(t, h, adminPass, b1.Operation.OperationID, 5*time.Second)
	b2Term := waitHTTPOperationTerminal(t, h, adminPass, b2.Operation.OperationID, 5*time.Second)
	if b1Term.Status != ops.OpStatusCancelled {
		t.Fatalf("b1 terminal status = %q, want cancelled (counts=%+v)", b1Term.Status, b1Term.Counts)
	}
	if b2Term.Status != ops.OpStatusSucceeded {
		t.Fatalf("b2 terminal status = %q, want succeeded (cancel must not affect sibling job)", b2Term.Status)
	}
}

func TestAdminChannelUsageHTTP_SQLRealPaginationOver200Rows(t *testing.T) {
	ctx := context.Background()
	adminPass := "c02-usage-pagination-secret"
	cfgStore := newAdminOpsTestConfig(t, adminPass)
	sqlStore := openP3TestSQLStore(t)

	usageDomain, err := usage.NewSQLUsageDomain(ctx, sqlStore)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain: %v", err)
	}

	// 写入 260 条目标账号用量 + 15 条干扰账号用量，验证不再被 200 截断且 offset/limit 翻页完整无重漏。
	const targetCount = 260
	baseTS := float64(1735600000)
	rows := make([]storage.ChannelUsageRow, 0, targetCount+15)
	for i := 0; i < targetCount; i++ {
		id := fmt.Sprintf("u-c02-%04d", i)
		tr := fmt.Sprintf("trace-%04d", i)
		ts := baseTS + float64(i)
		rows = append(rows, storage.ChannelUsageRow{
			EntryID:     id,
			EntryIDHash: storage.HashKeySHA256(id),
			TS:          ts,
			DayKey:      "2024-12-31",
			Channel:     "chatgpt",
			AccountID:   "acc-usage-260",
			Action:      usage.ActionImage,
			Result:      usage.ResultSuccess,
			TraceID:     tr,
			QuotaCost:   1,
			PayloadJSON: storage.JSONText(fmt.Sprintf(`{"id":%q,"ts":%.0f,"channel":"chatgpt","account_id":"acc-usage-260","action":"image","model":"gpt-image-2.6","result":"success","trace_id":%q,"cost":{"quota":1}}`, id, ts, tr)),
		})
	}
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("u-other-%04d", i)
		tr := fmt.Sprintf("other-%04d", i)
		ts := baseTS + float64(i)
		rows = append(rows, storage.ChannelUsageRow{
			EntryID:     id,
			EntryIDHash: storage.HashKeySHA256(id),
			TS:          ts,
			DayKey:      "2024-12-31",
			Channel:     "vivify",
			AccountID:   "acc-other",
			Action:      usage.ActionImage,
			Result:      usage.ResultSuccess,
			TraceID:     tr,
			CreditsCost: 2,
			PayloadJSON: storage.JSONText(fmt.Sprintf(`{"id":%q,"ts":%.0f,"channel":"vivify","account_id":"acc-other","action":"image","model":"vivify-wan-2.7-image","result":"success","trace_id":%q,"cost":{"credits":2}}`, id, ts, tr)),
		})
	}
	if err := sqlStore.DB().WithContext(ctx).CreateInBatches(rows, 100).Error; err != nil {
		t.Fatalf("seed channel usage rows: %v", err)
	}

	srv := NewServer(Options{
		Config:    cfgStore,
		Storage:   sqlStore,
		UsageRepo: usageDomain,
	})
	h := srv.Handler()

	seenTraces := make(map[string]struct{}, targetCount)
	var prevTS float64 = 1e18
	for offset := 0; offset < targetCount; offset += 50 {
		path := fmt.Sprintf("/api/channel-usage?account_id=acc-usage-260&limit=50&offset=%d", offset)
		rec := adminOpsJSONRequest(t, h, adminPass, http.MethodGet, path, "", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
		var page struct {
			Items  []map[string]any `json:"items"`
			Total  int64            `json:"total"`
			Limit  int              `json:"limit"`
			Offset int              `json:"offset"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode page: %v", err)
		}
		if page.Total != targetCount {
			t.Fatalf("offset=%d total = %d, want %d (must not truncate at 200)", offset, page.Total, targetCount)
		}
		wantLen := 50
		if targetCount-offset < wantLen {
			wantLen = targetCount - offset
		}
		if len(page.Items) != wantLen {
			t.Fatalf("offset=%d len(items) = %d, want %d", offset, len(page.Items), wantLen)
		}
		for _, item := range page.Items {
			tr, _ := item["trace_id"].(string)
			if _, dup := seenTraces[tr]; dup {
				t.Fatalf("duplicate trace_id across pages: %s", tr)
			}
			seenTraces[tr] = struct{}{}
			ts, _ := item["ts"].(float64)
			if ts > prevTS {
				t.Fatalf("usage page ordering broken: %.0f > %.0f", ts, prevTS)
			}
			prevTS = ts
		}
	}
	if len(seenTraces) != targetCount {
		t.Fatalf("traversed unique usage rows = %d, want %d", len(seenTraces), targetCount)
	}

	// 验证 HEAD /api/channel-usage 无响应体。
	headRec := adminOpsJSONRequest(t, h, adminPass, http.MethodHead, "/api/channel-usage?account_id=acc-usage-260&limit=50&offset=200", "", "", nil)
	if headRec.Code != http.StatusOK || !bytes.Equal(headRec.Body.Bytes(), nil) {
		t.Fatalf("HEAD /api/channel-usage = %d bodyLen=%d, want 200/0", headRec.Code, headRec.Body.Len())
	}
}

func TestNormalizeAccountJobParamsAndFilterAllNormalization(t *testing.T) {
	t.Parallel()

	norm, err := normalizeAccountJobParamsForHTTP("group", ops.AccountJobParams{GroupID: "group:Group-A"})
	if err != nil {
		t.Fatalf("normalizeAccountJobParamsForHTTP failed: %v", err)
	}
	if norm.GroupID != "group-a" {
		t.Fatalf("normalized GroupID = %q, want %q", norm.GroupID, "group-a")
	}

	norm2, err := normalizeAccountJobParamsForHTTP("group", ops.AccountJobParams{GroupID: "Group-A"})
	if err != nil {
		t.Fatalf("normalizeAccountJobParamsForHTTP mixed case failed: %v", err)
	}
	if norm2.GroupID != "group-a" {
		t.Fatalf("normalized GroupID = %q, want %q", norm2.GroupID, "group-a")
	}

	parsed, err := parseStrictAccountJobFilter(map[string]any{"group_id": "ALL", "status": "ALL"})
	if err != nil {
		t.Fatalf("parseStrictAccountJobFilter failed: %v", err)
	}
	if !parsed.isUnfilteredAllPool {
		t.Fatalf("expected group_id=ALL & status=ALL to be unfiltered all pool")
	}
	if parsed.query.Get("group_id") != "" {
		t.Fatalf("expected normalized query group_id to be empty, got %q", parsed.query.Get("group_id"))
	}
}

// 静默引用 auth 包确保测试签名随 Identity 演进同步编译检查。
var _ = auth.Identity{}
