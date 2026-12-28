package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// TestChatGPTRefreshWithoutRefreshTokenSkipsAndZeroOAuthCalls 验证任务 2：
// 当 ChatGPT 账号没有 refresh_token 时，续期直接跳过（RefreshOutcomeSkipped），
// OAuth 上游调用严格为 0 次，updated=0，且不推进 generation 或误写盘。
func TestChatGPTRefreshWithoutRefreshTokenSkipsAndZeroOAuthCalls(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC))
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-no-rt-web", "source_type": "web", "status": StatusNormal, "quota": 5},
		{"access_token": "tok-no-rt-codex", "source_type": "codex", "status": StatusNormal, "quota": 5},
		{"access_token": "tok-with-rt", "refresh_token": "rt-valid-123", "source_type": "web", "status": StatusNormal, "quota": 5},
	}, clock.Now())

	raw, _, err := readAccountsSnapshot(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Reconcile(context.Background(), raw, 0); err != nil {
		t.Fatal(err)
	}

	var oauthCalls atomic.Int32
	refresher := NewTokenRefresher(pool, repo, func(snap AccountSnapshot) (channels.CredentialRefresher, bool) {
		return stubCredRefresher{fn: func(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
			oauthCalls.Add(1)
			return channels.RefreshResult{
				AccessToken:  "tok-refreshed-new",
				RefreshToken: "rt-refreshed-new",
			}, nil
		}}, true
	})
	refresher.Now = clock.Now

	// 1. 无 refresh_token 的 web 账号：OAuth 请求 0 次，outcome=skipped，generation=0。
	resWeb, err := refresher.RefreshAccount(context.Background(), "tok-no-rt-web")
	if err != nil {
		t.Fatalf("RefreshAccount web without rt err = %v", err)
	}
	if resWeb.Outcome != RefreshOutcomeSkipped {
		t.Fatalf("expected RefreshOutcomeSkipped, got %+v", resWeb)
	}
	if oauthCalls.Load() != 0 {
		t.Fatalf("expected 0 OAuth calls when refresh_token missing, got %d", oauthCalls.Load())
	}
	if repo.Generation() != 0 {
		t.Fatalf("skipped refresh must not advance generation, got %d", repo.Generation())
	}

	// 2. 批量刷新：2 个无 refresh_token 账号计为 skipped（updated=0），仅 1 个有 refresh_token 账号发起 1 次 OAuth 并 updated=1。
	batch, err := refresher.RefreshBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("RefreshBatch err = %v", err)
	}
	var updated, skipped int
	for _, r := range batch {
		switch r.Outcome {
		case RefreshOutcomeUpdated:
			updated++
		case RefreshOutcomeSkipped:
			skipped++
		}
	}
	if updated != 1 || skipped != 2 {
		t.Fatalf("batch counts: updated=%d skipped=%d (results=%+v)", updated, skipped, batch)
	}
	if oauthCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 OAuth call for the single account with refresh_token, got %d", oauthCalls.Load())
	}
}

type probeHTTPError struct {
	status int
	msg    string
}

func (e probeHTTPError) Error() string   { return e.msg }
func (e probeHTTPError) StatusCode() int { return e.status }

type richFakeQuotaProbe struct {
	fn func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error)
}

func (f richFakeQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	return f.fn(ctx, account)
}

// TestProbeRefresherPreserves401InvalidClassification 验证任务 3：
// 上游返回 401（无论 probe 同时返回 ProbeInvalid + err，还是仅返回包装后的 401 StatusError）时，
// 必须准确归类为 invalid（invalid=1, unreachable=0）并将账号状态更新为「异常」、quota=0；
// 同时 403 非挑战归类为 invalid，而 403 Cloudflare 验证挑战保持 unreachable 不误伤号。
func TestProbeRefresherPreserves401InvalidClassification(t *testing.T) {
	now := time.Date(2026, 12, 23, 7, 0, 0, 0, time.UTC)
	staleAt := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)

	t.Run("MeQuotaProbe style ProbeInvalid with 401 error", func(t *testing.T) {
		pool := NewPoolFromRaw([]map[string]any{
			{"access_token": "tok-401-chatgpt", "source_type": "web", "status": StatusNormal, "quota": 8, "last_remote_checked_at": staleAt},
		}, PoolConfig{Now: func() time.Time { return now }})

		probe := richFakeQuotaProbe{fn: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid},
				probeHTTPError{status: http.StatusUnauthorized, msg: "token invalid or expired"}
		}}
		refresher := &ProbeRefresher{Pool: pool, ProbeFor: chatgptResolver(probe), Now: func() time.Time { return now }}
		res, err := refresher.Refresh(context.Background(), ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Probed.Invalid != 1 || res.Probed.Unreachable != 0 || res.Refreshed != 1 {
			t.Fatalf("401 classification lost: probed=%+v refreshed=%d", res.Probed, res.Refreshed)
		}
		snap, ok := pool.GetAccount("tok-401-chatgpt")
		if !ok || snap.Status != StatusAbnormal || snap.Quota != 0 {
			t.Fatalf("expected account status=异常 quota=0 after 401, got %+v", snap)
		}
	})

	t.Run("wrapped transport 401 and 403 distinction", func(t *testing.T) {
		pool := NewPoolFromRaw([]map[string]any{
			{"access_token": "tok-wrapped-401", "source_type": "web", "status": StatusNormal, "quota": 6, "last_remote_checked_at": staleAt},
			{"access_token": "tok-403-auth", "source_type": "web", "status": StatusNormal, "quota": 6, "last_remote_checked_at": staleAt},
			{"access_token": "tok-403-cf", "source_type": "web", "status": StatusNormal, "quota": 6, "last_remote_checked_at": staleAt},
		}, PoolConfig{Now: func() time.Time { return now }})

		probe := richFakeQuotaProbe{fn: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			switch asString(account["access_token"]) {
			case "tok-wrapped-401":
				return channels.QuotaProbeResult{}, fmt.Errorf("fetch me failed: %w", &transport.StatusError{Status: http.StatusUnauthorized, Message: "unauthorized"})
			case "tok-403-auth":
				return channels.QuotaProbeResult{}, fmt.Errorf("fetch me failed: %w", &transport.StatusError{Status: http.StatusForbidden, Message: "account forbidden"})
			case "tok-403-cf":
				return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
					probeHTTPError{status: http.StatusForbidden, msg: "upstream cloudflare verification challenge"}
			default:
				return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, nil
			}
		}}
		refresher := &ProbeRefresher{Pool: pool, ProbeFor: chatgptResolver(probe), Now: func() time.Time { return now }}
		res, err := refresher.Refresh(context.Background(), ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Probed.Invalid != 2 || res.Probed.Unreachable != 1 || res.Refreshed != 2 {
			t.Fatalf("unexpected counts: probed=%+v refreshed=%d", res.Probed, res.Refreshed)
		}
		if s, _ := pool.GetAccount("tok-wrapped-401"); s.Status != StatusAbnormal || s.Quota != 0 {
			t.Fatalf("tok-wrapped-401 = %+v", s)
		}
		if s, _ := pool.GetAccount("tok-403-auth"); s.Status != StatusAbnormal || s.Quota != 0 {
			t.Fatalf("tok-403-auth = %+v", s)
		}
		if s, _ := pool.GetAccount("tok-403-cf"); s.Status != StatusNormal || s.Quota != 6 {
			t.Fatalf("403 cloudflare challenge must stay unreachable and preserve account: %+v", s)
		}
	})
}

// TestStaleProbeNeverOverwritesUpdatedCredentials 验证任务 4：
// 并发/延迟的旧探活在账号凭据已更新（如更新 session_token/access_token）之后写回，
// 写锁内重新比对凭据快照指纹后必须丢弃该陈旧探活，绝不将新账号从正常覆盖为异常或将额度从 8 覆盖为 0。
func TestStaleProbeNeverOverwritesUpdatedCredentials(t *testing.T) {
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	staleAt := now.Add(-20 * time.Minute).Format(time.RFC3339Nano)

	t.Run("durable repository discards stale probe after concurrent session_token update", func(t *testing.T) {
		_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
			{
				"id":                     "token:vivstable01",
				"source_type":            "vivify",
				"session_token":          "viv-old-bad-session",
				"status":                 StatusNormal,
				"quota":                  8,
				"last_remote_checked_at": staleAt,
			},
		}, now)
		raw, _, err := readAccountsSnapshot(filepath.Join(dir, "accounts.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.Reconcile(context.Background(), raw, 0); err != nil {
			t.Fatal(err)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		probe := richFakeQuotaProbe{fn: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			close(entered)
			<-release
			// 模拟旧凭据探活返回 401 invalid（将会试图把账号写为异常、quota=0）
			return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid},
				probeHTTPError{status: http.StatusUnauthorized, msg: "old session invalid"}
		}}
		refresher := &ProbeRefresher{
			Pool:    pool,
			Durable: repo,
			ProbeFor: func(snap AccountSnapshot) (channels.QuotaProbe, bool) {
				return probe, true
			},
			Now: func() time.Time { return now },
		}

		planCh := make(chan ProbePlan, 1)
		errCh := make(chan error, 1)
		go func() {
			p, e := refresher.PlanProbe(context.Background(), ProbeOptions{SourceType: "vivify"})
			planCh <- p
			errCh <- e
		}()

		<-entered
		// 在探活飞行期间，管理员更新了该账号的新 session_token（状态仍正常、额度 8）。
		newSess := "viv-new-fresh-session"
		if _, err := repo.Update(context.Background(), AccountUpdateInput{
			ID:           "token:vivstable01",
			SessionToken: &newSess,
		}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
			t.Fatalf("concurrent update failed: %v", err)
		}
		close(release)

		if planErr := <-errCh; planErr != nil {
			t.Fatalf("PlanProbe err = %v", planErr)
		}
		stalePlan := <-planCh
		if len(stalePlan.Updates) != 1 || stalePlan.Updates[0].ExpectedCredDigest == "" {
			t.Fatalf("expected 1 update with ExpectedCredDigest, got %+v", stalePlan)
		}

		// 1) 通过 Commit 提交陈旧计划：必须直接丢弃，不覆盖新凭据状态与额度。
		commitRes, err := refresher.Commit(context.Background(), stalePlan)
		if err != nil {
			t.Fatalf("Commit err = %v", err)
		}
		if commitRes.Refreshed != 0 || commitRes.Probed.Invalid != 0 {
			t.Fatalf("stale probe must be discarded in Commit: %+v", commitRes)
		}

		// 2) 直接绕过 Commit 的预过滤、直调 ApplyProbeResults 验证仓库写锁内的终极指纹校验防线！
		directRes, err := repo.ApplyProbeResults(context.Background(), stalePlan.Updates, WriteMeta{}, Actor{ID: "probe"}, now)
		if err != nil {
			t.Fatalf("ApplyProbeResults err = %v", err)
		}
		if directRes.Updated != 0 || len(directRes.SkippedStale) != 1 {
			t.Fatalf("ApplyProbeResults must discard stale update inside write lock: %+v", directRes)
		}

		// 核验号池与磁盘均保持正常、额度 8 且持有新凭据。
		snap, ok := pool.GetAccount("token:vivstable01")
		if !ok || snap.Status != StatusNormal || snap.Quota != 8 || rawSessionToken(snap.Fields) != newSess {
			t.Fatalf("new account corrupted by stale probe: %+v ok=%v", snap, ok)
		}
		diskRaw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
		if !strings.Contains(string(diskRaw), newSess) || strings.Contains(string(diskRaw), StatusAbnormal) {
			t.Fatalf("disk account corrupted by stale probe: %s", diskRaw)
		}
	})

	t.Run("in-memory pool discards stale probe after concurrent access_token update", func(t *testing.T) {
		pool := NewPoolFromRaw([]map[string]any{
			{
				"id":                     "token:memstable01",
				"access_token":           "tok-old-1",
				"source_type":            "web",
				"status":                 StatusNormal,
				"quota":                  8,
				"last_remote_checked_at": staleAt,
			},
		}, PoolConfig{Now: func() time.Time { return now }})

		probe := richFakeQuotaProbe{fn: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
		}}
		refresher := &ProbeRefresher{Pool: pool, ProbeFor: chatgptResolver(probe), Now: func() time.Time { return now }}
		stalePlan, err := refresher.PlanProbe(context.Background(), ProbeOptions{})
		if err != nil {
			t.Fatal(err)
		}

		// 在 Commit 前原地替换内存账号的 access_token。
		pool.repo.Apply("token:memstable01", func(s AccountSnapshot) AccountSnapshot {
			s.AccessToken = "tok-new-2"
			s.Fields["access_token"] = "tok-new-2"
			return s
		})

		res, err := refresher.Commit(context.Background(), stalePlan)
		if err != nil {
			t.Fatal(err)
		}
		if res.Refreshed != 0 || res.Probed.Invalid != 0 {
			t.Fatalf("in-memory Commit must discard stale probe: %+v", res)
		}
		snap, ok := pool.GetAccount("token:memstable01")
		if !ok || snap.Status != StatusNormal || snap.Quota != 8 || snap.AccessToken != "tok-new-2" {
			t.Fatalf("in-memory account corrupted by stale probe: %+v", snap)
		}
	})
}

// TestLimitedAccountRecheckedAfterResetTimeAndRecovers 验证任务 5：
// 额度耗尽/限流账号在重置时间之前保持跳过，重置时间过去 24 小时后必须被纳入复查探活，
// 并在探活成功后恢复为 StatusNormal 可用状态。
func TestLimitedAccountRecheckedAfterResetTimeAndRecovers(t *testing.T) {
	baseTime := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clock := testkit.NewManualClock(baseTime)
	resetAt := baseTime.Add(2 * time.Hour)

	pool := NewPoolFromRaw([]map[string]any{
		{
			"access_token":           "tok-limited-restore",
			"source_type":            "web",
			"status":                 StatusLimited,
			"quota":                  0,
			"restore_at":             resetAt.Format(time.RFC3339),
			"last_remote_checked_at": baseTime.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		},
		{
			"access_token":           "tok-limited-qreset",
			"source_type":            "web",
			"status":                 StatusLimited,
			"quota":                  0,
			"quota_reset_at":         resetAt.Format(time.RFC3339),
			"last_remote_checked_at": baseTime.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		},
		{
			"access_token":           "tok-limited-no-field",
			"source_type":            "web",
			"status":                 StatusLimited,
			"quota":                  0,
			"last_remote_checked_at": baseTime.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		},
	}, PoolConfig{Now: clock.Now})

	var probeHits atomic.Int32
	probe := richFakeQuotaProbe{fn: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
		probeHits.Add(1)
		q := 10
		unk := false
		return channels.QuotaProbeResult{
			Outcome:           channels.ProbeOK,
			Quota:             &q,
			ImageQuotaUnknown: &unk,
		}, nil
	}}
	refresher := &ProbeRefresher{
		Pool:      pool,
		ProbeFor:  chatgptResolver(probe),
		Now:       clock.Now,
		Freshness: 5 * time.Minute,
	}

	// 1. 重置时间尚未到达（baseTime，距离 resetAt 还有 2 小时，且无字段账号仅限流 10 分钟）：全部跳过，探活 0 次。
	beforeRes, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if probeHits.Load() != 0 || beforeRes.Refreshed != 0 {
		t.Fatalf("must not probe limited accounts before reset time: hits=%d res=%+v", probeHits.Load(), beforeRes)
	}

	// 2. 推进时钟至重置时间过去 24 小时后（resetAt + 24h）：全部 3 个限流账号必须纳入复查并恢复正常！
	clock.Set(resetAt.Add(24 * time.Hour))
	afterRes, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if probeHits.Load() != 3 || afterRes.Probed.OK != 3 || afterRes.Refreshed != 3 {
		t.Fatalf("expected all 3 limited accounts rechecked and recovered after reset+24h: hits=%d res=%+v", probeHits.Load(), afterRes)
	}
	for _, tok := range []string{"tok-limited-restore", "tok-limited-qreset", "tok-limited-no-field"} {
		snap, ok := pool.GetAccount(tok)
		if !ok || snap.Status != StatusNormal || snap.Quota != 10 {
			t.Fatalf("account %s did not recover: %+v ok=%v", tok, snap, ok)
		}
		if _, stillHas := snap.Fields["restore_at"]; stillHas {
			t.Fatalf("stale restore_at should be cleared on recovery: %+v", snap.Fields)
		}
		if _, stillHas := snap.Fields["quota_reset_at"]; stillHas {
			t.Fatalf("stale quota_reset_at should be cleared on recovery: %+v", snap.Fields)
		}
	}
}

// TestVerificationPausePersistsAcrossPoolRestartAndClearsOnResolve 验证任务 6：
// 触发人工验证暂停（challenge pause）后立即持久化到 accounts.json，
// 重新初始化 Pool（模拟进程重启）后暂停账号数仍为 1 且选号不会选中该账号；
// 调用 ResolveVerification 解除后同步持久化清除，重启后暂停账号数恢复为 0 且可正常选号。
func TestVerificationPausePersistsAcrossPoolRestartAndClearsOnResolve(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"k"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "test", Env: noopEnv})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{
			"id":                     "token:challenge01",
			"access_token":           "tok-challenge-secret",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  10,
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 启动实例 1
	reader1 := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool1 := NewPoolFromRaw(reader1.LoadAccounts(), PoolConfig{Now: func() time.Time { return now }, Concurrency: 2})
	_ = NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool1)

	pausedSnap, ok := pool1.RecordVerificationRequired("token:challenge01", "turnstile challenge cookie=cf_secret_999")
	if !ok || !pausedSnap.VerificationRequired {
		t.Fatalf("RecordVerificationRequired failed: %+v ok=%v", pausedSnap, ok)
	}
	if pool1.PausedVerificationCount() != 1 {
		t.Fatalf("paused count before restart = %d, want 1", pool1.PausedVerificationCount())
	}
	diskRaw, err := os.ReadFile(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diskRaw), `"verification_required": true`) {
		t.Fatalf("verification_required not persisted to accounts.json: %s", diskRaw)
	}
	testkit.AssertNoSecrets(t, "accounts.json verification_reason", string(diskRaw), "cf_secret_999")

	// 模拟进程重启（实例 2）：从磁盘全新加载 Pool 与 Domain
	reader2 := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool2 := NewPoolFromRaw(reader2.LoadAccounts(), PoolConfig{Now: func() time.Time { return now }, Concurrency: 2})
	_ = NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool2)

	if pool2.PausedVerificationCount() != 1 {
		t.Fatalf("paused count after restart = %d, want 1", pool2.PausedVerificationCount())
	}
	restartedSnap, ok := pool2.GetAccount("token:challenge01")
	if !ok || !restartedSnap.VerificationRequired || restartedSnap.Status != StatusNormal {
		t.Fatalf("restarted snapshot lost verification pause or altered status: %+v ok=%v", restartedSnap, ok)
	}
	if _, selErr := pool2.Select(context.Background(), SelectOptions{Filter: Filter{ChannelID: "chatgpt"}}); !errors.Is(selErr, ErrNoSelectableAccount) {
		t.Fatalf("restarted pool must NOT dispatch paused account, got err=%v", selErr)
	}

	// 解除人工验证暂停并再次模拟重启（实例 3）：验证持久化清除生效
	resolvedSnap, ok := pool2.ResolveVerification("token:challenge01")
	if !ok || resolvedSnap.VerificationRequired {
		t.Fatalf("ResolveVerification failed: %+v ok=%v", resolvedSnap, ok)
	}
	if pool2.PausedVerificationCount() != 0 {
		t.Fatalf("paused count after resolve = %d, want 0", pool2.PausedVerificationCount())
	}

	reader3 := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool3 := NewPoolFromRaw(reader3.LoadAccounts(), PoolConfig{Now: func() time.Time { return now }, Concurrency: 2})
	if pool3.PausedVerificationCount() != 0 {
		t.Fatalf("paused count after resolve + restart = %d, want 0", pool3.PausedVerificationCount())
	}
	res, selErr := pool3.Select(context.Background(), SelectOptions{Filter: Filter{ChannelID: "chatgpt"}})
	if selErr != nil || res.AccountID != "token:challenge01" {
		t.Fatalf("expected account selectable after resolve + restart, got res=%+v err=%v", res, selErr)
	}
	pool3.Release(res)
}

func TestApplySessionTokenToFieldsReplacesStructuredCookies(t *testing.T) {
	fields := map[string]any{
		"session_token": "old_sess",
		"sessionToken":  "old_sess",
		"cookie":        "__Secure-better-auth.session_token=old_sess; cf_clearance=stay_here",
		"cookies": []any{
			map[string]any{"name": "__Secure-better-auth.session_token", "value": "old_sess"},
			map[string]any{"name": "cf_clearance", "value": "stay_here"},
		},
	}
	applySessionTokenToFields(fields, "new_sess_888")
	if fields["session_token"] != "new_sess_888" {
		t.Fatalf("session_token = %#v", fields["session_token"])
	}
	if _, exists := fields["sessionToken"]; exists {
		t.Fatal("legacy sessionToken key should be removed")
	}
	cookieStr, _ := fields["cookie"].(string)
	if strings.Contains(cookieStr, "old_sess") || !strings.Contains(cookieStr, "new_sess_888") || !strings.Contains(cookieStr, "cf_clearance=stay_here") {
		t.Fatalf("cookie string replacement failed: %q", cookieStr)
	}
	cookiesArr, _ := fields["cookies"].([]any)
	first := cookiesArr[0].(map[string]any)
	second := cookiesArr[1].(map[string]any)
	if first["value"] != "new_sess_888" || second["value"] != "stay_here" {
		t.Fatalf("structured cookies replacement failed: %#v", cookiesArr)
	}
}
