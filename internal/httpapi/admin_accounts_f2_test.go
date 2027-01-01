package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func newF2SQLAccountsServer(t *testing.T, rawCfg map[string]any, initialAccounts []map[string]any, now time.Time) (http.Handler, *accounts.SQLAccountsDomain, *proxy.GroupRegistry, *accounts.Pool) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	sqlStore, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "jm_httpapi_f2_test",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })

	if rawCfg == nil {
		rawCfg = map[string]any{"auth-key": "test-auth"}
	}
	if _, hasKey := rawCfg["auth-key"]; !hasKey {
		rawCfg["auth-key"] = "test-auth"
	}
	cfgStore, err := config.LoadFromMap(rawCfg, accountGroupsNoopEnv)
	if err != nil {
		t.Fatalf("LoadFromMap: %v", err)
	}
	reg := proxy.LoadGroupRegistry(cfgStore.Raw())
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{
		Concurrency: 2,
		Now:         func() time.Time { return now },
	})
	domain := accounts.NewSQLAccountsDomain(sqlStore, reg, pool)
	domain.SetChannelRegistry(channels.Default())
	domain.SetConfigStore(cfgStore)
	accRepo := accounts.NewSQLAccountsRepository(domain)
	grpRepo := accounts.NewSQLAccountGroupsRepository(domain)

	if len(initialAccounts) > 0 {
		if _, err := accRepo.Create(context.Background(), accounts.AccountCreateInput{
			Accounts:    initialAccounts,
			ReturnItems: false,
		}, accounts.WriteMeta{}, accounts.Actor{ID: "seed"}); err != nil {
			t.Fatalf("seed accounts: %v", err)
		}
	}

	h := NewWithOptions(Options{
		Config:        cfgStore,
		Logger:        observability.NewLogger(nil),
		Calls:         observability.NewCallRecorder(),
		Storage:       storage.Memory{},
		Channels:      channels.Default(),
		AccountsRepo:  accRepo,
		AccountGroups: grpRepo,
		Proxy:         reg,
		Accounts:      pool,
		Cooldown:      policy.NewCooldownTracker(policy.CooldownConfig{}),
	})
	return h, domain, reg, pool
}

func TestF2CompatHTTP_MeterConsistencySummaryListEditAndClearCooldown(t *testing.T) {
	checkedAt := time.Date(2026, 12, 29, 7, 50, 0, 0, time.UTC)
	fixedNow := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	setAdminAccountsTestClock(t, func() time.Time { return fixedNow })

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}
	initial := []map[string]any{
		// 1. 无限额账号（原始 quota=-1，同时间戳检查）
		{"id": "cg-unlim", "access_token": "tok-cg-unlim", "source_type": "codex", "status": "正常", "quota": -1, "last_remote_checked_at": checkedAt.Format(time.RFC3339)},
		// 2. 无限额账号（将被运行态更晚探活覆写为确认 0）
		{"id": "cg-unlim-over", "access_token": "tok-cg-unlim-over", "source_type": "web", "status": "正常", "quota": -1, "last_remote_checked_at": checkedAt.Format(time.RFC3339)},
		// 3. 显式未知额度
		{"id": "cg-unknown", "access_token": "tok-cg-unk", "source_type": "web", "status": "正常", "quota": 0, "image_quota_unknown": true},
		// 4. 未确认本地零值
		{"id": "cg-unconf-zero", "access_token": "tok-cg-unconf", "source_type": "web", "status": "正常", "quota": 0},
		// 5. 实测确认零值
		{"id": "cg-conf-zero", "access_token": "tok-cg-zero", "source_type": "web", "status": "正常", "quota": 0, "last_remote_checked_at": checkedAt.Format(time.RFC3339)},
		// 6. 禁用确认零值（不计入 summary.zero_quota_count）
		{"id": "cg-dis-zero", "access_token": "tok-cg-dis", "source_type": "web", "status": "禁用", "quota": 0, "last_remote_checked_at": checkedAt.Format(time.RFC3339)},
		// 7. Vivify 实测 0 积分
		{"id": "viv-zero", "session_token": "viv-sess-0", "source_type": "vivify", "status": "正常", "remaining_credits": 0},
		// 8. igly 正常正积分
		{"id": "ig-pos", "cookie": "sid=ig-pos", "source_type": "igly", "status": "正常", "remaining_credits": 42},
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), initial); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	memRepo := accounts.NewMemoryRepository()
	pool := accounts.NewPool(memRepo, accounts.PoolConfig{
		Concurrency: 2,
		Now:         func() time.Time { return fixedNow },
	})
	if err := pool.Reconcile(context.Background(), initial, 1); err != nil {
		t.Fatal(err)
	}
	// 运行态更晚探活将 cg-unlim-over 覆写为确认 0
	newerProbe := checkedAt.Add(5 * time.Minute)
	memRepo.Apply("cg-unlim-over", func(cur accounts.AccountSnapshot) accounts.AccountSnapshot {
		cur.Quota = 0
		cur.ImageQuotaUnknown = false
		cur.LastRemoteChecked = newerProbe
		return cur
	})
	// 给 cg-unlim 挂一个临时生图冷却，后续验证 clear-cooldown 绝不把 -1 覆写为 0
	pool.RecordImageCooldown("cg-unlim", 10*time.Minute, "temp 429")

	domain := accounts.NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool)
	domain.SetChannelRegistry(channels.Default())
	handler := NewWithOptions(Options{
		Config:        store,
		Logger:        observability.NewLogger(nil),
		Calls:         observability.NewCallRecorder(),
		Storage:       reader,
		Channels:      channels.Default(),
		AccountsRepo:  accounts.NewAccountsRepository(domain),
		AccountGroups: accounts.FromAccountDomain(domain),
		Accounts:      pool,
		Cooldown:      policy.NewCooldownTracker(policy.CooldownConfig{}),
	})

	// 1. 验证 /api/accounts/summary：unlimited=1 (cg-unlim), zero_quota_count=3 (cg-unlim-over + cg-conf-zero + viv-zero),
	// unknown_quota_count=2 (cg-unknown + cg-unconf-zero，与 GET /api/accounts quota_state=="unknown" 同源对齐)
	sumRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/summary", "test-auth", "")
	if sumRec.Code != http.StatusOK {
		t.Fatalf("summary status=%d body=%s", sumRec.Code, sumRec.Body.String())
	}
	var summary accounts.AccountPoolSummary
	if err := json.Unmarshal(sumRec.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.UnlimitedQuotaCount != 1 {
		t.Fatalf("summary.UnlimitedQuotaCount = %d, want 1", summary.UnlimitedQuotaCount)
	}
	if summary.ZeroQuotaCount != 3 {
		t.Fatalf("summary.ZeroQuotaCount = %d, want 3 (summary=%+v)", summary.ZeroQuotaCount, summary)
	}
	if summary.UnknownQuotaCount != 2 || summary.ByChannel["chatgpt"].UnknownQuotaCount != 2 {
		t.Fatalf("summary.UnknownQuotaCount = %d (chatgpt=%d), want 2", summary.UnknownQuotaCount, summary.ByChannel["chatgpt"].UnknownQuotaCount)
	}
	if summary.ByChannel["chatgpt"].ZeroQuotaCount != 2 || summary.ByChannel["vivify"].ZeroQuotaCount != 1 || summary.ByChannel["igly"].ZeroQuotaCount != 0 {
		t.Fatalf("by_channel zero_quota_count mismatch: %+v", summary.ByChannel)
	}

	// 2. 验证 GET /api/accounts?status_mode=effective 每条显式计量字段与原始负值保护
	listRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts?status_mode=effective", "test-auth", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	itemsByID := map[string]map[string]any{}
	for _, raw := range decodeAuthResult(t, listRec)["items"].([]any) {
		m := raw.(map[string]any)
		itemsByID[cleanString(m["id"])] = m
	}

	// cg-unlim：尽管在号池中存在运行态快照，绝不能把 quota 覆写为 0！
	u := itemsByID["cg-unlim"]
	if u["quota"] != float64(-1) {
		t.Fatalf("cg-unlim quota overwritten! got %#v, want -1", u["quota"])
	}
	if u["meter_kind"] != "quota" || u["quota_state"] != accounts.QuotaStateUnlimited || u["quota_value"] != nil {
		t.Fatalf("cg-unlim meter fields mismatch: %#v", u)
	}

	// cg-unlim-over：被更晚运行态探活覆写为确认 0
	uo := itemsByID["cg-unlim-over"]
	if uo["quota"] != float64(0) || uo["quota_state"] != accounts.QuotaStateKnown || uo["quota_value"] != float64(0) || uo["effective_status"] != accounts.EffectiveStatusLimited {
		t.Fatalf("cg-unlim-over mismatch: %#v", uo)
	}

	// cg-unknown & cg-unconf-zero：均为 unknown + quota_value=null，绝不伪造 0
	for _, id := range []string{"cg-unknown", "cg-unconf-zero"} {
		row := itemsByID[id]
		if row["meter_kind"] != "quota" || row["quota_state"] != accounts.QuotaStateUnknown || row["quota_value"] != nil {
			t.Fatalf("%s must expose quota_state=unknown & quota_value=null, got %#v", id, row)
		}
	}

	// cg-conf-zero & viv-zero：确认零值 -> known + 0
	if cz := itemsByID["cg-conf-zero"]; cz["meter_kind"] != "quota" || cz["quota_state"] != accounts.QuotaStateKnown || cz["quota_value"] != float64(0) {
		t.Fatalf("cg-conf-zero mismatch: %#v", cz)
	}
	if vz := itemsByID["viv-zero"]; vz["meter_kind"] != "credits" || vz["quota_state"] != accounts.QuotaStateKnown || vz["quota_value"] != float64(0) {
		t.Fatalf("viv-zero mismatch: %#v", vz)
	}
	if ip := itemsByID["ig-pos"]; ip["meter_kind"] != "credits" || ip["quota_state"] != accounts.QuotaStateKnown || ip["quota_value"] != float64(42) {
		t.Fatalf("ig-pos mismatch: %#v", ip)
	}

	// 3. 解除 cg-unlim 冷却：返回 item 仍保持 quota=-1, quota_state="unlimited", quota_value=null
	clearRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/cg-unlim/clear-cooldown", "test-auth", `{}`)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clear-cooldown status=%d body=%s", clearRec.Code, clearRec.Body.String())
	}
	clearedItem := decodeAuthResult(t, clearRec)["item"].(map[string]any)
	if clearedItem["quota"] != float64(-1) || clearedItem["quota_state"] != accounts.QuotaStateUnlimited || clearedItem["quota_value"] != nil {
		t.Fatalf("clear-cooldown item lost unlimited quota: %#v", clearedItem)
	}

	// 4. 编辑 cg-unlim 非额度字段（type=plus）：写后单条投影与列表回读均保持 quota=-1, quota_state="unlimited", quota_value=null
	updRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
		`{"account_id":"cg-unlim","type":"plus"}`)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update cg-unlim status=%d body=%s", updRec.Code, updRec.Body.String())
	}
	updItem := decodeAuthResult(t, updRec)["item"].(map[string]any)
	if updItem["quota"] != float64(-1) || updItem["meter_kind"] != "quota" || updItem["quota_state"] != accounts.QuotaStateUnlimited || updItem["quota_value"] != nil {
		t.Fatalf("update item lost unlimited quota: %#v", updItem)
	}
}

func TestF2CompatHTTP_AccountIDsOpaqueModeAndLegacyCompat(t *testing.T) {
	fixedNow := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	setAdminAccountsTestClock(t, func() time.Time { return fixedNow })

	rawAccounts := []map[string]any{
		{"id": "acc-explicit", "access_token": "secret-at-explicit", "refresh_token": "secret-rt-explicit", "source_type": "web", "status": "正常", "quota": 5},
		{"access_token": "secret-at-derived", "source_type": "codex", "status": "正常", "quota": 5},
		// 重复相同不透明 ID 应去重且保持稳定顺序
		{"id": "acc-explicit", "access_token": "secret-at-dup", "source_type": "web", "status": "正常", "quota": 5},
		{"session_token": "secret-viv-session", "source_type": "vivify", "status": "正常", "remaining_credits": 20},
		{"id": "sid=secret-igly-cookie", "cookie": "sid=secret-igly-cookie", "source_type": "igly", "status": "正常", "remaining_credits": 30},
		{"id": "acc-incomplete", "source_type": "web", "status": "incomplete"},
		{"id": "acc-demo", "access_token": "secret-demo", "source_type": "web", "status": "正常", "is_demo": true},
	}

	handler := adminHandler(t, map[string]any{"auth-key": "test-auth"}, rawAccounts)

	// 1. GET /api/accounts/ids?id_mode=opaque：仅返回 account_ids，不含 tokens，零凭据泄露，去重且顺序稳定
	rec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/ids?id_mode=opaque&status_mode=effective", "test-auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("opaque ids status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	for _, secret := range []string{
		"secret-at-explicit", "secret-rt-explicit", "secret-at-derived", "secret-at-dup",
		"secret-viv-session", "sid=secret-igly-cookie", "secret-demo",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("id_mode=opaque leaked secret %q in %s", secret, body)
		}
	}
	payload := decodeAuthResult(t, rec)
	if payload["id_mode"] != "opaque" {
		t.Fatalf("id_mode = %#v, want opaque", payload["id_mode"])
	}
	if _, hasTokens := payload["tokens"]; hasTokens {
		t.Fatalf("id_mode=opaque must NOT contain tokens key: %#v", payload)
	}
	if payload["as_of"] != fixedNow.Format(time.RFC3339) {
		t.Fatalf("as_of = %#v", payload["as_of"])
	}
	ids := stringSlice(payload["account_ids"])
	if int(payload["total"].(float64)) != len(ids) || len(ids) != 5 {
		t.Fatalf("expected 5 deduplicated non-demo opaque IDs, got total=%v ids=%#v", payload["total"], ids)
	}
	if ids[0] != "acc-explicit" || !strings.HasPrefix(ids[1], "token:") || !strings.HasPrefix(ids[2], "token:") || !strings.HasPrefix(ids[3], "token:") || ids[4] != "acc-incomplete" {
		t.Fatalf("unexpected opaque ID ordering/format: %#v", ids)
	}

	// 2. HEAD /api/accounts/ids?id_mode=opaque 返回 200 空正文
	headRec := authUsersRequest(t, handler, http.MethodHead, "/api/accounts/ids?id_mode=opaque", "test-auth", "")
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD opaque ids status=%d len=%d", headRec.Code, headRec.Body.Len())
	}

	// 3. 空筛选结果返回空数组 []（非 null）
	emptyRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/ids?id_mode=opaque&keyword=nonexistent", "test-auth", "")
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("empty opaque ids status=%d", emptyRec.Code)
	}
	emptyPayload := decodeAuthResult(t, emptyRec)
	if arr, ok := emptyPayload["account_ids"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("empty account_ids must be [], got %#v", emptyPayload["account_ids"])
	}

	// 4. 非法、空白与重复 id_mode 返回 400 invalid_request
	for _, target := range []string{
		"/api/accounts/ids?id_mode=bogus",
		"/api/accounts/ids?id_mode=",
		"/api/accounts/ids?id_mode=opaque&id_mode=legacy",
	} {
		badRec := authUsersRequest(t, handler, http.MethodGet, target, "test-auth", "")
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d body=%s, want 400", target, badRec.Code, badRec.Body.String())
		}
		detail := decodeAuthResult(t, badRec)["detail"].(map[string]any)
		if detail["code"] != "invalid_request" {
			t.Fatalf("GET %s detail=%#v, want invalid_request", target, detail)
		}
	}

	// 5. 默认与 id_mode=legacy 严格保持向后兼容
	for _, target := range []string{"/api/accounts/ids", "/api/accounts/ids?id_mode=legacy"} {
		legRec := authUsersRequest(t, handler, http.MethodGet, target, "test-auth", "")
		if legRec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", target, legRec.Code, legRec.Body.String())
		}
		legPayload := decodeAuthResult(t, legRec)
		if _, hasTokens := legPayload["tokens"]; !hasTokens {
			t.Fatalf("legacy %s missing tokens: %#v", target, legPayload)
		}
		if _, hasAccountIDs := legPayload["account_ids"]; hasAccountIDs {
			t.Fatalf("legacy %s must not include account_ids: %#v", target, legPayload)
		}
	}
}

type countingRefreshProvider struct {
	calls atomic.Int32
}

func (c *countingRefreshProvider) Normalize(_ any) (channels.Credential, error) {
	return channels.Credential{}, nil
}

func (c *countingRefreshProvider) Refresh(_ context.Context, _ map[string]any) (channels.RefreshResult, error) {
	c.calls.Add(1)
	return channels.RefreshResult{AccessToken: "refreshed-tok-new"}, nil
}

func TestF2CompatHTTP_StrictIDWriteEndpointsAndRefreshGuard(t *testing.T) {
	runWriteSuite := func(t *testing.T, handler http.Handler) {
		// 先创建账号组供绑组测试使用
		grpRec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth",
			`{"id":"ops-grp","name":"Ops Group","enabled":true}`)
		if grpRec.Code != http.StatusOK {
			t.Fatalf("create group status=%d body=%s", grpRec.Code, grpRec.Body.String())
		}

		// 拉取 opaque IDs
		idsRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/ids?id_mode=opaque", "test-auth", "")
		if idsRec.Code != http.StatusOK {
			t.Fatalf("opaque ids status=%d body=%s", idsRec.Code, idsRec.Body.String())
		}
		opaqueIDs := stringSlice(decodeAuthResult(t, idsRec)["account_ids"])
		if len(opaqueIDs) != 2 {
			t.Fatalf("expected 2 opaque IDs, got %#v", opaqueIDs)
		}
		id1, id2 := opaqueIDs[0], opaqueIDs[1]

		// 1. POST /api/accounts/update 严格 account_id 定位
		// 1a. 传真实 access_token 到 account_id → 404（绝不匹配凭据或误新增）
		rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			`{"account_id":"tok-strict-http-1","status":"禁用"}`)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("update with raw token in account_id status=%d body=%s, want 404", rec.Code, rec.Body.String())
		}
		// 1b. 空 account_id 即使带了 access_token → 400 invalid_request（绝不回落）
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			`{"account_id":"","access_token":"tok-strict-http-1","status":"禁用"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("update with empty account_id status=%d body=%s, want 400", rec.Code, rec.Body.String())
		}
		// 1c. account_id 与 id 冲突 → 400
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			`{"account_id":"`+id1+`","id":"`+id2+`","status":"禁用"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("update with conflicting account_id/id status=%d, want 400", rec.Code)
		}
		// 1d. 正确 account_id 原地替换 access_token → 200 且保留不透明 ID
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			`{"account_id":"`+id2+`","access_token":"tok-strict-http-2-new"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("update by account_id status=%d body=%s", rec.Code, rec.Body.String())
		}
		updItem := decodeAuthResult(t, rec)["item"].(map[string]any)
		if updItem["id"] != id2 || updItem["access_token"] != "tok-strict-http-2-new" {
			t.Fatalf("in-place account_id update mismatch: %#v", updItem)
		}

		// 2. POST /api/accounts/batch-update 严格 account_ids
		for _, badBody := range []string{
			`{"account_ids":[],"action":"disable"}`,
			`{"account_ids":["   "],"action":"disable"}`,
			`{"account_ids":["` + id1 + `"],"access_tokens":["tok-strict-http-1"],"action":"disable"}`,
			`{"account_ids":[],"access_tokens":["tok-strict-http-1"],"action":"disable"}`,
		} {
			rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth", badBody)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("batch-update bad body %s status=%d body=%s, want 400", badBody, rec.Code, rec.Body.String())
			}
		}
		// as_task=true 保持 501
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
			`{"account_ids":["`+id1+`"],"action":"disable","as_task":true}`)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("batch-update as_task=true status=%d, want 501", rec.Code)
		}
		// 传真实 token 到 account_ids → updated=0 且 errors 不回显明文
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
			`{"account_ids":["tok-strict-http-1"],"action":"disable"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("batch-update cred-miss status=%d body=%s", rec.Code, rec.Body.String())
		}
		buMiss := decodeAuthResult(t, rec)
		if buMiss["updated"] != float64(0) {
			t.Fatalf("batch-update cred-miss updated=%v, want 0", buMiss["updated"])
		}
		buErrs := stringSlice(buMiss["errors"])
		if len(buErrs) != 1 || strings.Contains(buErrs[0], "tok-strict-http-1") {
			t.Fatalf("batch-update errors mismatch/leaked: %#v", buErrs)
		}
		// 传合法 opaque ID → updated=1
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/batch-update", "test-auth",
			`{"account_ids":["`+id1+`"],"action":"disable"}`)
		if rec.Code != http.StatusOK || decodeAuthResult(t, rec)["updated"] != float64(1) {
			t.Fatalf("batch-update by opaque id failed: status=%d body=%s", rec.Code, rec.Body.String())
		}

		// 3. POST /api/accounts/group 严格 account_ids
		for _, badBody := range []string{
			`{"account_ids":[],"group_id":"ops-grp"}`,
			`{"account_ids":["  "],"group_id":"ops-grp"}`,
			`{"account_ids":["` + id1 + `"],"access_tokens":["tok-strict-http-1"],"group_id":"ops-grp"}`,
			`{"account_ids":[],"access_tokens":["tok-strict-http-1"],"group_id":"ops-grp"}`,
		} {
			rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth", badBody)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("group bind bad body %s status=%d body=%s, want 400", badBody, rec.Code, rec.Body.String())
			}
		}
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
			`{"account_ids":["tok-strict-http-1"],"group_id":"ops-grp"}`)
		if rec.Code != http.StatusOK || decodeAuthResult(t, rec)["updated"] != float64(0) {
			t.Fatalf("group bind cred-miss failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
			`{"account_ids":["`+id1+`","`+id2+`"],"group_id":"ops-grp"}`)
		if rec.Code != http.StatusOK || decodeAuthResult(t, rec)["updated"] != float64(2) {
			t.Fatalf("group bind by opaque ids failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		// 解绑
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/group", "test-auth",
			`{"account_ids":["`+id1+`"],"group_id":"__ungrouped__"}`)
		if rec.Code != http.StatusOK || decodeAuthResult(t, rec)["updated"] != float64(1) {
			t.Fatalf("group unbind by opaque id failed: status=%d body=%s", rec.Code, rec.Body.String())
		}

		// 4. DELETE /api/accounts 严格 account_ids
		for _, badBody := range []string{
			`{"account_ids":[]}`,
			`{"account_ids":["  "]}`,
			`{"account_ids":["` + id1 + `"],"tokens":["tok-strict-http-1"]}`,
			`{"account_ids":[],"tokens":["tok-strict-http-1"]}`,
		} {
			rec = authUsersRequest(t, handler, http.MethodDelete, "/api/accounts", "test-auth", badBody)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("delete bad body %s status=%d body=%s, want 400", badBody, rec.Code, rec.Body.String())
			}
			detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
			if detail["code"] != "validation_error" {
				t.Fatalf("delete bad body %s code=%v, want validation_error", badBody, detail["code"])
			}
		}
		// as_task=true 保持 501
		rec = authUsersRequest(t, handler, http.MethodDelete, "/api/accounts", "test-auth",
			`{"account_ids":["`+id1+`"],"as_task":true}`)
		if rec.Code != http.StatusNotImplemented {
			t.Fatalf("delete as_task=true status=%d, want 501", rec.Code)
		}
		// 传真实 token 到 account_ids → removed=0
		rec = authUsersRequest(t, handler, http.MethodDelete, "/api/accounts", "test-auth",
			`{"account_ids":["tok-strict-http-1","tok-strict-http-2-new"]}`)
		if rec.Code != http.StatusOK || decodeAuthResult(t, rec)["removed"] != float64(0) {
			t.Fatalf("delete cred-miss must remove 0: status=%d body=%s", rec.Code, rec.Body.String())
		}
		// 传合法 opaque ID → removed=1，剩余 1 条
		rec = authUsersRequest(t, handler, http.MethodDelete, "/api/accounts", "test-auth",
			`{"account_ids":["`+id1+`"]}`)
		if rec.Code != http.StatusOK || decodeAuthResult(t, rec)["removed"] != float64(1) {
			t.Fatalf("delete by opaque id failed: status=%d body=%s", rec.Code, rec.Body.String())
		}

		// 5. POST /api/accounts/{id}/clear-cooldown 严格按不透明 ID 定位，传裸 access_token 必须 404
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/tok-strict-http-2-new/clear-cooldown", "test-auth", `{}`)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("clear-cooldown with raw access_token status=%d body=%s, want 404", rec.Code, rec.Body.String())
		}
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts/"+id2+"/clear-cooldown", "test-auth", `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("clear-cooldown with opaque id status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
	}

	seed := []map[string]any{
		{"id": "acc-strict-1", "access_token": "tok-strict-http-1", "source_type": "web", "status": "正常", "quota": 5},
		{"access_token": "tok-strict-http-2", "source_type": "codex", "status": "正常", "quota": 5},
	}

	t.Run("JSON backend", func(t *testing.T) {
		handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, seed)
		runWriteSuite(t, handler)
	})

	t.Run("SQL backend", func(t *testing.T) {
		handler, _, _, _ := newF2SQLAccountsServer(t, nil, seed, time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
		runWriteSuite(t, handler)
	})

	t.Run("POST /api/accounts/refresh rejects empty target without expanding to full pool", func(t *testing.T) {
		store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, accountGroupsNoopEnv)
		if err != nil {
			t.Fatal(err)
		}
		pool := accounts.NewPoolFromRaw([]map[string]any{
			{"id": "acc-r1", "access_token": "tok-r1", "refresh_token": "rt-r1", "source_type": "web", "status": "正常"},
			{"id": "acc-r2", "access_token": "tok-r2", "refresh_token": "rt-r2", "source_type": "web", "status": "正常"},
		}, accounts.PoolConfig{Concurrency: 2})
		provider := &countingRefreshProvider{}
		refresher := &accounts.TokenRefresher{
			Pool: pool,
			RefresherFor: func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool) {
				return provider, true
			},
		}
		handler := NewWithOptions(Options{
			Config:         store,
			Logger:         observability.NewLogger(nil),
			Calls:          observability.NewCallRecorder(),
			Storage:        storage.Memory{},
			Channels:       channels.Default(),
			Accounts:       pool,
			TokenRefresher: refresher,
		})

		for _, badBody := range []string{
			`{"account_ids":[]}`,
			`{"account_ids":["","   "]}`,
			`{"account_ids":null}`,
			`{"account_id":""}`,
			`{"account_id":"   "}`,
			`{"account_id":null}`,
			`{"source_type":""}`,
			`{"source_type":null}`,
			`{"account_id":"acc-r1","account_ids":["acc-r2"]}`,
			`{"account_ids":["acc-r1"],"source_type":"web"}`,
		} {
			rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/refresh", "test-auth", badBody)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("refresh %s status=%d body=%s, want 400", badBody, rec.Code, rec.Body.String())
			}
		}
		if got := provider.calls.Load(); got != 0 {
			t.Fatalf("empty/invalid refresh targets must NOT expand to full pool, got %d upstream refresh calls", got)
		}

		// 单个 account_id 仅触发 1 次（不扩展至全池）
		rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/refresh", "test-auth", `{"account_id":"acc-r1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("single refresh status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := provider.calls.Load(); got != 1 {
			t.Fatalf("single account refresh expected 1 call, got %d", got)
		}
	})

	t.Run("POST /api/accounts/refresh strictly rejects raw access_token and session_token in account_id and account_ids", func(t *testing.T) {
		store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, accountGroupsNoopEnv)
		if err != nil {
			t.Fatal(err)
		}
		pool := accounts.NewPoolFromRaw([]map[string]any{
			{"id": "acc-cg-opaque", "access_token": "raw-cg-access-secret-1", "refresh_token": "rt-cg-1", "source_type": "web", "status": "正常"},
			{"id": "acc-viv-opaque", "session_token": "raw-viv-session-secret-2", "source_type": "vivify", "status": "正常"},
		}, accounts.PoolConfig{Concurrency: 2})
		provider := &countingRefreshProvider{}
		refresher := &accounts.TokenRefresher{
			Pool: pool,
			RefresherFor: func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool) {
				return provider, true
			},
		}
		handler := NewWithOptions(Options{
			Config:         store,
			Logger:         observability.NewLogger(nil),
			Calls:          observability.NewCallRecorder(),
			Storage:        storage.Memory{},
			Channels:       channels.Default(),
			Accounts:       pool,
			TokenRefresher: refresher,
		})

		// 1. 传裸 access_token 或 session_token 到 account_id：严格 404，0 上游调用，绝不回显凭据
		for _, rawCred := range []string{"raw-cg-access-secret-1", "raw-viv-session-secret-2"} {
			rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/refresh", "test-auth",
				`{"account_id":"`+rawCred+`"}`)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("refresh with raw credential %q in account_id status=%d body=%s, want 404", rawCred, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), rawCred) {
				t.Fatalf("refresh error response leaked raw credential %q: %s", rawCred, rec.Body.String())
			}
		}

		// 2. 传裸 access_token 与 session_token 到 account_ids：绝不命中任何账号（total=0, updated=0, 0 上游调用）
		recBatch := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/refresh", "test-auth",
			`{"account_ids":["raw-cg-access-secret-1","raw-viv-session-secret-2"]}`)
		if recBatch.Code != http.StatusOK {
			t.Fatalf("batch refresh with raw creds status=%d body=%s, want 200", recBatch.Code, recBatch.Body.String())
		}
		if strings.Contains(recBatch.Body.String(), "raw-cg-access-secret-1") || strings.Contains(recBatch.Body.String(), "raw-viv-session-secret-2") {
			t.Fatalf("batch refresh response leaked raw credentials: %s", recBatch.Body.String())
		}
		batchPayload := decodeAuthResult(t, recBatch)
		if batchPayload["total"] != float64(0) || batchPayload["updated"] != float64(0) {
			t.Fatalf("batch refresh with raw creds must hit 0 accounts, got %#v", batchPayload)
		}
		if got := provider.calls.Load(); got != 0 {
			t.Fatalf("raw credentials in refresh must trigger 0 upstream calls, got %d", got)
		}

		// 3. 混合合法不透明 ID 与裸凭据：仅命中合法不透明 ID（1 次上游调用）
		recMixed := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/refresh", "test-auth",
			`{"account_ids":["acc-viv-opaque","raw-cg-access-secret-1"]}`)
		if recMixed.Code != http.StatusOK {
			t.Fatalf("mixed batch refresh status=%d body=%s", recMixed.Code, recMixed.Body.String())
		}
		mixedPayload := decodeAuthResult(t, recMixed)
		if mixedPayload["total"] != float64(1) || mixedPayload["updated"] != float64(1) {
			t.Fatalf("mixed batch refresh expected total=1 updated=1, got %#v", mixedPayload)
		}
		if got := provider.calls.Load(); got != 1 {
			t.Fatalf("mixed batch refresh expected 1 upstream call, got %d", got)
		}

		// 4. 顺带验证纯内存号池分支的 POST /api/accounts/{id}/clear-cooldown 也拒绝裸凭据
		for _, rawCred := range []string{"raw-cg-access-secret-1", "raw-viv-session-secret-2"} {
			recCC := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/"+rawCred+"/clear-cooldown", "test-auth", `{}`)
			if recCC.Code != http.StatusNotFound {
				t.Fatalf("pool-only clear-cooldown with raw cred %q status=%d body=%s, want 404", rawCred, recCC.Code, recCC.Body.String())
			}
		}
	})
}

func TestF2CompatHTTP_DirectProxyRoundTripAndEgressVerification(t *testing.T) {
	ctx := context.Background()
	upstream := testkit.NewMockUpstream(t)
	upstream.Handle(http.MethodGet, "/check", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mockProxy := testkit.NewMockProxy(t, "u", "p")
	tr := transport.NewGoTransport(transport.GoTransportOptions{DialTimeout: 2 * time.Second})
	t.Cleanup(func() { _ = tr.Close() })

	rawCfg := map[string]any{
		"auth-key": "test-auth",
		"proxy":    mockProxy.ProxyURL(),
		"proxy_groups": []any{
			map[string]any{
				"id":       "east",
				"name":     "East",
				"enabled":  true,
				"strategy": "round_robin",
				"nodes": []any{
					map[string]any{"id": "n1", "name": "N1", "url": mockProxy.ProxyURL(), "enabled": true},
				},
			},
			map[string]any{
				"id":       "dead",
				"name":     "Dead",
				"enabled":  false,
				"strategy": "round_robin",
				"nodes": []any{
					map[string]any{"id": "n0", "name": "N0", "url": mockProxy.ProxyURL(), "enabled": false},
				},
			},
		},
	}

	runHTTPProxySuite := func(t *testing.T, handler http.Handler, reg *proxy.GroupRegistry) {
		// 1. POST /api/account-groups 创建直连组与代理组，并切换代理组 -> direct 验证 proxy_group_id 清理
		rec := authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth",
			`{"id":"grp-direct","name":"Direct Group","proxy":"group:east","enabled":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("create grp-direct initial status=%d body=%s", rec.Code, rec.Body.String())
		}
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth",
			`{"id":"grp-direct","name":"Direct Group","proxy":"DIRECT","enabled":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("update grp-direct -> DIRECT status=%d body=%s", rec.Code, rec.Body.String())
		}
		grpPayload := decodeAuthResult(t, rec)
		savedGroup := grpPayload["group"].(map[string]any)
		if savedGroup["proxy"] != proxy.SourceDirect {
			t.Fatalf("saved group proxy=%#v, want direct", savedGroup["proxy"])
		}
		if cleanString(savedGroup["proxy_group_id"]) != "" {
			t.Fatalf("saved group must clear stale proxy_group_id, got %#v", savedGroup["proxy_group_id"])
		}

		// 创建绑代理的组与绑失效代理的组
		for _, body := range []string{
			`{"id":"grp-proxied","name":"Proxied Group","proxy":"group:east","enabled":true}`,
			`{"id":"grp-dead","name":"Dead Group","proxy":"group:dead","enabled":true}`,
		} {
			rec = authUsersRequest(t, handler, http.MethodPost, "/api/account-groups", "test-auth", body)
			if rec.Code != http.StatusOK {
				t.Fatalf("create group %s status=%d body=%s", body, rec.Code, rec.Body.String())
			}
		}

		// 回读 GET /api/account-groups 验证 grp-direct 为 "direct" 且 proxy_group_id 为 ""
		getGrps := authUsersRequest(t, handler, http.MethodGet, "/api/account-groups", "test-auth", "")
		if getGrps.Code != http.StatusOK {
			t.Fatalf("GET /api/account-groups status=%d", getGrps.Code)
		}
		foundDirect := false
		for _, gAny := range decodeAuthResult(t, getGrps)["groups"].([]any) {
			g := gAny.(map[string]any)
			if g["id"] == "grp-direct" {
				foundDirect = true
				if g["proxy"] != proxy.SourceDirect || g["proxy_group_id"] != "" {
					t.Fatalf("GET /api/account-groups grp-direct mismatch: %#v", g)
				}
			}
		}
		if !foundDirect {
			t.Fatal("grp-direct missing in GET /api/account-groups")
		}

		// 2. POST /api/accounts 创建带 "DIRECT"、留空继承的账号
		rec = authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", `{
			"accounts": [
				{"id":"acc-d","access_token":"tok-p-1","source_type":"web","group_id":"grp-proxied","proxy":"DIRECT"},
				{"id":"acc-p","access_token":"tok-p-2","source_type":"web","group_id":"grp-proxied","proxy":""},
				{"id":"acc-gd","access_token":"tok-p-3","source_type":"web","group_id":"grp-direct","proxy":""},
				{"id":"acc-dead","access_token":"tok-p-4","source_type":"web","group_id":"grp-dead","proxy":""}
			],
			"refresh": false,
			"return_items": true
		}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/accounts with direct proxy status=%d body=%s", rec.Code, rec.Body.String())
		}

		// 回读 GET /api/accounts 验证 acc-d 保持 "direct"
		listRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/accounts status=%d", listRec.Code)
		}
		accMap := map[string]map[string]any{}
		for _, itemAny := range decodeAuthResult(t, listRec)["items"].([]any) {
			m := itemAny.(map[string]any)
			accMap[cleanString(m["id"])] = m
		}
		if accMap["acc-d"]["proxy"] != proxy.SourceDirect {
			t.Fatalf("GET /api/accounts acc-d proxy=%#v, want direct", accMap["acc-d"]["proxy"])
		}

		// 3. POST /api/accounts/update 切 direct -> 自定义代理 -> DIRECT -> 空继承
		for _, tc := range []struct {
			proxyIn   string
			wantProxy string
		}{
			{"http://u:secret@127.0.0.1:8080", "http://[REDACTED]@127.0.0.1:8080"},
			{"DIRECT", proxy.SourceDirect},
			{"", ""},
			{"direct", proxy.SourceDirect},
		} {
			updRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
				`{"account_id":"acc-d","proxy":"`+tc.proxyIn+`"}`)
			if updRec.Code != http.StatusOK {
				t.Fatalf("update proxy=%q status=%d body=%s", tc.proxyIn, updRec.Code, updRec.Body.String())
			}
			got := cleanString(decodeAuthResult(t, updRec)["item"].(map[string]any)["proxy"])
			if got != tc.wantProxy {
				t.Fatalf("update proxy=%q got=%q, want %q", tc.proxyIn, got, tc.wantProxy)
			}
		}

		// 4. 实测 proxy.Resolver + GoTransport + MockProxy 出口往返
		resolver := proxy.NewResolver(reg, proxy.NewSelector(nil, nil))
		callEgress := func(accountProxy, groupID, explicit string) error {
			prof := resolver.Resolve(proxy.ResolveOptions{
				Account:  proxy.AccountRef{Proxy: accountProxy, GroupID: groupID},
				Explicit: explicit,
				Upstream: true,
			})
			proxyURL, requireProxy, err := prof.TransportProxy()
			if err != nil {
				return err
			}
			resp, err := tr.Do(ctx, transport.Request{
				Method:       http.MethodGet,
				URL:          upstream.BaseURL() + "/check",
				Proxy:        proxyURL,
				RequireProxy: requireProxy,
				Timeout:      3 * time.Second,
			})
			if err != nil {
				return err
			}
			if resp.Status != http.StatusOK {
				return errors.New("unexpected upstream status")
			}
			return nil
		}

		// 4a. acc-d (proxy="direct", group="grp-proxied") → 走直连，不经 MockProxy
		mockProxy.SetAvailable(true)
		mockProxy.Reset()
		upstream.Reset()
		if err := callEgress(proxy.SourceDirect, "grp-proxied", ""); err != nil {
			t.Fatalf("acc-d direct egress failed: %v", err)
		}
		if len(mockProxy.Records()) != 0 || len(upstream.Records()) != 1 {
			t.Fatalf("acc-d must bypass MockProxy: proxy=%d upstream=%d", len(mockProxy.Records()), len(upstream.Records()))
		}

		// 4b. acc-p (proxy="", group="grp-proxied") → 走 MockProxy；MockProxy 不可用时零直连泄露
		mockProxy.Reset()
		upstream.Reset()
		if err := callEgress("", "grp-proxied", ""); err != nil {
			t.Fatalf("acc-p proxied egress failed: %v", err)
		}
		if len(mockProxy.Records()) != 1 || len(upstream.Records()) != 1 {
			t.Fatalf("acc-p must go through MockProxy: proxy=%d upstream=%d", len(mockProxy.Records()), len(upstream.Records()))
		}
		mockProxy.SetAvailable(false)
		upstream.Reset()
		if err := callEgress("", "grp-proxied", ""); err == nil {
			t.Fatal("acc-p must fail when MockProxy unavailable")
		}
		if len(upstream.Records()) != 0 {
			t.Fatalf("acc-p leaked directly to upstream on proxy failure!")
		}
		mockProxy.SetAvailable(true)

		// 4c. acc-gd (proxy="", group="grp-direct") → 走直连
		mockProxy.Reset()
		upstream.Reset()
		if err := callEgress("", "grp-direct", ""); err != nil {
			t.Fatalf("acc-gd group direct egress failed: %v", err)
		}
		if len(mockProxy.Records()) != 0 || len(upstream.Records()) != 1 {
			t.Fatalf("acc-gd must bypass default MockProxy: proxy=%d upstream=%d", len(mockProxy.Records()), len(upstream.Records()))
		}

		// 4d. acc-dead (proxy="", group="grp-dead")：下层级 explicit=direct 不能绕过（仅走默认代理）；
		// 当默认代理设为 direct 时，直接 fail-closed 返回 ErrProxyUnavailable（0 直连泄露）。
		mockProxy.Reset()
		upstream.Reset()
		if err := callEgress("", "grp-dead", proxy.SourceDirect); err != nil {
			t.Fatalf("acc-dead with valid default proxy fallback err=%v", err)
		}
		if len(mockProxy.Records()) != 1 {
			t.Fatalf("acc-dead must not bypass to explicit=direct when valid default proxy exists: proxy=%d", len(mockProxy.Records()))
		}

		prevDefault := reg.DefaultReference()
		reg.SetDefaultReference(proxy.SourceDirect)
		upstream.Reset()
		errDead := callEgress("", "grp-dead", proxy.SourceDirect)
		reg.SetDefaultReference(prevDefault)
		if !errors.Is(errDead, proxy.ErrProxyUnavailable) {
			t.Fatalf("acc-dead with default=direct err=%v, want ErrProxyUnavailable", errDead)
		}
		if len(upstream.Records()) != 0 {
			t.Fatalf("acc-dead with default=direct leaked directly to upstream!")
		}
	}

	t.Run("JSON backend", func(t *testing.T) {
		cfgBytes, _ := json.Marshal(rawCfg)
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: accountGroupsNoopEnv})
		if err != nil {
			t.Fatal(err)
		}
		writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
		accountsPath, _, _ := writer.Paths()
		reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
		reg := proxy.LoadGroupRegistry(store.Raw())
		pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{Concurrency: 2})
		domain := accounts.NewAccountsDomain(store, writer, accountsPath, reg, pool)
		domain.SetChannelRegistry(channels.Default())
		h := NewWithOptions(Options{
			Config:        store,
			Logger:        observability.NewLogger(nil),
			Calls:         observability.NewCallRecorder(),
			Storage:       reader,
			Channels:      channels.Default(),
			AccountsRepo:  accounts.NewAccountsRepository(domain),
			AccountGroups: accounts.FromAccountDomain(domain),
			Proxy:         reg,
			Accounts:      pool,
		})
		runHTTPProxySuite(t, h, reg)
	})

	t.Run("SQL backend", func(t *testing.T) {
		h, _, reg, _ := newF2SQLAccountsServer(t, rawCfg, nil, time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
		runHTTPProxySuite(t, h, reg)
	})
}

// TestAccountsListGenerationAndNotesUpdate_JSONAndSQL 验证：
//  1. GET /api/accounts 返回同快照 accounts 域 generation；
//  2. POST /api/accounts/update 支持更新与清空 notes 字段并持久化回读；
//  3. 基于 GET /api/accounts 返回的 generation 进行 expected_generation 并发校验（匹配成功、过期 409）。
func TestAccountsListGenerationAndNotesUpdate_JSONAndSQL(t *testing.T) {
	runSuite := func(t *testing.T, handler http.Handler) {
		t.Helper()
		// 1. 初始列表包含 generation（非负整数）
		initList := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
		if initList.Code != http.StatusOK {
			t.Fatalf("initial GET /api/accounts status=%d body=%s", initList.Code, initList.Body.String())
		}
		initBody := decodeAuthResult(t, initList)
		initGenVal, hasGen := initBody["generation"]
		if !hasGen {
			t.Fatalf("GET /api/accounts missing generation field: %#v", initBody)
		}
		initGen := uint64(initGenVal.(float64))

		// 2. 创建账号推进 generation，随后回读 GET /api/accounts 拿到最新 generation
		createRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts", "test-auth", `{
			"accounts": [
				{"id":"acc-notes-1","access_token":"tok-notes-1","source_type":"web","notes":"初始备注"}
			],
			"refresh": false,
			"return_items": true
		}`)
		if createRec.Code != http.StatusOK {
			t.Fatalf("POST /api/accounts status=%d body=%s", createRec.Code, createRec.Body.String())
		}
		afterCreate := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
		if afterCreate.Code != http.StatusOK {
			t.Fatalf("GET /api/accounts after create status=%d body=%s", afterCreate.Code, afterCreate.Body.String())
		}
		afterCreateBody := decodeAuthResult(t, afterCreate)
		genAfterCreate := uint64(afterCreateBody["generation"].(float64))
		if genAfterCreate <= initGen {
			t.Fatalf("generation did not advance after create: init=%d after=%d", initGen, genAfterCreate)
		}

		// 3. 使用当前 generation 更新 notes
		updRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			fmt.Sprintf(`{"account_id":"acc-notes-1","notes":"  VIP 主力号  ","expected_generation":%d}`, genAfterCreate))
		if updRec.Code != http.StatusOK {
			t.Fatalf("update notes status=%d body=%s", updRec.Code, updRec.Body.String())
		}
		updBody := decodeAuthResult(t, updRec)
		updItem, _ := updBody["item"].(map[string]any)
		if updItem == nil || updItem["notes"] != "VIP 主力号" {
			t.Fatalf("updated item notes=%#v, want VIP 主力号", updItem)
		}
		genAfterUpdate := uint64(updBody["generation"].(float64))
		if genAfterUpdate <= genAfterCreate {
			t.Fatalf("generation did not advance after notes update: before=%d after=%d", genAfterCreate, genAfterUpdate)
		}

		// 4. 过期 expected_generation 必须 409 generation_conflict
		staleRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			fmt.Sprintf(`{"account_id":"acc-notes-1","notes":"stale","expected_generation":%d}`, genAfterCreate))
		if staleRec.Code != http.StatusConflict {
			t.Fatalf("stale update status=%d body=%s, want 409", staleRec.Code, staleRec.Body.String())
		}

		// 5. GET /api/accounts 回读确认持久化新 notes 与最新 generation
		listAfterUpdate := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
		if listAfterUpdate.Code != http.StatusOK {
			t.Fatalf("GET /api/accounts after update status=%d body=%s", listAfterUpdate.Code, listAfterUpdate.Body.String())
		}
		listAfterUpdateBody := decodeAuthResult(t, listAfterUpdate)
		if gotGen := uint64(listAfterUpdateBody["generation"].(float64)); gotGen != genAfterUpdate {
			t.Fatalf("GET /api/accounts generation=%d, want %d", gotGen, genAfterUpdate)
		}
		listedItems := listAfterUpdateBody["items"].([]any)
		if len(listedItems) != 1 || listedItems[0].(map[string]any)["notes"] != "VIP 主力号" {
			t.Fatalf("GET /api/accounts items=%#v, want notes=VIP 主力号", listedItems)
		}

		// 6. 传入空串清空 notes 并回读确认已清空
		clearRec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/update", "test-auth",
			fmt.Sprintf(`{"account_id":"acc-notes-1","notes":"","expected_generation":%d}`, genAfterUpdate))
		if clearRec.Code != http.StatusOK {
			t.Fatalf("clear notes status=%d body=%s", clearRec.Code, clearRec.Body.String())
		}
		clearBody := decodeAuthResult(t, clearRec)
		clearItem, _ := clearBody["item"].(map[string]any)
		if cleanString(clearItem["notes"]) != "" {
			t.Fatalf("cleared item notes=%#v, want empty", clearItem["notes"])
		}
		listAfterClear := authUsersRequest(t, handler, http.MethodGet, "/api/accounts", "test-auth", "")
		if listAfterClear.Code != http.StatusOK {
			t.Fatalf("GET /api/accounts after clear status=%d", listAfterClear.Code)
		}
		afterClearItems := decodeAuthResult(t, listAfterClear)["items"].([]any)
		if len(afterClearItems) != 1 || cleanString(afterClearItems[0].(map[string]any)["notes"]) != "" {
			t.Fatalf("GET /api/accounts after clear notes=%#v, want empty", afterClearItems)
		}
	}

	rawCfg := map[string]any{"auth-key": "test-auth"}
	t.Run("JSON backend", func(t *testing.T) {
		cfgBytes, _ := json.Marshal(rawCfg)
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: accountGroupsNoopEnv})
		if err != nil {
			t.Fatal(err)
		}
		writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
		accountsPath, _, _ := writer.Paths()
		reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
		reg := proxy.LoadGroupRegistry(store.Raw())
		pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{Concurrency: 2})
		domain := accounts.NewAccountsDomain(store, writer, accountsPath, reg, pool)
		domain.SetChannelRegistry(channels.Default())
		h := NewWithOptions(Options{
			Config:        store,
			Logger:        observability.NewLogger(nil),
			Calls:         observability.NewCallRecorder(),
			Storage:       reader,
			Channels:      channels.Default(),
			AccountsRepo:  accounts.NewAccountsRepository(domain),
			AccountGroups: accounts.FromAccountDomain(domain),
			Proxy:         reg,
			Accounts:      pool,
		})
		runSuite(t, h)
	})

	t.Run("SQL backend", func(t *testing.T) {
		h, _, _, _ := newF2SQLAccountsServer(t, rawCfg, nil, time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
		runSuite(t, h)
	})
}
