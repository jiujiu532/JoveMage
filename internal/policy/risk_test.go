package policy

import (
	"net/http"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/testkit"
)

func TestCooldownTrackerFiveFeedbackCategoriesAndRules(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	tracker := NewCooldownTracker(CooldownConfig{
		DefaultRateLimitWait: 30 * time.Second,
		Now:                  clock.Now,
	})

	// ① 网络/传输临时故障：计入熔断故障，不置入人工暂停，不伪装成额度耗尽
	netDec := tracker.Record(UpstreamFeedback{
		Kind:       FeedbackNetworkTemporary,
		Channel:    "chatgpt",
		AccountID:  "token:aaaa111111",
		Scope:      "image",
		StatusCode: http.StatusBadGateway,
		Reason:     "upstream connection reset with Bearer sk-secret-network-token-123456",
	})
	if netDec.Kind != FeedbackNetworkTemporary || !netDec.CountsCircuitFailure || netDec.PausedForManual {
		t.Fatalf("network decision = %+v", netDec)
	}
	testkit.AssertNoSecrets(t, "network feedback reason", netDec.Reason, "sk-secret-network-token-123456")

	// ② 已确认额度耗尽（insufficient_quota）：429 insufficient_quota，允许同线路换号但严禁跨线路/换出口
	quotaDec := tracker.Record(UpstreamFeedback{
		Kind:      FeedbackQuotaExhausted,
		Channel:   "chatgpt",
		AccountID: "token:aaaa111111",
		Scope:     "web",
		Reason:    "image_gen remaining=0",
	})
	if quotaDec.HTTPStatus != http.StatusTooManyRequests || quotaDec.ErrorCode != "insufficient_quota" {
		t.Fatalf("quota decision status/code = %+v", quotaDec)
	}
	if !quotaDec.AllowRotateAccount || quotaDec.AllowSwitchLine || quotaDec.AllowSwitchEgress || quotaDec.CountsCircuitFailure {
		t.Fatalf("quota rotation flags = %+v", quotaDec)
	}

	// ③ 上游限流（rate_limit_exceeded）：必须遵守 RetryAfter 等待时间，严禁换号/换线路/换出口自动重提
	rlDec := tracker.Record(UpstreamFeedback{
		Kind:       FeedbackRateLimited,
		Channel:    "vivify",
		AccountID:  "token:bbbb222222",
		Scope:      "image",
		RetryAfter: 45 * time.Second,
		Reason:     "too many image requests",
	})
	if rlDec.HTTPStatus != http.StatusTooManyRequests || rlDec.ErrorCode != "rate_limit_exceeded" || rlDec.RetryAfter != 45*time.Second {
		t.Fatalf("rate limit decision = %+v", rlDec)
	}
	if rlDec.AllowAutoRetry || rlDec.AllowRotateAccount || rlDec.AllowSwitchLine || rlDec.AllowSwitchEgress {
		t.Fatalf("rate limit must forbid bypass/retry: %+v", rlDec)
	}
	gate := tracker.Check("vivify", "token:bbbb222222", "image")
	if gate.Allowed || gate.RetryAfter != 45*time.Second {
		t.Fatalf("gate during rate limit = %+v", gate)
	}
	// 其他账号与渠道不受影响
	if !tracker.Allow("vivify", "token:cccc333333", "image") || !tracker.Allow("igly", "token:bbbb222222", "image") {
		t.Fatal("rate limit leaked across accounts or channels")
	}
	// 等待时间未满（推进 44s）仍禁止通行；满 45s 后自动恢复
	clock.Advance(44 * time.Second)
	if tracker.Allow("vivify", "token:bbbb222222", "image") {
		t.Fatal("must respect full RetryAfter duration")
	}
	clock.Advance(1 * time.Second)
	if !tracker.Allow("vivify", "token:bbbb222222", "image") {
		t.Fatal("should recover after RetryAfter elapses")
	}

	// ④ 上游明确拒绝（内容安全拦截 / 参数非法）：严禁换号/换线路/换出口自动重提，不误熔断
	rejectDec := tracker.Record(UpstreamFeedback{
		Kind:       FeedbackExplicitReject,
		Channel:    "chatgpt",
		AccountID:  "token:aaaa111111",
		Scope:      "edit",
		StatusCode: http.StatusBadRequest,
		Code:       "content_policy_violation",
		Reason:     "safety system rejected prompt",
	})
	if rejectDec.HTTPStatus != http.StatusBadRequest || rejectDec.ErrorCode != "content_policy_violation" {
		t.Fatalf("explicit reject = %+v", rejectDec)
	}
	if rejectDec.AllowAutoRetry || rejectDec.AllowRotateAccount || rejectDec.AllowSwitchLine || rejectDec.AllowSwitchEgress || rejectDec.CountsCircuitFailure {
		t.Fatalf("explicit reject must forbid any retry/rotation: %+v", rejectDec)
	}

	// ⑤ 要求人工验证（Turnstile / Arkose / 403 challenge）：置入暂停提示状态，时间流逝不自动解除，不影响其他账号/能力
	verifyDec := tracker.Record(UpstreamFeedback{
		Kind:       FeedbackVerificationRequired,
		Channel:    "chatgpt",
		AccountID:  "token:dddd444444",
		Scope:      "codex",
		StatusCode: http.StatusForbidden,
		Reason:     "arkose challenge triggered for cookie=cf_secret_val_999",
	})
	if !verifyDec.PausedForManual || verifyDec.ErrorCode != "verification_required" {
		t.Fatalf("verification decision = %+v", verifyDec)
	}
	if verifyDec.AllowAutoRetry || verifyDec.AllowRotateAccount || verifyDec.AllowSwitchLine || verifyDec.AllowSwitchEgress {
		t.Fatalf("verification required must forbid bypass/rotation: %+v", verifyDec)
	}
	testkit.AssertNoSecrets(t, "verification reason", verifyDec.Reason, "cf_secret_val_999")

	// 推进 24 小时仍保持暂停，且不影响同账号另一能力（若仅暂停 codex）或其他账号/渠道
	clock.Advance(24 * time.Hour)
	vGate := tracker.Check("chatgpt", "token:dddd444444", "codex")
	if vGate.Allowed || !vGate.Paused {
		t.Fatalf("verification pause must persist until manual resolution: %+v", vGate)
	}
	if !tracker.Allow("chatgpt", "token:eeee555555", "codex") || !tracker.Allow("igly", "token:dddd444444", "image") {
		t.Fatal("verification pause must not affect healthy accounts or other channels")
	}

	// 人工/受控解除后立即恢复
	if !tracker.ResolveVerification("chatgpt", "token:dddd444444", "codex") {
		t.Fatal("expected ResolveVerification to return true")
	}
	if !tracker.Allow("chatgpt", "token:dddd444444", "codex") {
		t.Fatal("should allow after manual verification resolution")
	}
}

func TestCooldownTrackerMonotonicLateSuccessDoesNotClearNewCooldownOrPause(t *testing.T) {
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC))
	tracker := NewCooldownTracker(CooldownConfig{Now: clock.Now})

	earlyReqStarted := clock.Now()
	clock.Advance(5 * time.Second)

	// 在 earlyReq 发出之后，另一并发请求触发了 60s 限流冷却
	tracker.Record(UpstreamFeedback{
		Kind:       FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  "token:acc1",
		Scope:      "upload",
		RetryAfter: 60 * time.Second,
	})
	// 随后收到更短的 10s 限流反馈：单调不缩短既有 60s 窗口
	tracker.Record(UpstreamFeedback{
		Kind:       FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  "token:acc1",
		Scope:      "upload",
		RetryAfter: 10 * time.Second,
	})
	if got := tracker.Check("chatgpt", "token:acc1", "upload"); got.RetryAfter != 60*time.Second {
		t.Fatalf("shorter retry-after must not shrink existing cooldown: %+v", got)
	}

	// earlyReq 迟到成功返回：绝不能清除在它发出之后新记录的冷却！
	clock.Advance(2 * time.Second)
	tracker.RecordSuccessAt("chatgpt", "token:acc1", "upload", earlyReqStarted)
	if tracker.Allow("chatgpt", "token:acc1", "upload") {
		t.Fatal("late success from earlier request must not clear newer cooldown")
	}
	// 上传冷却不影响纯文生图 scope，但必须同时拦截依赖上传的 "edit" scope！
	if !tracker.Allow("chatgpt", "token:acc1", "image") {
		t.Fatal("upload scope cooldown must not block image scope")
	}
	if tracker.Allow("chatgpt", "token:acc1", "edit") {
		t.Fatal("upload scope cooldown MUST block edit scope")
	}

	// 即使在冷却设置之后发出的并发新请求成功（startedAt > cooldownSetAt），在 Retry-After 尚未到期前也绝不能提前清零活跃冷却！
	clock.Advance(3 * time.Second)
	laterReqStarted := clock.Now()
	tracker.RecordSuccessAt("chatgpt", "token:acc1", "upload", laterReqStarted)
	if tracker.Allow("chatgpt", "token:acc1", "upload") || tracker.Allow("chatgpt", "token:acc1", "edit") {
		t.Fatal("active Retry-After cooldown must never be cleared prematurely before expiration")
	}

	// 同样：生图冷却（image）也必须拦截 edit scope
	tracker.Record(UpstreamFeedback{
		Kind:       FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  "token:acc2",
		Scope:      "image",
		RetryAfter: 30 * time.Second,
	})
	if tracker.Allow("chatgpt", "token:acc2", "edit") {
		t.Fatal("image scope cooldown MUST also block edit scope")
	}

	// Minor #1 回归：RecordSuccessAt(scope="edit") 同时清理 edit/image/upload 轨上已到期条目，
	// 但绝不提前清理未到期冷却或解除人工验证暂停。
	tracker.Record(UpstreamFeedback{
		Kind:       FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  "token:acc3",
		Scope:      "image",
		RetryAfter: 10 * time.Second,
	})
	tracker.Record(UpstreamFeedback{
		Kind:       FeedbackRateLimited,
		Channel:    "chatgpt",
		AccountID:  "token:acc3",
		Scope:      "upload",
		RetryAfter: 60 * time.Second,
	})
	clock.Advance(15 * time.Second)
	tracker.RecordSuccessAt("chatgpt", "token:acc3", "edit", clock.Now())
	if !tracker.Allow("chatgpt", "token:acc3", "image") {
		t.Fatal("expired image cooldown must be cleared by RecordSuccessAt(edit)")
	}
	if tracker.Allow("chatgpt", "token:acc3", "upload") {
		t.Fatal("unexpired upload cooldown must NOT be cleared prematurely by RecordSuccessAt(edit)")
	}
	clock.Advance(50 * time.Second)
	tracker.RecordSuccessAt("chatgpt", "token:acc3", "edit", clock.Now())
	if !tracker.Allow("chatgpt", "token:acc3", "upload") || !tracker.Allow("chatgpt", "token:acc3", "edit") {
		t.Fatal("expired upload cooldown must be cleared by RecordSuccessAt(edit)")
	}
}

func TestClassifyHTTPFeedbackAndControlledRateBudgetClock(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	kind, wait := ClassifyHTTPFeedback(403, map[string]string{"cf-mitigated": "challenge"}, "Just a moment...", now)
	if kind != FeedbackVerificationRequired || wait != 0 {
		t.Fatalf("cf challenge = (%s, %s)", kind, wait)
	}

	kind, _ = ClassifyHTTPFeedback(429, nil, `{"error":{"code":"insufficient_quota"}}`, now)
	if kind != FeedbackQuotaExhausted {
		t.Fatalf("quota 429 = %s", kind)
	}

	kind, wait = ClassifyHTTPFeedback(429, map[string]string{"Retry-After": "90"}, `{"error":"rate_limit_exceeded"}`, now)
	if kind != FeedbackRateLimited || wait != 90*time.Second {
		t.Fatalf("rate limit 429 = (%s, %s)", kind, wait)
	}

	kind, _ = ClassifyHTTPFeedback(400, nil, `{"error":{"code":"content_policy_violation"}}`, now)
	if kind != FeedbackExplicitReject {
		t.Fatalf("safety reject = %s", kind)
	}

	kind, _ = ClassifyHTTPFeedback(503, nil, `service unavailable`, now)
	if kind != FeedbackNetworkTemporary {
		t.Fatalf("503 = %s", kind)
	}

	// 验证 RateBudget 完全受注入的可控时钟驱动
	clock := testkit.NewManualClock(now)
	budget := NewRateBudget(RateBudgetConfig{
		PerSec:   1.0,
		Capacity: 1.0,
		Now:      clock.Now,
	})
	defer budget.Close()

	lease, ok := budget.TryAcquire("vivify", "image")
	if !ok {
		t.Fatal("initial token should be available")
	}
	lease.Release()

	// 时钟未推进时无新令牌
	if _, ok := budget.TryAcquire("vivify", "image"); ok {
		t.Fatal("token must not refill when controlled clock is frozen")
	}
	clock.Advance(500 * time.Millisecond)
	if _, ok := budget.TryAcquire("vivify", "image"); ok {
		t.Fatal("0.5 token should still be insufficient")
	}
	clock.Advance(500 * time.Millisecond)
	lease2, ok := budget.TryAcquire("vivify", "image")
	if !ok {
		t.Fatal("token must refill after controlled clock advances 1s")
	}
	lease2.Release()
}
