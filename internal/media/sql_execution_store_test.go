package media

import (
	"context"
	"errors"
	"image/color"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
	"gorm.io/gorm"
)

func openTestMediaSQLStore(t *testing.T) *storage.SQLStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "jm_media_sql_test_01",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store
}

type sqlServiceHarness struct {
	sqlStore  *storage.SQLStore
	execStore *SQLExecutionStore
	catalog   *SQLCatalog
	tags      *SQLTagStore
	blobs     *LocalBlobStore
	clock     *testkit.ManualClock
	pool      *accounts.Pool
	cooldown  *policy.CooldownTracker
	circuit   *policy.CircuitBreaker
	proxyRes  *proxy.Resolver
	usageRepo *usage.UsageDomain
	logsRepo  *logs.LogsDomain
}

func newSQLServiceHarness(t *testing.T, rawAccounts []map[string]any) *sqlServiceHarness {
	t.Helper()
	sqlStore := openTestMediaSQLStore(t)
	execStore, err := NewSQLExecutionStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore: %v", err)
	}
	catalog, err := NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	tags, err := NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLTagStore: %v", err)
	}

	sb := testkit.NewSandbox(t)
	clock := testkit.NewManualClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))

	repo := accounts.NewMemoryRepository()
	pool := accounts.NewPool(repo, accounts.PoolConfig{
		Freshness:   5 * time.Minute,
		Concurrency: 4,
		Now:         clock.Now,
	})
	if len(rawAccounts) > 0 {
		if err := pool.Reconcile(context.Background(), rawAccounts, 1); err != nil {
			t.Fatalf("reconcile accounts: %v", err)
		}
	}

	cooldown := policy.NewCooldownTracker(policy.CooldownConfig{
		DefaultRateLimitWait: 30 * time.Second,
		Now:                  clock.Now,
	})
	circuit := policy.NewCircuitBreaker(policy.CircuitConfig{
		FailureThreshold: 3,
		Cooldown:         2 * time.Minute,
		Now:              clock.Now,
	})

	proxyReg := proxy.NewGroupRegistry()
	proxySel := proxy.NewSelector(nil, clock.Now)
	proxyRes := proxy.NewResolver(proxyReg, proxySel)

	blobs, err := NewLocalBlobStore(filepath.Join(sb.DataDir, "images"))
	if err != nil {
		t.Fatalf("NewLocalBlobStore: %v", err)
	}
	usageRepo := usage.NewUsageDomain(filepath.Join(sb.DataDir, "channel_usage.json"))
	logsRepo := logs.NewLogsDomain(filepath.Join(sb.DataDir, "logs.jsonl"))

	return &sqlServiceHarness{
		sqlStore:  sqlStore,
		execStore: execStore,
		catalog:   catalog,
		tags:      tags,
		blobs:     blobs,
		clock:     clock,
		pool:      pool,
		cooldown:  cooldown,
		circuit:   circuit,
		proxyRes:  proxyRes,
		usageRepo: usageRepo,
		logsRepo:  logsRepo,
	}
}

func (h *sqlServiceHarness) newService(t *testing.T, exec ChannelExecutor) *ImageService {
	t.Helper()
	svc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger: h.execStore,
		ResolveModel:    defaultTestModelResolver(),
		Executor:        exec,
		Pool:            h.pool,
		ProxyResolver:   h.proxyRes,
		Cooldown:        h.cooldown,
		Circuit:         h.circuit,
		Gallery:         Gallery{Blobs: h.blobs, Catalog: h.catalog, Tags: h.tags},
		UsageRepo:       h.usageRepo,
		CallLogs:        h.logsRepo,
		Now:             h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}
	return svc
}

func (h *sqlServiceHarness) usageCount(t *testing.T) int {
	t.Helper()
	items, err := h.usageRepo.Query(context.Background(), storage.UsageQuery{Limit: 100})
	if err != nil {
		t.Fatalf("usageRepo.Query failed: %v", err)
	}
	return len(items)
}

func testChatGPTAccount() []map[string]any {
	return []map[string]any{
		{
			"id":           "acc-sql-1",
			"channel_id":   "chatgpt",
			"source_type":  "web",
			"access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1IjoxfQ.sig_sql_1",
		},
	}
}

// TestSQLExecutionStoreNoDBConnectionHeldDuringUpstreamAndActiveTaskCount 验证核心红线：
// 上游生图阻塞期间数据库连接池 InUse 必须为 0（短事务释放连接），且 ImageService.ActiveTaskCount 准确反映在途任务。
func TestSQLExecutionStoreNoDBConnectionHeldDuringUpstreamAndActiveTaskCount(t *testing.T) {
	h := newSQLServiceHarness(t, testChatGPTAccount())
	pngBytes := makeValidPNG(t, 16, 16, color.RGBA{R: 20, G: 120, B: 220, A: 255})

	enteredUpstream := make(chan struct{})
	releaseUpstream := make(chan struct{})
	var upstreamInUse atomic.Int32
	var upstreamActiveCount atomic.Int32

	var svc *ImageService
	exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		upstreamInUse.Store(int32(h.sqlStore.PoolStats().InUse))
		upstreamActiveCount.Store(int32(svc.ActiveTaskCount()))
		close(enteredUpstream)
		<-releaseUpstream
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
			UpstreamID: "up-short-tx-1",
		}, nil
	})
	svc = h.newService(t, exec)

	if svc.ActiveTaskCount() != 0 {
		t.Fatalf("initial ActiveTaskCount = %d, want 0", svc.ActiveTaskCount())
	}

	done := make(chan error, 1)
	var result ExecuteResult
	go func() {
		var err error
		result, err = svc.Execute(context.Background(), ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-short-tx",
			IdempotencyKey: "idem-short-tx-1",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "a calm alpine lake",
			N:              1,
			ResponseFormat: "url",
		})
		done <- err
	}()

	select {
	case <-enteredUpstream:
	case err := <-done:
		t.Fatalf("Execute exited before entering upstream: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting to enter upstream")
	}
	if got := upstreamInUse.Load(); got != 0 {
		t.Fatalf("DB PoolStats.InUse while blocked in upstream = %d, want 0", got)
	}
	if got := h.sqlStore.PoolStats().InUse; got != 0 {
		t.Fatalf("DB PoolStats.InUse observed externally while blocked in upstream = %d, want 0", got)
	}
	if got := upstreamActiveCount.Load(); got != 1 {
		t.Fatalf("ActiveTaskCount while in upstream = %d, want 1", got)
	}
	close(releaseUpstream)

	if err := <-done; err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if svc.ActiveTaskCount() != 0 {
		t.Fatalf("ActiveTaskCount after completion = %d, want 0", svc.ActiveTaskCount())
	}
	if len(result.SavedRels) != 1 {
		t.Fatalf("SavedRels = %v, want 1", result.SavedRels)
	}

	// 验证落盘到 jm_image_tasks、jm_dedup_facts 与 jm_gallery_items 的完整一致性。
	rec, ok := h.execStore.Get(result.TaskID)
	if !ok || rec.Status != ExecStatusSucceeded || !rec.UsageRecorded {
		t.Fatalf("unexpected task record: ok=%v rec=%+v", ok, rec)
	}
	var fact storage.DedupFactRow
	if err := h.sqlStore.DB().Where("task_id = ?", result.TaskID).First(&fact).Error; err != nil {
		t.Fatalf("missing dedup fact: %v", err)
	}
	if !fact.UsageSettled || fact.Status != string(ExecStatusSucceeded) || fact.SettleKey != "img-"+result.TaskID {
		t.Fatalf("unexpected dedup fact: %+v", fact)
	}
	catItem, found := h.catalog.Get(result.SavedRels[0])
	if !found || asString(catItem.Extra["api_key_id"]) != "key-short-tx" || catItem.TaskID != result.TaskID {
		t.Fatalf("unexpected gallery catalog item: found=%v item=%+v", found, catItem)
	}
}

// TestSQLExecutionStoreIdempotencyConcurrencyCaseSensitivityAndConflict 验证：
//  1. 并发同幂等键仅触发 1 次上游，重放返回缓存结果且 0 新增计量；
//  2. 同幂等键不同负载返回 409 idempotency_conflict；
//  3. 幂等键严格区分大小写（"Idem-A" 与 "idem-a" 互不碰撞），且按调用方严格隔离；
//  4. 无幂等键请求允许重复提交（ScopeHash 为 NULL）；
//  5. 数据库唯一约束兜底拦截跨实例同 scope_hash 并发写入。
func TestSQLExecutionStoreIdempotencyConcurrencyCaseSensitivityAndConflict(t *testing.T) {
	h := newSQLServiceHarness(t, testChatGPTAccount())
	pngBytes := makeValidPNG(t, 12, 12, color.RGBA{R: 180, G: 60, B: 90, A: 255})

	var upstreamCalls atomic.Int32
	gate := make(chan struct{})
	firstStarted := make(chan struct{})
	var startOnce sync.Once

	exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		n := upstreamCalls.Add(1)
		if n == 1 {
			startOnce.Do(func() { close(firstStarted) })
			<-gate
		}
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
			UpstreamID: "up-idem",
		}, nil
	})
	svc := h.newService(t, exec)

	baseReq := ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-alpha",
		IdempotencyKey: "Idem-Case-1",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "sunset canyon",
		N:              1,
		ResponseFormat: "b64_json",
	}

	firstDone := make(chan struct{})
	var firstRes ExecuteResult
	var firstErr error
	go func() {
		defer close(firstDone)
		firstRes, firstErr = svc.Execute(context.Background(), baseReq)
	}()

	select {
	case <-firstStarted:
	case <-firstDone:
		t.Fatalf("first Execute exited before entering upstream: %v", firstErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first Execute to enter upstream")
	}
	// 并发同键请求 -> 409 request_in_progress，绝不再次调用上游。
	_, inFlightErr := svc.Execute(context.Background(), baseReq)
	var svcErr *ServiceError
	if !errors.As(inFlightErr, &svcErr) || svcErr.HTTPStatus != http.StatusConflict || svcErr.Code != ErrCodeRequestInProgress {
		t.Fatalf("expected 409 request_in_progress during concurrent same key, got %v", inFlightErr)
	}

	// 并发同键不同参数 -> 409 idempotency_conflict。
	diffReq := baseReq
	diffReq.Prompt = "different prompt"
	_, fpErr := svc.Execute(context.Background(), diffReq)
	if !errors.As(fpErr, &svcErr) || svcErr.HTTPStatus != http.StatusConflict || svcErr.Code != ErrCodeIdempotencyConflict {
		t.Fatalf("expected 409 idempotency_conflict during concurrent diff payload, got %v", fpErr)
	}

	close(gate)
	<-firstDone
	if firstErr != nil {
		t.Fatalf("first Execute failed: %v", firstErr)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstreamCalls = %d, want 1", upstreamCalls.Load())
	}

	// 完成后重放相同请求 -> Replayed=true、0 次新增上游、0 次新增用量。
	replayRes, replayErr := svc.Execute(context.Background(), baseReq)
	if replayErr != nil {
		t.Fatalf("replay Execute failed: %v", replayErr)
	}
	if !replayRes.Replayed || replayRes.TaskID != firstRes.TaskID {
		t.Fatalf("unexpected replay result: %+v", replayRes)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstreamCalls after replay = %d, want 1", upstreamCalls.Load())
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("usage count after replay = %d, want 1", got)
	}

	// 完成后同键不同参数 -> 409 idempotency_conflict。
	_, afterDiffErr := svc.Execute(context.Background(), diffReq)
	if !errors.As(afterDiffErr, &svcErr) || svcErr.HTTPStatus != http.StatusConflict || svcErr.Code != ErrCodeIdempotencyConflict {
		t.Fatalf("expected 409 idempotency_conflict after completion, got %v", afterDiffErr)
	}

	// 大小写敏感：小写 "idem-case-1" 视为独立幂等键，正常执行第 2 次上游。
	lowerReq := baseReq
	lowerReq.IdempotencyKey = "idem-case-1"
	lowerRes, lowerErr := svc.Execute(context.Background(), lowerReq)
	if lowerErr != nil {
		t.Fatalf("lowercase idempotency key failed: %v", lowerErr)
	}
	if lowerRes.Replayed || lowerRes.TaskID == firstRes.TaskID {
		t.Fatalf("lowercase idempotency key must be distinct from uppercase: %+v vs %+v", lowerRes, firstRes)
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("upstreamCalls after lowercase key = %d, want 2", upstreamCalls.Load())
	}

	// 无幂等键请求连续执行 2 次均成功（ScopeHash 为 NULL，不触发唯一约束冲突）。
	for i := 0; i < 2; i++ {
		noKeyReq := baseReq
		noKeyReq.IdempotencyKey = ""
		if _, err := svc.Execute(context.Background(), noKeyReq); err != nil {
			t.Fatalf("keyless Execute #%d failed: %v", i, err)
		}
	}
	if upstreamCalls.Load() != 4 {
		t.Fatalf("upstreamCalls after 2 keyless requests = %d, want 4", upstreamCalls.Load())
	}

	// 验证数据库 UNIQUE 约束兜底：绕过 AcquireIdempotencyGate 直接 SaveSubmitting 同 scope_hash 必须返回 ExecutionScopeConflictError。
	dupErr := h.execStore.SaveSubmitting(context.Background(), ExecutionRecord{
		TaskID:         "imgtask_db_unique_race",
		CallerKind:     CallerAPIKey,
		CallerID:       "key-alpha",
		IdempotencyKey: "Idem-Case-1",
		Fingerprint:    "different-fp",
		Operation:      OpGenerate,
		ChannelID:      "chatgpt",
		Model:          "gpt-image-2",
		RequestedCount: 1,
		CreatedAt:      h.clock.Now().Unix(),
		UpdatedAt:      h.clock.Now().Unix(),
	})
	var conflictErr *ExecutionScopeConflictError
	if !errors.As(dupErr, &conflictErr) || !errors.Is(dupErr, ErrExecutionScopeConflict) || !conflictErr.FingerprintMismatch {
		t.Fatalf("expected ExecutionScopeConflictError with FingerprintMismatch=true, got %v", dupErr)
	}
}

// TestSQLExecutionStoreStartupCrashRecoveryAndIndexPlan 验证：
//  1. submitting 崩溃中断 -> 启动恢复转为 pending_verification（0 次自动重发）；
//  2. result_saved 存图后结算前崩溃 -> 启动恢复自动幂等结算一次（usage_recorded=true, status=succeeded）；
//  3. 管理员 allow_retry 后原幂等键可合法重试；
//  4. 启动扫描仅查询活跃状态并命中 idx_jm_image_tasks_status_updated 索引。
func TestSQLExecutionStoreStartupCrashRecoveryAndIndexPlan(t *testing.T) {
	h := newSQLServiceHarness(t, testChatGPTAccount())
	pngBytes := makeValidPNG(t, 10, 10, color.RGBA{R: 50, G: 200, B: 80, A: 255})
	ctx := context.Background()

	// 1. 种子一条模拟上游调用中断的 submitting 记录（无图库落盘）
	if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
		TaskID:         "imgtask_crash_submitting",
		CallerKind:     CallerAPIKey,
		CallerID:       "key-crash",
		IdempotencyKey: "idem-crash-sub",
		Fingerprint:    "fp-sub",
		Operation:      OpGenerate,
		ChannelID:      "chatgpt",
		LineID:         "web",
		Model:          "gpt-image-2",
		ResponseFormat: "b64_json",
		AccountID:      "acc-sql-1",
		RequestedCount: 1,
		OutboundCount:  1,
		CreatedAt:      h.clock.Now().Unix(),
		UpdatedAt:      h.clock.Now().Unix(),
	}); err != nil {
		t.Fatalf("SaveSubmitting failed: %v", err)
	}

	// 2. 使用 afterResultSavedHook 制造「图库已落盘 + result_saved 已提交、用量结算前崩溃」
	var upstreamCalls atomic.Int32
	exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		upstreamCalls.Add(1)
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
			UpstreamID: "up-crash-saved",
		}, nil
	})
	svc1 := h.newService(t, exec)
	var crashedSavedTaskID string
	svc1.afterResultSavedHook = func(taskID string) error {
		crashedSavedTaskID = taskID
		return errors.New("simulated crash before usage settlement")
	}

	_, err := svc1.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-crash",
		IdempotencyKey: "idem-crash-saved",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "forest mist",
		N:              1,
		ResponseFormat: "b64_json",
	})
	if err == nil {
		t.Fatal("expected simulated crash error")
	}
	if crashedSavedTaskID == "" {
		t.Fatal("expected afterResultSavedHook to fire")
	}
	if h.usageCount(t) != 0 {
		t.Fatal("usage should not be recorded before settlement")
	}

	// 3. 模拟进程重启：新建 SQLExecutionStore 与 ImageService 执行 RecoverOnStartup
	restartedExecStore, err := NewSQLExecutionStore(h.sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore restart: %v", err)
	}
	h.execStore = restartedExecStore
	svc2 := h.newService(t, exec)

	summary, err := svc2.RecoverOnStartup(ctx)
	if err != nil {
		t.Fatalf("RecoverOnStartup failed: %v", err)
	}
	if summary.TransitionedToPending != 1 {
		t.Fatalf("TransitionedToPending = %d, want 1", summary.TransitionedToPending)
	}
	if summary.FinalizedSucceeded != 1 {
		t.Fatalf("FinalizedSucceeded = %d, want 1", summary.FinalizedSucceeded)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("startup recovery must NEVER auto-resubmit upstream, calls=%d", upstreamCalls.Load())
	}

	subRec, ok := svc2.GetExecution("imgtask_crash_submitting")
	if !ok || subRec.Status != ExecStatusPendingVerification {
		t.Fatalf("crashed submitting task = %+v, want pending_verification", subRec)
	}
	savedRec, ok := svc2.GetExecution(crashedSavedTaskID)
	if !ok || savedRec.Status != ExecStatusSucceeded || !savedRec.UsageRecorded {
		t.Fatalf("crashed result_saved task = %+v, want succeeded+usage_recorded", savedRec)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("usage count after startup recovery = %d, want 1", got)
	}

	// 4. 管理员人工裁决 allow_retry 清理 pending_verification 后，原幂等键允许重新提交
	if _, err := svc2.ResolvePendingVerification(ctx, ResolvePendingInput{
		TaskID: "imgtask_crash_submitting",
		Action: ResolutionAllowRetry,
	}); err != nil {
		t.Fatalf("ResolvePendingVerification allow_retry failed: %v", err)
	}
	retryRes, retryErr := svc2.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-crash",
		IdempotencyKey: "idem-crash-sub",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "fresh retry after admin confirmation",
		N:              1,
		ResponseFormat: "b64_json",
	})
	if retryErr != nil {
		t.Fatalf("retry after allow_retry failed: %v", retryErr)
	}
	if retryRes.Replayed {
		t.Fatal("expected fresh execution after allow_retry")
	}

	// 5. 验证启动活跃扫描走 status 前导索引（v2 idx_jm_image_tasks_status_updated 或 v4 idx_jm_image_tasks_recovery_due / idx_jm_image_tasks_status_created），绝非全表扫描。
	type planRow struct {
		Detail string `gorm:"column:detail"`
	}
	var plans []planRow
	if err := h.sqlStore.DB().Raw(
		"EXPLAIN QUERY PLAN SELECT * FROM jm_image_tasks WHERE status IN ('submitting', 'result_saved') ORDER BY updated_at_s DESC",
	).Scan(&plans).Error; err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	foundIdx := false
	for _, p := range plans {
		if strings.Contains(p.Detail, "SCAN jm_image_tasks") {
			t.Fatalf("unexpected full table scan on jm_image_tasks: %+v", plans)
		}
		if strings.Contains(p.Detail, "idx_jm_image_tasks_status_updated") ||
			strings.Contains(p.Detail, "idx_jm_image_tasks_recovery_due") ||
			strings.Contains(p.Detail, "idx_jm_image_tasks_status_created") {
			foundIdx = true
		}
	}
	if !foundIdx {
		t.Fatalf("expected startup query plan to use a status-leading index on jm_image_tasks, got: %+v", plans)
	}
}

// TestSQLExecutionStoreQ5DedupFactsProtectionAfterOverwriteRollback 验证 Q5 核心不变量：
//  1. 覆盖恢复删除 jm_image_tasks 中快照后新增的任务，但 jm_dedup_facts 独立保留：
//     - 重放同 Idempotency-Key 命中 jm_dedup_facts，0 上游调用、0 重复计量；
//     - 若图库索引被回退且本地图缺失或被他人占有，安全返回不可用而不泄露其他调用方数据；
//     - 不同 payload 重放同键仍报 409 idempotency_conflict；
//  2. 覆盖恢复将任务回退到备份时刻的 result_saved / submitting，而 jm_dedup_facts 已标记 usage_settled=true：
//     - 启动恢复直接推进至 succeeded（usage_recorded=true），0 重复计量、0 自动重发；
//  3. 覆盖恢复回退后孤立留在 jm_dedup_facts 中的 pending_verification 可通过 ListPendingVerificationsIncludingDedup 追溯。
func TestSQLExecutionStoreQ5DedupFactsProtectionAfterOverwriteRollback(t *testing.T) {
	h := newSQLServiceHarness(t, testChatGPTAccount())
	pngBytes := makeValidPNG(t, 14, 14, color.RGBA{R: 220, G: 180, B: 40, A: 255})
	ctx := context.Background()

	var upstreamCalls atomic.Int32
	exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		upstreamCalls.Add(1)
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
			UpstreamID: "up-q5-1",
		}, nil
	})
	svc := h.newService(t, exec)

	req := ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-q5-owner",
		IdempotencyKey: "idem-q5-after-backup",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "golden lantern",
		N:              1,
		ResponseFormat: "b64_json",
	}
	origRes, err := svc.Execute(ctx, req)
	if err != nil {
		t.Fatalf("initial Execute failed: %v", err)
	}
	if upstreamCalls.Load() != 1 || h.usageCount(t) != 1 {
		t.Fatalf("unexpected initial counts: calls=%d usage=%d", upstreamCalls.Load(), h.usageCount(t))
	}

	// 场景 A：模拟 Q5 原地覆盖回退可见业务历史（删除 jm_image_tasks 与 jm_gallery_items 中该记录），
	// 但 jm_dedup_facts 与磁盘原图保留。
	if err := h.sqlStore.DB().Where("task_id = ?", origRes.TaskID).Delete(&storage.ImageTaskRow{}).Error; err != nil {
		t.Fatalf("simulate rollback delete jm_image_tasks: %v", err)
	}
	if err := h.catalog.Delete(origRes.SavedRels[0]); err != nil {
		t.Fatalf("simulate rollback delete jm_gallery_items: %v", err)
	}

	// 重放同键（b64_json，原图仍在且 SHA-256 一致）-> 命中 jm_dedup_facts，0 上游、0 重复计量！
	replay1, err := svc.Execute(ctx, req)
	if err != nil {
		t.Fatalf("Q5 dedup replay (blob intact) failed: %v", err)
	}
	if !replay1.Replayed || replay1.TaskID != origRes.TaskID || len(replay1.Data) != 1 || replay1.Data[0].B64JSON == "" {
		t.Fatalf("unexpected Q5 replay result: %+v", replay1)
	}
	if upstreamCalls.Load() != 1 || h.usageCount(t) != 1 {
		t.Fatalf("Q5 replay triggered duplicate upstream or billing: calls=%d usage=%d", upstreamCalls.Load(), h.usageCount(t))
	}

	// 同键不同参数 -> 命中 jm_dedup_facts 报 409 idempotency_conflict，0 上游。
	diffReq := req
	diffReq.Prompt = "altered prompt after restore"
	_, diffErr := svc.Execute(ctx, diffReq)
	var svcErr *ServiceError
	if !errors.As(diffErr, &svcErr) || svcErr.HTTPStatus != http.StatusConflict || svcErr.Code != ErrCodeIdempotencyConflict {
		t.Fatalf("expected 409 idempotency_conflict from dedup_facts, got %v", diffErr)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("diff payload must not call upstream: calls=%d", upstreamCalls.Load())
	}

	// 若目录被还原后同一路径被其他调用方占有 -> 严禁泄露他人数据，必须明确拒绝且 0 上游。
	if err := h.catalog.Upsert(MediaMetadata{
		Rel:   origRes.SavedRels[0],
		Local: true,
		Extra: map[string]any{"api_key_id": "key-other-caller"},
	}); err != nil {
		t.Fatalf("seed other-caller catalog item: %v", err)
	}
	_, nonOwnedErr := svc.Execute(ctx, req)
	if !errors.As(nonOwnedErr, &svcErr) || svcErr.Code != ErrCodeImageUnavailable {
		t.Fatalf("expected image_unavailable when catalog rel owned by another caller, got %v", nonOwnedErr)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("non-owned replay must not call upstream: calls=%d", upstreamCalls.Load())
	}
	// 删除原图后再重放 -> 明确返回 image_unavailable 且 0 上游。
	_ = h.catalog.Delete(origRes.SavedRels[0])
	_ = h.blobs.Delete(origRes.SavedRels[0])
	_, missingErr := svc.Execute(ctx, req)
	if !errors.As(missingErr, &svcErr) || svcErr.Code != ErrCodeImageUnavailable {
		t.Fatalf("expected image_unavailable when blob deleted after restore, got %v", missingErr)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("missing blob replay must not call upstream: calls=%d", upstreamCalls.Load())
	}

	// 场景 B：模拟备份恢复回退了跨快照任务：jm_image_tasks 中它处于 result_saved（usage_recorded=false），
	// 但 jm_dedup_facts 保留了它之后已完成结算（usage_settled=true, status=succeeded）的事实。
	crossTaskID := "imgtask_q5_cross_snapshot"
	crossScope := scopeHashPtr(CallerAPIKey, "key-q5-owner", "idem-q5-cross")
	if err := h.sqlStore.DB().Create(&storage.ImageTaskRow{
		TaskID:          crossTaskID,
		ScopeHash:       crossScope,
		ScopeKey:        PublicScopeKey(CallerAPIKey, "key-q5-owner", "idem-q5-cross"),
		CallerKind:      string(CallerAPIKey),
		CallerID:        "key-q5-owner",
		IdempotencyKey:  "idem-q5-cross",
		Fingerprint:     "fp-cross",
		Operation:       string(OpGenerate),
		ChannelID:       "chatgpt",
		Model:           "gpt-image-2",
		Status:          string(ExecStatusResultSaved),
		SavedImagesJSON: storage.JSONText("[]"),
		UsageRecorded:   false,
		Version:         1,
		CreatedAtS:      h.clock.Now().Unix(),
		UpdatedAtS:      h.clock.Now().Unix(),
	}).Error; err != nil {
		t.Fatalf("seed restored result_saved row: %v", err)
	}
	if err := h.sqlStore.DB().Create(&storage.DedupFactRow{
		TaskID:          crossTaskID,
		ScopeHash:       crossScope,
		SettleKey:       "img-" + crossTaskID,
		CallerKind:      string(CallerAPIKey),
		CallerID:        "key-q5-owner",
		IdempotencyKey:  "idem-q5-cross",
		Fingerprint:     "fp-cross",
		ChannelID:       "chatgpt",
		Model:           "gpt-image-2",
		Operation:       string(OpGenerate),
		Status:          string(ExecStatusSucceeded),
		UsageSettled:    true,
		SavedImagesJSON: storage.JSONText("[]"),
		CreatedAtS:      h.clock.Now().Unix(),
		UpdatedAtS:      h.clock.Now().Unix(),
	}).Error; err != nil {
		t.Fatalf("seed settled dedup fact: %v", err)
	}

	usageBefore := h.usageCount(t)
	summary, err := svc.RecoverOnStartup(ctx)
	if err != nil {
		t.Fatalf("RecoverOnStartup with Q5 settled fact failed: %v", err)
	}
	if summary.FinalizedSucceeded != 0 {
		t.Fatalf("already-settled Q5 task must NOT trigger new settlement, FinalizedSucceeded=%d", summary.FinalizedSucceeded)
	}
	if got := h.usageCount(t); got != usageBefore {
		t.Fatalf("usage count changed from %d to %d — double billing detected!", usageBefore, got)
	}
	reconciled, ok := h.execStore.Get(crossTaskID)
	if !ok || reconciled.Status != ExecStatusSucceeded || !reconciled.UsageRecorded {
		t.Fatalf("cross-snapshot task not reconciled to succeeded: ok=%v rec=%+v", ok, reconciled)
	}

	// 场景 C：覆盖恢复后仅留存在 jm_dedup_facts 的孤立 pending_verification 任务可被 ListPendingVerificationsIncludingDedup 追踪。
	orphanPendingID := "imgtask_q5_orphan_pending"
	orphanScope := scopeHashPtr(CallerAPIKey, "key-q5-owner", "idem-q5-orphan-pending")
	if err := h.sqlStore.DB().Create(&storage.DedupFactRow{
		TaskID:         orphanPendingID,
		ScopeHash:      orphanScope,
		SettleKey:      "img-" + orphanPendingID,
		CallerKind:     string(CallerAPIKey),
		CallerID:       "key-q5-owner",
		IdempotencyKey: "idem-q5-orphan-pending",
		Fingerprint:    "fp-orphan",
		ChannelID:      "chatgpt",
		Model:          "gpt-image-2",
		Operation:      string(OpGenerate),
		Status:         string(ExecStatusPendingVerification),
		ErrorCode:      ErrCodeVerificationPending,
		ErrorMessage:   storage.JSONText("disconnected after submit before restore"),
		CreatedAtS:     h.clock.Now().Unix(),
		UpdatedAtS:     h.clock.Now().Unix(),
	}).Error; err != nil {
		t.Fatalf("seed orphan pending dedup fact: %v", err)
	}
	pendingList, err := h.execStore.ListPendingVerificationsIncludingDedup(ctx)
	if err != nil {
		t.Fatalf("ListPendingVerificationsIncludingDedup failed: %v", err)
	}
	foundOrphan := false
	for _, p := range pendingList {
		if p.TaskID == orphanPendingID && p.FromDedupFact && p.Status == ExecStatusPendingVerification {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("expected orphan pending dedup fact %q in list, got %+v", orphanPendingID, pendingList)
	}
}

// TestSQLExecutionStoreCompleteSettlementWithHookAtomicity 验证 CompleteSettlementWithHook 事务原子性：
// hook 失败时整体回滚（任务保持 result_saved、dedup_facts 保持 unsettled），hook 成功时两者一并提交。
func TestSQLExecutionStoreCompleteSettlementWithHookAtomicity(t *testing.T) {
	store := openTestMediaSQLStore(t)
	execStore, err := NewSQLExecutionStore(store)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC().Unix()

	if err := execStore.SaveSubmitting(ctx, ExecutionRecord{
		TaskID:         "imgtask_hook_atomicity",
		CallerKind:     CallerAPIKey,
		CallerID:       "key-hook",
		IdempotencyKey: "idem-hook",
		Fingerprint:    "fp-hook",
		Operation:      OpGenerate,
		ChannelID:      "chatgpt",
		Model:          "gpt-image-2",
		RequestedCount: 1,
		CreatedAt:      now,
		UpdatedAt:      now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := execStore.TransitionToResultSaved(ctx, "imgtask_hook_atomicity", []SavedImageRef{{Rel: "2026/12/27/a.png"}}, "up-1", 1, 120, now); err != nil || !changed {
		t.Fatalf("TransitionToResultSaved: changed=%v err=%v", changed, err)
	}

	// 1. Hook 返回错误 -> 整个事务回滚，状态仍为 result_saved 且 usage_settled=false。
	_, won, hookErr := execStore.CompleteSettlementWithHook(ctx, "imgtask_hook_atomicity", now+1, func(tx *gorm.DB) error {
		return errors.New("injected usage tx failure")
	})
	if hookErr == nil || won {
		t.Fatalf("expected rollback on hook error, won=%v err=%v", won, hookErr)
	}
	rec, ok := execStore.Get("imgtask_hook_atomicity")
	if !ok || rec.Status != ExecStatusResultSaved || rec.UsageRecorded {
		t.Fatalf("task must remain result_saved after hook rollback: %+v", rec)
	}
	var fact storage.DedupFactRow
	if err := store.DB().Where("task_id = ?", "imgtask_hook_atomicity").First(&fact).Error; err != nil {
		t.Fatal(err)
	}
	if fact.UsageSettled || fact.Status == string(ExecStatusSucceeded) {
		t.Fatalf("dedup fact must roll back with tx: %+v", fact)
	}

	// 2. Hook 在同一事务写入 jm_channel_usage 并返回 nil -> 任务、防重与用量同时原子提交。
	entryHash := storage.HashKeySHA256("img-imgtask_hook_atomicity")
	settled, won, err := execStore.CompleteSettlementWithHook(ctx, "imgtask_hook_atomicity", now+2, func(tx *gorm.DB) error {
		return tx.Create(&storage.ChannelUsageRow{
			EntryID:     "img-imgtask_hook_atomicity",
			EntryIDHash: entryHash,
			TS:          float64(now + 2),
			DayKey:      "2026-12-27",
			Channel:     "chatgpt",
			AccountID:   "acc-1",
			APIKeyID:    "key-hook",
			Action:      "image",
			Result:      "success",
			TraceID:     "imgtask_hook_atomicity",
			QuotaCost:   1,
			PayloadJSON: storage.JSONText("{}"),
		}).Error
	})
	if err != nil || !won || settled.Status != ExecStatusSucceeded || !settled.UsageRecorded {
		t.Fatalf("CompleteSettlementWithHook commit failed: won=%v err=%v rec=%+v", won, err, settled)
	}
	if err := store.DB().Where("task_id = ?", "imgtask_hook_atomicity").First(&fact).Error; err != nil {
		t.Fatal(err)
	}
	if !fact.UsageSettled || fact.Status != string(ExecStatusSucceeded) {
		t.Fatalf("dedup fact must be settled: %+v", fact)
	}
	var usageCnt int64
	if err := store.DB().Model(&storage.ChannelUsageRow{}).Where("entry_id_hash = ?", entryHash).Count(&usageCnt).Error; err != nil || usageCnt != 1 {
		t.Fatalf("usage row committed count = %d, err=%v", usageCnt, err)
	}
}

// TestImageServiceQ5OrphanDedupPendingVerificationResolution 验证 C4 回归修复：
// 当 Q5 覆盖恢复清空 jm_image_tasks 但独立保留 jm_dedup_facts 中的 pending_verification 事实时：
//  1. ImageService.ListPendingVerifications() 与 GetExecution() 仍可完整发现并展示该孤立待核验任务；
//  2. ResolvePendingVerification 支持 allow_retry（删除 pending 事实并允许原幂等键重试）；
//  3. ResolvePendingVerification 支持 confirm_failed（推进 jm_dedup_facts 为 failed 并释放 scope_hash）；
//  4. ResolvePendingVerification 支持 confirm_succeeded（物化 jm_image_tasks 行、存图、唯一结算一次，后续重放命中缓存且 0 重复计费）。
func TestImageServiceQ5OrphanDedupPendingVerificationResolution(t *testing.T) {
	h := newSQLServiceHarness(t, testChatGPTAccount())
	ctx := context.Background()
	pngBytes := makeValidPNG(t, 12, 12, color.RGBA{R: 40, G: 150, B: 240, A: 255})

	var upstreamCalls atomic.Int32
	var shouldDisconnect atomic.Bool
	shouldDisconnect.Store(true)

	exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		upstreamCalls.Add(1)
		if shouldDisconnect.Load() {
			return ProviderOutput{}, &ProviderError{
				Stage:               StageSubmit,
				UncertainAcceptance: true,
				UpstreamID:          "up-uncertain-" + req.TaskID,
				Message:             "connection reset after upstream submit",
			}
		}
		return ProviderOutput{
			Images:     []ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
			UpstreamID: "up-fresh-" + req.TaskID,
		}, nil
	})
	svc := h.newService(t, exec)

	createPending := func(idemKey, prompt string) string {
		t.Helper()
		_, err := svc.Execute(ctx, ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-orphan-q5",
			IdempotencyKey: idemKey,
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         prompt,
			N:              1,
			ResponseFormat: "b64_json",
		})
		var svcErr *ServiceError
		if !errors.As(err, &svcErr) || svcErr.Code != ErrCodeVerificationPending {
			t.Fatalf("expected verification_pending for %s, got %v", idemKey, err)
		}
		var fact storage.DedupFactRow
		if qErr := h.sqlStore.DB().Where("idempotency_key = ?", idemKey).First(&fact).Error; qErr != nil {
			t.Fatalf("find dedup fact for %s: %v", idemKey, qErr)
		}
		return fact.TaskID
	}

	taskAllowRetry := createPending("idem-orphan-retry", "orphan retry prompt")
	taskConfirmFail := createPending("idem-orphan-fail", "orphan fail prompt")
	taskConfirmSucc := createPending("idem-orphan-succ", "orphan succ prompt")

	// 模拟 Q5 原地覆盖恢复到这 3 条任务之前的历史快照：清空 jm_image_tasks，保留 jm_dedup_facts。
	if err := h.sqlStore.DB().Exec("DELETE FROM " + storage.TableImageTasks).Error; err != nil {
		t.Fatalf("wipe jm_image_tasks: %v", err)
	}

	// 1. ImageService.ListPendingVerifications() 必须列出全部 3 条孤立待核验任务，且 GetExecution() 可查到。
	pending := svc.ListPendingVerifications()
	if len(pending) != 3 {
		t.Fatalf("ListPendingVerifications() len = %d, want 3: %+v", len(pending), pending)
	}
	for _, tid := range []string{taskAllowRetry, taskConfirmFail, taskConfirmSucc} {
		rec, ok := svc.GetExecution(tid)
		if !ok || !rec.FromDedupFact || rec.Status != ExecStatusPendingVerification {
			t.Fatalf("GetExecution(%s) = ok:%v rec:%+v, want pending from dedup fact", tid, ok, rec)
		}
	}

	// 2. ResolutionAllowRetry：清理孤立 pending 事实后，原幂等键允许重新提交成功。
	if _, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{
		TaskID: taskAllowRetry,
		Action: ResolutionAllowRetry,
	}); err != nil {
		t.Fatalf("ResolvePendingVerification(allow_retry) failed: %v", err)
	}
	if _, ok := svc.GetExecution(taskAllowRetry); ok {
		t.Fatalf("allow_retry task %s should no longer exist in GetExecution", taskAllowRetry)
	}
	shouldDisconnect.Store(false)
	// 推进模拟时钟越过 3 次断连触发的熔断冷却窗口，模拟管理员人工核验后的合法重试。
	h.clock.Advance(3 * time.Minute)
	retryRes, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-orphan-q5",
		IdempotencyKey: "idem-orphan-retry",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "orphan retry prompt",
		N:              1,
		ResponseFormat: "b64_json",
	})
	if err != nil || retryRes.Replayed {
		t.Fatalf("fresh retry after allow_retry failed: res=%+v err=%v", retryRes, err)
	}
	if got := h.usageCount(t); got != 1 {
		t.Fatalf("usage count after retry = %d, want 1", got)
	}

	// 3. ResolutionConfirmFailed：更新 jm_dedup_facts 为 failed 并释放 scope_hash，从待核验队列移除。
	failRec, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{
		TaskID: taskConfirmFail,
		Action: ResolutionConfirmFailed,
		Reason: "operator verified upstream rejected",
	})
	if err != nil {
		t.Fatalf("ResolvePendingVerification(confirm_failed) failed: %v", err)
	}
	if failRec.Status != ExecStatusFailed || !strings.Contains(failRec.ErrorMessage, "operator verified upstream rejected") {
		t.Fatalf("unexpected confirm_failed record: %+v", failRec)
	}
	var failFact storage.DedupFactRow
	if err := h.sqlStore.DB().Where("task_id = ?", taskConfirmFail).First(&failFact).Error; err != nil {
		t.Fatalf("load confirmed-failed dedup fact: %v", err)
	}
	if failFact.Status != string(ExecStatusFailed) || failFact.ScopeHash != nil || failFact.UsageSettled {
		t.Fatalf("unexpected confirmed-failed dedup fact: %+v", failFact)
	}

	// 4. ResolutionConfirmSucceeded：物化 jm_image_tasks、保存图片、原子结算并唯一记账一次。
	succRec, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{
		TaskID:           taskConfirmSucc,
		Action:           ResolutionConfirmSucceeded,
		UpstreamID:       "up-recovered-succ",
		RecoveredOutputs: []ProviderImageOutput{{Bytes: pngBytes, ContentType: "image/png"}},
	})
	if err != nil {
		t.Fatalf("ResolvePendingVerification(confirm_succeeded) failed: %v", err)
	}
	if succRec.Status != ExecStatusSucceeded || !succRec.UsageRecorded || len(succRec.SavedImages) != 1 {
		t.Fatalf("unexpected confirm_succeeded record: %+v", succRec)
	}
	if got := h.usageCount(t); got != 2 {
		t.Fatalf("usage count after confirm_succeeded = %d, want 2", got)
	}
	var succTask storage.ImageTaskRow
	if err := h.sqlStore.DB().Where("task_id = ?", taskConfirmSucc).First(&succTask).Error; err != nil {
		t.Fatalf("materialized jm_image_tasks row missing: %v", err)
	}
	if succTask.Status != string(ExecStatusSucceeded) || !succTask.UsageRecorded {
		t.Fatalf("unexpected materialized task row: %+v", succTask)
	}
	var succFact storage.DedupFactRow
	if err := h.sqlStore.DB().Where("task_id = ?", taskConfirmSucc).First(&succFact).Error; err != nil {
		t.Fatalf("load settled dedup fact: %v", err)
	}
	if succFact.Status != string(ExecStatusSucceeded) || !succFact.UsageSettled {
		t.Fatalf("unexpected settled dedup fact: %+v", succFact)
	}

	// 所有 3 条孤立待核验任务均已裁决完毕，ListPendingVerifications 必须为空。
	if remaining := svc.ListPendingVerifications(); len(remaining) != 0 {
		t.Fatalf("expected 0 remaining pending verifications, got %+v", remaining)
	}

	// 重放已 confirm_succeeded 的幂等键：命中缓存，0 次新增上游、0 次重复计费。
	callsBeforeReplay := upstreamCalls.Load()
	replayRes, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-orphan-q5",
		IdempotencyKey: "idem-orphan-succ",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "orphan succ prompt",
		N:              1,
		ResponseFormat: "b64_json",
	})
	if err != nil || !replayRes.Replayed || replayRes.TaskID != taskConfirmSucc || len(replayRes.Data) != 1 {
		t.Fatalf("replay after confirm_succeeded failed: res=%+v err=%v", replayRes, err)
	}
	if upstreamCalls.Load() != callsBeforeReplay || h.usageCount(t) != 2 {
		t.Fatalf("replay triggered duplicate upstream or billing: calls=%d (before=%d) usage=%d", upstreamCalls.Load(), callsBeforeReplay, h.usageCount(t))
	}
}
