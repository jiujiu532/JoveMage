package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func reconcileRaw(token, source, status, groupID string, quota int) map[string]any {
	raw := map[string]any{"access_token": token, "source_type": source}
	if status != "" {
		raw["status"] = status
	}
	if groupID != "" {
		raw["group_id"] = groupID
	}
	if quota != 0 {
		raw["quota"] = quota
	}
	return raw
}

func TestPoolReconcileInsertsNewAndSyncsDurableConfig(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})

	if err := pool.Reconcile(context.Background(), []map[string]any{
		reconcileRaw("tok-a", "web", "正常", "g1", 3),
		reconcileRaw("tok-b", "vivify", "正常", "", 0),
	}, 7); err != nil {
		t.Fatal(err)
	}
	if pool.AppliedGeneration() != 7 {
		t.Fatalf("generation = %d, want 7", pool.AppliedGeneration())
	}

	res, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pool.Release(res)

	// group_id 必须同步进 snapshot Fields（供 bind/unbind 可见）。
	foundGroup := false
	for _, snap := range pool.repo.List() {
		if snap.AccessToken == "tok-a" {
			if asString(snap.Fields["group_id"]) != "g1" {
				t.Fatalf("durable group_id not synced: %+v", snap.Fields["group_id"])
			}
			foundGroup = true
		}
	}
	if !foundGroup {
		t.Fatal("tok-a account missing after reconcile")
	}
}

func TestPoolReconcilePreservesRuntimeOutcome(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	raw := reconcileRaw("tok-limited", "web", "正常", "", 5)
	repo := NewMemoryRepository()
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})

	if err := pool.Reconcile(context.Background(), []map[string]any{raw}, 1); err != nil {
		t.Fatal(err)
	}
	// 运行时把账号标记为限流（未持久化）。
	account, _ := repo.Get("tok-limited")
	applied, ok := repo.Apply(account.Identity(), func(snap AccountSnapshot) AccountSnapshot {
		return ApplyTransition(snap, ExhaustedOutcome("taste_exhausted").Transition, now)
	})
	if !ok {
		t.Fatal("apply runtime outcome failed")
	}
	if applied.Status != StatusLimited {
		t.Fatalf("runtime status = %s, want 限流", applied.Status)
	}

	// 无关的 bind/delete 触发 reconcile：durable status 未变，runtime 限流必须保留。
	if err := pool.Reconcile(context.Background(), []map[string]any{raw}, 2); err != nil {
		t.Fatal(err)
	}
	after, _ := repo.Get(applied.Identity())
	if after.Status != StatusLimited {
		t.Fatalf("runtime outcome lost after reconcile: %s", after.Status)
	}
	// 未持久化的 runtime Fields 键保留。
	if asString(after.Fields["last_remote_check_event"]) == "" && asString(after.Fields["last_remote_check_result"]) == "" {
		t.Fatalf("runtime-only fields lost: %+v", after.Fields)
	}
}

func TestPoolReconcileHonorsDurableStatusChange(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository()
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})

	if err := pool.Reconcile(context.Background(), []map[string]any{
		reconcileRaw("tok-admin", "web", "正常", "", 9),
	}, 1); err != nil {
		t.Fatal(err)
	}

	// 管理端禁用：durable status 显式变化，必须采纳为不可选。
	if err := pool.Reconcile(context.Background(), []map[string]any{
		reconcileRaw("tok-admin", "web", "禁用", "", 9),
	}, 2); err != nil {
		t.Fatal(err)
	}
	account, _ := repo.Get("tok-admin")
	if account.Status != StatusDisabled {
		t.Fatalf("durable disable not honored: %s", account.Status)
	}
	if _, err := pool.Select(context.Background(), SelectOptions{}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("disabled account must not be selectable: %v", err)
	}

	// 重新启用：durable status 又变化回正常，恢复可选资格。
	if err := pool.Reconcile(context.Background(), []map[string]any{
		reconcileRaw("tok-admin", "web", "正常", "", 9),
	}, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Select(context.Background(), SelectOptions{}); err != nil {
		t.Fatalf("re-enabled account must be selectable: %v", err)
	}
}

func TestPoolReconcileRemovesDeletedAccountAndTombstonesInFlight(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	raws := []map[string]any{
		reconcileRaw("tok-del", "web", "正常", "", 3),
		reconcileRaw("tok-keep", "web", "正常", "", 3),
	}
	repo := NewMemoryRepository()
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 2, NewID: sequentialID()})
	if err := pool.Reconcile(context.Background(), raws, 1); err != nil {
		t.Fatal(err)
	}

	// 先占用 "tok-del" 的 image slot，制造 in-flight。
	res, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 找出幸存账号（tok-keep）的 opaque identity。
	var kept string
	for _, snap := range repo.List() {
		if snap.AccessToken == "tok-keep" {
			kept = snap.Identity()
		}
	}
	if kept == "" {
		t.Fatal("tok-keep account missing")
	}
	if res.AccountID == kept {
		t.Fatal("round-robin should have selected tok-del first")
	}

	// durable 删除 tok-del：in-flight=1 → tombstone，不再新选；另一个账号仍可用。
	if err := pool.Reconcile(context.Background(), []map[string]any{reconcileRaw("tok-keep", "web", "正常", "", 3)}, 2); err != nil {
		t.Fatal(err)
	}
	if pool.UnavailableErr() != nil {
		t.Fatalf("reconcile must not fail-closed: %v", pool.UnavailableErr())
	}
	if _, tomb := pool.tombstones[res.AccountID]; !tomb {
		t.Fatal("in-flight deleted account must be tombstoned")
	}
	if pool.InFlight(res.AccountID) != 1 {
		t.Fatalf("tombstone lost in-flight: %d", pool.InFlight(res.AccountID))
	}
	// tombstone 账号不再参与新 selection。
	next, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatalf("kept account must remain selectable: %v", err)
	}
	if next.AccountID != kept {
		t.Fatalf("tombstone account selected: %s", next.AccountID)
	}
	pool.Release(next)

	// 释放 tombstone 账号的最后一次 in-flight → 从仓库清理。
	pool.Release(res)
	if _, ok := repo.Get(kept); !ok {
		t.Fatalf("kept account must still exist: %s", kept)
	}
	if pool.InFlight(res.AccountID) != 0 {
		t.Fatalf("tombstone release left in-flight: %d", pool.InFlight(res.AccountID))
	}
	if _, tomb := pool.tombstones[res.AccountID]; tomb {
		t.Fatal("tombstone must be cleared after last release")
	}
	// 已删除账号必须从仓库移除。
	if _, ok := repo.Get(res.AccountID); ok {
		t.Fatalf("deleted account still in repo: %s", res.AccountID)
	}
	// kept 账号仍可正常选择。
	if _, err := pool.Select(context.Background(), SelectOptions{}); err != nil {
		t.Fatalf("kept account must remain selectable: %v", err)
	}
}

func TestPoolReconcileRejectsStaleGeneration(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }})
	if err := pool.Reconcile(context.Background(), []map[string]any{reconcileRaw("tok-a", "web", "", "", 0)}, 5); err != nil {
		t.Fatal(err)
	}
	err := pool.Reconcile(context.Background(), []map[string]any{reconcileRaw("tok-a", "web", "", "", 0)}, 4)
	if err == nil || !strings.Contains(err.Error(), "stale reconcile") {
		t.Fatalf("stale generation must be rejected: %v", err)
	}
	if pool.AppliedGeneration() != 5 {
		t.Fatalf("applied generation regressed: %d", pool.AppliedGeneration())
	}
}

func TestPoolReconcileAllowsSameGenerationIdempotentReplay(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})
	items := []map[string]any{reconcileRaw("tok-a", "web", "正常", "", 1)}
	if err := pool.Reconcile(context.Background(), items, 9); err != nil {
		t.Fatal(err)
	}
	// 同 generation 完全一致重放（committed-but-degraded 后的 read-back 重试）必须幂等成功。
	if err := pool.Reconcile(context.Background(), items, 9); err != nil {
		t.Fatalf("same-generation replay must succeed: %v", err)
	}
	if len(pool.repo.List()) != 1 {
		t.Fatalf("replay duplicated accounts: %d", len(pool.repo.List()))
	}
}

func TestPoolMarkUnavailableFailClosesSelectAndRecoversOnReconcile(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})
	pool.MarkUnavailable(errors.New("committed but read-back degraded"))

	if _, err := pool.Select(context.Background(), SelectOptions{}); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("select must fail-closed: %v", err)
	}
	if err := pool.Reconcile(context.Background(), []map[string]any{reconcileRaw("tok-a", "web", "正常", "", 1)}, 1); err != nil {
		t.Fatalf("reconcile is the recovery path and must succeed: %v", err)
	}
	if pool.UnavailableErr() != nil {
		t.Fatal("unavailableErr must be cleared after successful reconcile")
	}
	// 恢复后旧（可能含已删除凭据）快照不再被使用：以新 read-back 为准。
	if _, err := pool.Select(context.Background(), SelectOptions{}); err != nil {
		t.Fatalf("select must resume after recovery: %v", err)
	}
}

func TestPoolReconcileSkipsTombstoneReappearance(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository()
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	if err := pool.Reconcile(context.Background(), []map[string]any{
		reconcileRaw("tok-gone", "web", "正常", "", 1),
	}, 1); err != nil {
		t.Fatal(err)
	}
	res, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// durable 删除（in-flight=1 → tombstone）。
	if err := pool.Reconcile(context.Background(), nil, 2); err != nil {
		t.Fatal(err)
	}
	if _, tomb := pool.tombstones[res.AccountID]; !tomb {
		t.Fatal("in-flight deleted account must be tombstoned")
	}
	// tombstone 账号以旧 identity 在 durable 重新出现：不得复活（仍排除选择）。
	if err := pool.Reconcile(context.Background(), []map[string]any{reconcileRaw("tok-gone", "web", "正常", "", 1)}, 3); err != nil {
		t.Fatal(err)
	}
	if _, tomb := pool.tombstones[res.AccountID]; !tomb {
		t.Fatal("tombstone must persist across reappearance while in-flight")
	}
	if _, err := pool.Select(context.Background(), SelectOptions{}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("reappeared tombstone account must stay unselectable: %v", err)
	}
	// 最后一次 release 后才清理。
	pool.Release(res)
	if _, ok := repo.Get(res.AccountID); ok {
		t.Fatal("tombstone account must be removed after last release")
	}
}

func TestPoolReconcileHonorsDurableQuotaChangeWithJSONNumbers(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository()
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})

	// 生产 durable raw 经 jsonio.Unmarshal（UseNumber）解码，数值字段是 json.Number
	// 而不是 float64；asInt 必须能读取，否则快照配额恒为 0、管理端额度调整无法采纳。
	if err := pool.Reconcile(context.Background(), []map[string]any{{
		"access_token": "tok-q", "source_type": "web", "status": "正常", "quota": json.Number("5"),
	}}, 1); err != nil {
		t.Fatal(err)
	}
	account, _ := repo.Get("tok-q")
	if account.Quota != 5 {
		t.Fatalf("quota = %d, want 5", account.Quota)
	}
	// 管理端把额度改为 8：reconcile 必须采纳 durable 值。
	if err := pool.Reconcile(context.Background(), []map[string]any{{
		"access_token": "tok-q", "source_type": "web", "status": "正常", "quota": json.Number("8"),
	}}, 2); err != nil {
		t.Fatal(err)
	}
	after, _ := repo.Get("tok-q")
	if after.Quota != 8 {
		t.Fatalf("durable quota change not honored: %d", after.Quota)
	}
}

// TestPoolReconcileDoesNotReviveClearedVolatileFields 验证 Minor：
// mergeReconciledSnapshot 绝不复活已被 durable 清除的易失冷却/重置/错误/验证字段。
func TestPoolReconcileDoesNotReviveClearedVolatileFields(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository()
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})

	volatileKeys := []string{
		"restore_at",
		"quota_reset_at",
		"rate_limited_until",
		"cooldown_until",
		"reset_at",
		"reset_after",
		"last_refresh_error",
		"verification_required",
		"verification_reason",
		"verification_set_at",
		"client_id",
	}

	initial := map[string]any{
		"access_token":          "tok-volatile",
		"source_type":           "web",
		"status":                StatusLimited,
		"quota":                 0,
		"client_id":             CodexOAuthClientID,
		"restore_at":            now.Add(10 * time.Minute).Format(time.RFC3339),
		"quota_reset_at":        now.Add(10 * time.Minute).Format(time.RFC3339),
		"rate_limited_until":    now.Add(10 * time.Minute).Format(time.RFC3339),
		"cooldown_until":        now.Add(10 * time.Minute).Format(time.RFC3339),
		"reset_at":              now.Add(10 * time.Minute).Format(time.RFC3339),
		"reset_after":           now.Add(10 * time.Minute).Format(time.RFC3339),
		"last_refresh_error":    "old refresh failure",
		"verification_required": true,
		"verification_reason":   "old challenge",
		"verification_set_at":   now.Format(time.RFC3339),
		"custom_note":           "keep-me",
	}
	if err := pool.Reconcile(context.Background(), []map[string]any{initial}, 1); err != nil {
		t.Fatal(err)
	}
	// 运行期累加当日生图用量，验证 Reconcile 保留最新 DailyImageDate/DailyImageCount 并同步写回 Fields
	pool.RecordDailyImageUsage(opaqueAccountID("tok-volatile"), 4, now)

	// durable 侧清除全部易失冷却/重置/错误/验证/client_id 字段并恢复正常。
	cleaned := map[string]any{
		"access_token": "tok-volatile",
		"source_type":  "web",
		"status":       StatusNormal,
		"quota":        5,
	}
	if err := pool.Reconcile(context.Background(), []map[string]any{cleaned}, 2); err != nil {
		t.Fatal(err)
	}

	after, ok := repo.Get("tok-volatile")
	if !ok {
		t.Fatal("account missing after reconcile")
	}
	for _, key := range volatileKeys {
		if _, exists := after.Fields[key]; exists {
			t.Fatalf("cleared volatile field %q was revived in Fields: %+v", key, after.Fields)
		}
	}
	if after.Fields["custom_note"] != "keep-me" {
		t.Fatalf("non-volatile runtime field should be preserved, got %#v", after.Fields["custom_note"])
	}
	wantDate := DailyImageDateInShanghai(now)
	if after.DailyImageDate != wantDate || after.DailyImageCount != 4 ||
		asString(after.Fields["daily_image_date"]) != wantDate || asInt(after.Fields["daily_image_count"]) != 4 {
		t.Fatalf("daily usage not synced back to Fields after reconcile: date=%q count=%d fields=%#v",
			after.DailyImageDate, after.DailyImageCount, after.Fields)
	}
}
