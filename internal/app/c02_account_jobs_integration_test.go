package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func doC02JSON(t *testing.T, application *App, sess appAdminSession, method, path string, bodyObj any) *httptest.ResponseRecorder {
	t.Helper()
	var bodyStr string
	if bodyObj != nil {
		raw, err := json.Marshal(bodyObj)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		bodyStr = string(raw)
	}
	req := sess.newRequest(method, path, bodyStr)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	return rec
}

func waitC02AppOpTerminal(t *testing.T, application *App, sess appAdminSession, opID string, timeout time.Duration) ops.OperationHeader {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rec := doC02JSON(t, application, sess, http.MethodGet, "/api/admin-operations/"+opID, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/admin-operations/%s = %d %s", opID, rec.Code, rec.Body.String())
		}
		var payload struct {
			Operation ops.OperationHeader `json:"operation"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode op detail: %v", err)
		}
		if !payload.Operation.Counts.Conserved() {
			t.Fatalf("operation %s counts not conserved: %+v", opID, payload.Operation.Counts)
		}
		if ops.IsTerminalOpStatus(payload.Operation.Status) {
			return payload.Operation
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("operation %s did not reach terminal status within %v", opID, timeout)
	return ops.OperationHeader{}
}

func bootstrapFreshC02App(t *testing.T, root, adminPass string) (*App, appAdminSession) {
	t.Helper()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")
	noEnv := func(string) (string, bool) { return "", false }

	application, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Env:        noEnv,
	})
	if err != nil {
		t.Fatalf("app.New fresh: %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	setupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup", strings.NewReader(fmt.Sprintf(`{
		"admin_password": %q,
		"confirm_password": %q,
		"database": {"backend": "sqlite"}
	}`, adminPass, adminPass)))
	setupReq.Host = "127.0.0.1"
	setupReq.Header.Set("Origin", "http://127.0.0.1")
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", setupRec.Code, setupRec.Body.String())
	}
	sess := loginAppAdmin(t, application, adminPass)
	return application, sess
}

func TestC02App_ProductionWiringPreviewSubmitProbeParallelCancelAndAllActions(t *testing.T) {
	root := t.TempDir()
	adminPass := "c02-e2e-admin-pass-2026"
	application, sess := bootstrapFreshC02App(t, root, adminPass)

	if application.OpsStore == nil || application.AccountJobs == nil {
		t.Fatalf("expected hot-activated OpsStore & AccountJobs, got ops=%v jobs=%v", application.OpsStore, application.AccountJobs)
	}

	// 启动本地代理（好代理 + 不可用代理）与本地模拟上游（零真实外部网络）。
	proxyPass := "c02_proxy_secret_pass_991"
	goodProxy := testkit.NewMockProxy(t, "c02_user", proxyPass)
	deadProxy := testkit.NewMockProxy(t, "dead_user", "dead_secret")
	deadProxy.SetAvailable(false)

	upstream := testkit.NewMockUpstream(t)

	tokA1 := "tok_c02_group_a_1_secret"
	tokA2 := "tok_c02_group_a_2_secret"
	tokP1 := "tok_c02_group_p_1_secret"
	tokP2 := "tok_c02_group_p_2_secret"
	tokDead := "tok_c02_dead_proxy_secret"
	tokDis := "tok_c02_disabled_secret"
	rtP1 := "rt_c02_group_p_1_refresh_secret"
	tokP1Fresh := "tok_c02_group_p_1_fresh_secret"

	var (
		hitMu       sync.Mutex
		probedToks  []string
		slowGateOn  atomic.Bool
		slowEntered = make(chan string, 10)
		slowRelease = make(chan struct{})
		oauthHits   atomic.Int32
	)

	upstream.Handle(http.MethodGet, chatgpt.UserInfoPath, func(w http.ResponseWriter, r *http.Request) {
		authHdr := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		hitMu.Lock()
		probedToks = append(probedToks, authHdr)
		hitMu.Unlock()

		// 当测试并行调度与取消时，阻塞 group-a 的上游探活响应，放行 group-p 快速完成。
		if slowGateOn.Load() && (authHdr == tokA1 || authHdr == tokA2) {
			select {
			case slowEntered <- authHdr:
			default:
			}
			select {
			case <-slowRelease:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"user-c02","email":"c02@example.test"}`))
	})

	upstream.Handle(http.MethodPost, chatgpt.ConversationInitPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"limits_progress":[{"feature_name":"image_gen","remaining":12,"reset_after":"2026-12-31T00:00:00Z"}]}`))
	})

	upstream.Handle(http.MethodPost, "/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		oauthHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  tokP1Fresh,
			"refresh_token": rtP1,
			"expires_in":    3600,
		})
	})

	// 配置代理组与 ChatGPT 渠道指向本地 MockUpstream。
	for _, pg := range []map[string]any{
		{
			"id": "pg-good", "name": "Good Proxy", "strategy": "round_robin", "enabled": true,
			"nodes": []map[string]any{{"id": "n-good", "name": "Good", "url": goodProxy.ProxyURL(), "enabled": true}},
		},
		{
			"id": "pg-dead", "name": "Dead Proxy", "strategy": "round_robin", "enabled": true,
			"nodes": []map[string]any{{"id": "n-dead", "name": "Dead", "url": deadProxy.ProxyURL(), "enabled": true}},
		},
	} {
		if rec := doC02JSON(t, application, sess, http.MethodPost, "/api/proxy/groups", pg); rec.Code != http.StatusOK {
			t.Fatalf("POST /api/proxy/groups = %d %s", rec.Code, rec.Body.String())
		}
	}

	if rec := doC02JSON(t, application, sess, http.MethodPost, "/api/settings", map[string]any{
		"proxy": "group:pg-good",
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":         true,
				"base_url":        upstream.BaseURL(),
				"oauth_token_url": upstream.BaseURL() + "/oauth/token",
			},
		},
	}); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings = %d %s", rec.Code, rec.Body.String())
	}

	for _, grp := range []map[string]any{
		{"id": "group-a", "name": "Group A", "enabled": true, "proxy": "group:pg-good"},
		{"id": "group-p", "name": "Group P", "enabled": true, "proxy": "group:pg-good"},
		{"id": "group-dead", "name": "Group Dead", "enabled": true, "proxy": "group:pg-dead"},
		{"id": "group-target", "name": "Group Target", "enabled": true, "proxy": "group:pg-good"},
	} {
		if rec := doC02JSON(t, application, sess, http.MethodPost, "/api/account-groups", grp); rec.Code != http.StatusOK {
			t.Fatalf("POST /api/account-groups = %d %s", rec.Code, rec.Body.String())
		}
	}

	if rec := doC02JSON(t, application, sess, http.MethodPost, "/api/accounts", map[string]any{
		"accounts": []map[string]any{
			{"account_id": "acc-a1", "access_token": tokA1, "email": "a1@example.test", "source_type": "web", "status": "正常", "group_id": "group-a", "quota": 1},
			{"account_id": "acc-a2", "access_token": tokA2, "email": "a2@example.test", "source_type": "web", "status": "正常", "group_id": "group-a", "quota": 1},
			{"account_id": "acc-p1", "access_token": tokP1, "refresh_token": rtP1, "email": "p1@example.test", "source_type": "web", "status": "正常", "group_id": "group-p", "quota": 1},
			{"account_id": "acc-p2", "access_token": tokP2, "email": "p2@example.test", "source_type": "web", "status": "正常", "group_id": "group-p", "quota": 1},
			{"account_id": "acc-dead", "access_token": tokDead, "email": "dead@example.test", "source_type": "web", "status": "正常", "group_id": "group-dead", "quota": 1},
			{"account_id": "acc-dis", "access_token": tokDis, "email": "dis@example.test", "source_type": "web", "status": "禁用", "group_id": "group-p", "quota": 1},
		},
		"refresh":      false,
		"return_items": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d %s", rec.Code, rec.Body.String())
	}

	previewAndSubmit := func(action string, scope ops.AccountScope, params ops.AccountJobParams, idem string) (ops.AccountJobPreviewResult, ops.OperationHeader) {
		t.Helper()
		pRec := doC02JSON(t, application, sess, http.MethodPost, "/api/account-jobs/preview", ops.AccountJobPreviewRequest{
			Action: action, Scope: scope, Params: params,
		})
		if pRec.Code != http.StatusOK {
			t.Fatalf("preview %s = %d %s", action, pRec.Code, pRec.Body.String())
		}
		var prev ops.AccountJobPreviewResult
		if err := json.Unmarshal(pRec.Body.Bytes(), &prev); err != nil {
			t.Fatalf("decode preview %s: %v", action, err)
		}
		gen := prev.AccountsGeneration
		sRec := doC02JSON(t, application, sess, http.MethodPost, "/api/account-jobs", ops.AccountJobSubmitRequest{
			Action:             action,
			Scope:              scope,
			Params:             params,
			ExpectedGeneration: &gen,
			PreviewDigest:      prev.PreviewDigest,
			IdempotencyKey:     idem,
		})
		if sRec.Code != http.StatusAccepted {
			t.Fatalf("submit %s = %d %s, want 202", action, sRec.Code, sRec.Body.String())
		}
		var sub struct {
			Operation ops.OperationHeader `json:"operation"`
		}
		if err := json.Unmarshal(sRec.Body.Bytes(), &sub); err != nil {
			t.Fatalf("decode submit %s: %v", action, err)
		}
		return prev, sub.Operation
	}

	// 1. 精确筛选探活 group-p（含 2 正常 + 1 禁用）：只触达 p1/p2，全部经过 MockProxy，非目标 0 触达。
	goodProxy.Reset()
	upstream.Reset()
	prevP, opP := previewAndSubmit(ops.AccountActionProbe, ops.AccountScope{
		Kind:   ops.ScopeKindFilter,
		Filter: map[string]any{"group_id": "group-p"},
	}, ops.AccountJobParams{}, "e2e-probe-p")
	if prevP.MatchedCount != 3 || prevP.EligibleCount != 2 || prevP.SkippedCount != 1 {
		t.Fatalf("group-p preview mismatch: %+v", prevP)
	}
	termP := waitC02AppOpTerminal(t, application, sess, opP.OperationID, 10*time.Second)
	if termP.Status != ops.OpStatusSucceeded || termP.Counts.Succeeded != 2 || termP.Counts.Skipped != 1 {
		t.Fatalf("group-p probe terminal mismatch: %+v", termP)
	}
	if len(goodProxy.Records()) == 0 {
		t.Fatal("expected group-p probes to traverse MockProxy, got 0 proxy records")
	}
	hitMu.Lock()
	gotToks := append([]string(nil), probedToks...)
	probedToks = nil
	hitMu.Unlock()
	sort.Strings(gotToks)
	if strings.Join(gotToks, ",") != tokP1+","+tokP2 {
		t.Fatalf("probed tokens = %v, want exact [%s, %s]", gotToks, tokP1, tokP2)
	}

	// 2. 强制代理零直连回退：探活绑定 deadProxy 的 acc-dead，必须失败且 MockUpstream 收到 0 请求！
	upstream.Reset()
	_, opDead := previewAndSubmit(ops.AccountActionProbe, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-dead",
	}, ops.AccountJobParams{}, "e2e-probe-dead")
	termDead := waitC02AppOpTerminal(t, application, sess, opDead.OperationID, 10*time.Second)
	if termDead.Status != ops.OpStatusFailed || termDead.Counts.Failed != 1 {
		t.Fatalf("dead proxy probe terminal = %+v, want failed(1)", termDead)
	}
	if upstream.Count() != 0 {
		t.Fatalf("dead proxy MUST NOT fall back direct to upstream: upstream hits = %d", upstream.Count())
	}

	// 3. 并行作业公平调度与定向取消：Job A（group-a 阻塞）与 Job P（group-p 快速）并发，P 先完成，取消 A 不影响 P。
	slowGateOn.Store(true)
	_, opSlowA := previewAndSubmit(ops.AccountActionProbe, ops.AccountScope{
		Kind:   ops.ScopeKindFilter,
		Filter: map[string]any{"group_id": "group-a"},
	}, ops.AccountJobParams{}, "e2e-parallel-a")
	select {
	case <-slowEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Job A to enter upstream probe")
	}

	_, opFastP := previewAndSubmit(ops.AccountActionProbe, ops.AccountScope{
		Kind:   ops.ScopeKindFilter,
		Filter: map[string]any{"group_id": "group-p"},
	}, ops.AccountJobParams{}, "e2e-parallel-p")
	termFastP := waitC02AppOpTerminal(t, application, sess, opFastP.OperationID, 10*time.Second)
	if termFastP.Status != ops.OpStatusSucceeded || termFastP.Counts.Succeeded != 2 {
		t.Fatalf("Job P must finish while Job A is blocked: %+v", termFastP)
	}

	cancelRec := doC02JSON(t, application, sess, http.MethodPost, "/api/admin-operations/"+opSlowA.OperationID+"/cancel", map[string]any{})
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("cancel Job A = %d %s", cancelRec.Code, cancelRec.Body.String())
	}
	slowGateOn.Store(false)
	close(slowRelease)
	termSlowA := waitC02AppOpTerminal(t, application, sess, opSlowA.OperationID, 10*time.Second)
	if termSlowA.Status != ops.OpStatusCancelled || !termSlowA.Counts.Conserved() {
		t.Fatalf("Job A terminal = %+v, want cancelled with conserved counts", termSlowA)
	}

	// 4. 校验其余真实动作：refresh / disable / enable / group / unbind(__ungrouped__) / delete。
	_, opRef := previewAndSubmit(ops.AccountActionRefresh, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-p1",
	}, ops.AccountJobParams{}, "e2e-refresh-p1")
	termRef := waitC02AppOpTerminal(t, application, sess, opRef.OperationID, 10*time.Second)
	if termRef.Status != ops.OpStatusSucceeded || termRef.Counts.Succeeded != 1 || oauthHits.Load() < 1 {
		t.Fatalf("refresh acc-p1 failed: term=%+v oauthHits=%d", termRef, oauthHits.Load())
	}

	_, opDis := previewAndSubmit(ops.AccountActionDisable, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-p2",
	}, ops.AccountJobParams{}, "e2e-disable-p2")
	if term := waitC02AppOpTerminal(t, application, sess, opDis.OperationID, 5*time.Second); term.Status != ops.OpStatusSucceeded {
		t.Fatalf("disable acc-p2 = %+v", term)
	}
	_, opEn := previewAndSubmit(ops.AccountActionEnable, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-p2",
	}, ops.AccountJobParams{}, "e2e-enable-p2")
	if term := waitC02AppOpTerminal(t, application, sess, opEn.OperationID, 5*time.Second); term.Status != ops.OpStatusSucceeded {
		t.Fatalf("enable acc-p2 = %+v", term)
	}

	_, opGrp := previewAndSubmit(ops.AccountActionGroup, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-p2",
	}, ops.AccountJobParams{GroupID: "group-target"}, "e2e-group-p2")
	if term := waitC02AppOpTerminal(t, application, sess, opGrp.OperationID, 5*time.Second); term.Status != ops.OpStatusSucceeded {
		t.Fatalf("group acc-p2 = %+v", term)
	}
	if snap, ok := application.Accounts.GetAccountByStrictID("acc-p2"); !ok || snap.Fields["group_id"] != "group-target" {
		t.Fatalf("acc-p2 group not updated in pool: ok=%v group=%v", ok, snap.Fields["group_id"])
	}

	_, opUnbind := previewAndSubmit(ops.AccountActionGroup, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-p2",
	}, ops.AccountJobParams{GroupID: "__ungrouped__"}, "e2e-unbind-p2")
	if term := waitC02AppOpTerminal(t, application, sess, opUnbind.OperationID, 5*time.Second); term.Status != ops.OpStatusSucceeded {
		t.Fatalf("unbind acc-p2 = %+v", term)
	}
	if snap, ok := application.Accounts.GetAccountByStrictID("acc-p2"); !ok || strings.TrimSpace(fmt.Sprint(snap.Fields["group_id"])) != "" && snap.Fields["group_id"] != nil {
		t.Fatalf("acc-p2 not unbound in pool: ok=%v group=%v", ok, snap.Fields["group_id"])
	}

	_, opDel := previewAndSubmit(ops.AccountActionDelete, ops.AccountScope{
		Kind:      ops.ScopeKindSingle,
		AccountID: "acc-dead",
	}, ops.AccountJobParams{ConfirmDelete: true}, "e2e-delete-dead")
	if term := waitC02AppOpTerminal(t, application, sess, opDel.OperationID, 5*time.Second); term.Status != ops.OpStatusSucceeded {
		t.Fatalf("delete acc-dead = %+v", term)
	}
	if _, ok := application.Accounts.GetAccountByStrictID("acc-dead"); ok {
		t.Fatal("acc-dead should be removed from pool after delete job")
	}

	// 5. 零凭据泄露核查：管理操作列表与所有详情/明细中严禁出现代理口令、token 或 refresh_token。
	listRec := doC02JSON(t, application, sess, http.MethodGet, "/api/admin-operations?page=1&page_size=50", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list ops = %d %s", listRec.Code, listRec.Body.String())
	}
	allRespText := listRec.Body.String()
	for _, secret := range []string{proxyPass, tokA1, tokP1, tokP1Fresh, rtP1, tokDead, adminPass} {
		if strings.Contains(allRespText, secret) {
			t.Fatalf("admin operations response leaked secret %q", secret)
		}
	}
}

func TestC02App_RestartMarksUnfinishedJobsInterruptedZeroAutoReplay(t *testing.T) {
	root := t.TempDir()
	adminPass := "c02-restart-admin-pass-2026"
	app1, sess1 := bootstrapFreshC02App(t, root, adminPass)

	// 创建账号并向持久化 OpsStore 写入一个模拟进程崩溃前处于 running + queued 态的删除批次。
	if rec := doC02JSON(t, app1, sess1, http.MethodPost, "/api/accounts", map[string]any{
		"accounts": []map[string]any{
			{"account_id": "acc-survive-1", "access_token": "tok_survive_1", "email": "s1@example.test", "source_type": "web", "status": "正常", "quota": 5},
			{"account_id": "acc-survive-2", "access_token": "tok_survive_2", "email": "s2@example.test", "source_type": "web", "status": "正常", "quota": 5},
		},
		"refresh": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("seed accounts: %d %s", rec.Code, rec.Body.String())
	}

	ctx := context.Background()
	unfinished, _, err := app1.OpsStore.CreateBatchOperation(ctx, ops.BatchCreateInput{
		Module:      "accounts",
		Action:      ops.AccountActionDelete,
		ActorType:   "admin",
		ActorID:     "admin",
		TargetType:  "account",
		ScopeKind:   ops.ScopeKindIDs,
		ScopeDigest: "crash-digest",
		CanCancel:   true,
		Summary:     "simulated crash mid-delete",
		Items: []ops.BatchItemInput{
			{TargetType: "account", TargetID: "acc-survive-1", TargetLabel: "s1@example.test", InitialStatus: ops.ItemStatusQueued},
			{TargetType: "account", TargetID: "acc-survive-2", TargetLabel: "s2@example.test", InitialStatus: ops.ItemStatusQueued},
		},
	})
	if err != nil {
		t.Fatalf("CreateBatchOperation: %v", err)
	}
	// 认领第 1 条为 running，第 2 条保留 queued，随后关闭进程模拟异常重启。
	if _, claimed, claimErr := app1.OpsStore.ClaimNextQueuedItem(ctx, unfinished.OperationID); claimErr != nil || !claimed {
		t.Fatalf("ClaimNextQueuedItem: claimed=%v err=%v", claimed, claimErr)
	}
	if err := app1.Close(); err != nil {
		t.Fatalf("app1.Close: %v", err)
	}

	// 同目录冷重启 app2：生产组合根 Start() 必须把历史未终态批次标为 interrupted，未完成分项标为 unknown，且 0 自动重放！
	noEnv := func(string) (string, bool) { return "", false }
	app2, err := New(Options{
		ConfigPath: filepath.Join(root, "config.json"),
		DataDir:    filepath.Join(root, "data"),
		Listen:     "127.0.0.1:0",
		Env:        noEnv,
	})
	if err != nil {
		t.Fatalf("app2 restart failed: %v", err)
	}
	t.Cleanup(func() { _ = app2.Close() })
	sess2 := loginAppAdmin(t, app2, adminPass)

	detailRec := doC02JSON(t, app2, sess2, http.MethodGet, "/api/admin-operations/"+unfinished.OperationID, nil)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET restarted op = %d %s", detailRec.Code, detailRec.Body.String())
	}
	var detail struct {
		Operation ops.OperationHeader `json:"operation"`
	}
	_ = json.Unmarshal(detailRec.Body.Bytes(), &detail)
	if detail.Operation.Status != ops.OpStatusInterrupted || detail.Operation.ReasonCode != "process_interrupted" {
		t.Fatalf("restarted op header = %+v, want status=interrupted reason=process_interrupted", detail.Operation)
	}
	if detail.Operation.Counts.Queued != 0 || detail.Operation.Counts.Running != 0 || detail.Operation.Counts.Unknown != 2 || !detail.Operation.Counts.Conserved() {
		t.Fatalf("restarted op counts = %+v, want unknown=2 queued=0 running=0", detail.Operation.Counts)
	}

	itemsRec := doC02JSON(t, app2, sess2, http.MethodGet, "/api/admin-operations/"+unfinished.OperationID+"/items?only_abnormal=true", nil)
	var itemsRes ops.ListItemsResult
	_ = json.Unmarshal(itemsRec.Body.Bytes(), &itemsRes)
	if itemsRes.Total != 2 || len(itemsRes.Items) != 2 {
		t.Fatalf("restarted op items = %+v, want 2 unknown items", itemsRes)
	}
	for _, it := range itemsRes.Items {
		if it.Status != ops.ItemStatusUnknown {
			t.Fatalf("item %s status = %q, want unknown", it.TargetID, it.Status)
		}
	}

	// 两条目标账号均必须存活（绝不自动重放删除操作）。
	if _, ok := app2.Accounts.GetAccountByStrictID("acc-survive-1"); !ok {
		t.Fatal("acc-survive-1 was unexpectedly deleted on restart")
	}
	if _, ok := app2.Accounts.GetAccountByStrictID("acc-survive-2"); !ok {
		t.Fatal("acc-survive-2 was unexpectedly deleted on restart")
	}
}

func TestC02App_BackupRestoreHooksPauseDrainAndResumeAdminJobs(t *testing.T) {
	root := t.TempDir()
	adminPass := "c02-restore-hooks-pass-2026"
	application, sess := bootstrapFreshC02App(t, root, adminPass)

	// 1. 添加一个账号并创建逻辑备份。
	if rec := doC02JSON(t, application, sess, http.MethodPost, "/api/accounts", map[string]any{
		"accounts": []map[string]any{
			{"account_id": "acc-restore-1", "access_token": "tok_restore_1", "email": "r1@example.test", "source_type": "web", "status": "正常", "quota": 5},
		},
		"refresh": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("seed account: %d %s", rec.Code, rec.Body.String())
	}

	backupRec := doC02JSON(t, application, sess, http.MethodPost, "/api/backups", map[string]any{
		"include_images": false,
	})
	if backupRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups = %d %s", backupRec.Code, backupRec.Body.String())
	}
	var bkResp struct {
		Item struct {
			ID       string `json:"id"`
			FileName string `json:"file_name"`
		} `json:"item"`
	}
	if err := json.Unmarshal(backupRec.Body.Bytes(), &bkResp); err != nil || bkResp.Item.FileName == "" {
		t.Fatalf("decode backup response: %s", backupRec.Body.String())
	}

	// 2. 预检并执行原地覆盖恢复（触发 PauseAndDrainAdminJobs -> Restore -> ResumeAdminJobs）。
	inspectRec := doC02JSON(t, application, sess, http.MethodPost, "/api/backups/inspect", map[string]any{
		"file_name": bkResp.Item.FileName,
	})
	if inspectRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/inspect = %d %s", inspectRec.Code, inspectRec.Body.String())
	}
	var insp struct {
		ArchiveSHA256    string `json:"archive_sha256"`
		TargetInstanceID string `json:"target_instance_id"`
	}
	if err := json.Unmarshal(inspectRec.Body.Bytes(), &insp); err != nil || insp.ArchiveSHA256 == "" {
		t.Fatalf("decode inspect: err=%v body=%s", err, inspectRec.Body.String())
	}

	restoreRec := doC02JSON(t, application, sess, http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":               bkResp.Item.FileName,
		"confirm_overwrite":       true,
		"expected_archive_sha256": insp.ArchiveSHA256,
		"expected_instance_id":    insp.TargetInstanceID,
	})
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/restore = %d %s", restoreRec.Code, restoreRec.Body.String())
	}

	// 3. 恢复结束后，AccountJobs 已通过 ResumeAdminJobs 恢复正常受理，可继续提交新批次并成功执行。
	prevRec := doC02JSON(t, application, sess, http.MethodPost, "/api/account-jobs/preview", ops.AccountJobPreviewRequest{
		Action: ops.AccountActionDisable,
		Scope:  ops.AccountScope{Kind: ops.ScopeKindSingle, AccountID: "acc-restore-1"},
	})
	if prevRec.Code != http.StatusOK {
		t.Fatalf("post-restore preview = %d %s", prevRec.Code, prevRec.Body.String())
	}
	var prev ops.AccountJobPreviewResult
	_ = json.Unmarshal(prevRec.Body.Bytes(), &prev)
	gen := prev.AccountsGeneration
	subRec := doC02JSON(t, application, sess, http.MethodPost, "/api/account-jobs", ops.AccountJobSubmitRequest{
		Action:             ops.AccountActionDisable,
		Scope:              ops.AccountScope{Kind: ops.ScopeKindSingle, AccountID: "acc-restore-1"},
		ExpectedGeneration: &gen,
		PreviewDigest:      prev.PreviewDigest,
	})
	if subRec.Code != http.StatusAccepted {
		t.Fatalf("post-restore submit = %d %s", subRec.Code, subRec.Body.String())
	}
	var sub struct {
		Operation ops.OperationHeader `json:"operation"`
	}
	_ = json.Unmarshal(subRec.Body.Bytes(), &sub)
	term := waitC02AppOpTerminal(t, application, sess, sub.Operation.OperationID, 5*time.Second)
	if term.Status != ops.OpStatusSucceeded || term.Counts.Succeeded != 1 {
		t.Fatalf("post-restore disable terminal = %+v", term)
	}
}

// TestC03BlockedStartupMarksInterruptedBeforePauseAndDrain 验证 WARNING-1：
// 启动期若因 pending_restore 进入 blocked 维护态，仍须先以 process_interrupted 收敛遗留未终态管理操作，
// 再调用 accountJobs.PauseAndDrain，防止历史 running 操作被误标为 paused_for_maintenance 或滞留 running。
func TestC03BlockedStartupMarksInterruptedBeforePauseAndDrain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")
	noEnv := func(string) (string, bool) { return "", false }

	app1, _ := bootstrapFreshC02App(t, root, "c03-blocked-startup-99")
	if app1.OpsStore == nil || app1.SQLStore == nil {
		t.Fatalf("expected OpsStore & SQLStore initialized after setup")
	}

	// 写入一条模拟进程崩溃前未终态的两阶段 sync 操作。
	dangling, err := app1.OpsStore.BeginSyncOperation(ctx, ops.SyncOperationInput{
		Module:  "settings",
		Action:  "settings_update",
		ActorID: "admin",
		Summary: "崩溃前未收敛的配置更新",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(dangling): %v", err)
	}

	// 持久化未完成恢复状态（数据库 + 本地标记文件），使下次启动进入 blocked 分支。
	nowMs := time.Now().UTC().UnixMilli()
	pendingRow := storage.RestoreStateRow{
		ID:          1,
		RestoreID:   "restore_c03_blocked_01",
		State:       storage.RestoreStateVerifying,
		StartedAtMs: nowMs,
		UpdatedAtMs: nowMs,
	}
	if err := app1.SQLStore.DB().Save(&pendingRow).Error; err != nil {
		t.Fatalf("save restore_state row: %v", err)
	}
	markerBytes, _ := json.Marshal(map[string]any{
		"restore_id":    pendingRow.RestoreID,
		"state":         pendingRow.State,
		"started_at_ms": nowMs,
		"updated_at_ms": nowMs,
	})
	if err := os.WriteFile(filepath.Join(dataDir, "restore_state.json"), markerBytes, 0o600); err != nil {
		t.Fatalf("write restore_state.json: %v", err)
	}
	if err := app1.Close(); err != nil {
		t.Fatalf("close app1: %v", err)
	}

	// 重启进入 blocked 维护态。
	app2, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Env:        noEnv,
	})
	if err != nil {
		t.Fatalf("app.New blocked restart: %v", err)
	}
	defer func() { _ = app2.Close() }()

	if app2.OpsStore == nil {
		t.Fatalf("expected OpsStore wired in blocked startup")
	}
	hdr, _, err := app2.OpsStore.GetOperation(ctx, dangling.OperationID)
	if err != nil {
		t.Fatalf("GetOperation(dangling): %v", err)
	}
	if hdr.Status != ops.OpStatusUncertain || hdr.ReasonCode != "process_interrupted" {
		t.Fatalf("blocked startup dangling op = (status=%q, reason=%q), want (uncertain, process_interrupted)",
			hdr.Status, hdr.ReasonCode)
	}
}
