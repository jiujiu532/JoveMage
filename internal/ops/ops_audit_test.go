package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/storage"
)

func TestC03TwoPhaseSyncOperationLifecycle(t *testing.T) {
	store, _ := openTestOpsStore(t, "inst_c03_two_phase")
	ctx := context.Background()

	// 1. BeginSyncOperation 写入 status=running, finished_at_ms=0, revision=1 与初始 started 事件。
	beginHdr, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module:             "settings",
		Action:             "settings_update",
		ActorType:          "admin",
		ActorID:            "admin",
		SourceIP:           "127.0.0.1",
		TargetType:         "settings",
		TargetID:           "global",
		TargetLabel:        "系统配置",
		ScopeKind:          ScopeKindGlobal,
		Scope:              map[string]any{"changed_fields": []string{"image_model_name"}},
		IdempotencyKey:     "idem-sync-001",
		RequestFingerprint: "fp-sync-001",
		Summary:            "正在更新系统配置",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation failed: %v", err)
	}
	if beginHdr.Status != OpStatusRunning {
		t.Fatalf("begin status = %q, want %q", beginHdr.Status, OpStatusRunning)
	}
	if beginHdr.Kind != OpKindSync {
		t.Fatalf("begin kind = %q, want %q", beginHdr.Kind, OpKindSync)
	}
	if beginHdr.FinishedAtMs != 0 {
		t.Fatalf("begin finished_at_ms = %d, want 0", beginHdr.FinishedAtMs)
	}
	if beginHdr.Revision != 1 {
		t.Fatalf("begin revision = %d, want 1", beginHdr.Revision)
	}

	// 同幂等键同指纹重入返回已有操作头，不新插行；同幂等键不同指纹返回 ErrIdempotencyConflict。
	replayed, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module:             "settings",
		Action:             "settings_update",
		ActorType:          "admin",
		ActorID:            "admin",
		IdempotencyKey:     "idem-sync-001",
		RequestFingerprint: "fp-sync-001",
		Summary:            "重放",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation replay failed: %v", err)
	}
	if replayed.OperationID != beginHdr.OperationID {
		t.Fatalf("replay opID = %q, want %q", replayed.OperationID, beginHdr.OperationID)
	}
	if _, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module:             "settings",
		Action:             "settings_update",
		ActorType:          "admin",
		ActorID:            "admin",
		IdempotencyKey:     "idem-sync-001",
		RequestFingerprint: "fp-different",
		Summary:            "冲突",
	}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflict err = %v, want ErrIdempotencyConflict", err)
	}

	// 2. FinalizeSyncOperation 以 CAS 推进至 succeeded，更新 diff/scope/target/summary/finished_at_ms/revision 并写事件。
	finHdr, err := store.FinalizeSyncOperation(ctx, beginHdr.OperationID, FinalizeSyncInput{
		Status:      OpStatusSucceeded,
		TargetID:    "global-v2",
		TargetLabel: "系统配置 v2",
		Scope:       map[string]any{"apply_mode": "hot", "password": "secret-should-be-redacted"},
		Diff:        map[string]any{"image_model_name": "gpt-image-2.6", "passphrase": "secret-backup-passphrase"},
		Summary:     "已更新系统配置",
	})
	if err != nil {
		t.Fatalf("FinalizeSyncOperation failed: %v", err)
	}
	if finHdr.Status != OpStatusSucceeded {
		t.Fatalf("final status = %q, want %q", finHdr.Status, OpStatusSucceeded)
	}
	if finHdr.FinishedAtMs <= 0 {
		t.Fatalf("final finished_at_ms = %d, want > 0", finHdr.FinishedAtMs)
	}
	if finHdr.Revision != 2 {
		t.Fatalf("final revision = %d, want 2", finHdr.Revision)
	}
	if finHdr.TargetID != "global-v2" || finHdr.TargetLabel != "系统配置 v2" {
		t.Fatalf("final target = (%q, %q), want (global-v2, 系统配置 v2)", finHdr.TargetID, finHdr.TargetLabel)
	}
	diffRaw, _ := json.Marshal(finHdr.Diff)
	scopeRaw, _ := json.Marshal(finHdr.Scope)
	if strings.Contains(string(diffRaw), "secret-backup-passphrase") || strings.Contains(string(scopeRaw), "secret-should-be-redacted") {
		t.Fatalf("secrets leaked into diff/scope: diff=%s scope=%s", diffRaw, scopeRaw)
	}

	// 已终态再次 Finalize 保持幂等不倒退。
	again, err := store.FinalizeSyncOperation(ctx, beginHdr.OperationID, FinalizeSyncInput{
		Status:     OpStatusFailed,
		ReasonCode: "should_not_overwrite",
		Summary:    "不应该覆盖",
	})
	if err != nil {
		t.Fatalf("idempotent FinalizeSyncOperation failed: %v", err)
	}
	if again.Status != OpStatusSucceeded || again.Revision != 2 || again.ReasonCode != "" {
		t.Fatalf("terminal operation regressed: %+v", again)
	}

	_, events, err := store.GetOperation(ctx, beginHdr.OperationID)
	if err != nil {
		t.Fatalf("GetOperation failed: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events count = %d, want 2 (started + completed)", len(events))
	}

	// 3. rejected 释放幂等键，允许修正后以同幂等键重试。
	rejBegin, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module:             "settings",
		Action:             "settings_update",
		ActorType:          "admin",
		ActorID:            "admin",
		IdempotencyKey:     "idem-reject-retry",
		RequestFingerprint: "fp-bad",
		Summary:            "即将被拒绝",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(reject) failed: %v", err)
	}
	rejFin, err := store.FinalizeSyncOperation(ctx, rejBegin.OperationID, FinalizeSyncInput{
		Status:                OpStatusRejected,
		ReasonCode:            "validation_error",
		Summary:               "参数校验失败",
		ReleaseIdempotencyKey: true,
	})
	if err != nil {
		t.Fatalf("FinalizeSyncOperation(rejected) failed: %v", err)
	}
	if rejFin.Status != OpStatusRejected || rejFin.ReasonCode != "validation_error" {
		t.Fatalf("rejected header mismatch: %+v", rejFin)
	}
	retryBegin, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module:             "settings",
		Action:             "settings_update",
		ActorType:          "admin",
		ActorID:            "admin",
		IdempotencyKey:     "idem-reject-retry",
		RequestFingerprint: "fp-fixed",
		Summary:            "修正后重试",
	})
	if err != nil {
		t.Fatalf("retry with released idempotency_key failed: %v", err)
	}
	if retryBegin.OperationID == rejBegin.OperationID {
		t.Fatalf("expected new operation_id after rejected key release")
	}

	// 4. 非法终态、不存在 ID 及故障注入核验。
	if _, err := store.FinalizeSyncOperation(ctx, retryBegin.OperationID, FinalizeSyncInput{Status: OpStatusRunning}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid status err = %v, want ErrInvalidInput", err)
	}
	if _, err := store.FinalizeSyncOperation(ctx, "op_nonexistent", FinalizeSyncInput{Status: OpStatusSucceeded}); !errors.Is(err, ErrOperationNotFound) {
		t.Fatalf("unknown opID err = %v, want ErrOperationNotFound", err)
	}
	store.SetFaultHooks(FaultHooks{
		BeforeBeginSync: func(SyncOperationInput) error { return errors.New("injected begin failure") },
	})
	if _, err := store.BeginSyncOperation(ctx, SyncOperationInput{Module: "proxy", Action: "proxy_test"}); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("begin fault err = %v, want ErrStoreUnavailable", err)
	}
	store.SetFaultHooks(FaultHooks{
		BeforeFinalizeSync: func(string, FinalizeSyncInput) error { return errors.New("injected finalize failure") },
	})
	if _, err := store.FinalizeSyncOperation(ctx, retryBegin.OperationID, FinalizeSyncInput{Status: OpStatusSucceeded}); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("finalize fault err = %v, want ErrStoreUnavailable", err)
	}
	store.SetFaultHooks(FaultHooks{})
}

func TestC03MarkInterruptedOperationsCoversSync(t *testing.T) {
	store, sqlStore := openTestOpsStore(t, "inst_c03_interrupt")
	ctx := context.Background()

	// 创建：1) 普通 running sync；2) 队列中 queued sync；3) 已完成 succeeded sync；
	//      4) 显式排除的 backups.backup_restore running sync；5) 另一条未被排除的旧 backups.backup_restore running sync；6) running batch_job。
	runningSync, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module: "proxy", Action: "proxy_profile_upsert", ActorID: "admin", Summary: "进行中同步写",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(runningSync): %v", err)
	}
	queuedSync, err := store.RecordSyncOperation(ctx, SyncOperationInput{
		Module: "storage", Action: "storage_reconcile", Kind: OpKindSync, Status: OpStatusQueued, ActorID: "admin", Summary: "排队中同步写",
	})
	if err != nil {
		t.Fatalf("RecordSyncOperation(queuedSync): %v", err)
	}
	doneSync, err := store.RecordSyncOperation(ctx, SyncOperationInput{
		Module: "keys", Action: "key_create", Kind: OpKindSync, Status: OpStatusSucceeded, ActorID: "admin", Summary: "已完成同步写",
	})
	if err != nil {
		t.Fatalf("RecordSyncOperation(doneSync): %v", err)
	}
	activeRestoreSync, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module: "backups", Action: "backup_restore", ActorID: "admin", Summary: "当前驱动维护排空的备份恢复",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(activeRestoreSync): %v", err)
	}
	staleRestoreSync, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module: "backups", Action: "backup_restore", ActorID: "admin", Summary: "遗留未排除的备份恢复（不得享受通配豁免）",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(staleRestoreSync): %v", err)
	}

	// 插入一条未终态 batch_job 验证既有批处理中断语义不被破坏。
	batchRow := storage.AdminOperationRow{
		OperationID:        "op_batch_running_01",
		InstanceGeneration: 1,
		Module:             "accounts",
		Action:             "probe",
		Kind:               OpKindBatchJob,
		Status:             OpStatusRunning,
		ActorType:          "admin",
		ActorID:            "admin",
		ScopeKind:          ScopeKindIDs,
		ScopeJSON:          "{}",
		DiffJSON:           "{}",
		Revision:           1,
		CanCancel:          true,
		TotalCount:         1,
		CreatedAtMs:        time.Now().UnixMilli(),
		StartedAtMs:        time.Now().UnixMilli(),
		UpdatedAtMs:        time.Now().UnixMilli(),
	}
	if err := sqlStore.DB().Create(&batchRow).Error; err != nil {
		t.Fatalf("insert batchRow: %v", err)
	}

	// 1. 维护排空（paused_for_maintenance）：仅精确豁免 WithExcludeInterruptOpID 指定的 activeRestoreSync，
	//    不再对 backups.backup_restore 做模块/动作通配豁免，staleRestoreSync 也必须收敛为 uncertain。
	maintCtx := WithExcludeInterruptOpID(ctx, activeRestoreSync.OperationID)
	affected, err := store.MarkInterruptedOperations(maintCtx, "paused_for_maintenance")
	if err != nil {
		t.Fatalf("MarkInterruptedOperations(maintenance): %v", err)
	}
	if affected != 4 {
		t.Fatalf("maintenance affected = %d, want 4 (runningSync + queuedSync + staleRestoreSync + batch)", affected)
	}

	for _, id := range []string{runningSync.OperationID, queuedSync.OperationID, staleRestoreSync.OperationID} {
		h, evs, err := store.GetOperation(ctx, id)
		if err != nil {
			t.Fatalf("GetOperation(%s): %v", id, err)
		}
		if h.Status != OpStatusUncertain || h.ReasonCode != "paused_for_maintenance" || h.FinishedAtMs <= 0 {
			t.Fatalf("sync op %s = (status=%q, reason=%q, finished=%d), want (uncertain, paused_for_maintenance, >0)",
				id, h.Status, h.ReasonCode, h.FinishedAtMs)
		}
		if len(evs) == 0 || evs[len(evs)-1].EventType != "uncertain" {
			t.Fatalf("sync op %s missing uncertain event: %+v", id, evs)
		}
	}

	if h, _, _ := store.GetOperation(ctx, doneSync.OperationID); h.Status != OpStatusSucceeded {
		t.Fatalf("doneSync status changed to %q", h.Status)
	}
	if h, _, _ := store.GetOperation(ctx, activeRestoreSync.OperationID); h.Status != OpStatusRunning {
		t.Fatalf("activeRestoreSync should remain running via exact excludeOpID, got %q", h.Status)
	}
	if h, _, _ := store.GetOperation(ctx, batchRow.OperationID); h.Status != OpStatusInterrupted {
		t.Fatalf("batchRow status = %q, want interrupted", h.Status)
	}

	// 2. 启动崩溃恢复（process_interrupted）：剩余未终态 sync（activeRestoreSync）标为 uncertain。
	crashAffected, err := store.MarkInterruptedOperations(ctx, "process_interrupted")
	if err != nil {
		t.Fatalf("MarkInterruptedOperations(crash): %v", err)
	}
	if crashAffected != 1 {
		t.Fatalf("crash affected = %d, want 1", crashAffected)
	}
	h, err := func() (OperationHeader, error) {
		hdr, _, err := store.GetOperation(ctx, activeRestoreSync.OperationID)
		return hdr, err
	}()
	if err != nil {
		t.Fatalf("GetOperation(%s): %v", activeRestoreSync.OperationID, err)
	}
	if h.Status != OpStatusUncertain || h.ReasonCode != "process_interrupted" || h.FinishedAtMs <= 0 {
		t.Fatalf("crash sync op %s = (status=%q, reason=%q, finished=%d), want (uncertain, process_interrupted, >0)",
			activeRestoreSync.OperationID, h.Status, h.ReasonCode, h.FinishedAtMs)
	}
}

func TestC03ListOperationsFiltersAndGlobalActive(t *testing.T) {
	store, sqlStore := openTestOpsStore(t, "inst_c03_list")
	ctx := context.Background()

	// 先在第 1 代次放一条活跃操作，随后推进 console_generation 至第 2 代次。
	oldGenActive, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module: "proxy", Action: "proxy_profile_upsert", ActorID: "admin", Summary: "旧代次活跃写",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(oldGenActive): %v", err)
	}
	if err := sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
		_, err := sqlStore.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("BumpConsoleGenerationTx: %v", err)
	}

	// 当前代次（gen=2）：2 条活跃（settings + backups）、1 条已完成（keys）、1 条未认证安全事件（auth）。
	curActive1, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module:             "settings",
		Action:             "settings_update",
		ActorType:          "admin",
		ActorID:            "admin",
		IdempotencyKey:     "idem-lookup-99",
		RequestFingerprint: "fp-lookup-99",
		Summary:            "配置更新中",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(curActive1): %v", err)
	}
	if _, err := store.BeginSyncOperation(ctx, SyncOperationInput{
		Module: "backups", Action: "backup_create", ActorType: "admin", ActorID: "admin", Summary: "备份创建中",
	}); err != nil {
		t.Fatalf("BeginSyncOperation(curActive2): %v", err)
	}
	keyOp, err := store.RecordSyncOperation(ctx, SyncOperationInput{
		Module: "keys", Action: "key_create", ActorType: "admin", ActorID: "admin", Status: OpStatusSucceeded, Summary: "创建密钥",
	})
	if err != nil {
		t.Fatalf("RecordSyncOperation(keyOp): %v", err)
	}
	secOp, err := store.RecordSyncOperation(ctx, SyncOperationInput{
		Module: "auth", Action: "login_failed", Kind: OpKindSecurityEvent, Status: OpStatusRejected,
		ActorType: "unauthenticated_security", ActorID: "", SourceIP: "198.51.100.7", Summary: "登录失败",
	})
	if err != nil {
		t.Fatalf("RecordSyncOperation(secOp): %v", err)
	}

	// 1. 按 module=keys 筛选时，Summary.Active=0，但 GlobalActive 必须仍为 2（不受筛选影响）。
	resKeys, err := store.ListOperations(ctx, ListOperationsFilter{Module: "keys"})
	if err != nil {
		t.Fatalf("ListOperations(module=keys): %v", err)
	}
	if resKeys.Total != 1 || resKeys.Items[0].OperationID != keyOp.OperationID {
		t.Fatalf("module=keys items mismatch: total=%d items=%+v", resKeys.Total, resKeys.Items)
	}
	if resKeys.Summary.Active != 0 {
		t.Fatalf("module=keys Summary.Active = %d, want 0", resKeys.Summary.Active)
	}
	if resKeys.GlobalActive != 2 {
		t.Fatalf("module=keys GlobalActive = %d, want 2", resKeys.GlobalActive)
	}

	// 2. 按 actor_type=unauthenticated_security 筛选。
	resSec, err := store.ListOperations(ctx, ListOperationsFilter{ActorType: "unauthenticated_security"})
	if err != nil {
		t.Fatalf("ListOperations(actor_type=unauthenticated_security): %v", err)
	}
	if resSec.Total != 1 || resSec.Items[0].OperationID != secOp.OperationID || resSec.Items[0].ActorID != "" {
		t.Fatalf("security_event filter mismatch: %+v", resSec.Items)
	}
	if resSec.GlobalActive != 2 {
		t.Fatalf("security filter GlobalActive = %d, want 2", resSec.GlobalActive)
	}

	// 3. 按 operation_id 精确查询。
	resByID, err := store.ListOperations(ctx, ListOperationsFilter{OperationID: curActive1.OperationID})
	if err != nil {
		t.Fatalf("ListOperations(operation_id): %v", err)
	}
	if resByID.Total != 1 || resByID.Items[0].OperationID != curActive1.OperationID {
		t.Fatalf("operation_id lookup mismatch: %+v", resByID.Items)
	}

	// 4. 按 idempotency_key + module 精确查证未知结果；缺 module 时返回 ErrInvalidInput。
	if _, err := store.ListOperations(ctx, ListOperationsFilter{IdempotencyKey: "idem-lookup-99"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("idempotency_key without module err = %v, want ErrInvalidInput", err)
	}
	resIdem, err := store.ListOperations(ctx, ListOperationsFilter{
		Module:         "settings",
		ActorID:        "admin",
		IdempotencyKey: "idem-lookup-99",
	})
	if err != nil {
		t.Fatalf("ListOperations(idempotency_key+module): %v", err)
	}
	if resIdem.Total != 1 || resIdem.Items[0].OperationID != curActive1.OperationID {
		t.Fatalf("idempotency_key lookup mismatch: total=%d items=%+v", resIdem.Total, resIdem.Items)
	}

	// 5. include_previous_generations=true 时 GlobalActive 纳入旧代次活跃数（3）。
	resAllGen, err := store.ListOperations(ctx, ListOperationsFilter{
		Module:                     "keys",
		IncludePreviousGenerations: true,
	})
	if err != nil {
		t.Fatalf("ListOperations(include_previous_generations=true): %v", err)
	}
	if resAllGen.GlobalActive != 3 {
		t.Fatalf("include_previous_generations=true GlobalActive = %d, want 3 (includes %s)", resAllGen.GlobalActive, oldGenActive.OperationID)
	}
}

func TestC03SecurityEventLimiterWindowAndBoundedEviction(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	limiter := NewSecurityEventLimiter(SecurityEventLimiterOptions{
		Window:     60 * time.Second,
		MaxSources: 3,
		Now:        func() time.Time { return now },
	})

	// 首条立即放行。
	d1 := limiter.Allow("203.0.113.10", "login_failed")
	if !d1.Allow || d1.SuppressedCount != 0 || d1.WindowSeconds != 60 {
		t.Fatalf("first allow = %+v, want Allow=true Suppressed=0 Window=60", d1)
	}

	// 60s 窗口内重复失败折叠计数。
	for i := 0; i < 5; i++ {
		now = now.Add(5 * time.Second)
		d := limiter.Allow("203.0.113.10", "login_failed")
		if d.Allow {
			t.Fatalf("attempt %d within window unexpectedly allowed", i+2)
		}
		if d.SuppressedCount != i+1 {
			t.Fatalf("attempt %d suppressed=%d, want %d", i+2, d.SuppressedCount, i+1)
		}
	}
	if got := limiter.SuppressedCount("203.0.113.10", "login_failed"); got != 5 {
		t.Fatalf("SuppressedCount = %d, want 5", got)
	}

	// 不同 action 与不同 source_ip 互不阻塞。
	if d := limiter.Allow("203.0.113.10", "login_rate_limited"); !d.Allow {
		t.Fatalf("different action should be allowed: %+v", d)
	}
	if d := limiter.Allow("203.0.113.11", "login_failed"); !d.Allow {
		t.Fatalf("different source_ip should be allowed: %+v", d)
	}
	if limiter.Size() != 3 {
		t.Fatalf("limiter size = %d, want 3", limiter.Size())
	}

	// 窗口滚过后，下一条放行并携带前一窗口的 suppressed_count=5。
	now = now.Add(40 * time.Second) // 距离首条 65s
	dRoll := limiter.Allow("203.0.113.10", "login_failed")
	if !dRoll.Allow || dRoll.SuppressedCount != 5 {
		t.Fatalf("post-window allow = %+v, want Allow=true SuppressedCount=5", dRoll)
	}

	// 有界 map 上限（MaxSources=3）：连续涌入 10 个新来源时淘汰最旧条目，严防 OOM，且淘汰后废弃槽位须置零。
	for i := 0; i < 10; i++ {
		now = now.Add(1 * time.Second)
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		if d := limiter.Allow(ip, "login_failed"); !d.Allow {
			t.Fatalf("new ip %s should be allowed", ip)
		}
		if limiter.Size() > 3 {
			t.Fatalf("limiter size exceeded MaxSources=3: got %d", limiter.Size())
		}
	}
	// 推进时钟使全部条目过窗并触发 evictExpiredLocked，检查底层数组尾部废弃槽位均已清零（NIT-5）。
	now = now.Add(120 * time.Second)
	if d := limiter.Allow("198.51.100.250", "login_failed"); !d.Allow {
		t.Fatalf("post-expiry ip should be allowed")
	}
	limiter.mu.Lock()
	backing := limiter.order[:cap(limiter.order)]
	for i := len(limiter.order); i < len(backing); i++ {
		if backing[i] != (securityEventKey{}) {
			limiter.mu.Unlock()
			t.Fatalf("stale slot at backing[%d] was not zeroed: %+v", i, backing[i])
		}
	}
	limiter.mu.Unlock()
}

func TestC03RedactHardeningSentinels(t *testing.T) {
	sentinels := []string{
		"SENTINEL_ADMIN_PASS_8842",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJzZW50aW5lbCJ9.sigSentinel99",
		"SENTINEL_SESSION_COOKIE_VAL",
		"SENTINEL_CSRF_TOKEN_VAL",
		"SENTINEL_PROXY_PASS_77",
		"jm_live_SENTINEL_APP_KEY_12345",
		"SENTINEL_KEY_HASH_SHA256",
		"SENTINEL_DRAW_SECRET_PROMPT",
		"SENTINEL_RESOLUTION_TOKEN_XYZ",
		"SENTINEL_WEBDAV_PASS_99",
		"SENTINEL_R2_ACCESS_KEY_ID",
		"SENTINEL_R2_SECRET_KEY",
		"SENTINEL_BACKUP_PASSPHRASE",
		"203.0.113.250",
		"198.51.100.251",
	}

	rawMap := map[string]any{
		"password":          sentinels[0],
		"access_token":      sentinels[1],
		"cookie":            "jovemage_session=" + sentinels[2],
		"csrf_token":        sentinels[3],
		"proxy_url":         "http://admin:" + sentinels[4] + "@10.0.0.9:8080",
		"raw_key":           sentinels[5],
		"key_hash":          sentinels[6],
		"prompt":            sentinels[7],
		"global_system_prompt": sentinels[7],
		"resolution_token":  sentinels[8],
		"webdav_password":   sentinels[9],
		"access_key_id":     sentinels[10],
		"secret_access_key": sentinels[11],
		"passphrase":        sentinels[12],
		"x_forwarded_for":   sentinels[13],
		"x_real_ip":         sentinels[14],
		"forwarded":         "for=" + sentinels[13],
		"raw_headers":       "X-Forwarded-For: " + sentinels[13] + "; Cookie: jovemage_session=" + sentinels[2],
		"has_passphrase":    true,
		"opaque_id":         "token:0123456789",
		"nested_nodes": []map[string]any{
			{
				"id":           "node-1",
				"url":          "https://dav:p@ss_" + sentinels[4] + "@dav.example.com/root",
				"password":     sentinels[9],
				"access_token": sentinels[1],
				"raw_bytes":    []byte("RAW_BINARY_" + sentinels[0]),
			},
		},
		"binary_blob": []byte("BIN_SECRET_" + sentinels[7]),
	}

	sanitizedMap, _ := json.Marshal(SanitizeMap(rawMap))
	sanitizedDiff, _ := json.Marshal(SanitizeDiff(rawMap))

	for _, s := range sentinels {
		if strings.Contains(string(sanitizedMap), s) {
			t.Fatalf("SanitizeMap leaked sentinel %q in %s", s, sanitizedMap)
		}
		if strings.Contains(string(sanitizedDiff), s) {
			t.Fatalf("SanitizeDiff leaked sentinel %q in %s", s, sanitizedDiff)
		}
	}
	if !strings.Contains(string(sanitizedMap), redactedBinaryPlaceholder) || !strings.Contains(string(sanitizedDiff), redactedBinaryPlaceholder) {
		t.Fatalf("expected []byte to be redacted to %s, got map=%s diff=%s", redactedBinaryPlaceholder, sanitizedMap, sanitizedDiff)
	}
	if !strings.Contains(string(sanitizedMap), "token:0123456789") {
		t.Fatalf("opaque account id should be preserved, got %s", sanitizedMap)
	}
	if !strings.Contains(string(sanitizedMap), `"has_passphrase":true`) {
		t.Fatalf("boolean has_passphrase should be preserved, got %s", sanitizedMap)
	}

	textSample := fmt.Sprintf(
		"id=token:abcdef0123 jovemage_session=%s Authorization: Bearer %s proxy=http://u:%s@1.2.3.4:8080 key=%s x-forwarded-for=%s resolution_token=%s",
		sentinels[2], sentinels[1], sentinels[4], sentinels[5], sentinels[13], sentinels[8],
	)
	cleaned := SanitizeText(textSample, 1024)
	for _, s := range []string{sentinels[1], sentinels[2], sentinels[4], sentinels[5], sentinels[8], sentinels[13]} {
		if strings.Contains(cleaned, s) {
			t.Fatalf("SanitizeText leaked sentinel %q in %q", s, cleaned)
		}
	}
	if !strings.Contains(cleaned, "token:abcdef0123") {
		t.Fatalf("SanitizeText corrupted opaque account id: %q", cleaned)
	}
	if !strings.Contains(cleaned, "jovemage_session=[REDACTED]") {
		t.Fatalf("SanitizeText did not redact jovemage_session prefix cleanly: %q", cleaned)
	}
}

func TestC03TxAuditOneShotAndRollback(t *testing.T) {
	store, sqlStore := openTestOpsStore(t, "inst_c03_tx_audit")
	ctx := context.Background()

	// 1. One-shot 防重复触发：同事务内连续调用两次 RunTxAudit 仅写入 1 条审计记录。
	auditCtx, rec := WithTxAuditDetail(ctx, store.BuildSyncTxAuditFunc(SyncOperationInput{
		Module:      "keys",
		Action:      "key_create",
		ActorType:   "admin",
		ActorID:     "admin",
		TargetType:  "api_key",
		TargetID:    "key-001",
		TargetLabel: "主应用密钥",
		Summary:     "创建应用密钥",
	}))
	if err := sqlStore.WithTx(auditCtx, func(tx *gorm.DB) error {
		if err := RunTxAudit(auditCtx, tx, TxAuditDetail{Summary: "首次触发"}); err != nil {
			return err
		}
		return RunTxAudit(auditCtx, tx, TxAuditDetail{Summary: "二次调用应被一次性护栏忽略"})
	}); err != nil {
		t.Fatalf("WithTx(one-shot) failed: %v", err)
	}
	if !rec.Called() {
		t.Fatalf("expected TxAuditRecorder.Called() == true")
	}
	listRes, err := store.ListOperations(ctx, ListOperationsFilter{Module: "keys"})
	if err != nil {
		t.Fatalf("ListOperations: %v", err)
	}
	if listRes.Total != 1 || listRes.Items[0].Summary != "首次触发" {
		t.Fatalf("one-shot expected 1 row with first summary, got total=%d items=%+v", listRes.Total, listRes.Items)
	}

	// 2. 审计写入失败包装 ErrAuditUnavailable 并回滚整笔业务 SQL 事务。
	store.SetFaultHooks(FaultHooks{
		BeforeRecordSync: func(SyncOperationInput) error { return errors.New("disk full") },
	})
	defer store.SetFaultHooks(FaultHooks{})

	failCtx := WithTxAudit(ctx, func(tx *gorm.DB) error {
		return store.BuildSyncTxAuditFunc(SyncOperationInput{
			Module: "accounts", Action: "account_import", ActorID: "admin", Summary: "导入账号",
		})(tx, TxAuditDetail{})
	})
	err = sqlStore.WithTx(failCtx, func(tx *gorm.DB) error {
		// 先在业务表写入一行模拟账号数据，再触发同事务审计失败。
		row := storage.AccountGroupRow{
			GroupID:     "grp_should_rollback",
			Name:        "应回滚分组",
			CreatedAtMs: time.Now().UnixMilli(),
			UpdatedAtMs: time.Now().UnixMilli(),
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return RunTxAudit(failCtx, tx, TxAuditDetail{})
	})
	if !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("expected ErrAuditUnavailable, got %v", err)
	}
	var count int64
	if err := sqlStore.DB().Model(&storage.AccountGroupRow{}).Where("group_id = ?", "grp_should_rollback").Count(&count).Error; err != nil {
		t.Fatalf("count rollback row: %v", err)
	}
	if count != 0 {
		t.Fatalf("business write was NOT rolled back on audit failure: count=%d", count)
	}

	// 3. CRITICAL-2：同事务审计幂等冲突保留 ErrAuditIdempotencyConflict（绝不重写为 ErrAuditUnavailable）且回滚事务；
	//    同时验证 SkipIdempotencyKey=true 的 no-op 路径不占用 idempotency_key_hash。
	store.SetFaultHooks(FaultHooks{})
	noopCtx, _ := WithTxAuditDetail(ctx, store.BuildSyncTxAuditFunc(SyncOperationInput{
		Module:             "accounts",
		Action:             "account_delete",
		ActorID:            "admin",
		IdempotencyKey:     "idem-tx-conflict-key",
		RequestFingerprint: storage.HashKeySHA256("noop-req"),
		Summary:            "无变更删除",
	}))
	if err := sqlStore.WithTx(noopCtx, func(tx *gorm.DB) error {
		return RunTxAudit(noopCtx, tx, TxAuditDetail{SkipIdempotencyKey: true})
	}); err != nil {
		t.Fatalf("noop SkipIdempotencyKey tx failed: %v", err)
	}
	// 因为 no-op 未占用 idempotency_key_hash，同一键用于真实写请求必须成功落库。
	realCtx, _ := WithTxAuditDetail(ctx, store.BuildSyncTxAuditFunc(SyncOperationInput{
		Module:             "accounts",
		Action:             "account_group_upsert",
		ActorID:            "admin",
		IdempotencyKey:     "idem-tx-conflict-key",
		RequestFingerprint: storage.HashKeySHA256("real-req-a"),
		Summary:            "创建分组 A",
	}))
	if err := sqlStore.WithTx(realCtx, func(tx *gorm.DB) error {
		return RunTxAudit(realCtx, tx, TxAuditDetail{})
	}); err != nil {
		t.Fatalf("real tx reusing key after noop failed: %v", err)
	}
	// 再以相同幂等键 + 不同请求指纹提交，必须返回 ErrAuditIdempotencyConflict（绝非 ErrAuditUnavailable）且回滚业务行！
	conflictCtx, _ := WithTxAuditDetail(ctx, store.BuildSyncTxAuditFunc(SyncOperationInput{
		Module:             "accounts",
		Action:             "account_group_upsert",
		ActorID:            "admin",
		IdempotencyKey:     "idem-tx-conflict-key",
		RequestFingerprint: storage.HashKeySHA256("real-req-b"),
		Summary:            "创建分组 B（冲突）",
	}))
	conflictErr := sqlStore.WithTx(conflictCtx, func(tx *gorm.DB) error {
		row := storage.AccountGroupRow{
			GroupID:     "grp_should_rollback_idem",
			Name:        "冲突应回滚分组",
			CreatedAtMs: time.Now().UnixMilli(),
			UpdatedAtMs: time.Now().UnixMilli(),
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return RunTxAudit(conflictCtx, tx, TxAuditDetail{})
	})
	if !errors.Is(conflictErr, ErrAuditIdempotencyConflict) {
		t.Fatalf("expected ErrAuditIdempotencyConflict, got %v", conflictErr)
	}
	if errors.Is(conflictErr, ErrAuditUnavailable) {
		t.Fatalf("ErrAuditIdempotencyConflict must NOT match ErrAuditUnavailable: %v", conflictErr)
	}
	if err := sqlStore.DB().Model(&storage.AccountGroupRow{}).Where("group_id = ?", "grp_should_rollback_idem").Count(&count).Error; err != nil {
		t.Fatalf("count idem rollback row: %v", err)
	}
	if count != 0 {
		t.Fatalf("business write was NOT rolled back on ErrAuditIdempotencyConflict: count=%d", count)
	}
}
