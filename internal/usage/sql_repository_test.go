package usage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/storage"
)

func openTestUsageSQLStore(t *testing.T, dbPath, instanceID string, mode storage.OpenMode) *storage.SQLStore {
	t.Helper()
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       mode,
		InstanceID: instanceID,
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL(%v) failed: %v", mode, err)
	}
	return store
}

func newTestSQLUsageDomain(t *testing.T) (*SQLUsageDomain, *storage.SQLStore, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	store := openTestUsageSQLStore(t, dbPath, "jm_usage_test_01", storage.OpenModeInitializeFresh)
	t.Cleanup(func() { _ = store.Close() })

	domain, err := NewSQLUsageDomain(context.Background(), store)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain failed: %v", err)
	}
	return domain, store, dbPath
}

func TestSQLUsageAppendDedupCaseSensitiveAndSanitize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, store, _ := newTestSQLUsageDomain(t)

	var audits []AuditEvent
	domain.SetAuditFunc(func(ev AuditEvent) {
		audits = append(audits, ev)
	})

	// 1. 正常追加并验证敏感字段脱敏。
	raw := makeEntry("Settle-01", ActionImage, ResultSuccess, 1000)
	raw.Note = "Authorization: Bearer sk-live-secret-token-1234567890"
	raw.Cost = Cost{Raw: map[string]any{
		"credits":      2.5,
		"quota":        1,
		"access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1In0.sig_secret_tail",
	}}
	raw.Extra = map[string]any{
		"api_key_id": "key-alpha",
		"password":   "super-secret-pw",
	}

	first, err := domain.Append(ctx, raw, WriteMeta{}, Actor{ID: "admin", RequestID: "req-1", TraceID: "tr-1"})
	if err != nil {
		t.Fatalf("first Append failed: %v", err)
	}
	if first.Idempotent || first.Generation != 1 || first.CurrentGeneration != 1 || first.PreviousGeneration != 0 {
		t.Fatalf("unexpected first result: %+v", first)
	}
	if domain.Generation() != 1 {
		t.Fatalf("domain.Generation() = %d, want 1", domain.Generation())
	}
	if len(audits) != 1 || audits[0].Action != "append_usage" || audits[0].Generation != 1 {
		t.Fatalf("audits = %+v", audits)
	}

	// 校验数据库载荷已脱敏。
	var persistedRow storage.ChannelUsageRow
	if err := store.DB().Where("entry_id_hash = ?", storage.HashKeySHA256("Settle-01")).First(&persistedRow).Error; err != nil {
		t.Fatalf("read persisted row failed: %v", err)
	}
	payloadText := string(persistedRow.PayloadJSON)
	for _, secret := range []string{"sk-live-secret-token", "super-secret-pw", "eyJzdWIi", "sig_secret_tail"} {
		if strings.Contains(payloadText, secret) {
			t.Fatalf("secret %q leaked into payload_json: %s", secret, payloadText)
		}
	}
	if persistedRow.APIKeyID != "key-alpha" || persistedRow.CreditsCost != 2.5 || persistedRow.QuotaCost != 1 {
		t.Fatalf("indexed columns mismatch: %+v", persistedRow)
	}

	// 2. 相同 entry_id 重复追加 -> 幂等 no-op（Idempotent=true、不双写、不推进 generation、不占 idempotency_key、不发审计）。
	dup, err := domain.Append(ctx, makeEntry("Settle-01", ActionImage, ResultSuccess, 2000), WriteMeta{IdempotencyKey: "dup-key"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("dup Append failed: %v", err)
	}
	if !dup.Idempotent || dup.Generation != 1 || dup.CurrentGeneration != 1 || dup.PreviousGeneration != 1 {
		t.Fatalf("dup result = %+v, want Idempotent=true gen=1", dup)
	}
	if domain.Generation() != 1 {
		t.Fatalf("dup must not bump generation: got %d", domain.Generation())
	}
	if len(audits) != 1 {
		t.Fatalf("dup must not emit audit: got %d", len(audits))
	}

	// 3. 大小写不同的 entry_id（"settle-01" vs "Settle-01"）必须视为不同结算记录；
	//    同时验证前面 dup no-op 未占用 "dup-key"。
	lower, err := domain.Append(ctx, makeEntry("settle-01", ActionEdit, ResultFailed, 1500), WriteMeta{IdempotencyKey: "dup-key"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("case-sensitive Append failed: %v", err)
	}
	if lower.Idempotent || lower.Generation != 2 || lower.PreviousGeneration != 1 {
		t.Fatalf("lower result = %+v, want gen=2", lower)
	}

	var count int64
	if err := store.DB().Model(&storage.ChannelUsageRow{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("row count = %d, want 2", count)
	}

	// 4. 非法条目返回 UsageValidationError。
	bad := makeEntry("bad", "bogus", ResultSuccess, 100)
	_, err = domain.Append(ctx, bad, WriteMeta{}, Actor{ID: "admin"})
	var valErr *UsageValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected UsageValidationError, got %T: %v", err, err)
	}
}

func TestSQLUsageGenerationCASAndIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, _, _ := newTestSQLUsageDomain(t)

	// expected_generation = 0 匹配。
	first, err := domain.Append(ctx, makeEntry("e1", ActionImage, ResultSuccess, 100), WriteMeta{
		ExpectedGeneration: u64p(0),
		IdempotencyKey:     "idem-1",
	}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("first append failed: %v", err)
	}
	if first.Generation != 1 || first.Idempotent {
		t.Fatalf("first = %+v", first)
	}

	// 同 key 同请求重放 -> Idempotent=true，不推进 generation。
	replay, err := domain.Append(ctx, makeEntry("e1", ActionImage, ResultSuccess, 100), WriteMeta{
		ExpectedGeneration: u64p(999), // 幂等重放先于 expected_generation 返回原结果
		IdempotencyKey:     "idem-1",
	}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if !replay.Idempotent || replay.Generation != 1 || replay.CurrentGeneration != 1 {
		t.Fatalf("replay = %+v", replay)
	}

	// 同 key 不同请求 -> UsageIdempotencyConflictError。
	_, err = domain.Append(ctx, makeEntry("e2", ActionImage, ResultFailed, 200), WriteMeta{
		IdempotencyKey: "idem-1",
	}, Actor{ID: "admin"})
	var idemErr *UsageIdempotencyConflictError
	if !errors.As(err, &idemErr) {
		t.Fatalf("expected UsageIdempotencyConflictError, got %T: %v", err, err)
	}

	// 错误 expected_generation -> UsageGenerationConflictError。
	_, err = domain.Append(ctx, makeEntry("e2", ActionImage, ResultSuccess, 200), WriteMeta{
		ExpectedGeneration: u64p(0),
	}, Actor{ID: "admin"})
	var genErr *UsageGenerationConflictError
	if !errors.As(err, &genErr) {
		t.Fatalf("expected UsageGenerationConflictError, got %T: %v", err, err)
	}
	if genErr.Expected != 0 || genErr.Current != 1 {
		t.Fatalf("genErr = %+v, want expected=0 current=1", genErr)
	}
	if domain.Generation() != 1 {
		t.Fatalf("domain.Generation() = %d, want 1", domain.Generation())
	}
}

func TestSQLUsageAppendInTxCommitRollbackAndDedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, store, _ := newTestSQLUsageDomain(t)

	// 1. 外层事务回滚时，AppendInTx 写入的用量行与 generation 一同回滚。
	rollbackSentinel := errors.New("task transition failed")
	err := store.WithTx(ctx, func(tx *gorm.DB) error {
		inserted, _, err := domain.AppendInTx(tx, makeEntry("tx-rollback", ActionImage, ResultSuccess, 100))
		if err != nil {
			return err
		}
		if !inserted {
			return errors.New("expected inserted=true")
		}
		return rollbackSentinel
	})
	if !errors.Is(err, rollbackSentinel) {
		t.Fatalf("expected rollback sentinel, got %v", err)
	}
	rows, err := domain.Query(ctx, storage.UsageQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("rolled-back entry must not persist: %+v", rows)
	}
	dbGen, err := store.GetDomainGeneration(ctx, storage.DomainChannelUsage)
	if err != nil || dbGen != 0 {
		t.Fatalf("db generation after rollback = %d err=%v, want 0", dbGen, err)
	}

	// 2. 外层事务提交成功，且同 entry_id 再次在事务中结算返回 inserted=false。
	err = store.WithTx(ctx, func(tx *gorm.DB) error {
		entry := makeEntry("tx-commit", ActionImage, ResultSuccess, 200)
		entry.Extra = map[string]any{"api_key_id": "key-tx"}
		inserted, item, err := domain.AppendInTx(tx, entry)
		if err != nil || !inserted || item["id"] != "tx-commit" {
			return fmt.Errorf("first AppendInTx inserted=%v item=%v err=%v", inserted, item, err)
		}
		dupInserted, _, err := domain.AppendInTx(tx, entry)
		if err != nil || dupInserted {
			return fmt.Errorf("second AppendInTx dupInserted=%v err=%v", dupInserted, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("commit tx failed: %v", err)
	}
	if err := domain.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if domain.Generation() != 1 {
		t.Fatalf("generation after AppendInTx commit = %d, want 1", domain.Generation())
	}
}

func TestSQLUsageRunRetentionAggregatesPreservesAndNoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, store, _ := newTestSQLUsageDomain(t)

	fixedNow := time.Date(2026, 6, 15, 8, 30, 0, 0, time.UTC)
	domain.WithClock(func() time.Time { return fixedNow })

	oldDay := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)  // 45 天前（过期）
	recent := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC) // 5 天前（保留）

	e1 := makeEntry("old-1", ActionImage, ResultSuccess, float64(oldDay.Unix()))
	e1.Cost = Cost{Credits: 1.5, Quota: 2}
	e1.Extra = map[string]any{"api_key_id": "key-1", "caller_kind": "api_key"}

	e2 := makeEntry("old-2", ActionImage, ResultSuccess, float64(oldDay.Add(time.Hour).Unix()))
	e2.Cost = Cost{Credits: 0.5, Quota: 1}
	e2.Extra = map[string]any{"api_key_id": "key-1", "caller_kind": "api_key"}

	e3 := makeEntry("old-3", ActionChat, ResultFailed, float64(oldDay.Add(2*time.Hour).Unix()))
	e3.Cost = Cost{Credits: 3, Quota: 0}

	eRecent := makeEntry("recent-1", ActionImage, ResultSuccess, float64(recent.Unix()))
	eRecent.Cost = Cost{Credits: 4, Quota: 5}
	eRecent.Extra = map[string]any{"api_key_id": "key-1", "caller_kind": "api_key"}

	for _, e := range []Entry{e1, e2, e3, eRecent} {
		if _, err := domain.Append(ctx, e, WriteMeta{}, Actor{ID: "admin"}); err != nil {
			t.Fatalf("seed Append(%s) failed: %v", e.ID, err)
		}
	}
	genBefore := domain.Generation()

	// 1. 首次 RunRetention：对 3 条过期明细生成 2 条日聚合行并删除 3 条过期明细，保留 recent-1。
	res, err := domain.RunRetention(ctx, 30, WriteMeta{IdempotencyKey: "ret-1"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("RunRetention failed: %v", err)
	}
	if res.RetentionDays != 30 || res.DaysProcessed != 1 || res.AggregateRowsWritten != 2 || res.Deleted != 3 {
		t.Fatalf("unexpected retention result: %+v", res)
	}
	if res.Generation != genBefore+1 || domain.Generation() != genBefore+1 {
		t.Fatalf("generation = %d/%d, want %d", res.Generation, domain.Generation(), genBefore+1)
	}

	// 验证库中剩余 3 行：2 条聚合行 + 1 条 recent-1 明细行。
	items, err := domain.Query(ctx, storage.UsageQuery{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("remaining items = %d, want 3: %+v", len(items), items)
	}
	var aggCount int
	for _, it := range items {
		if storage.IsAggregateRow(it) {
			aggCount++
			if !strings.HasPrefix(asString(it["trace_id"]), "daily-agg:2026-05-01:") {
				t.Fatalf("unexpected aggregate trace_id: %v", it["trace_id"])
			}
		}
	}
	if aggCount != 2 {
		t.Fatalf("aggregate count = %d, want 2", aggCount)
	}

	// 2. 再次执行 RunRetention（无过期明细）：必须是纯 no-op，不推进 generation、不删聚合行、不占 idempotency_key。
	genAfterFirst := domain.Generation()
	noop, err := domain.RunRetention(ctx, 30, WriteMeta{IdempotencyKey: "ret-noop"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("second RunRetention failed: %v", err)
	}
	if noop.Deleted != 0 || noop.AggregateRowsWritten != 0 || noop.Generation != genAfterFirst || domain.Generation() != genAfterFirst {
		t.Fatalf("expected noop retention, got %+v (domain gen=%d)", noop, domain.Generation())
	}

	// 3. 验证 SummarizeByAPIKey 在归档后仍准确统计 2(聚合) + 1(明细) = 3 次调用、credits=6、quota=8！
	summary, err := domain.SummarizeByAPIKey(ctx)
	if err != nil {
		t.Fatalf("SummarizeByAPIKey failed: %v", err)
	}
	k1 := summary["key-1"]
	if k1.TotalCalls != 3 || k1.SuccessCalls != 3 || k1.FailedCalls != 0 || k1.Credits != 6 || k1.Quota != 8 {
		t.Fatalf("key-1 summary after retention = %+v, want total=3 success=3 failed=0 credits=6 quota=8", k1)
	}

	// 4. 再补写一条同日过期明细并重新执行 RunRetention（复用刚才未被占用的 ret-noop 键）：
	//    已有 daily-agg 幂等键跳过重复写入，仅删除新过期明细，原有聚合行永不被删。
	extraOld := makeEntry("old-4", ActionChat, ResultFailed, float64(oldDay.Add(3*time.Hour).Unix()))
	if _, err := domain.Append(ctx, extraOld, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	genAfterExtra := domain.Generation()
	res2, err := domain.RunRetention(ctx, 30, WriteMeta{IdempotencyKey: "ret-noop"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("third RunRetention failed: %v", err)
	}
	if res2.Idempotent || res2.AggregateRowsWritten != 0 || res2.Deleted != 1 || res2.Generation != genAfterExtra+1 {
		t.Fatalf("unexpected third retention result: %+v", res2)
	}
	var aggRows int64
	if err := store.DB().Model(&storage.ChannelUsageRow{}).Where("is_aggregate = ?", true).Count(&aggRows).Error; err != nil {
		t.Fatal(err)
	}
	if aggRows != 2 {
		t.Fatalf("aggregates in DB = %d, want 2 (never deleted)", aggRows)
	}
}

func TestSQLUsageQueryFiltersOrderLimitAndDBErrorPropagation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, store, _ := newTestSQLUsageDomain(t)

	entries := []Entry{
		{ID: "u1", TS: 100, TraceID: "tr-1", Channel: "chatgpt", AccountID: "acc-a", Action: ActionImage, Result: ResultSuccess, Cost: Cost{Credits: 1, Quota: 1}, Extra: map[string]any{"api_key_id": "k1"}},
		{ID: "u2", TS: 200, TraceID: "tr-2", Channel: "vivify", AccountID: "acc-b", Action: ActionImage, Result: ResultFailed, Cost: Cost{Credits: 2, Quota: 0}, Extra: map[string]any{"api_key_id": "k1"}},
		{ID: "u3", TS: 200, TraceID: "tr-3", Channel: "chatgpt", AccountID: "acc-a", Action: ActionEdit, Result: ResultSuccess, Cost: Cost{Credits: 3, Quota: 2}, Extra: map[string]any{"api_key_id": "k2"}},
		{ID: "u4", TS: 300, TraceID: "tr-4", Channel: "igly", AccountID: "acc-c", Action: ActionImage, Result: ResultSuccess, Cost: Cost{Credits: 4, Quota: 1}, Extra: map[string]any{"api_key_id": "k2"}},
	}
	for _, e := range entries {
		if _, err := domain.Append(ctx, e, WriteMeta{}, Actor{ID: "admin"}); err != nil {
			t.Fatal(err)
		}
	}

	// 全量按 ts DESC, seq_id DESC 排序。
	all, err := domain.Query(ctx, storage.UsageQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 || asString(all[0]["id"]) != "u4" || asString(all[1]["id"]) != "u3" || asString(all[2]["id"]) != "u2" || asString(all[3]["id"]) != "u1" {
		t.Fatalf("unexpected order: %+v", all)
	}

	// 按 channel + operation + account 过滤。
	filtered, err := domain.Query(ctx, storage.UsageQuery{
		Channel:   "chatgpt",
		AccountID: "acc-a",
		Operation: ActionEdit,
		Limit:     10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || asString(filtered[0]["id"]) != "u3" {
		t.Fatalf("filtered = %+v", filtered)
	}

	// 按时间区间 [150, 250] 过滤 + limit=1。
	from, to := 150.0, 250.0
	ranged, err := domain.Query(ctx, storage.UsageQuery{From: &from, To: &to, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(ranged) != 1 || asString(ranged[0]["id"]) != "u3" {
		t.Fatalf("ranged = %+v", ranged)
	}

	// SummarizeByAPIKey 与 SummarizeByChannelAccount 精准汇总。
	byKey, err := domain.SummarizeByAPIKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if byKey["k1"] != (APIKeyUsageSummary{TotalCalls: 2, SuccessCalls: 1, FailedCalls: 1, Credits: 3, Quota: 1}) {
		t.Fatalf("k1 summary = %+v", byKey["k1"])
	}
	if byKey["k2"] != (APIKeyUsageSummary{TotalCalls: 2, SuccessCalls: 2, FailedCalls: 0, Credits: 7, Quota: 3}) {
		t.Fatalf("k2 summary = %+v", byKey["k2"])
	}

	byChAcc, err := domain.SummarizeByChannelAccount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if byChAcc["chatgpt:acc-a"].TotalCalls != 2 || byChAcc["chatgpt:acc-a"].Quota != 3 {
		t.Fatalf("chatgpt:acc-a summary = %+v", byChAcc["chatgpt:acc-a"])
	}

	// 关闭数据库后 Query / SummarizeByAPIKey 必须返回真实错误，绝不返回空切片掩盖故障！
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.Query(ctx, storage.UsageQuery{Limit: 10}); err == nil {
		t.Fatal("expected real DB error on Query after Close, got nil")
	}
	if _, err := domain.SummarizeByAPIKey(ctx); err == nil {
		t.Fatal("expected real DB error on SummarizeByAPIKey after Close, got nil")
	}
}

func TestSQLUsageRestartPersistenceAndReload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	const instID = "jm_usage_restart_01"

	store1 := openTestUsageSQLStore(t, dbPath, instID, storage.OpenModeInitializeFresh)
	dom1, err := NewSQLUsageDomain(ctx, store1)
	if err != nil {
		t.Fatal(err)
	}
	e := makeEntry("persist-1", ActionImage, ResultSuccess, 500)
	e.Extra = map[string]any{"api_key_id": "k-persist"}
	if _, err := dom1.Append(ctx, e, WriteMeta{IdempotencyKey: "k-idem"}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// 重启重新打开同一 SQLite 实例：generation 与数据完整保留。
	store2 := openTestUsageSQLStore(t, dbPath, instID, storage.OpenModeOpenExisting)
	defer func() { _ = store2.Close() }()

	dom2, err := NewSQLUsageDomain(ctx, store2)
	if err != nil {
		t.Fatal(err)
	}
	if dom2.Generation() != 1 {
		t.Fatalf("restarted generation = %d, want 1", dom2.Generation())
	}
	items, err := dom2.Query(ctx, storage.UsageQuery{Limit: 10})
	if err != nil || len(items) != 1 || asString(items[0]["id"]) != "persist-1" {
		t.Fatalf("restarted items = %+v err=%v", items, err)
	}

	// 模拟恢复覆盖后数据库 jm_domain_meta 变更，Reload 刷新 generation 并清空旧进程内幂等缓存。
	if _, err := dom2.Append(ctx, makeEntry("persist-2", ActionImage, ResultSuccess, 600), WriteMeta{IdempotencyKey: "stale-idem"}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	if err := store2.DB().Model(&storage.DomainMetaRow{}).
		Where("domain = ?", storage.DomainChannelUsage).
		Update("generation", 42).Error; err != nil {
		t.Fatal(err)
	}
	if err := dom2.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if dom2.Generation() != 42 {
		t.Fatalf("generation after Reload = %d, want 42", dom2.Generation())
	}
	// 旧幂等键已清空，复用同键执行不同条目不再触发旧冲突。
	if _, err := dom2.Append(ctx, makeEntry("persist-3", ActionEdit, ResultSuccess, 700), WriteMeta{IdempotencyKey: "stale-idem"}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("expected stale idempotency cache cleared by Reload, got %v", err)
	}
	if dom2.Generation() != 43 {
		t.Fatalf("generation after post-reload append = %d, want 43", dom2.Generation())
	}
}

func TestSQLUsageConcurrentAppendsNoRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, _, _ := newTestSQLUsageDomain(t)

	const workers = 6
	const perWorker = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers*perWorker)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				e := makeEntry(fmt.Sprintf("c-w%d-i%d", worker, i), ActionImage, ResultSuccess, float64(1000+worker*100+i))
				e.Extra = map[string]any{"api_key_id": fmt.Sprintf("key-%d", worker%2)}
				if _, err := domain.Append(ctx, e, WriteMeta{}, Actor{ID: "admin"}); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent Append failed: %v", err)
	}

	if domain.Generation() != workers*perWorker {
		t.Fatalf("generation = %d, want %d", domain.Generation(), workers*perWorker)
	}
	summary, err := domain.SummarizeByAPIKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary["key-0"].TotalCalls+summary["key-1"].TotalCalls != workers*perWorker {
		t.Fatalf("unexpected concurrent summary: %+v", summary)
	}
}

// TestSQLUsageAppendInTxRefreshesGenerationWithoutManualReload 回归验证 W1：
// 外层事务经 AppendInTx 提交后，无需手动 Reload，Generation() 即刻反映最新已提交 generation，
// 不会永久漂移停滞在 0；而回滚的 AppendInTx 不会污染 Generation()。
func TestSQLUsageAppendInTxRefreshesGenerationWithoutManualReload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	domain, store, _ := newTestSQLUsageDomain(t)

	if domain.Generation() != 0 {
		t.Fatalf("initial generation = %d, want 0", domain.Generation())
	}

	// 1. 回滚的 AppendInTx 绝不推进 Generation()。
	rollbackErr := errors.New("abort settle")
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		if _, _, err := domain.AppendInTx(tx, makeEntry("settle-rb", ActionImage, ResultSuccess, 100)); err != nil {
			return err
		}
		return rollbackErr
	}); !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation after rolled-back AppendInTx = %d, want 0", got)
	}

	// 2. 提交 2 笔 AppendInTx 后，不调 Reload 直接调 Generation() 必须返回 2。
	for i := 1; i <= 2; i++ {
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			inserted, _, err := domain.AppendInTx(tx, makeEntry(fmt.Sprintf("settle-ok-%d", i), ActionImage, ResultSuccess, float64(100+i)))
			if err != nil || !inserted {
				return fmt.Errorf("AppendInTx #%d inserted=%v err=%v", i, inserted, err)
			}
			return nil
		}); err != nil {
			t.Fatalf("commit AppendInTx #%d failed: %v", i, err)
		}
		if got := domain.Generation(); got != uint64(i) {
			t.Fatalf("Generation() after AppendInTx #%d without Reload = %d, want %d", i, got, i)
		}
	}

	// 3. 随后带 idempotency_key 的 Append 提交与重放也能看到后续 AppendInTx 推进的新 CurrentGeneration。
	first, err := domain.Append(ctx, makeEntry("admin-after-settle", ActionImage, ResultSuccess, 200), WriteMeta{
		ExpectedGeneration: u64p(2),
		IdempotencyKey:     "idem-after-settle",
	}, Actor{ID: "admin"})
	if err != nil || first.Generation != 3 {
		t.Fatalf("Append after AppendInTx = (%+v, %v), want gen=3", first, err)
	}
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		_, _, err := domain.AppendInTx(tx, makeEntry("settle-ok-3", ActionImage, ResultSuccess, 300))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	replay, err := domain.Append(ctx, makeEntry("admin-after-settle", ActionImage, ResultSuccess, 200), WriteMeta{
		IdempotencyKey: "idem-after-settle",
	}, Actor{ID: "admin"})
	if err != nil || !replay.Idempotent || replay.Generation != 3 || replay.CurrentGeneration != 4 {
		t.Fatalf("replay CurrentGeneration must reflect concurrent AppendInTx: %+v err=%v", replay, err)
	}
}

// TestSQLUsageConcurrentGenerationCASReturnsConflict409 回归验证 W1：
// 在 Append 与 RunRetention 事务中途发生并发 generation 递增（无论触发 NextDomainGeneration 的
// 前置版本不匹配还是 CAS ErrGenerationConflict），均返回 *UsageGenerationConflictError（409）
// 而非原始 storage.ErrDatabaseUnavailable，且事务完整回滚。
func TestSQLUsageConcurrentGenerationCASReturnsConflict409(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("append_mid_tx_bump_returns_409_and_rolls_back", func(t *testing.T) {
		t.Parallel()
		domain, store, _ := newTestSQLUsageDomain(t)
		if _, err := domain.Append(ctx, makeEntry("seed-1", ActionImage, ResultSuccess, 100), WriteMeta{}, Actor{ID: "admin"}); err != nil {
			t.Fatal(err)
		}

		// 模拟事务读完 curGen=1 之后、调用 NextDomainGeneration 之前发生并发 generation 递增。
		if err := store.DB().Exec(`
			CREATE TRIGGER test_bump_usage_gen_on_insert
			AFTER INSERT ON jm_channel_usage
			BEGIN
				UPDATE jm_domain_meta SET generation = generation + 1 WHERE domain = 'channel_usage';
			END;
		`).Error; err != nil {
			t.Fatal(err)
		}

		_, err := domain.Append(ctx, makeEntry("raced-entry", ActionImage, ResultSuccess, 200), WriteMeta{
			ExpectedGeneration: u64p(1),
		}, Actor{ID: "admin"})
		var genErr *UsageGenerationConflictError
		if !errors.As(err, &genErr) {
			t.Fatalf("expected *UsageGenerationConflictError, got %T: %v", err, err)
		}
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			t.Fatalf("must not return ErrDatabaseUnavailable on generation CAS race: %v", err)
		}
		if genErr.Expected != 1 || genErr.Current != 2 {
			t.Fatalf("genErr = %+v, want expected=1 current=2", genErr)
		}
		// 事务必须回滚：raced-entry 未入库且 generation 回到 1。
		var cnt int64
		if err := store.DB().Model(&storage.ChannelUsageRow{}).Where("entry_id = ?", "raced-entry").Count(&cnt).Error; err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("raced-entry must roll back, found %d rows", cnt)
		}
	})

	t.Run("append_and_retention_next_gen_cas_error_returns_409_and_rolls_back", func(t *testing.T) {
		t.Parallel()
		domain, store, _ := newTestSQLUsageDomain(t)
		fixedNow := time.Date(2026, 6, 15, 8, 30, 0, 0, time.UTC)
		domain.WithClock(func() time.Time { return fixedNow })

		oldTS := float64(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC).Unix())
		if _, err := domain.Append(ctx, makeEntry("old-seed", ActionImage, ResultSuccess, oldTS), WriteMeta{}, Actor{ID: "admin"}); err != nil {
			t.Fatal(err)
		}

		// 注册一次性 GORM Before-Update 回调：在 NextDomainGeneration 执行条件 CAS Updates 前抢先递增 generation，
		// 精确触发 storage.ErrGenerationConflict。
		var armRace bool
		const cbName = "test:w1_usage_cas_race"
		if err := store.DB().Callback().Update().Before("gorm:update").Register(cbName, func(db *gorm.DB) {
			if !armRace || db.Statement == nil || db.Statement.Table != storage.TableDomainMeta {
				return
			}
			armRace = false
			_ = db.Session(&gorm.Session{NewDB: true, SkipHooks: true}).
				Exec("UPDATE "+storage.TableDomainMeta+" SET generation = generation + 1 WHERE domain = ?", storage.DomainChannelUsage).Error
		}); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.DB().Callback().Update().Remove(cbName) }()

		// 1. Append 命中 NextDomainGeneration CAS 冲突 -> *UsageGenerationConflictError 且回滚插入。
		armRace = true
		_, err := domain.Append(ctx, makeEntry("cas-raced-append", ActionImage, ResultSuccess, float64(fixedNow.Unix())), WriteMeta{
			ExpectedGeneration: u64p(1),
		}, Actor{ID: "admin"})
		var genErr *UsageGenerationConflictError
		if !errors.As(err, &genErr) {
			t.Fatalf("Append CAS race expected *UsageGenerationConflictError, got %T: %v", err, err)
		}
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			t.Fatalf("Append CAS race must not return ErrDatabaseUnavailable: %v", err)
		}
		var appendedCnt int64
		if err := store.DB().Model(&storage.ChannelUsageRow{}).Where("entry_id = ?", "cas-raced-append").Count(&appendedCnt).Error; err != nil {
			t.Fatal(err)
		}
		if appendedCnt != 0 {
			t.Fatalf("cas-raced-append must roll back, found %d", appendedCnt)
		}

		// 2. RunRetention 命中 NextDomainGeneration CAS 冲突 -> *UsageGenerationConflictError 且保留原明细不生成半成品聚合。
		armRace = true
		_, err = domain.RunRetention(ctx, 30, WriteMeta{
			ExpectedGeneration: u64p(1),
		}, Actor{ID: "admin"})
		genErr = nil
		if !errors.As(err, &genErr) {
			t.Fatalf("RunRetention CAS race expected *UsageGenerationConflictError, got %T: %v", err, err)
		}
		if errors.Is(err, storage.ErrDatabaseUnavailable) {
			t.Fatalf("RunRetention CAS race must not return ErrDatabaseUnavailable: %v", err)
		}
		var detailCnt, aggCnt int64
		if err := store.DB().Model(&storage.ChannelUsageRow{}).Where("is_aggregate = ?", false).Count(&detailCnt).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.DB().Model(&storage.ChannelUsageRow{}).Where("is_aggregate = ?", true).Count(&aggCnt).Error; err != nil {
			t.Fatal(err)
		}
		if detailCnt != 1 || aggCnt != 0 {
			t.Fatalf("RunRetention CAS race did not roll back cleanly: detail=%d agg=%d", detailCnt, aggCnt)
		}
	})
}
