package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func makeTestCallRecordRow(callID string, startedAtMs int64) storage.CallRecordRow {
	endedAtMs := startedAtMs + 120
	detailJSON, _, _ := BoundCallDetailJSON(CallRecordDetailPayload{
		Request: CallRequestSnapshot{
			Headers:        map[string]string{"content-type": "application/json"},
			ClientCategory: "openai-sdk",
			Params:         CallRequestParams{Model: "gpt-image-2.6", Operation: "generate", N: 1},
		},
		Response: CallResponseSnapshot{
			HTTPStatus: 200,
			Headers:    map[string]string{"content-type": "application/json"},
		},
		Trace: CallTraceSnapshot{
			Spans:     []CallTraceStageSpan{{Stage: "ingress", Status: "ok"}},
			SubEvents: []observability.SubStageEvent{},
		},
		Meta: CallDetailMeta{Source: "v1_capture"},
	}, DefaultCallRecordsMaxDetailBytes)
	return storage.CallRecordRow{
		CallID:             callID,
		RequestID:          "req_" + callID,
		TraceID:            "tr_" + callID,
		Endpoint:           "/v1/images/generations",
		Method:             "POST",
		Operation:          "generate",
		CallerKind:         "api_key",
		APIKeyID:           "key_alpha",
		APIKeyName:         "Alpha Key",
		ChannelID:          "chatgpt",
		LineID:             "web",
		Model:              "gpt-image-2.6",
		AccountID:          "acc_web_1",
		AccountLabel:       "web_1",
		IdempotencyOutcome: "none",
		HTTPStatus:         200,
		FinalStatus:        "succeeded",
		Summary:            "image generated ok",
		StartedAtMs:        startedAtMs,
		EndedAtMs:          endedAtMs,
		DurationMs:         120,
		RequestedCount:     1,
		SucceededCount:     1,
		OutboundAttempts:   1,
		HasImages:          true,
		DetailJSON:         storage.JSONText(detailJSON),
	}
}

func TestC04CallRecords_AsyncBatchWriteAndDuplicateCallIDIdempotency(t *testing.T) {
	store := newTestSQLLogsStore(t)
	ctx := context.Background()

	domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
		QueueCapacity: 256,
		BatchSize:     25,
		FlushInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	baseMs := time.Now().UnixMilli()
	for i := 0; i < 40; i++ {
		row := makeTestCallRecordRow(fmt.Sprintf("call_batch_%03d", i), baseMs+int64(i))
		if ok := domain.Enqueue(row); !ok {
			t.Fatalf("Enqueue %d unexpectedly dropped", i)
		}
	}
	// 重复相同 call_id 必须由 OnConflict(DoNothing) 幂等吸收，不报错也不产生重复行。
	dupRow := makeTestCallRecordRow("call_batch_005", baseMs+999)
	dupRow.Summary = "mutated duplicate should be ignored"
	if ok := domain.Enqueue(dupRow); !ok {
		t.Fatalf("Enqueue duplicate call_id unexpectedly dropped")
	}

	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	var totalRows int64
	if err := store.DB().Model(&storage.CallRecordRow{}).Count(&totalRows).Error; err != nil {
		t.Fatalf("count jm_call_records: %v", err)
	}
	if totalRows != 40 {
		t.Fatalf("jm_call_records count = %d, want 40", totalRows)
	}

	detail, found, err := domain.GetByCallID(ctx, "call_batch_005")
	if err != nil || !found {
		t.Fatalf("GetByCallID call_batch_005: found=%v err=%v", found, err)
	}
	if detail.Call.Summary != "image generated ok" {
		t.Fatalf("duplicate call_id overwrote original row: summary=%q", detail.Call.Summary)
	}

	health := domain.CaptureHealth()
	if health.Enqueued != 41 || health.Flushed != 41 || health.Degraded {
		t.Fatalf("unexpected CaptureHealth: %+v", health)
	}
}

func TestC04CallRecords_NonBlockingDropFullAndWriteRetryDegradation(t *testing.T) {
	ctx := context.Background()

	// 1. 满队非阻塞丢弃 + 降级时间窗 + 限频告警。
	blockCh := make(chan struct{})
	writerStarted := make(chan struct{}, 1)
	var alertMu sync.Mutex
	var alerts []CallRecordAlert

	domainFull, err := NewSQLCallRecordsDomain(ctx, nil, SQLCallRecordsConfig{
		QueueCapacity: 4,
		BatchSize:     1,
		FlushInterval: 10 * time.Millisecond,
		AlertInterval: 10 * time.Second,
		OnAlert: func(a CallRecordAlert) {
			alertMu.Lock()
			alerts = append(alerts, a)
			alertMu.Unlock()
		},
		BatchWriter: func(writeCtx context.Context, rows []storage.CallRecordRow) error {
			select {
			case writerStarted <- struct{}{}:
			default:
			}
			select {
			case <-blockCh:
				return nil
			case <-writeCtx.Done():
				return writeCtx.Err()
			}
		},
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain (full): %v", err)
	}

	baseMs := time.Now().UnixMilli()
	if !domainFull.Enqueue(makeTestCallRecordRow("call_hold_0", baseMs)) {
		t.Fatalf("first enqueue should succeed")
	}
	select {
	case <-writerStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("batch writer did not start")
	}

	// 填满容量 4 并额外触发 5 次非阻塞丢弃，测量耗时确保严格非阻塞。
	start := time.Now()
	dropped := 0
	for i := 1; i <= 9; i++ {
		if !domainFull.Enqueue(makeTestCallRecordRow(fmt.Sprintf("call_full_%d", i), baseMs+int64(i))) {
			dropped++
		}
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Enqueue blocked caller for %v", elapsed)
	}
	if dropped != 5 {
		t.Fatalf("dropped = %d, want 5", dropped)
	}

	hFull := domainFull.CaptureHealth()
	if !hFull.Degraded || hFull.DroppedFull != 5 || hFull.FirstDegradedAtMs <= 0 || hFull.LastDegradedAtMs < hFull.FirstDegradedAtMs {
		t.Fatalf("unexpected degraded health on queue full: %+v", hFull)
	}
	alertMu.Lock()
	alertCount := len(alerts)
	firstAlertReason := ""
	if alertCount > 0 {
		firstAlertReason = alerts[0].Reason
	}
	alertMu.Unlock()
	if alertCount != 1 || firstAlertReason != "queue_full" {
		t.Fatalf("expected rate-limited single queue_full alert, got count=%d reason=%q", alertCount, firstAlertReason)
	}

	close(blockCh)
	if err := domainFull.Close(context.Background()); err != nil {
		t.Fatalf("Close domainFull: %v", err)
	}

	// 2. 写库持续失败经过有限重试（MaxRetries=2 -> 共 3 次尝试）后记录 dropped_write_failed 并限频告警。
	var attempts atomic.Int32
	var writeAlerts []CallRecordAlert
	var writeAlertMu sync.Mutex
	domainFail, err := NewSQLCallRecordsDomain(ctx, nil, SQLCallRecordsConfig{
		QueueCapacity:    16,
		BatchSize:        2,
		FlushInterval:    10 * time.Millisecond,
		MaxRetries:       2,
		BaseRetryBackoff: 5 * time.Millisecond,
		AlertInterval:    10 * time.Second,
		OnAlert: func(a CallRecordAlert) {
			writeAlertMu.Lock()
			writeAlerts = append(writeAlerts, a)
			writeAlertMu.Unlock()
		},
		BatchWriter: func(_ context.Context, _ []storage.CallRecordRow) error {
			attempts.Add(1)
			return errors.New("simulated sqlite busy")
		},
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain (fail): %v", err)
	}
	defer func() { _ = domainFail.Close(context.Background()) }()

	domainFail.Enqueue(makeTestCallRecordRow("call_fail_1", baseMs))
	domainFail.Enqueue(makeTestCallRecordRow("call_fail_2", baseMs+1))
	if err := domainFail.Flush(ctx); err != nil {
		t.Fatalf("Flush domainFail: %v", err)
	}

	if got := attempts.Load(); got != 3 {
		t.Fatalf("write attempts = %d, want 3 (1 + 2 retries)", got)
	}
	hFail := domainFail.CaptureHealth()
	if !hFail.Degraded || hFail.DroppedWriteFailed != 2 || hFail.Flushed != 0 {
		t.Fatalf("unexpected degraded health on write failure: %+v", hFail)
	}
	writeAlertMu.Lock()
	if len(writeAlerts) != 1 || writeAlerts[0].Reason != "write_failed" {
		t.Fatalf("expected single write_failed alert, got %+v", writeAlerts)
	}
	writeAlertMu.Unlock()
}

func TestC04CallRecords_PauseAndDrainResumeAndGenerationIsolation(t *testing.T) {
	store := newTestSQLLogsStore(t)
	ctx := context.Background()

	domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
		QueueCapacity: 64,
		BatchSize:     10,
		FlushInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	baseMs := time.Now().UnixMilli()
	gen1Row := makeTestCallRecordRow("call_gen1_01", baseMs)
	gen1Row.TaskID = "task_shared_id"
	if !domain.Enqueue(gen1Row) {
		t.Fatalf("enqueue gen1 row failed")
	}

	// 恢复前排空暂停：暂停后旧代次数据已落盘，暂停期间新入队立即丢弃并记 dropped_paused。
	if err := domain.PauseAndDrain(ctx); err != nil {
		t.Fatalf("PauseAndDrain: %v", err)
	}
	if domain.Enqueue(makeTestCallRecordRow("call_during_pause", baseMs+10)) {
		t.Fatalf("enqueue during pause must return false")
	}
	if h := domain.CaptureHealth(); h.DroppedPaused != 1 || !h.Degraded {
		t.Fatalf("expected dropped_paused=1 degraded=true, got %+v", h)
	}

	// 模拟恢复完成推进 console_generation 至代次 2，并写入同 task_id 的新任务行。
	var newGen uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var bumpErr error
		newGen, bumpErr = store.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
		return bumpErr
	}); err != nil {
		t.Fatalf("BumpConsoleGenerationTx: %v", err)
	}
	if newGen != 2 {
		t.Fatalf("newGen = %d, want 2", newGen)
	}
	if err := store.DB().Create(&storage.ImageTaskRow{
		TaskID:         "task_shared_id",
		ChannelID:      "chatgpt",
		LineID:         "web",
		Operation:      "generate",
		Model:          "gpt-image-2.6",
		CallerKind:     "api_key",
		CallerID:       "key_alpha",
		Status:         "succeeded",
		RequestedCount:  1,
		SucceededCount:  1,
		SavedImagesJSON: storage.JSONText("[]"),
		ErrorMessage:    storage.JSONText(""),
		CreatedAtS:      1700000000,
		UpdatedAtS:      1700000001,
	}).Error; err != nil {
		t.Fatalf("seed task_shared_id: %v", err)
	}

	domain.Resume()
	if err := domain.ReloadGeneration(ctx); err != nil {
		t.Fatalf("ReloadGeneration: %v", err)
	}
	if domain.CurrentGeneration() != 2 {
		t.Fatalf("CurrentGeneration = %d, want 2", domain.CurrentGeneration())
	}

	gen2Row := makeTestCallRecordRow("call_gen2_01", baseMs+20)
	gen2Row.TaskID = "task_shared_id"
	if !domain.Enqueue(gen2Row) {
		t.Fatalf("enqueue gen2 row failed")
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush gen2: %v", err)
	}

	// 默认列表只看当前代次（gen 2）。
	listCur, err := domain.List(ctx, CallRecordsFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("List current gen: %v", err)
	}
	if listCur.Total != 1 || len(listCur.Items) != 1 || listCur.Items[0].CallID != "call_gen2_01" || listCur.ConsoleGeneration != 2 {
		t.Fatalf("unexpected current-gen list: %+v", listCur)
	}
	if listCur.Items[0].TaskFinalStatus != "succeeded" {
		t.Fatalf("expected gen2 item TaskFinalStatus=succeeded, got %q", listCur.Items[0].TaskFinalStatus)
	}

	// 开启 include_previous_generations=true 可见两代记录，但 gen1 绝不得关联 gen2 任务。
	listAll, err := domain.List(ctx, CallRecordsFilter{IncludePreviousGenerations: true, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("List all gens: %v", err)
	}
	if listAll.Total != 2 || len(listAll.Items) != 2 {
		t.Fatalf("expected 2 items across generations, got total=%d len=%d", listAll.Total, len(listAll.Items))
	}
	if listAll.Items[1].CallID != "call_gen1_01" || listAll.Items[1].TaskFinalStatus != "" {
		t.Fatalf("gen1 item must not receive gen2 TaskFinalStatus: %+v", listAll.Items[1])
	}

	// D4.2 详情防串联：gen1 记录查详情时必须返回 conflict_rejected 且 task=nil；gen2 返回 linked。
	gen1Detail, found, err := domain.GetByCallID(ctx, "call_gen1_01")
	if err != nil || !found {
		t.Fatalf("GetByCallID gen1: found=%v err=%v", found, err)
	}
	if gen1Detail.TaskCorrelationStatus != "conflict_rejected" || gen1Detail.Task != nil {
		t.Fatalf("gen1 must be conflict_rejected with nil task, got status=%q task=%+v", gen1Detail.TaskCorrelationStatus, gen1Detail.Task)
	}
	gen2Detail, found, err := domain.GetByCallID(ctx, "call_gen2_01")
	if err != nil || !found {
		t.Fatalf("GetByCallID gen2: found=%v err=%v", found, err)
	}
	if gen2Detail.TaskCorrelationStatus != "linked" || gen2Detail.Task == nil || gen2Detail.Task.TaskID != "task_shared_id" {
		t.Fatalf("gen2 must link task_shared_id, got status=%q task=%+v", gen2Detail.TaskCorrelationStatus, gen2Detail.Task)
	}
}

func TestC04CallRecords_ListSelectExcludesDetailJSONAndAllFilters(t *testing.T) {
	store := newTestSQLLogsStore(t)
	ctx := context.Background()

	domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
		QueueCapacity: 64,
		BatchSize:     20,
		FlushInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	// 注册 GORM Query + Row 回调捕获所有针对 jm_call_records 的 List 查询 SQL（含 Scan），严格断言不包含 detail_json。
	var sqlMu sync.Mutex
	var capturedSQL []string
	var recordSQL atomic.Bool
	spyFn := func(db *gorm.DB) {
		if !recordSQL.Load() || db == nil || db.Statement == nil {
			return
		}
		stmtSQL := db.Statement.SQL.String()
		if strings.Contains(strings.ToLower(stmtSQL), "jm_call_records") {
			sqlMu.Lock()
			capturedSQL = append(capturedSQL, stmtSQL)
			sqlMu.Unlock()
		}
	}
	if err := store.DB().Callback().Query().After("gorm:query").Register("c04_test_sql_spy_query", spyFn); err != nil {
		t.Fatalf("register gorm query spy: %v", err)
	}
	if err := store.DB().Callback().Row().After("gorm:row").Register("c04_test_sql_spy_row", spyFn); err != nil {
		t.Fatalf("register gorm row spy: %v", err)
	}

	t0 := int64(1700000000000)
	r1 := makeTestCallRecordRow("call_f_web_gen", t0+100)
	r1.ChannelID, r1.LineID, r1.Operation, r1.Model = "chatgpt", "web", "generate", "gpt-image-2.6"
	r1.FinalStatus, r1.HTTPStatus, r1.DurationMs = "succeeded", 200, 320
	r1.Summary = "100%_special!match"

	r2 := makeTestCallRecordRow("call_f_codex_edit", t0+200)
	r2.ChannelID, r2.LineID, r2.Operation, r2.Model = "chatgpt", "codex", "edit", "gpt-image-2.6"
	r2.FinalStatus, r2.HTTPStatus, r2.DurationMs = "partial", 200, 1500
	r2.APIKeyID, r2.APIKeyName, r2.AccountID, r2.AccountLabel = "key_beta", "Beta Key", "acc_codex_1", "codex_1"
	r2.TaskID = "task_edit_01"

	r3 := makeTestCallRecordRow("call_f_vivify_rl", t0+300)
	r3.ChannelID, r3.LineID, r3.Operation, r3.Model = "vivify", "vivify", "generate", "vivify-flux"
	r3.FinalStatus, r3.HTTPStatus, r3.DurationMs = "rate_limited", 429, 80

	r4 := makeTestCallRecordRow("call_f_models", t0+400)
	r4.Endpoint, r4.Method, r4.Operation = "/v1/models", "GET", "models"
	r4.ChannelID, r4.LineID, r4.Model, r4.AccountID, r4.AccountLabel = "", "", "", "", ""
	r4.FinalStatus, r4.HTTPStatus, r4.DurationMs, r4.HasImages = "succeeded", 200, 12, false

	r5 := makeTestCallRecordRow("call_f_igly_pending", t0+500)
	r5.ChannelID, r5.LineID, r5.Operation, r5.Model = "igly", "igly", "generate", "igly-seedream-5-0"
	r5.FinalStatus, r5.HTTPStatus, r5.DurationMs = "pending_verification", 504, 9000

	for _, r := range []storage.CallRecordRow{r1, r2, r3, r4, r5} {
		domain.Enqueue(r)
	}
	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	recordSQL.Store(true)
	all, err := domain.List(ctx, CallRecordsFilter{Page: 1, PageSize: 20})
	recordSQL.Store(false)
	if err != nil {
		t.Fatalf("List all: %v", err)
	}

	sqlMu.Lock()
	if len(capturedSQL) == 0 {
		sqlMu.Unlock()
		t.Fatalf("expected SQL spy to capture List queries")
	}
	for _, s := range capturedSQL {
		if strings.Contains(strings.ToLower(s), "detail_json") {
			sqlMu.Unlock()
			t.Fatalf("List SQL MUST NOT select detail_json, got: %s", s)
		}
	}
	sqlMu.Unlock()

	// 验证排序 started_at_ms DESC, seq_id DESC 与 8 项 Summary 分桶。
	if all.Total != 5 || all.Summary.Succeeded != 2 || all.Summary.Partial != 1 || all.Summary.RateLimited != 1 || all.Summary.PendingVerification != 1 {
		t.Fatalf("unexpected summary buckets: %+v", all.Summary)
	}
	if all.Items[0].CallID != "call_f_igly_pending" || all.Items[4].CallID != "call_f_web_gen" {
		t.Fatalf("unexpected order: first=%s last=%s", all.Items[0].CallID, all.Items[4].CallID)
	}

	// 验证 operation=image 匹配 generate OR edit（排除 models）。
	imgOnly, err := domain.List(ctx, CallRecordsFilter{Operation: "image"})
	if err != nil || imgOnly.Total != 4 {
		t.Fatalf("operation=image total=%d err=%v, want 4", imgOnly.Total, err)
	}

	// 验证 line=chatgpt_codex / chatgpt_web。
	codexOnly, err := domain.List(ctx, CallRecordsFilter{Line: "chatgpt_codex"})
	if err != nil || codexOnly.Total != 1 || codexOnly.Items[0].CallID != "call_f_codex_edit" {
		t.Fatalf("line=chatgpt_codex unexpected: %+v err=%v", codexOnly, err)
	}

	// 验证 q 对 LIKE 特殊通配符 % / _ / ! 进行 ESCAPE '!' 转义，仅精准命中包含字面量 100%_special! 的 r1。
	escapedQ, err := domain.List(ctx, CallRecordsFilter{Query: "100%_special!"})
	if err != nil || escapedQ.Total != 1 || escapedQ.Items[0].CallID != "call_f_web_gen" {
		t.Fatalf("escaped LIKE q failed: total=%d items=%+v err=%v", escapedQ.Total, escapedQ.Items, err)
	}

	// 验证组合过滤：start_ms / end_ms / http_status / min_duration_ms / api_key_id / account_id / task_id / model / channel / status。
	startMs := t0 + 150
	endMs := t0 + 350
	http200 := 200
	minDur := int64(1000)
	combo, err := domain.List(ctx, CallRecordsFilter{
		StartMs:       &startMs,
		EndMs:         &endMs,
		HTTPStatus:    &http200,
		MinDurationMs: &minDur,
		APIKeyID:      "key_beta",
		AccountID:     "acc_codex_1",
		TaskID:        "task_edit_01",
		Model:         "gpt-image-2.6",
		Channel:       "chatgpt",
		Status:        "partial",
	})
	if err != nil || combo.Total != 1 || combo.Items[0].CallID != "call_f_codex_edit" {
		t.Fatalf("combo filter failed: total=%d err=%v", combo.Total, err)
	}
}

func TestC04CallRecords_DeleteIsolationAndValidation(t *testing.T) {
	store := newTestSQLLogsStore(t)
	ctx := context.Background()

	domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
		QueueCapacity: 64,
		BatchSize:     10,
		FlushInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain: %v", err)
	}
	defer func() { _ = domain.Close(context.Background()) }()

	// 在 6 张业务/审计表播种样本行，验证 Delete 绝不触碰其中任何一行。
	if err := store.DB().Create(&storage.ImageTaskRow{
		TaskID: "task_keep_1", ChannelID: "chatgpt", LineID: "web", Operation: "generate",
		Model: "gpt-image-2.6", CallerKind: "api_key", CallerID: "key_alpha", Status: "succeeded",
		RequestedCount: 1, SucceededCount: 1, SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText(""),
		CreatedAtS: 1700000000, UpdatedAtS: 1700000000,
	}).Error; err != nil {
		t.Fatalf("seed jm_image_tasks: %v", err)
	}
	scopeHash := storage.HashKeySHA256("v1_image:key_alpha:keep")
	if err := store.DB().Create(&storage.DedupFactRow{
		TaskID: "task_keep_1", ScopeHash: &scopeHash, SettleKey: "settle_keep_1",
		CallerKind: "api_key", CallerID: "key_alpha", ChannelID: "chatgpt", Operation: "generate",
		Model: "gpt-image-2.6", Status: "completed", SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText(""),
		CreatedAtS: 1700000000, UpdatedAtS: 1700000000,
	}).Error; err != nil {
		t.Fatalf("seed jm_dedup_facts: %v", err)
	}
	if err := store.DB().Create(&storage.ChannelUsageRow{
		EntryID: "usage_keep_1", EntryIDHash: storage.HashKeySHA256("usage_keep_1"),
		TS: 1700000000, DayKey: "2026-01-01", Channel: "chatgpt", AccountID: "acc_web_1",
		APIKeyID: "key_alpha", Action: "generate", Result: "ok", PayloadJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatalf("seed jm_channel_usage: %v", err)
	}
	if err := store.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-01-01/keep.png"), Rel: "2026-01-01/keep.png",
		Filename: "keep.png", TaskID: "task_keep_1", ChannelID: "chatgpt", OwnerKeyID: "key_alpha",
		LocalAvailable: true, ExtraJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatalf("seed jm_gallery_items: %v", err)
	}
	if err := store.DB().Create(&storage.AdminOperationRow{
		OperationID: "op_keep_1", Module: "logs", Action: "keep", ActorType: "admin",
		ActorID: "admin", TargetType: "call_records", ScopeKind: "single", Status: "succeeded",
		ScopeJSON: storage.JSONText("{}"), DiffJSON: storage.JSONText("{}"),
		CreatedAtMs: 1700000000000, StartedAtMs: 1700000000000, UpdatedAtMs: 1700000000000,
	}).Error; err != nil {
		t.Fatalf("seed jm_admin_operations: %v", err)
	}
	if err := store.DB().Create(&storage.CallLogRow{
		LogID: "log_keep_1", LogIDHash: storage.HashKeySHA256("log_keep_1"), LogType: "call",
		TimeStr: "2026-01-01 00:00:00", DateStr: "2026-01-01", CreatedAtMs: 1700000000000,
		ChannelID: "chatgpt", Model: "gpt-image-2.6", StatusCode: 200, DetailJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatalf("seed jm_call_logs: %v", err)
	}

	// 播种 3 条 jm_call_records。
	t0 := int64(1700000001000)
	domain.Enqueue(makeTestCallRecordRow("call_del_1", t0))
	domain.Enqueue(makeTestCallRecordRow("call_del_2", t0+1000))
	domain.Enqueue(makeTestCallRecordRow("call_keep_3", t0+5000))
	if err := domain.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// 空条件与越界参数必须拒绝。
	if _, err := domain.Delete(ctx, CallRecordsDeleteInput{}); !errors.Is(err, ErrCallRecordsValidation) {
		t.Fatalf("empty delete err=%v, want ErrCallRecordsValidation", err)
	}
	zero := int64(0)
	if _, err := domain.Delete(ctx, CallRecordsDeleteInput{BeforeMs: &zero}); !errors.Is(err, ErrCallRecordsValidation) {
		t.Fatalf("before_ms=0 err=%v, want ErrCallRecordsValidation", err)
	}
	tooMany := make([]string, MaxCallRecordsDeleteIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("call_%d", i)
	}
	if _, err := domain.Delete(ctx, CallRecordsDeleteInput{CallIDs: tooMany}); !errors.Is(err, ErrCallRecordsValidation) {
		t.Fatalf(">500 call_ids err=%v, want ErrCallRecordsValidation", err)
	}

	// 挂接同事务审计钩子，验证按 call_ids 删除触发 storage.RunTxAudit 且支持幂等回放与冲突拒绝。
	var auditCalls int
	var lastAuditMeta storage.TxAuditDetail
	makeAuditCtx := func() context.Context {
		return storage.WithTxAuditRecorder(ctx, storage.NewTxAuditRecorder(func(_ *gorm.DB, detail storage.TxAuditDetail) error {
			auditCalls++
			lastAuditMeta = detail
			return nil
		}))
	}
	delRes, err := domain.Delete(makeAuditCtx(), CallRecordsDeleteInput{
		CallIDs:        []string{"call_del_1"},
		IdempotencyKey: "idem_del_01",
	})
	if err != nil {
		t.Fatalf("Delete call_del_1: %v", err)
	}
	if delRes.Removed != 1 || auditCalls != 1 || lastAuditMeta.SkipIdempotencyKey {
		t.Fatalf("unexpected delete result=%+v auditCalls=%d meta=%+v", delRes, auditCalls, lastAuditMeta)
	}
	// 同键同参数回放返回原响应且不再触发事务写与审计。
	replayRes, err := domain.Delete(makeAuditCtx(), CallRecordsDeleteInput{
		CallIDs:        []string{"call_del_1"},
		IdempotencyKey: "idem_del_01",
	})
	if err != nil || replayRes.Removed != 1 || auditCalls != 1 {
		t.Fatalf("idempotent replay failed: res=%+v auditCalls=%d err=%v", replayRes, auditCalls, err)
	}
	// 同键不同参数必须冲突。
	if _, err := domain.Delete(makeAuditCtx(), CallRecordsDeleteInput{
		CallIDs:        []string{"call_del_2"},
		IdempotencyKey: "idem_del_01",
	}); !errors.Is(err, ErrCallRecordsIdempotencyConflict) {
		t.Fatalf("idempotency conflict err=%v, want ErrCallRecordsIdempotencyConflict", err)
	}

	// 按 before_ms 仅删除 call_del_2，保留 call_keep_3。
	cutoff := t0 + 2000
	delBefore, err := domain.Delete(makeAuditCtx(), CallRecordsDeleteInput{BeforeMs: &cutoff})
	if err != nil || delBefore.Removed != 1 {
		t.Fatalf("Delete before_ms: res=%+v err=%v", delBefore, err)
	}

	// 核查 jm_call_records 仅剩 1 条，其余 6 张表行数严格不变。
	assertTableCount := func(table string, want int64) {
		t.Helper()
		var cnt int64
		if err := store.DB().Table(table).Count(&cnt).Error; err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if cnt != want {
			t.Fatalf("table %s count = %d, want %d", table, cnt, want)
		}
	}
	assertTableCount(storage.TableCallRecords, 1)
	assertTableCount(storage.TableImageTasks, 1)
	assertTableCount(storage.TableDedupFacts, 1)
	assertTableCount(storage.TableChannelUsage, 1)
	assertTableCount(storage.TableGalleryItems, 1)
	assertTableCount(storage.TableAdminOperations, 1)
	assertTableCount(storage.TableCallLogs, 1)
}

func TestC04CallRecords_BoundDetailJSON16KiBAndSanitization(t *testing.T) {
	// 1. A17 文本全链路脱敏。
	raw := "Cookie: __Secure-next-auth.session-token=secret_cookie_val; " +
		"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyIn0.sig12345 " +
		"http://proxyuser:proxypass123@127.0.0.1:8080/signed?X-Amz-Signature=deadbeef&token=tok999 " +
		"rt_1234567890abcdef sk-proj-abcdef1234567890 " +
		"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg== " +
		"\r\n\t\x00" + strings.Repeat("A", 120)
	cleaned := SanitizeCallRecordText(raw, 512)
	for _, forbidden := range []string{
		"secret_cookie_val", "eyJhbGciOiJIUzI1NiJ9", "sig12345",
		"proxypass123", "X-Amz-Signature", "deadbeef", "tok999",
		"rt_1234567890abcdef", "sk-proj-abcdef1234567890", "iVBORw0KGgo",
		"\r", "\n", "\t", "\x00", strings.Repeat("A", 96),
	} {
		if strings.Contains(cleaned, forbidden) {
			t.Fatalf("SanitizeCallRecordText leaked %q in %q", forbidden, cleaned)
		}
	}

	// 2. 16 KiB detail_json 渐进裁剪，确保合法 JSON、<= 16 KiB 且同步返回 snapshotTruncated & stagesTruncated。
	hugeSubs := make([]observability.SubStageEvent, 0, 180)
	for i := 0; i < 180; i++ {
		off := int64(i * 10)
		dur := int64(5)
		hugeSubs = append(hugeSubs, observability.SubStageEvent{
			ParentStage:   observability.StageUpstreamExecute,
			SubStage:      observability.SubStageDownload,
			Status:        observability.StageStatusOK,
			Count:         1,
			StartOffsetMs: &off,
			EndOffsetMs:   &off,
			DurationMs:    &dur,
			Reason:        strings.Repeat("reason_block_", 25),
		})
	}
	payload := CallRecordDetailPayload{
		Request: CallRequestSnapshot{
			Headers:        map[string]string{"x-request-id": strings.Repeat("r", 3000)},
			ClientCategory: "openai-sdk",
			Params:         CallRequestParams{Model: "gpt-image-2.6", Operation: "generate"},
		},
		Response: CallResponseSnapshot{
			HTTPStatus:   502,
			Headers:      map[string]string{"x-trace-id": strings.Repeat("t", 3000)},
			ErrorCode:    "upstream_error",
			ErrorMessage: strings.Repeat("upstream failure message ", 400),
		},
		Trace: CallTraceSnapshot{
			Spans:     []CallTraceStageSpan{{Stage: "upstream_execute", Status: "failed"}},
			SubEvents: hugeSubs,
		},
		Meta: CallDetailMeta{Source: "v1_capture"},
	}

	encoded, snapTrunc, stagesTrunc := BoundCallDetailJSON(payload, DefaultCallRecordsMaxDetailBytes)
	if len(encoded) > DefaultCallRecordsMaxDetailBytes {
		t.Fatalf("encoded detail_json length %d exceeds %d", len(encoded), DefaultCallRecordsMaxDetailBytes)
	}
	if !snapTrunc || !stagesTrunc {
		t.Fatalf("expected snapshotTruncated=true & stagesTruncated=true, got snap=%v stages=%v", snapTrunc, stagesTrunc)
	}
	var parsed CallRecordDetailPayload
	if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
		t.Fatalf("truncated detail_json is invalid JSON: %v", err)
	}
	if !parsed.Meta.SnapshotTruncated || !parsed.Trace.StagesTruncated {
		t.Fatalf("parsed truncation flags mismatch: meta=%+v trace.truncated=%v", parsed.Meta, parsed.Trace.StagesTruncated)
	}
}

func TestC04CallRecords_HighThroughputNonBlockingSmoke(t *testing.T) {
	ctx := context.Background()
	var written atomic.Int64
	domain, err := NewSQLCallRecordsDomain(ctx, nil, SQLCallRecordsConfig{
		QueueCapacity: DefaultCallRecordsQueueCapacity,
		BatchSize:     DefaultCallRecordsBatchSize,
		FlushInterval: 20 * time.Millisecond,
		BatchWriter: func(_ context.Context, rows []storage.CallRecordRow) error {
			written.Add(int64(len(rows)))
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewSQLCallRecordsDomain: %v", err)
	}

	const totalRequests = 12000
	baseMs := time.Now().UnixMilli()
	// 预先构造测试样本行，避免将夹具 json.Marshal 耗时误算进 Enqueue 非阻塞热路径。
	rows := make([]storage.CallRecordRow, totalRequests)
	for i := 0; i < totalRequests; i++ {
		rows[i] = makeTestCallRecordRow(fmt.Sprintf("call_ht_%05d", i), baseMs+int64(i))
	}

	start := time.Now()
	var accepted, dropped int64
	for i := 0; i < totalRequests; i++ {
		if domain.Enqueue(rows[i]) {
			accepted++
		} else {
			dropped++
		}
	}
	enqueueElapsed := time.Since(start)
	if enqueueElapsed > 3*time.Second {
		t.Fatalf("12000 Enqueue calls took %v, expected fast non-blocking path", enqueueElapsed)
	}
	if err := domain.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	h := domain.CaptureHealth()
	if h.Enqueued != accepted || h.DroppedFull != dropped || h.Enqueued+h.DroppedFull != totalRequests {
		t.Fatalf("accounting mismatch: accepted=%d dropped=%d health=%+v", accepted, dropped, h)
	}
	if written.Load() != accepted || h.Flushed != accepted {
		t.Fatalf("written=%d flushed=%d, want %d", written.Load(), h.Flushed, accepted)
	}
}

func TestSanitizeCallRecordText_FastPathEquivalence(t *testing.T) {
	safeInputs := []struct {
		raw  string
		want string
	}{
		{"gpt-image-2.6", "gpt-image-2.6"},
		{"req_call_ht_00001", "req_call_ht_00001"},
		{"user-01@example.test", "user-01@example.test"},
		{"generated 1 image ok", "generated 1 image ok"},
		{"line1\r\nline2\t\x00ok", "line1 line2 ok"},
		{strings.Repeat("A", 95), strings.Repeat("A", 95)}, // 95 字节未达 96 字节长串阈值，稳定走快路径
	}
	for _, tc := range safeInputs {
		if mayNeedCallRecordSanitize(strings.TrimSpace(tc.raw)) {
			t.Fatalf("expected fast path (false) for safe input %q", tc.raw)
		}
		got := SanitizeCallRecordText(tc.raw, 256)
		if got != tc.want {
			t.Fatalf("SanitizeCallRecordText(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	sensitiveInputs := []struct {
		raw       string
		forbidden string
	}{
		{"Bearer SecretToken12345678", "SecretToken12345678"},
		{"bEaReR MixedCaseSecret999", "MixedCaseSecret999"},
		{"eyjLowerCaseHeader.payload.sig", "eyjLowerCaseHeader"},
		{"eyJHeaderToken123.eyJPayload.sig", "eyJHeaderToken123"},
		{"sk-1234567890abcdef1234", "sk-1234567890abcdef1234"},
		{"rt_refreshsecret12345", "rt_refreshsecret12345"},
		{"jm_live_keysecret98765", "jm_live_keysecret98765"},
		{"http://user:pass@127.0.0.1:8080/a?sig=TopSecret", "TopSecret"},
		{strings.Repeat("A", 96), strings.Repeat("A", 50)}, // 96 字节精确触发慢路径长串脱敏
		{strings.Repeat("A", 100), strings.Repeat("A", 50)},
	}
	for _, tc := range sensitiveInputs {
		if !mayNeedCallRecordSanitize(strings.TrimSpace(tc.raw)) {
			t.Fatalf("expected slow path (true) for sensitive input %q", tc.raw)
		}
		got := SanitizeCallRecordText(tc.raw, 512)
		if strings.Contains(got, tc.forbidden) {
			t.Fatalf("fast-path guard leaked %q in %q -> %q", tc.forbidden, tc.raw, got)
		}
	}
}

func TestC04CallRecords_ReviewFixes_C1_C2_W1_W2_W3_W4_NIT3_NIT4_NIT5(t *testing.T) {
	ctx := context.Background()

	// C-1：含 @ 代理密码与多段引号 Cookie 全链路脱敏。
	t.Run("C1_at_proxy_password_and_quoted_cookies", func(t *testing.T) {
		raw := `http://puser:p@ss@word@127.0.0.1:8888/img?sig=S1 ` +
			`Cookie="a=1; __Host-sid=COOKIE_SECRET_1" ` +
			`"Cookie": "b=2; __Secure-sid=COOKIE_SECRET_2" ` +
			`Set-Cookie='c=3; __Host-sid=COOKIE_SECRET_3; HttpOnly'`
		cleaned := SanitizeCallRecordText(raw, 512)
		for _, forbidden := range []string{
			"puser", "p@ss@word", "ss@word",
			"COOKIE_SECRET_1", "COOKIE_SECRET_2", "COOKIE_SECRET_3",
		} {
			if strings.Contains(cleaned, forbidden) {
				t.Fatalf("SanitizeCallRecordText leaked %q in %q", forbidden, cleaned)
			}
		}
	})

	// C-2：POST /api/calls/delete 跨重启持久化幂等查重（同参 0 二次删除返回原 removed；异参命中 0 行返回 409；跨 action 复用返回 409）。
	t.Run("C2_persistent_delete_idempotency_across_restart", func(t *testing.T) {
		store := newTestSQLLogsStore(t)
		opsStore := ops.NewStore(store)
		domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
			QueueCapacity: 64,
			BatchSize:     10,
			FlushInterval: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewSQLCallRecordsDomain: %v", err)
		}
		defer func() { _ = domain.Close(context.Background()) }()

		t0 := int64(1700010000000)
		domain.Enqueue(makeTestCallRecordRow("call_c2_1", t0))
		domain.Enqueue(makeTestCallRecordRow("call_c2_2", t0+100))
		domain.Enqueue(makeTestCallRecordRow("call_c2_keep", t0+9000))
		if err := domain.Flush(ctx); err != nil {
			t.Fatalf("Flush: %v", err)
		}

		makeOpsAuditCtx := func(idemKey, fp string) context.Context {
			auditCtx, _ := ops.WithTxAuditDetail(ctx, opsStore.BuildSyncTxAuditFunc(ops.SyncOperationInput{
				Module:             "logs",
				Action:             "call_records_delete",
				ActorType:          "admin",
				ActorID:            "admin",
				TargetType:         "call_records",
				TargetLabel:        "清理外部调用日志",
				ScopeKind:          "filter",
				IdempotencyKey:     idemKey,
				RequestFingerprint: fp,
				Summary:            "主动清理外部调用日志",
			}))
			return auditCtx
		}

		cutoff := t0 + 500
		fp1 := computeCallRecordsDeleteFingerprint([]string{}, true, cutoff)
		del1, err := domain.Delete(makeOpsAuditCtx("idem_c2_restart", fp1), CallRecordsDeleteInput{
			BeforeMs:           &cutoff,
			IdempotencyKey:     "idem_c2_restart",
			ActorID:            "admin",
			RequestFingerprint: fp1,
		})
		if err != nil || del1.Removed != 2 {
			t.Fatalf("initial delete: res=%+v err=%v, want removed=2", del1, err)
		}

		var opsCountAfterFirst int64
		if err := store.DB().Model(&storage.AdminOperationRow{}).Count(&opsCountAfterFirst).Error; err != nil {
			t.Fatalf("count admin ops: %v", err)
		}
		if opsCountAfterFirst != 1 {
			t.Fatalf("opsCountAfterFirst = %d, want 1", opsCountAfterFirst)
		}

		// 模拟进程重启清空内存幂等缓存，并在相同 before_ms 之前新落盘一条符合条件的新记录。
		domain.idemMu.Lock()
		domain.idem = make(map[string]callRecordsIdemEntry)
		domain.idemOrder = nil
		domain.idemMu.Unlock()

		domain.Enqueue(makeTestCallRecordRow("call_c2_new_after_restart", t0+200))
		if err := domain.Flush(ctx); err != nil {
			t.Fatalf("Flush new row: %v", err)
		}

		// 1) 同参重放：必须跳过 DELETE 与重复审计，返回原 removed=2，且新行必须保留！
		replay, err := domain.Delete(makeOpsAuditCtx("idem_c2_restart", fp1), CallRecordsDeleteInput{
			BeforeMs:           &cutoff,
			IdempotencyKey:     "idem_c2_restart",
			ActorID:            "admin",
			RequestFingerprint: fp1,
		})
		if err != nil || replay.Removed != 2 {
			t.Fatalf("restart replay: res=%+v err=%v, want removed=2", replay, err)
		}
		var newRowCount int64
		if err := store.DB().Model(&storage.CallRecordRow{}).Where("call_id = ?", "call_c2_new_after_restart").Count(&newRowCount).Error; err != nil {
			t.Fatalf("count new row: %v", err)
		}
		if newRowCount != 1 {
			t.Fatalf("restart replay illegally deleted post-restart row! count=%d", newRowCount)
		}
		var opsCountAfterReplay int64
		if err := store.DB().Model(&storage.AdminOperationRow{}).Count(&opsCountAfterReplay).Error; err != nil {
			t.Fatalf("count admin ops after replay: %v", err)
		}
		if opsCountAfterReplay != opsCountAfterFirst {
			t.Fatalf("restart replay wrote duplicate audit row: before=%d after=%d", opsCountAfterFirst, opsCountAfterReplay)
		}

		// 2) 清空内存缓存后，异参且命中 0 行复用同键 -> 必须在执行 DELETE 前返回 ErrCallRecordsIdempotencyConflict（409）。
		domain.idemMu.Lock()
		domain.idem = make(map[string]callRecordsIdemEntry)
		domain.idemOrder = nil
		domain.idemMu.Unlock()

		fpDiff := computeCallRecordsDeleteFingerprint([]string{"call_nonexistent_zero_hit"}, false, 0)
		if _, err := domain.Delete(makeOpsAuditCtx("idem_c2_restart", fpDiff), CallRecordsDeleteInput{
			CallIDs:            []string{"call_nonexistent_zero_hit"},
			IdempotencyKey:     "idem_c2_restart",
			ActorID:            "admin",
			RequestFingerprint: fpDiff,
		}); !errors.Is(err, ErrCallRecordsIdempotencyConflict) {
			t.Fatalf("different-params zero-hit reuse err=%v, want ErrCallRecordsIdempotencyConflict", err)
		}

		// 3) 跨 action（同 module="logs" 下已有 call_logs_delete 占用同键），即使命中 0 行也必须返回 409。
		if _, err := opsStore.RecordSyncOperation(ctx, ops.SyncOperationInput{
			Module:             "logs",
			Action:             "call_logs_delete",
			Status:             ops.OpStatusSucceeded,
			ActorType:          "admin",
			ActorID:            "admin",
			TargetType:         "call_logs",
			IdempotencyKey:     "idem_cross_action_key",
			RequestFingerprint: storage.HashKeySHA256("call_logs_delete_fp"),
			Summary:            "cleanup old call logs",
		}); err != nil {
			t.Fatalf("seed call_logs_delete audit row: %v", err)
		}
		if _, err := domain.Delete(makeOpsAuditCtx("idem_cross_action_key", fpDiff), CallRecordsDeleteInput{
			CallIDs:            []string{"call_nonexistent_zero_hit"},
			IdempotencyKey:     "idem_cross_action_key",
			ActorID:            "admin",
			RequestFingerprint: fpDiff,
		}); !errors.Is(err, ErrCallRecordsIdempotencyConflict) {
			t.Fatalf("cross-action zero-hit reuse err=%v, want ErrCallRecordsIdempotencyConflict", err)
		}

		// 4) 全新幂等键且命中 0 行 -> SkipIdempotencyKey=true，不占用持久化幂等键。
		zeroRes, err := domain.Delete(makeOpsAuditCtx("idem_fresh_zero", fpDiff), CallRecordsDeleteInput{
			CallIDs:            []string{"call_nonexistent_zero_hit"},
			IdempotencyKey:     "idem_fresh_zero",
			ActorID:            "admin",
			RequestFingerprint: fpDiff,
		})
		if err != nil || zeroRes.Removed != 0 {
			t.Fatalf("fresh zero-hit delete: res=%+v err=%v", zeroRes, err)
		}
		fpReal := computeCallRecordsDeleteFingerprint([]string{"call_c2_new_after_restart"}, false, 0)
		realRes, err := domain.Delete(makeOpsAuditCtx("idem_fresh_zero", fpReal), CallRecordsDeleteInput{
			CallIDs:            []string{"call_c2_new_after_restart"},
			IdempotencyKey:     "idem_fresh_zero",
			ActorID:            "admin",
			RequestFingerprint: fpReal,
		})
		if err != nil || realRes.Removed != 1 {
			t.Fatalf("reuse after pure no-op failed: res=%+v err=%v", realRes, err)
		}
	})

	// W-1 + NIT-4：锁内校验/补齐实例代次，旧代次行直接按 dropped_paused 丢弃且先写降级时间窗再加计数。
	t.Run("W1_NIT4_generation_mismatch_dropped_in_enqueue_and_window_ordered", func(t *testing.T) {
		store := newTestSQLLogsStore(t)
		domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
			QueueCapacity: 32,
			BatchSize:     10,
			FlushInterval: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewSQLCallRecordsDomain: %v", err)
		}
		defer func() { _ = domain.Close(context.Background()) }()

		// 推进至代次 2。
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			_, bumpErr := store.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
			return bumpErr
		}); err != nil {
			t.Fatalf("BumpConsoleGenerationTx: %v", err)
		}
		if err := domain.ReloadGeneration(ctx); err != nil {
			t.Fatalf("ReloadGeneration: %v", err)
		}

		// 携带旧代次 1 的行必须被直接丢弃并计入 dropped_paused，绝不落盘进代次 2。
		stale := makeTestCallRecordRow("call_w1_stale", time.Now().UnixMilli())
		stale.InstanceGeneration = 1
		if domain.Enqueue(stale) {
			t.Fatalf("stale generation row must be dropped by Enqueue")
		}
		h := domain.CaptureHealth()
		if !h.Degraded || h.DroppedPaused != 1 || h.FirstDegradedAtMs <= 0 || h.LastDegradedAtMs < h.FirstDegradedAtMs {
			t.Fatalf("unexpected health after stale-gen drop: %+v", h)
		}

		// 未显式指定代次（0）的行在锁内补齐为当前代次 2 并正常落盘。
		fresh := makeTestCallRecordRow("call_w1_fresh", time.Now().UnixMilli()+1)
		fresh.InstanceGeneration = 0
		if !domain.Enqueue(fresh) {
			t.Fatalf("fresh generation row should enqueue")
		}
		if err := domain.Flush(ctx); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		if _, found, err := domain.GetByCallID(ctx, "call_w1_stale"); err != nil || found {
			t.Fatalf("stale row must not persist: found=%v err=%v", found, err)
		}
		gotFresh, found, err := domain.GetByCallID(ctx, "call_w1_fresh")
		if err != nil || !found || gotFresh.Call.InstanceGeneration != 2 {
			t.Fatalf("fresh row unexpected: found=%v err=%v gen=%d", found, err, gotFresh.Call.InstanceGeneration)
		}
	})

	// W-2：Close(ctx) 超时触发停机硬信号后，runWorker 立即停写、不再对剩余批次或重试调用 BatchWriter。
	t.Run("W2_close_timeout_stops_worker_and_accounts_remaining", func(t *testing.T) {
		releaseFirst := make(chan struct{})
		firstStarted := make(chan struct{}, 1)
		var writerCalls atomic.Int32

		domain, err := NewSQLCallRecordsDomain(ctx, nil, SQLCallRecordsConfig{
			QueueCapacity:    32,
			BatchSize:        2,
			FlushInterval:    10 * time.Millisecond,
			MaxRetries:       3,
			BaseRetryBackoff: 5 * time.Millisecond,
			BatchWriter: func(_ context.Context, _ []storage.CallRecordRow) error {
				callNo := writerCalls.Add(1)
				if callNo == 1 {
					select {
					case firstStarted <- struct{}{}:
					default:
					}
					<-releaseFirst
					return errors.New("simulated closed store")
				}
				return errors.New("should never be called after stopSleepCh closed")
			},
		})
		if err != nil {
			t.Fatalf("NewSQLCallRecordsDomain: %v", err)
		}

		t0 := time.Now().UnixMilli()
		for i := 0; i < 6; i++ {
			if !domain.Enqueue(makeTestCallRecordRow(fmt.Sprintf("call_w2_%d", i), t0+int64(i))) {
				t.Fatalf("Enqueue %d failed", i)
			}
		}
		select {
		case <-firstStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("first BatchWriter call did not start")
		}

		// Close 在短超时内返回 DeadlineExceeded 并关闭 stopSleepCh。
		shortCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		if err := domain.Close(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Close err = %v, want DeadlineExceeded", err)
		}
		doneCh := domain.workerDone
		close(releaseFirst)

		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("runWorker did not exit promptly after Close timeout")
		}

		if got := writerCalls.Load(); got != 1 {
			t.Fatalf("BatchWriter called %d times after Close timeout, want exactly 1", got)
		}
		h := domain.CaptureHealth()
		if h.Flushed != 0 || h.DroppedWriteFailed != 6 || h.QueueDepth != 0 || !h.Degraded || h.FirstDegradedAtMs <= 0 {
			t.Fatalf("unexpected health after Close timeout: %+v", h)
		}
	})

	// W-3 + W-4 + NIT-3：SARGable channel_id/line_id 索引查询、超大 page 防溢出、关联与恢复字段收紧。
	t.Run("W3_W4_NIT3_sargable_index_page_overflow_and_task_details", func(t *testing.T) {
		store := newTestSQLLogsStore(t)
		domain, err := NewSQLCallRecordsDomain(ctx, store, SQLCallRecordsConfig{
			QueueCapacity: 64,
			BatchSize:     10,
			FlushInterval: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewSQLCallRecordsDomain: %v", err)
		}
		defer func() { _ = domain.Close(context.Background()) }()

		t0 := int64(1700020000000)
		r1 := makeTestCallRecordRow("call_w3_1", t0)
		r1.TaskID = "task_nit3_pending"
		r2 := makeTestCallRecordRow("call_w3_2", t0+100)
		r2.TaskID = "task_nit3_pending"
		domain.Enqueue(r1)
		domain.Enqueue(r2)
		if err := domain.Flush(ctx); err != nil {
			t.Fatalf("Flush: %v", err)
		}

		// 播种非终态任务（elapsed_ms=0）且 recovery_json 含凭据文本，验证 execution_duration_ms 为 nil 且 recovery_source 已脱敏。
		if err := store.DB().Create(&storage.ImageTaskRow{
			TaskID:          "task_nit3_pending",
			ChannelID:       "chatgpt",
			LineID:          "web",
			Operation:       "generate",
			Model:           "gpt-image-2.6",
			CallerKind:      "api_key",
			CallerID:        "key_alpha",
			Status:          "pending_verification",
			RequestedCount:  1,
			SucceededCount:  0,
			ElapsedMs:       0,
			SavedImagesJSON: storage.JSONText("[]"),
			ErrorMessage:    storage.JSONText(""),
			RecoveryJSON:    storage.JSONText(`{"recovered_via":"poll_Bearer sk-secret1234567890abcdef_leak","reason_code":"check"}`),
			CreatedAtS:      1700020000,
			UpdatedAtS:      1700020001,
		}).Error; err != nil {
			t.Fatalf("seed task_nit3_pending: %v", err)
		}

		// W-3：捕获 SQL 断言不含 LOWER(channel_id) / LOWER(line_id)。
		var sqlMu sync.Mutex
		var captured []string
		var capturing atomic.Bool
		spy := func(db *gorm.DB) {
			if !capturing.Load() || db == nil || db.Statement == nil {
				return
			}
			s := db.Statement.SQL.String()
			if strings.Contains(strings.ToLower(s), "jm_call_records") {
				sqlMu.Lock()
				captured = append(captured, s)
				sqlMu.Unlock()
			}
		}
		_ = store.DB().Callback().Query().After("gorm:query").Register("c04_w3_spy_q", spy)
		_ = store.DB().Callback().Row().After("gorm:row").Register("c04_w3_spy_r", spy)

		capturing.Store(true)
		listRes, err := domain.List(ctx, CallRecordsFilter{
			Channel:  "ChatGPT",
			Line:     "chatgpt_web",
			Page:     1,
			PageSize: 10,
		})
		detailRes, found, detailErr := domain.GetByCallID(ctx, "call_w3_1")
		capturing.Store(false)

		if err != nil || listRes.Total != 2 {
			t.Fatalf("List channel/line filter: total=%d err=%v", listRes.Total, err)
		}
		if detailErr != nil || !found || detailRes.Task == nil {
			t.Fatalf("GetByCallID call_w3_1: found=%v err=%v task=%+v", found, detailErr, detailRes.Task)
		}
		sqlMu.Lock()
		for _, stmt := range captured {
			low := strings.ToLower(stmt)
			if strings.Contains(low, "lower(channel_id)") || strings.Contains(low, "lower(line_id)") {
				sqlMu.Unlock()
				t.Fatalf("non-SARGable LOWER() remained in query: %s", stmt)
			}
		}
		sqlMu.Unlock()

		// 核验 SQLite EXPLAIN QUERY PLAN 命中复合索引 idx_jm_call_records_channel_started。
		type planRow struct {
			Detail string `gorm:"column:detail"`
		}
		var plan []planRow
		if err := store.DB().Raw(
			"EXPLAIN QUERY PLAN SELECT seq_id FROM jm_call_records WHERE channel_id = ? AND line_id = ? ORDER BY started_at_ms DESC, seq_id DESC LIMIT 10",
			"chatgpt", "web",
		).Scan(&plan).Error; err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
		}
		planText := ""
		for _, p := range plan {
			planText += p.Detail + " "
		}
		if !strings.Contains(planText, "idx_jm_call_records_channel_started") {
			t.Fatalf("expected idx_jm_call_records_channel_started in query plan, got: %s", planText)
		}

		// W-4：超大 page（math.MaxInt）绝不负溢出，也不误返第 1 页。
		hugePageRes, err := domain.List(ctx, CallRecordsFilter{
			Page:     math.MaxInt,
			PageSize: 50,
		})
		if err != nil {
			t.Fatalf("List(page=math.MaxInt) err=%v", err)
		}
		if hugePageRes.Total != 2 || len(hugePageRes.Items) != 0 {
			t.Fatalf("List(page=math.MaxInt) got total=%d len=%d, want total=2 len=0", hugePageRes.Total, len(hugePageRes.Items))
		}

		// NIT-3a：verifyCallTaskCorrelationFields 任一侧 channel_id 为空必须拒绝。
		if verifyCallTaskCorrelationFields("t1", "", "api_key", "k1", "t1", "chatgpt", "api_key", "k1") {
			t.Fatalf("empty call channel_id must be rejected")
		}
		if verifyCallTaskCorrelationFields("t1", "chatgpt", "api_key", "k1", "t1", "", "api_key", "k1") {
			t.Fatalf("empty task channel_id must be rejected")
		}

		// NIT-3b：非终态任务 elapsed_ms=0 时 execution_duration_ms 必须为 nil；recovery_source 必须脱敏。
		if detailRes.Task.ExecutionDurationMs != nil {
			t.Fatalf("non-terminal task with elapsed_ms=0 must omit execution_duration_ms, got %d", *detailRes.Task.ExecutionDurationMs)
		}
		if strings.Contains(detailRes.Task.RecoverySource, "sk-secret1234567890abcdef") {
			t.Fatalf("recovery_source leaked secret: %q", detailRes.Task.RecoverySource)
		}
		for _, ev := range detailRes.Task.RecoveryEvents {
			if strings.Contains(ev.Source, "sk-secret1234567890abcdef") {
				t.Fatalf("recovery_events.source leaked secret: %q", ev.Source)
			}
		}

		// 终态任务 elapsed_ms=0 允许输出 execution_duration_ms=0。
		if err := store.DB().Model(&storage.ImageTaskRow{}).Where("task_id = ?", "task_nit3_pending").Update("status", "succeeded").Error; err != nil {
			t.Fatalf("update task status: %v", err)
		}
		termDetail, found, err := domain.GetByCallID(ctx, "call_w3_1")
		if err != nil || !found || termDetail.Task == nil || termDetail.Task.ExecutionDurationMs == nil || *termDetail.Task.ExecutionDurationMs != 0 {
			t.Fatalf("terminal task should expose execution_duration_ms=0, got %+v err=%v", termDetail.Task, err)
		}
	})

	// NIT-5：BoundCallDetailJSON 降级裁剪前拷贝切片，绝不原地篡改调用方 Spans / SubEvents。
	t.Run("NIT5_bound_detail_json_does_not_mutate_caller_slices", func(t *testing.T) {
		origSpanReason := strings.Repeat("span_reason_", 20)
		origSubReason := strings.Repeat("sub_reason_", 20)
		spans := []CallTraceStageSpan{{Stage: observability.StageIngress, Status: observability.StageStatusFailed, Reason: origSpanReason}}
		subs := make([]observability.SubStageEvent, 30)
		for i := range subs {
			subs[i] = observability.SubStageEvent{
				ParentStage: observability.StageUpstreamExecute,
				SubStage:    observability.SubStageStream,
				Status:      observability.StageStatusFailed,
				Count:       1,
				Reason:      origSubReason,
			}
		}
		payload := CallRecordDetailPayload{
			Request: CallRequestSnapshot{
				Headers:        map[string]string{"x-request-id": strings.Repeat("r", 2048)},
				ClientCategory: "openai-sdk",
			},
			Response: CallResponseSnapshot{
				HTTPStatus:   502,
				Headers:      map[string]string{"x-trace-id": strings.Repeat("t", 2048)},
				ErrorMessage: strings.Repeat("err ", 300),
			},
			Trace: CallTraceSnapshot{
				Spans:     spans,
				SubEvents: subs,
			},
			Meta: CallDetailMeta{Source: "v1_capture"},
		}
		_, snapTrunc, _ := BoundCallDetailJSON(payload, 1024)
		if !snapTrunc {
			t.Fatalf("expected truncation for 1024-byte cap")
		}
		if spans[0].Reason != origSpanReason {
			t.Fatalf("BoundCallDetailJSON mutated caller Spans[0].Reason in place: got len=%d want len=%d", len(spans[0].Reason), len(origSpanReason))
		}
		if subs[0].Reason != origSubReason {
			t.Fatalf("BoundCallDetailJSON mutated caller SubEvents[0].Reason in place: got len=%d want len=%d", len(subs[0].Reason), len(origSubReason))
		}
	})
}
