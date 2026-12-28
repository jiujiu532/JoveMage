package accounts

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func probeEnvNoop(string) (string, bool) { return "", false }

// fakeQuotaProbe 按 access_token 返回预置结果/错误。
type fakeQuotaProbe struct {
	results map[string]channels.QuotaProbeResult
	errs    map[string]error
}

func (f fakeQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	if err := ctx.Err(); err != nil {
		return channels.QuotaProbeResult{}, err
	}
	token, _ := account["access_token"].(string)
	if f.errs != nil {
		if err, ok := f.errs[token]; ok {
			return channels.QuotaProbeResult{}, err
		}
	}
	if f.results != nil {
		if result, ok := f.results[token]; ok {
			return result, nil
		}
	}
	return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, nil
}

// chatgptResolver 返回只解析 chatgpt 渠道账号的 ProbeFor。
func chatgptResolver(p channels.QuotaProbe) func(AccountSnapshot) (channels.QuotaProbe, bool) {
	return func(snap AccountSnapshot) (channels.QuotaProbe, bool) {
		if snap.ChannelID != "chatgpt" {
			return nil, false
		}
		return p, true
	}
}

func TestProbeRefresherPlanDoesNotMutatePool(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	pool := NewPoolFromRaw([]map[string]any{
		{"access_token": "tok-plan", "source_type": "web", "status": StatusNormal, "quota": 9,
			"last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)},
	}, PoolConfig{Now: func() time.Time { return now }})
	probe := fakeQuotaProbe{results: map[string]channels.QuotaProbeResult{
		"tok-plan": {Outcome: channels.ProbeOK, Quota: intPtr(2), ImageQuotaUnknown: boolPtr(false)},
	}}
	refresher := &ProbeRefresher{Pool: pool, ProbeFor: chatgptResolver(probe), Now: func() time.Time { return now }}
	before := pool.Snapshot(Filter{SourceType: "web"})[0]
	generation := pool.AppliedGeneration()
	plan, err := refresher.PlanProbe(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Updates) != 1 || plan.Refreshed != 1 || plan.Counts.OK != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	after := pool.Snapshot(Filter{SourceType: "web"})[0]
	if after.Quota != before.Quota || !after.LastRemoteChecked.Equal(before.LastRemoteChecked) || pool.AppliedGeneration() != generation {
		t.Fatalf("PlanProbe mutated pool: before=%+v after=%+v generation=%d/%d", before, after, generation, pool.AppliedGeneration())
	}
	if _, ok := after.Fields["last_remote_check_attempt_at"]; ok {
		t.Fatalf("PlanProbe wrote attempt trace: %+v", after.Fields)
	}
	if _, err := refresher.Commit(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	updated := pool.Snapshot(Filter{SourceType: "web"})[0]
	if updated.Quota != 2 || !updated.LastRemoteChecked.Equal(now) {
		t.Fatalf("Commit did not apply plan: %+v", updated)
	}
}

func TestProbeRefresherStaleSelectionAndInMemoryApply(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	zero := 0
	trueVal := true
	pool := NewPoolFromRaw([]map[string]any{
		{"access_token": "tok-stale", "source_type": "web", "status": StatusNormal, "quota": 5, "last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)},
		{"access_token": "tok-fresh", "source_type": "web", "status": StatusNormal, "quota": 3, "last_remote_checked_at": now.Format(time.RFC3339Nano)},
		{"access_token": "tok-limited", "source_type": "web", "status": StatusLimited, "quota": 0, "last_remote_checked_at": now.Add(-20 * time.Minute).Format(time.RFC3339Nano)},
		{"cookie": "vivify-session", "source_type": "vivify", "status": StatusNormal, "last_remote_checked_at": now.Add(-20 * time.Minute).Format(time.RFC3339Nano)},
	}, PoolConfig{Now: func() time.Time { return now }})

	probe := fakeQuotaProbe{results: map[string]channels.QuotaProbeResult{
		"tok-stale": {Outcome: channels.ProbeOK, Quota: &zero, ImageQuotaUnknown: &trueVal},
	}}
	refresher := &ProbeRefresher{
		Pool:      pool,
		ProbeFor:  chatgptResolver(probe),
		Now:       func() time.Time { return now },
		Freshness: 5 * time.Minute,
	}
	result, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 1 {
		t.Fatalf("refreshed = %d", result.Refreshed)
	}
	if result.Probed.OK != 1 {
		t.Fatalf("probed = %+v", result.Probed)
	}
	// tok-stale 应被探活为 image_quota_unknown=true（quota 0），并进入 fresh 窗口。
	// 默认快照排除旁路 vivify（cookie-only），因此只有 3 个 web 账号。
	stale := pool.Snapshot(Filter{SourceType: "web"})
	if len(stale) != 3 {
		t.Fatalf("snapshot len = %d", len(stale))
	}
	var updated *AccountSnapshot
	for i := range stale {
		if stale[i].AccessToken == "tok-stale" {
			updated = &stale[i]
			break
		}
	}
	if updated == nil || !updated.LastRemoteChecked.Equal(now) || !updated.ImageQuotaUnknown {
		t.Fatalf("updated = %+v", updated)
	}
	// fresh 账号（tok-fresh）与探活后的 tok-stale 都是 current_available。
	if result.CurrentAvailable != 2 {
		t.Fatalf("current_available = %d", result.CurrentAvailable)
	}
	// 尝试痕迹写入，防止下轮重探。
	if attempt, ok := updated.Fields["last_remote_check_attempt_at"]; !ok || attempt == "" {
		t.Fatalf("attempt trace missing: %+v", updated.Fields)
	}
}

func TestProbeRefresherFourStateMapping(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	stale := func(token string) map[string]any {
		return map[string]any{"access_token": token, "source_type": "web", "status": StatusNormal, "quota": 9, "last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)}
	}
	pool := NewPoolFromRaw([]map[string]any{
		stale("tok-ok"),
		stale("tok-exhausted"),
		stale("tok-invalid"),
		stale("tok-unreachable"),
	}, PoolConfig{Now: func() time.Time { return now }})

	probe := fakeQuotaProbe{results: map[string]channels.QuotaProbeResult{
		"tok-ok":          {Outcome: channels.ProbeOK, Quota: intPtr(8), ImageQuotaUnknown: boolPtr(false)},
		"tok-exhausted":   {Outcome: channels.ProbeExhausted, Quota: intPtr(0), ImageQuotaUnknown: boolPtr(false)},
		"tok-invalid":     {Outcome: channels.ProbeInvalid},
		"tok-unreachable": {Outcome: channels.ProbeUnreachable},
	}}
	refresher := &ProbeRefresher{Pool: pool, ProbeFor: chatgptResolver(probe), Now: func() time.Time { return now }}
	result, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 3 { // unreachable 只记 attempt，不计 refreshed
		t.Fatalf("refreshed = %d", result.Refreshed)
	}
	if result.Probed.OK != 1 || result.Probed.Exhausted != 1 || result.Probed.Invalid != 1 || result.Probed.Unreachable != 1 {
		t.Fatalf("probed = %+v", result.Probed)
	}
	snaps := pool.Snapshot(Filter{SourceType: "web"})
	byToken := map[string]AccountSnapshot{}
	for _, snap := range snaps {
		byToken[snap.AccessToken] = snap
	}
	if got := byToken["tok-ok"]; got.Status != StatusNormal || got.Quota != 8 {
		t.Fatalf("ok = %+v", got)
	}
	if got := byToken["tok-exhausted"]; got.Status != StatusLimited || got.Quota != 0 || got.ImageQuotaUnknown {
		t.Fatalf("exhausted = %+v", got)
	}
	if got := byToken["tok-invalid"]; got.Status != StatusAbnormal || got.Quota != 0 {
		t.Fatalf("invalid = %+v", got)
	}
	if got := byToken["tok-unreachable"]; got.Status != StatusNormal || got.Quota != 9 {
		t.Fatalf("unreachable must not change status/quota: %+v", got)
	}
	// unreachable 也写 attempt 痕迹（防止热循环重探）。
	if _, ok := byToken["tok-unreachable"].Fields["last_remote_check_attempt_at"]; !ok {
		t.Fatalf("unreachable attempt trace missing: %+v", byToken["tok-unreachable"].Fields)
	}
}

func TestProbeRefresherRecentAttemptSkipsStale(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	pool := NewPoolFromRaw([]map[string]any{
		{"access_token": "tok-attempt", "source_type": "web", "status": StatusNormal, "quota": 5,
			"last_remote_checked_at":       now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			"last_remote_check_attempt_at": now.Add(-1 * time.Minute).Format(time.RFC3339Nano)},
	}, PoolConfig{Now: func() time.Time { return now }})
	refresher := &ProbeRefresher{Pool: pool, ProbeFor: chatgptResolver(fakeQuotaProbe{}), Now: func() time.Time { return now }}
	result, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 0 || result.Probed.OK != 0 {
		t.Fatalf("recent attempt must skip: %+v", result)
	}
}

func TestProbeRefresherDurableCommit(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: filepath.Join(dir, "config.json"), Version: "0.9.1", Env: probeEnvNoop})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	items := []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": StatusNormal, "quota": 5,
			"last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)},
		{"access_token": "tok-b", "source_type": "web", "status": StatusNormal, "quota": 2,
			"last_remote_checked_at": now.Add(-15 * time.Minute).Format(time.RFC3339Nano)},
	}
	if err := writer.SaveAccounts(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool := NewPoolFromRaw(reader.LoadAccounts(), PoolConfig{Now: func() time.Time { return now }})
	registry := proxy.LoadGroupRegistry(store.Raw())
	domain := NewAccountsDomain(store, writer, accountsPath, registry, pool)
	repo := NewAccountsRepository(domain)

	probe := fakeQuotaProbe{results: map[string]channels.QuotaProbeResult{
		"tok-a": {Outcome: channels.ProbeOK, Quota: intPtr(7), ImageQuotaUnknown: boolPtr(false)},
		"tok-b": {Outcome: channels.ProbeExhausted, Quota: intPtr(0), ImageQuotaUnknown: boolPtr(false)},
	}}
	refresher := &ProbeRefresher{
		Pool: pool, Durable: repo,
		ProbeFor:  chatgptResolver(probe),
		Now:       func() time.Time { return now },
		Freshness: 5 * time.Minute,
	}
	result, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 2 {
		t.Fatalf("refreshed = %d", result.Refreshed)
	}
	if result.Generation == 0 || result.CurrentGeneration != result.Generation {
		t.Fatalf("generation meta = %+v", result)
	}
	// 落盘校验：accounts.json 已更新 status/quota/checked。
	raw, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"quota": 7`) || !strings.Contains(text, `"status": "限流"`) {
		t.Fatalf("accounts.json not updated: %s", text)
	}
	// 号池已 reconcile：tok-a fresh（current），tok-b 限流。
	if result.CurrentAvailable != 1 {
		t.Fatalf("current_available = %d", result.CurrentAvailable)
	}
	snaps := pool.Snapshot(Filter{SourceType: "web"})
	for _, snap := range snaps {
		if snap.AccessToken == "tok-a" && snap.Quota != 7 {
			t.Fatalf("pool quota = %d", snap.Quota)
		}
		if snap.AccessToken == "tok-b" && snap.Status != StatusLimited {
			t.Fatalf("pool status = %s", snap.Status)
		}
	}
}

func TestProbeRefresherNoProbeRecordsAttempt(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	pool := NewPoolFromRaw([]map[string]any{
		{"access_token": "tok-x", "source_type": "web", "status": StatusNormal, "quota": 5,
			"last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)},
	}, PoolConfig{Now: func() time.Time { return now }})
	// ProbeFor 恒返回 false（渠道无 probe）→ unreachable attempt-only。
	refresher := &ProbeRefresher{Pool: pool, ProbeFor: func(AccountSnapshot) (channels.QuotaProbe, bool) { return nil, false }, Now: func() time.Time { return now }}
	result, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Refreshed != 0 || result.Probed.Unreachable != 1 {
		t.Fatalf("result = %+v", result)
	}
	snaps := pool.Snapshot(Filter{SourceType: "web"})
	if len(snaps) != 1 || snaps[0].Status != StatusNormal {
		t.Fatalf("status changed: %+v", snaps)
	}
	if _, ok := snaps[0].Fields["last_remote_check_attempt_at"]; !ok {
		t.Fatalf("attempt trace missing: %+v", snaps[0].Fields)
	}
}

// TestP9_LimitedAccountShortRestoreAtBypassesRecentAttempt 验证 Major-2：
// 10:00:00 探活得 ProbeExhausted 且 restore_at=10:02:00，在 10:02:30（<5m 新鲜窗口内）触发 PlanProbe 必须放行到期复查；
// 若 10:02:30 复查仍不可达，则 10:03:00（attemptedAt >= resetAt 且在新鲜窗口内）才拦截，避免热重试。
func TestP9_LimitedAccountShortRestoreAtBypassesRecentAttempt(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	restoreAt := t0.Add(2 * time.Minute) // 10:02:00（短于 5m 新鲜窗口）
	now := t0

	pool := NewPoolFromRaw([]map[string]any{
		{
			"access_token":           "tok-short-reset",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  5,
			"last_remote_checked_at": t0.Add(-10 * time.Minute).Format(time.RFC3339Nano),
		},
	}, PoolConfig{Now: func() time.Time { return now }, Freshness: 5 * time.Minute})

	probeOutcome := channels.QuotaProbeResult{
		Outcome:   channels.ProbeExhausted,
		RestoreAt: restoreAt.Format(time.RFC3339),
	}
	refresher := &ProbeRefresher{
		Pool: pool,
		ProbeFor: chatgptResolver(fakeQuotaProbe{
			results: map[string]channels.QuotaProbeResult{
				"tok-short-reset": probeOutcome,
			},
		}),
		Now:       func() time.Time { return now },
		Freshness: 5 * time.Minute,
	}

	// 1. 10:00:00 探活得 ProbeExhausted + restore_at=10:02:00。
	firstRes, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatalf("initial probe failed: %v", err)
	}
	if firstRes.Probed.Exhausted != 1 {
		t.Fatalf("expected 1 exhausted, got %+v", firstRes.Probed)
	}

	// 2. 10:01:30 尚未到 restore_at，不放行。
	now = t0.Add(90 * time.Second)
	earlyPlan, err := refresher.PlanProbe(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(earlyPlan.Updates) != 0 {
		t.Fatalf("must not recheck before restore_at, got %d updates", len(earlyPlan.Updates))
	}

	// 3. 10:02:30（距离 10:00:00 仅 2m30s < 5m 新鲜窗口）必须放行到期复查！
	now = t0.Add(2*time.Minute + 30*time.Second)
	refresher.ProbeFor = chatgptResolver(fakeQuotaProbe{
		results: map[string]channels.QuotaProbeResult{
			"tok-short-reset": {Outcome: channels.ProbeUnreachable},
		},
	})
	duePlan, err := refresher.PlanProbe(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(duePlan.Updates) != 1 {
		t.Fatalf("expected PlanProbe to recheck limited account at 10:02:30 after restore_at=10:02:00, got %d updates", len(duePlan.Updates))
	}
	if _, err := refresher.Commit(context.Background(), duePlan); err != nil {
		t.Fatal(err)
	}

	// 4. 10:03:00：因 10:02:30 >= restore_at 已尝试过且在 5m 新鲜窗口内，此时应拦截避免热重试。
	now = t0.Add(3 * time.Minute)
	throttledPlan, err := refresher.PlanProbe(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(throttledPlan.Updates) != 0 {
		t.Fatalf("expected post-reset recent attempt to throttle at 10:03:00, got %d updates", len(throttledPlan.Updates))
	}

	// 5. 10:08:00（过了 10:02:30 后的 5m 新鲜窗口）：再次放行复查并恢复正常。
	now = t0.Add(8 * time.Minute)
	refresher.ProbeFor = chatgptResolver(fakeQuotaProbe{
		results: map[string]channels.QuotaProbeResult{
			"tok-short-reset": {Outcome: channels.ProbeOK, Quota: intPtr(6), ImageQuotaUnknown: boolPtr(false)},
		},
	})
	recRes, err := refresher.Refresh(context.Background(), ProbeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if recRes.Probed.OK != 1 {
		t.Fatalf("expected recovery probe OK=1, got %+v", recRes.Probed)
	}
	snap, _ := pool.GetAccount("tok-short-reset")
	if snap.Status != StatusNormal || snap.Quota != 6 {
		t.Fatalf("expected recovered normal account quota=6, got %+v", snap)
	}
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }
