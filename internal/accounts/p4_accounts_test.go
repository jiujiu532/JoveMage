package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type stubCredRefresher struct {
	fn func(ctx context.Context, account map[string]any) (channels.RefreshResult, error)
}

func (s stubCredRefresher) Normalize(raw any) (channels.Credential, error) {
	return channels.Credential{}, nil
}

func (s stubCredRefresher) Refresh(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
	return s.fn(ctx, account)
}

type statusRefreshErr struct {
	status   int
	msg      string
	terminal bool
}

func (e statusRefreshErr) Error() string    { return e.msg }
func (e statusRefreshErr) StatusCode() int  { return e.status }
func (e statusRefreshErr) IsTerminal() bool { return e.terminal }

func TestTokenRefresherSingleflightCoalescesConcurrentCalls(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{{
		"access_token":  "tok-initial-secret",
		"refresh_token": "rt-initial-secret",
		"source_type":   "web",
		"status":        StatusNormal,
	}}, clock.Now())

	raw, _, err := readAccountsSnapshot(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Reconcile(context.Background(), raw, 0); err != nil {
		t.Fatal(err)
	}

	var upstreamCalls atomic.Int32
	gate := make(chan struct{})
	entered := make(chan struct{})
	var enterOnce sync.Once

	refresher := NewTokenRefresher(pool, repo, func(snap AccountSnapshot) (channels.CredentialRefresher, bool) {
		return stubCredRefresher{fn: func(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
			upstreamCalls.Add(1)
			enterOnce.Do(func() { close(entered) })
			<-gate
			q := 15
			return channels.RefreshResult{
				AccessToken:  "tok-refreshed-secret",
				RefreshToken: "rt-refreshed-secret",
				AccountID:    "acct-stable-01",
				Quota:        &q,
			}, nil
		}}, true
	})
	refresher.Now = clock.Now

	const workers = 12
	results := make([]SingleRefreshResult, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = refresher.RefreshAccount(context.Background(), "tok-initial-secret")
		}(i)
	}

	<-entered
	// 给其余协程进入 singleflight 等待队列留出调度时间
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()

	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream refresh call for concurrent requests, got %d", upstreamCalls.Load())
	}

	sharedCount := 0
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d err = %v", i, errs[i])
		}
		if results[i].Outcome != RefreshOutcomeUpdated {
			t.Fatalf("worker %d outcome = %+v", i, results[i])
		}
		if results[i].Shared {
			sharedCount++
		}
	}
	if sharedCount != workers-1 {
		t.Fatalf("expected %d shared waiters, got %d", workers-1, sharedCount)
	}

	// 验证磁盘与号池均已原子更新为新 token，且稳定 Identity 不漂移
	snap, ok := pool.GetAccount(results[0].AccountID)
	if !ok || snap.AccessToken != "tok-refreshed-secret" || snap.Quota != 15 {
		t.Fatalf("pool snapshot after refresh = %+v ok=%v", snap, ok)
	}
}

func TestTokenRefresherSkipsDisabledProtectsOptimisticCASAndNeverDeletesOnTempFailure(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC))
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-disabled", "refresh_token": "rt-dis", "source_type": "web", "status": StatusDisabled},
		{"access_token": "tok-enabled-false", "refresh_token": "rt-ef", "source_type": "web", "status": StatusNormal, "enabled": false},
		{"access_token": "tok-cas", "refresh_token": "rt-cas-old", "source_type": "web", "status": StatusNormal},
		{"access_token": "tok-flaky", "refresh_token": "rt-flaky", "source_type": "web", "status": StatusNormal, "quota": 6},
		{"access_token": "tok-revoked", "refresh_token": "rt-revoked-secret", "source_type": "web", "status": StatusNormal, "quota": 4},
	}, clock.Now())

	initialRaw, _, _ := readAccountsSnapshot(filepath.Join(dir, "accounts.json"))
	if err := pool.Reconcile(context.Background(), initialRaw, 0); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	casGate := make(chan struct{})
	casEntered := make(chan struct{})

	refresher := NewTokenRefresher(pool, repo, func(snap AccountSnapshot) (channels.CredentialRefresher, bool) {
		return stubCredRefresher{fn: func(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
			calls.Add(1)
			tok := asString(account["access_token"])
			switch tok {
			case "tok-cas":
				close(casEntered)
				<-casGate
				return channels.RefreshResult{
					AccessToken:  "tok-stale-from-old-refresh",
					RefreshToken: "rt-stale",
				}, nil
			case "tok-flaky":
				return channels.RefreshResult{}, statusRefreshErr{
					status: 503,
					msg:    "upstream 503 gateway timeout for refresh_token=rt-flaky",
				}
			case "tok-revoked":
				return channels.RefreshResult{}, statusRefreshErr{
					status:   401,
					msg:      "oauth invalid_grant for Bearer tok-revoked refresh_token=rt-revoked-secret",
					terminal: true,
				}
			default:
				return channels.RefreshResult{AccessToken: tok}, nil
			}
		}}, true
	})
	refresher.Now = clock.Now

	// 1. 已禁用账号（status=="禁用" 或 enabled==false）跳过续期，0 网络请求
	resDis, err := refresher.RefreshAccount(context.Background(), "tok-disabled")
	if err != nil || resDis.Outcome != RefreshOutcomeSkipped || calls.Load() != 0 {
		t.Fatalf("disabled status must skip: res=%+v err=%v calls=%d", resDis, err, calls.Load())
	}
	resEF, err := refresher.RefreshAccount(context.Background(), "tok-enabled-false")
	if err != nil || resEF.Outcome != RefreshOutcomeSkipped || calls.Load() != 0 {
		t.Fatalf("enabled=false must skip: res=%+v err=%v calls=%d", resEF, err, calls.Load())
	}

	// 2. 乐观版本保护（CAS）：续期网络请求飞行期间，外部导入/替换了该账号的 cookie/凭据 -> 旧续期结果必须放弃写回！
	casDone := make(chan SingleRefreshResult, 1)
	go func() {
		r, _ := refresher.RefreshAccount(context.Background(), "tok-cas")
		casDone <- r
	}()
	<-casEntered
	newCookie := "oai-did=admin-imported-newer-credential"
	if _, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken: "tok-cas",
		Cookie:      &newCookie,
	}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("concurrent admin credential update failed: %v", err)
	}
	close(casGate)
	casRes := <-casDone
	if casRes.Outcome != RefreshOutcomeConflict {
		t.Fatalf("expected CAS RefreshOutcomeConflict when credentials changed mid-flight, got %+v", casRes)
	}
	diskBytes, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(diskBytes), "tok-stale-from-old-refresh") || !strings.Contains(string(diskBytes), newCookie) {
		t.Fatalf("stale refresh overwrote newer admin credential: %s", diskBytes)
	}

	// 3. 临时网络/5xx 故障：绝不删除健康账号，也不改为禁用或异常！
	flakyRes, err := refresher.RefreshAccount(context.Background(), "tok-flaky")
	if err != nil || flakyRes.Outcome != RefreshOutcomeTemporaryError {
		t.Fatalf("temporary failure = %+v err=%v", flakyRes, err)
	}
	testkit.AssertNoSecrets(t, "temporary refresh error", flakyRes.Reason, "rt-flaky")
	flakySnap, ok := pool.GetAccount("tok-flaky")
	if !ok || flakySnap.Status != StatusNormal || flakySnap.Quota != 6 {
		t.Fatalf("temporary failure must preserve healthy account and quota: %+v ok=%v", flakySnap, ok)
	}

	// 4. 明确不可恢复凭据失效（invalid_grant / 401 吊销）：不删除账号，不设为禁用，标记为「异常」并脱敏原因
	revRes, err := refresher.RefreshAccount(context.Background(), "tok-revoked")
	if err != nil || revRes.Outcome != RefreshOutcomeInvalidated {
		t.Fatalf("revoked credential = %+v err=%v", revRes, err)
	}
	testkit.AssertNoSecrets(t, "revoked refresh reason", revRes.Reason, "tok-revoked", "rt-revoked-secret")
	revSnap, ok := pool.GetAccount("tok-revoked")
	if !ok || revSnap.Status != StatusAbnormal {
		t.Fatalf("revoked credential must mark account 异常 (not deleted or 禁用): %+v ok=%v", revSnap, ok)
	}
}

func TestPoolTieredRuntimeCooldownsAndMonotonicNoRegression(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC))
	repo := NewMemoryRepository(
		AccountSnapshot{
			ID:                "acc-main",
			AccessToken:       "tok-main-secret",
			SourceType:        "web",
			ChannelID:         "chatgpt",
			Status:            StatusNormal,
			Quota:             10,
			LastRemoteChecked: clock.Now(),
		},
	)
	pool := NewPool(repo, PoolConfig{Now: clock.Now, Concurrency: 4})

	// 1. 记录上传冷却（UploadCooldown）：需要上传参考图的 edit 不可选，但纯文生图 image 正常可选！且持久 Status 保持「正常」
	earlyStarted := clock.Now()
	clock.Advance(2 * time.Second)

	snap, ok := pool.RecordUploadCooldown("acc-main", 60*time.Second, "upload rate limit")
	if !ok || snap.Status != StatusNormal {
		t.Fatalf("upload cooldown must not alter persistent Status: %+v", snap)
	}

	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("edit must be blocked during upload cooldown, got %v", err)
	}

	imgRes, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationImage},
	})
	if err != nil || imgRes.AccountID != "acc-main" {
		t.Fatalf("text-to-image must remain selectable during upload cooldown, got res=%+v err=%v", imgRes, err)
	}
	pool.Release(imgRes)

	// 2. 单调冷却不回退：在冷却产生之前发出的较早 edit 请求迟到返回成功，绝不能清空后来记录的上传冷却！
	clock.Advance(3 * time.Second)
	pool.RecordAttemptSuccess("acc-main", OperationEdit, earlyStarted)
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("late success from earlier request must NOT clear newer upload cooldown, got %v", err)
	}

	// 3. 生图冷却（ImageCooldown）：文生图与编辑均不可选；且 Reconcile 刷新不会冲掉运行时冷却
	pool.RecordImageCooldown("acc-main", 30*time.Second, "image generation rate limit")
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationImage},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("image must be blocked during image cooldown, got %v", err)
	}
	if err := pool.Reconcile(context.Background(), []map[string]any{{
		"id": "acc-main", "access_token": "tok-main-secret", "source_type": "web", "status": StatusNormal, "quota": 10,
	}}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationImage},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatal("Reconcile must preserve active runtime image cooldown")
	}

	// 推进 30s 后生图冷却到期，但 60s 上传冷却仍剩余 -> 文生图恢复可选，编辑继续受限！
	clock.Advance(30 * time.Second)
	imgRes2, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationImage},
	})
	if err != nil {
		t.Fatalf("image should recover after 30s image cooldown: %v", err)
	}
	pool.Release(imgRes2)
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatal("upload cooldown (60s) should still block edit at t+33s")
	}

	// 4. 待人工验证暂停（VerificationRequired）：迟到成功和时间流逝均不能自动解除，仅人工恢复后解除
	pool.RecordVerificationRequired("acc-main", "turnstile challenge cookie=secret_cf_123")
	pausedSnap, _ := pool.GetAccount("acc-main")
	testkit.AssertNoSecrets(t, "verification reason", pausedSnap.VerificationReason, "secret_cf_123")
	if pausedSnap.Status != StatusNormal {
		t.Fatalf("verification pause must stay separate from persistent Status: %s", pausedSnap.Status)
	}

	clock.Advance(2 * time.Hour)
	pool.RecordAttemptSuccess("acc-main", OperationImage, clock.Now())
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationImage},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatal("verification pause must not clear automatically on time advance or late success")
	}

	pool.ResolveVerification("acc-main")
	recoveredRes, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit},
	})
	if err != nil {
		t.Fatalf("expected account selectable after ResolveVerification: %v", err)
	}
	pool.Release(recoveredRes)
}

func TestQuotaFourStatesKnownZeroNeverOverwrittenOrTreatedAsUnknown(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC))
	freshness := 5 * time.Minute

	// 构造包含旧 Fields["quota"]=9 和旧 Fields["image_quota_unknown"]=true 的账号，验证 QuotaView 与四态严格准确
	accPos := AccountSnapshot{
		ID:                "pos",
		AccessToken:       "tok-pos",
		SourceType:        "vivify",
		ChannelID:         "vivify",
		Status:            StatusNormal,
		Quota:             8,
		ImageQuotaUnknown: false,
		LastRemoteChecked: clock.Now(),
	}
	accKnownZero := AccountSnapshot{
		ID:                "zero",
		AccessToken:       "tok-zero",
		SourceType:        "vivify",
		ChannelID:         "vivify",
		Status:            StatusNormal,
		Quota:             5,
		ImageQuotaUnknown: true,
		LastRemoteChecked: clock.Now().Add(-time.Minute),
		Fields: map[string]any{
			"quota":               9,
			"image_quota_unknown": true,
		},
	}
	// 远端最新观测确认余额为已知 0！必须覆盖旧余额 5/9 并清除 unknown=true
	zeroVal := 0
	accKnownZero = ApplyQuotaObservation(accKnownZero, &zeroVal, false, clock.Now())
	if accKnownZero.Quota != 0 || accKnownZero.ImageQuotaUnknown || accKnownZero.Status != StatusLimited {
		t.Fatalf("known zero observation failed: %+v", accKnownZero)
	}
	// 乱序迟到的旧正数观测（t - 30s）绝不能覆盖更新的已知零！
	oldFive := 5
	accKnownZero = ApplyQuotaObservation(accKnownZero, &oldFive, false, clock.Now().Add(-30*time.Second))
	if accKnownZero.Quota != 0 || accKnownZero.ImageQuotaUnknown {
		t.Fatalf("stale positive observation overwrote newer known zero: %+v", accKnownZero)
	}
	// QuotaView 必须权威输出 quota=0 且 image_quota_unknown=false（绝不泄漏 Fields 中的旧 9 或旧 true）
	qView := accKnownZero.QuotaView()
	if qView["quota"] != 0 || qView["image_quota_unknown"] != false {
		t.Fatalf("QuotaView corrupted known zero with stale Fields: %#v", qView)
	}

	// ③ 未知余额账号（ImageQuotaUnknown=true）
	accUnknown := AccountSnapshot{
		ID:                "unk",
		AccessToken:       "tok-unk",
		SourceType:        "vivify",
		ChannelID:         "vivify",
		Status:            StatusNormal,
		Quota:             0,
		ImageQuotaUnknown: true,
		LastRemoteChecked: clock.Now(),
	}

	// ④ 超过 Freshness 窗口的过期账号（不计入 CurrentQuota / CurrentAvailable）
	accExpired := AccountSnapshot{
		ID:                "exp",
		AccessToken:       "tok-exp",
		SourceType:        "vivify",
		ChannelID:         "vivify",
		Status:            StatusNormal,
		Quota:             20,
		ImageQuotaUnknown: false,
		LastRemoteChecked: clock.Now().Add(-freshness - time.Second),
	}

	metrics := Evaluate([]AccountSnapshot{accPos, accKnownZero, accUnknown, accExpired}, clock.Now(), freshness)
	// 新鲜可用只有 accPos (quota=8) 和 accUnknown (unknown=1)；accExpired 计入 UnconfirmedAvailable；accKnownZero 不计入可用
	if metrics.CurrentAvailable != 2 || metrics.CurrentQuota != 8 || metrics.UnknownQuotaCount != 1 {
		t.Fatalf("four-state current metrics = %+v", metrics)
	}
	if metrics.UnconfirmedAvailable != 1 {
		t.Fatalf("expired account must be unconfirmed, got %+v", metrics)
	}

	// 验证仅存在已知零账号（包括 Status==正常 + 新鲜 Quota==0 + RejectKnownZero，以及 Status==限流）时 Select 返回 ErrQuotaExhausted
	zeroPool := NewPool(NewMemoryRepository(
		AccountSnapshot{
			ID:                "fresh-zero-normal",
			AccessToken:       "tok-z1",
			SourceType:        "igly",
			ChannelID:         "igly",
			Status:            StatusNormal,
			Quota:             0,
			ImageQuotaUnknown: false,
			LastRemoteChecked: clock.Now(),
		},
	), PoolConfig{Now: clock.Now, Freshness: freshness})

	_, err := zeroPool.Select(context.Background(), SelectOptions{
		Filter:          Filter{ChannelID: "igly"},
		RejectKnownZero: true,
	})
	if !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("expected ErrQuotaExhausted for fresh known-zero account, got %v", err)
	}

	// 而未知额度（ImageQuotaUnknown=true, Quota=0）在 RejectKnownZero=true 下依然作为未知放行！
	unkPool := NewPool(NewMemoryRepository(AccountSnapshot{
		ID:                "fresh-unk",
		AccessToken:       "tok-u1",
		SourceType:        "igly",
		ChannelID:         "igly",
		Status:            StatusNormal,
		Quota:             0,
		ImageQuotaUnknown: true,
		LastRemoteChecked: clock.Now(),
	}), PoolConfig{Now: clock.Now, Freshness: freshness})
	unkRes, err := unkPool.Select(context.Background(), SelectOptions{
		Filter:          Filter{ChannelID: "igly"},
		RejectKnownZero: true,
	})
	if err != nil || unkRes.AccountID != "fresh-unk" {
		t.Fatalf("unknown quota account must not be treated as known zero: res=%+v err=%v", unkRes, err)
	}
	unkPool.Release(unkRes)
}

func TestVivifyAndIglyProjectionBoundariesZeroSecretLeakage(t *testing.T) {
	sessSecret := "viv-sess-private-998877"
	cookieSecret := "igly_auth=cookie-private-665544"
	proxySecret := "socks5://puser:ppass-secret@127.0.0.1:1080"

	snap, ok := SnapshotFromRaw(map[string]any{
		"source_type":       "vivify",
		"session_token":     sessSecret,
		"cookie":            cookieSecret,
		"proxy":             proxySecret,
		"remaining_credits": 5,
	})
	if !ok {
		t.Fatal("expected vivify snapshot")
	}
	testkit.AssertNoSecrets(t, "opaque identity", snap.Identity(), sessSecret, cookieSecret, "puser", "ppass-secret")

	meterJSON, _ := json.Marshal(snap.MeterView())
	quotaJSON, _ := json.Marshal(snap.QuotaView())
	testkit.AssertNoSecrets(t, "MeterView", string(meterJSON), sessSecret, cookieSecret, "puser", "ppass-secret")
	testkit.AssertNoSecrets(t, "QuotaView", string(quotaJSON), sessSecret, cookieSecret, "puser", "ppass-secret")

	probeView := snap.ProbeView()
	if probeView["session_token"] != sessSecret || probeView["cookie"] != cookieSecret || probeView["proxy"] != proxySecret {
		t.Fatalf("ProbeView must privately deliver channel credentials and proxy: %#v", probeView)
	}
	providerView := snap.ProviderView()
	if providerView["session_token"] != sessSecret || providerView["cookie"] != cookieSecret || providerView["proxy"] != proxySecret {
		t.Fatalf("ProviderView must privately deliver channel credentials and proxy: %#v", providerView)
	}
}

func TestNonRotatingRiskOutcomesAndActiveCooldownNotPrematurelyCleared(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC))
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "acc-1", AccessToken: "tok-1", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 5, LastRemoteChecked: clock.Now()},
		AccountSnapshot{ID: "acc-2", AccessToken: "tok-2", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 5, LastRemoteChecked: clock.Now()},
	)
	pool := NewPool(repo, PoolConfig{Now: clock.Now, Concurrency: 2})
	runner := NewRunner(pool)

	// 1. RejectedOutcome：严禁换号重提（Attempts == 1），且不计入渠道熔断
	calls := 0
	res, err := runner.Run(context.Background(), AttemptRequest{
		MaxAttempts: 4,
		Select:      SelectOptions{Filter: Filter{ChannelID: "chatgpt"}},
	}, func(ctx context.Context, r Reservation, a AccountSnapshot) (any, Outcome, error) {
		calls++
		out := RejectedOutcome("content_policy_violation for Bearer tok-1")
		return nil, out, errors.New(out.Message)
	})
	if err == nil || calls != 1 || res.Attempts != 1 || res.Outcome.CountsAsCircuitFailure() {
		t.Fatalf("RejectedOutcome must stop immediately without rotating or tripping circuit: calls=%d res=%+v err=%v", calls, res, err)
	}
	testkit.AssertNoSecrets(t, "rejected outcome message", res.Outcome.Message, "tok-1")

	// 2. VerificationRequiredOutcome：严禁换号重提，且自动将该账号置入 VerificationRequired 暂停状态，不影响 acc-2
	calls = 0
	res, err = runner.Run(context.Background(), AttemptRequest{
		MaxAttempts: 4,
		Select:      SelectOptions{Filter: Filter{ChannelID: "chatgpt"}},
	}, func(ctx context.Context, r Reservation, a AccountSnapshot) (any, Outcome, error) {
		calls++
		out := VerificationRequiredOutcome("arkose challenge cookie=sec_val_1")
		return nil, out, errors.New(out.Message)
	})
	if err == nil || calls != 1 || res.Outcome.CountsAsCircuitFailure() {
		t.Fatalf("VerificationRequiredOutcome must not rotate: calls=%d res=%+v", calls, res)
	}
	pausedAcc, _ := pool.GetAccount(res.AccountID)
	if !pausedAcc.VerificationRequired || pausedAcc.Status != StatusNormal {
		t.Fatalf("account must be paused for verification while keeping persistent Status: %+v", pausedAcc)
	}

	// 3. RateLimitedOutcome：严禁换号重提，且在冷却未到期前调用 RecordAttemptSuccess 绝不能提前清零冷却
	calls = 0
	resRL, err := runner.Run(context.Background(), AttemptRequest{
		MaxAttempts: 4,
		Select:      SelectOptions{Filter: Filter{ChannelID: "chatgpt"}},
	}, func(ctx context.Context, r Reservation, a AccountSnapshot) (any, Outcome, error) {
		calls++
		out := RateLimitedOutcome("rate_limit_exceeded", 45*time.Second)
		return nil, out, errors.New(out.Message)
	})
	if err == nil || calls != 1 || resRL.Outcome.CountsAsCircuitFailure() {
		t.Fatalf("RateLimitedOutcome must not rotate: calls=%d res=%+v", calls, resRL)
	}
	// 推进 10s（仍在 45s 冷却期内），即使出现较晚发起的并发成功请求，也不得提前清零活跃冷却
	clock.Advance(10 * time.Second)
	pool.RecordAttemptSuccess(resRL.AccountID, OperationImage, clock.Now())
	rlAcc, _ := pool.GetAccount(resRL.AccountID)
	if !rlAcc.InImageCooldown(clock.Now()) {
		t.Fatal("active Retry-After cooldown must NOT be cleared before full duration elapses")
	}
}

func TestTokenRefresherWaiterCancelRaceZeroQuotaSyncAndUpdateCredentialGuard(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC))
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-race", "refresh_token": "rt-race", "source_type": "web", "status": StatusNormal, "quota": 5},
		{"source_type": "vivify", "session_token": "viv-only-session", "status": StatusNormal},
	}, clock.Now())

	initialRaw, _, _ := readAccountsSnapshot(filepath.Join(dir, "accounts.json"))
	if err := pool.Reconcile(context.Background(), initialRaw, 0); err != nil {
		t.Fatal(err)
	}

	// 1. Update 凭据完整性校验：禁止把无 access_token 的 vivify 账号改成 web/chatgpt，也禁止清空唯一凭据
	var vivID string
	for _, snap := range pool.AllSnapshots() {
		if snap.ChannelID == "vivify" {
			vivID = snap.Identity()
		}
	}
	webSrc := "web"
	var validation *ValidationError
	if _, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken: vivID,
		SourceType:  &webSrc,
	}, WriteMeta{}, Actor{ID: "admin"}); !errors.As(err, &validation) {
		t.Fatalf("updating session-only vivify account to web without access_token must fail, got %v", err)
	}
	emptyStr := ""
	if _, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken:  vivID,
		SessionToken: &emptyStr,
	}, WriteMeta{}, Actor{ID: "admin"}); !errors.As(err, &validation) {
		t.Fatalf("clearing the sole credential of an account must fail, got %v", err)
	}

	// 2. TokenRefresher 单飞等待者取消后新调用不蹭已取消 flight，且续期返回已知 Quota=0 自动同步 StatusLimited
	var flightCount atomic.Int32
	firstStarted := make(chan struct{})
	refresher := NewTokenRefresher(pool, repo, func(snap AccountSnapshot) (channels.CredentialRefresher, bool) {
		return stubCredRefresher{fn: func(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
			n := flightCount.Add(1)
			if n == 1 {
				close(firstStarted)
				<-ctx.Done()
				return channels.RefreshResult{}, ctx.Err()
			}
			zero := 0
			return channels.RefreshResult{
				AccessToken:       "tok-race-v2",
				RefreshToken:      "rt-race-v2",
				Quota:             &zero,
				ImageQuotaUnknown: false,
			}, nil
		}}, true
	})
	refresher.Now = clock.Now

	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, rErr := refresher.RefreshAccount(ctx1, "tok-race")
		errCh1 <- rErr
	}()
	<-firstStarted
	cancel1()
	if err := <-errCh1; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for first caller, got %v", err)
	}

	// 紧接着发起第二次续期：必须启动全新 flight2 并成功完成，且 Quota=0 自动把状态同步为 StatusLimited
	res2, err := refresher.RefreshAccount(context.Background(), "tok-race")
	if err != nil || res2.Outcome != RefreshOutcomeUpdated || flightCount.Load() != 2 {
		t.Fatalf("second refresh after canceled flight = %+v err=%v flights=%d", res2, err, flightCount.Load())
	}
	afterSnap, ok := pool.GetAccount(res2.AccountID)
	if !ok || afterSnap.Quota != 0 || afterSnap.Status != StatusLimited {
		t.Fatalf("refresh with known zero quota must sync StatusLimited: %+v ok=%v", afterSnap, ok)
	}

	// 3. 仅配置 vivify 或 igly 账号时，ProbeRefresher 全池巡检（SourceType==""）能真实扫描并返回准确非零指标
	vivOnlyPool := NewPoolFromRaw([]map[string]any{{
		"source_type":            "vivify",
		"session_token":          "viv-probe-sess",
		"status":                 StatusNormal,
		"last_remote_checked_at": clock.Now().Add(-20 * time.Minute).Format(time.RFC3339Nano),
	}}, PoolConfig{Now: clock.Now})

	probeRefresher := &ProbeRefresher{
		Pool: vivOnlyPool,
		Now:  clock.Now,
		ProbeFor: func(snap AccountSnapshot) (channels.QuotaProbe, bool) {
			if snap.ChannelID != "vivify" {
				return nil, false
			}
			return sessionQuotaProbe{quota: 9}, true
		},
	}
	probeOut, err := probeRefresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatalf("vivify-only ProbeRefresher failed: %v", err)
	}
	if probeOut.Refreshed != 1 || probeOut.Probed.OK != 1 || probeOut.CurrentAvailable != 1 || probeOut.CurrentQuota != 9 {
		t.Fatalf("vivify-only ProbeRefresher metrics inaccurate: %+v", probeOut)
	}
}

type sessionQuotaProbe struct {
	quota int
}

func (p sessionQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	if strings.TrimSpace(asString(account["session_token"])) == "" {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
	}
	q := p.quota
	unk := false
	return channels.QuotaProbeResult{
		Outcome:           channels.ProbeOK,
		Quota:             &q,
		ImageQuotaUnknown: &unk,
	}, nil
}
