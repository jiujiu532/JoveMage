package media

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

func openTestSQLStoreForTaskReader(t *testing.T) *storage.SQLStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "task_reader_test.db")
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:      storage.BackendSQLite,
		DSN:          dbPath,
		Mode:         storage.OpenModeInitializeFresh,
		InstanceID:   "inst-task-reader-test",
		AppVersion:   "0.9.1",
		QueryTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestOpsP6_SQLImageTaskReader_ListFilterPaginationAndZeroNPlusOne(t *testing.T) {
	ctx := context.Background()
	store := openTestSQLStoreForTaskReader(t)
	db := store.DB()

	fixedNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	baseTS := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC).Unix()

	// 写入 25 条可见任务（跨 3 渠道、多状态）+ 若干图库/防重/用量记录 + 1 条孤立 jm_dedup_facts。
	channels := []string{"chatgpt", "vivify", "igly"}
	statuses := []ExecutionStatus{
		ExecStatusSucceeded,
		ExecStatusPendingVerification,
		ExecStatusResultSaved,
		ExecStatusFailed,
		ExecStatusSubmitting,
	}
	for i := 0; i < 25; i++ {
		tid := fmt.Sprintf("imgtask_list_%02d", i)
		if i == 3 {
			tid = "imgtask_CaseMix_03"
		}
		ch := channels[i%len(channels)]
		st := statuses[i%len(statuses)]
		usageRec := st == ExecStatusSucceeded
		succCnt := 0
		if st == ExecStatusSucceeded || st == ExecStatusResultSaved {
			succCnt = 1
		}
		row := storage.ImageTaskRow{
			TaskID:          tid,
			ScopeKey:        fmt.Sprintf("api_key:key-secret-%d:idem-secret-%d", i, i),
			CallerKind:      string(CallerAPIKey),
			CallerID:        fmt.Sprintf("key-%02d", i),
			CallerName:      fmt.Sprintf("App-%02d", i),
			IdempotencyKey:  fmt.Sprintf("idem-secret-%d", i),
			Fingerprint:     fmt.Sprintf("fp-secret-%d", i),
			TraceID:         fmt.Sprintf("trace-%02d", i),
			Operation:       string(OpGenerate),
			ChannelID:       ch,
			LineID:          ch,
			Model:           ch + "-model",
			AccountID:       fmt.Sprintf("acc-%02d", i),
			ProxySource:     "http://proxyuser:proxypass@10.0.0.1:8080",
			UpstreamID:      fmt.Sprintf("up-secret-%02d", i),
			RequestedCount:  1,
			OutboundCount:   1,
			SucceededCount:  succCnt,
			Status:          string(st),
			SavedImagesJSON: storage.JSONText(`[{"rel":"2026/12/28/a.png","revised_prompt":"top secret prompt"}]`),
			UsageRecorded:   usageRec,
			ErrorMessage:    storage.JSONText("raw upstream internal error secret"),
			ElapsedMs:       int64(100 + i),
			Version:         1,
			CreatedAtS:      baseTS + int64(i*60),
			UpdatedAtS:      baseTS + int64(i*60) + 10,
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("seed task %s: %v", tid, err)
		}
		if succCnt > 0 {
			rel := fmt.Sprintf("2026/12/28/%s.png", tid)
			gRow := storage.GalleryItemRow{
				RelHash:        storage.HashKeySHA256(rel),
				Rel:            rel,
				Filename:       tid + ".png",
				MediaType:      "image",
				DateStr:        "2026-12-28",
				SizeBytes:      1024,
				OwnerKeyID:     row.CallerID,
				TaskID:         tid,
				ImageIndex:     0,
				ChannelID:      ch,
				StorageMode:    "local",
				LocalAvailable: true,
				ReplicaStatus:  ReplicaStatusAvailable,
				CreatedAtStr:   "2026-12-28 08:00:00",
				MTimeS:         row.UpdatedAtS,
				ExtraJSON:      storage.JSONText("{}"),
			}
			if err := db.Create(&gRow).Error; err != nil {
				t.Fatalf("seed gallery %s: %v", tid, err)
			}
		}
		if usageRec {
			entryID := "img-" + tid
			uRow := storage.ChannelUsageRow{
				EntryID:     entryID,
				EntryIDHash: storage.HashKeySHA256(entryID),
				TS:          float64(row.UpdatedAtS),
				DayKey:      "2026-12-28",
				Channel:     ch,
				AccountID:   row.AccountID,
				APIKeyID:    row.CallerID,
				Action:      "image",
				Result:      "success",
				TraceID:     row.TraceID,
				IsAggregate: false,
				PayloadJSON: storage.JSONText("{}"),
			}
			if err := db.Create(&uRow).Error; err != nil {
				t.Fatalf("seed usage %s: %v", tid, err)
			}
		}
	}

	// 写入 1 条孤立 jm_dedup_facts（不在 jm_image_tasks 中），绝不可混入 ListImageTasks。
	orphanFact := storage.DedupFactRow{
		TaskID:          "imgtask_orphan_only",
		CallerKind:      string(CallerAPIKey),
		CallerID:        "key-orphan",
		ChannelID:       "vivify",
		Model:           "vivify-gpt-image-2",
		Operation:       string(OpGenerate),
		Status:          string(ExecStatusPendingVerification),
		OutboundCount:   1,
		UsageSettled:    false,
		SavedImagesJSON: storage.JSONText("[]"),
		ErrorCode:       ErrCodeVerificationPending,
		ErrorMessage:    storage.JSONText("orphan pending"),
		CreatedAtS:      baseTS + 9999,
		UpdatedAtS:      baseTS + 9999,
	}
	if err := db.Create(&orphanFact).Error; err != nil {
		t.Fatalf("seed orphan fact: %v", err)
	}

	reader, err := NewSQLImageTaskReader(store, ImageTaskReaderOptions{
		Clock: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	// 注册 GORM 查询计数器，证明 ListImageTasks 为严格 O(1) 批查询（零 N+1）且不读敏感列、无 LIKE。
	var (
		queryCount atomic.Int32
		badSQL     string
	)
	cbName := "test_ops_p6_count_queries"
	if err := db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		queryCount.Add(1)
		sqlStr := strings.ToLower(tx.Statement.SQL.String())
		for _, forbidden := range []string{
			"saved_images_json", "error_message", "fingerprint",
			"scope_key", "idempotency_key", "upstream_id", "proxy_source", " like ",
		} {
			if strings.Contains(sqlStr, forbidden) {
				badSQL = tx.Statement.SQL.String()
			}
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	defer db.Callback().Query().Remove(cbName)

	// 1. 第 1 页（20 条）：总数应严格为 25（不含孤立 dedup_fact），SQL 次数 <= 5（0 N+1）。
	queryCount.Store(0)
	page1, err := reader.ListImageTasks(ctx, ImageTaskListQuery{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("ListImageTasks page 1: %v", err)
	}
	if badSQL != "" {
		t.Fatalf("ListImageTasks executed forbidden column or LIKE query: %s", badSQL)
	}
	if gotQ := queryCount.Load(); gotQ > 5 {
		t.Fatalf("ListImageTasks N+1 detected: executed %d SQL queries for 20 rows, want <= 5", gotQ)
	}
	if page1.Total != 25 || len(page1.Items) != 20 || page1.Page != 1 || page1.PageSize != 20 {
		t.Fatalf("unexpected page1 meta: total=%d len=%d page=%d pageSize=%d", page1.Total, len(page1.Items), page1.Page, page1.PageSize)
	}
	if page1.AsOf != fixedNow.Format(time.RFC3339) {
		t.Fatalf("page1.AsOf = %q, want %q", page1.AsOf, fixedNow.Format(time.RFC3339))
	}
	// 验证稳定降序与无孤立任务混入。
	for i := 1; i < len(page1.Items); i++ {
		if page1.Items[i].CreatedAt > page1.Items[i-1].CreatedAt {
			t.Fatalf("items not sorted DESC by created_at: [%d]=%d > [%d]=%d", i, page1.Items[i].CreatedAt, i-1, page1.Items[i-1].CreatedAt)
		}
	}
	for _, it := range page1.Items {
		if it.TaskID == orphanFact.TaskID {
			t.Fatalf("orphan dedup_fact %s leaked into ListImageTasks", orphanFact.TaskID)
		}
	}

	// 校验序列化结果零敏感字段泄露。
	rawJSON, _ := json.Marshal(page1)
	rawStr := string(rawJSON)
	for _, secret := range []string{
		"scope_key", "idempotency_key", "fingerprint", "upstream_id", "proxy_source",
		"revised_prompt", "top secret prompt", "proxypass", "up-secret-", "idem-secret-", "raw upstream internal error",
	} {
		if strings.Contains(rawStr, secret) {
			t.Fatalf("ListImageTasks JSON leaked %q: %s", secret, rawStr)
		}
	}

	// 2. 第 2 页（剩余 5 条）
	page2, err := reader.ListImageTasks(ctx, ImageTaskListQuery{Page: 2, PageSize: 20})
	if err != nil {
		t.Fatalf("ListImageTasks page 2: %v", err)
	}
	if page2.Total != 25 || len(page2.Items) != 5 {
		t.Fatalf("page2 total=%d len=%d, want 25 / 5", page2.Total, len(page2.Items))
	}

	// 3. 按渠道 + 状态 + 半开时间区间筛选（先过滤后 COUNT）
	startS := baseTS + 5*60
	endExclS := baseTS + 15*60
	filtered, err := reader.ListImageTasks(ctx, ImageTaskListQuery{
		ChannelID:     "vivify",
		Status:        string(ExecStatusSucceeded),
		StartAtS:      &startS,
		EndExclusiveS: &endExclS,
		Page:          1,
		PageSize:      20,
	})
	if err != nil {
		t.Fatalf("ListImageTasks filtered: %v", err)
	}
	if filtered.Total != int64(len(filtered.Items)) {
		t.Fatalf("filtered total=%d != len=%d", filtered.Total, len(filtered.Items))
	}
	for _, it := range filtered.Items {
		if it.ChannelID != "vivify" || it.Status != string(ExecStatusSucceeded) || it.CreatedAt < startS || it.CreatedAt >= endExclS {
			t.Fatalf("filtered item out of bounds: %+v", it)
		}
		if it.SettlementState != "settled" || it.StorageSummary.LocalAvailable != 1 {
			t.Fatalf("expected settled & local_available=1, got %+v", it)
		}
	}

	// 4. 精确大小写 task_id 查询：命中原大小写，大小写不一致返回 0 条，孤立 fact 返回 0 条。
	exactHit, err := reader.ListImageTasks(ctx, ImageTaskListQuery{TaskID: "imgtask_CaseMix_03", Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("exact task_id: %v", err)
	}
	if exactHit.Total != 1 || len(exactHit.Items) != 1 || exactHit.Items[0].TaskID != "imgtask_CaseMix_03" {
		t.Fatalf("expected exact hit for imgtask_CaseMix_03, got %+v", exactHit)
	}
	wrongCase, err := reader.ListImageTasks(ctx, ImageTaskListQuery{TaskID: "imgtask_casemix_03", Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("wrong case task_id: %v", err)
	}
	if wrongCase.Total != 0 || len(wrongCase.Items) != 0 {
		t.Fatalf("case-mismatched task_id must return 0 items, got %+v", wrongCase)
	}
	orphanHit, err := reader.ListImageTasks(ctx, ImageTaskListQuery{TaskID: orphanFact.TaskID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("orphan task_id: %v", err)
	}
	if orphanHit.Total != 0 || len(orphanHit.Items) != 0 {
		t.Fatalf("orphan dedup_fact must not be queryable in ListImageTasks, got %+v", orphanHit)
	}
}

func TestOpsP6_SQLImageTaskReader_DetailArtifactsLogsSettlementAndRedaction(t *testing.T) {
	ctx := context.Background()
	store := openTestSQLStoreForTaskReader(t)
	db := store.DB()
	signer := NewResolutionTokenSigner()
	fixedNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 场景 A：成功恢复的多图任务（4 张图覆盖：本地可读、both 待补传仍可读、远端节点停用不可读、归属冲突不可读），
	// 伴随原失败日志 + 恢复成功日志并列、同 trace 另一任务不串日志、用量明细已聚合/清理但结算已确认、邮箱账号脱敏。
	savedJSON, _ := encodeSavedImagesJSON([]SavedImageRef{
		{Rel: "2026/12/28/m 0.png", MIMEType: "image/png", Size: 100, Width: 64, Height: 64, SHA256: "sha-slot-0"},
		{Rel: "2026/12/28/m1.png", MIMEType: "image/png", Size: 200, Width: 64, Height: 64, SHA256: "sha-slot-1"},
		{Rel: "2026/12/28/m2.png", MIMEType: "image/png", Size: 300, Width: 64, Height: 64, SHA256: "sha-slot-2"},
		{Rel: "2026/12/28/m3.png", MIMEType: "image/png", Size: 400, Width: 64, Height: 64, SHA256: "sha-slot-3"},
	})
	recMetaJSON, _ := EncodeRecoveryMetadata(&RecoveryMetadata{
		Version:             RecoverySchemaVersion,
		Mode:                RecoveryModeVivifyTask,
		Capability:          RecoveryCapabilityPollTask,
		Source:              RecoverySourceCheckpoint,
		TaskIDs:             []string{"vivify-secret-job-999"},
		Complete:            true,
		ExpectedCount:       4,
		ExternalAttempts:    2,
		MaxExternalAttempts: 12,
		RecoveredVia:        RecoverySourceUpstreamPoll,
		ReasonCode:          "upstream_poll_recovered",
	})
	taskA := storage.ImageTaskRow{
		TaskID:          "imgtask_multi_A",
		CallerKind:      string(CallerAPIKey),
		CallerID:        "key-owner-A",
		CallerName:      "sk-should-never-leak-raw",
		TraceID:         "trace-shared-1",
		Operation:       string(OpGenerate),
		ChannelID:       "vivify",
		LineID:          "vivify",
		Model:           "vivify-gpt-image-2",
		AccountID:       "alice@secret-domain.com",
		ProxySource:     "http://u:p@127.0.0.1:8888",
		UpstreamID:      "up-internal-secret-A",
		RequestedCount:  4,
		OutboundCount:   1,
		SucceededCount:  4,
		Status:          string(ExecStatusSucceeded),
		SavedImagesJSON: savedJSON,
		UsageRecorded:   true,
		ElapsedMs:       2450,
		RecoveryJSON:    storage.JSONText(recMetaJSON),
		Version:         3,
		CreatedAtS:      fixedNow.Unix() - 120,
		UpdatedAtS:      fixedNow.Unix() - 10,
	}
	if err := db.Create(&taskA).Error; err != nil {
		t.Fatalf("seed taskA: %v", err)
	}
	// jm_dedup_facts 已结算，但故意不插入 jm_channel_usage 明细 -> 模拟已聚合/已清理（usage_entry_aggregated_or_pruned=true）。
	if err := db.Create(&storage.DedupFactRow{
		TaskID:          taskA.TaskID,
		CallerKind:      taskA.CallerKind,
		CallerID:        taskA.CallerID,
		ChannelID:       taskA.ChannelID,
		Status:          string(ExecStatusSucceeded),
		UsageSettled:    true,
		SavedImagesJSON: savedJSON,
		CreatedAtS:      taskA.CreatedAtS,
		UpdatedAtS:      taskA.UpdatedAtS,
	}).Error; err != nil {
		t.Fatalf("seed dedupA: %v", err)
	}

	w64, h64 := 64, 64
	gallerySeeds := []storage.GalleryItemRow{
		// slot 0: local available (含空格检验路径段转义)
		{
			RelHash: storage.HashKeySHA256("2026/12/28/m 0.png"), Rel: "2026/12/28/m 0.png", Filename: "m 0.png",
			SizeBytes: 100, Width: &w64, Height: &h64, SHA256: "sha-slot-0",
			OwnerKeyID: "key-owner-A", TaskID: taskA.TaskID, ImageIndex: 0, ChannelID: "vivify",
			StorageMode: "local", LocalAvailable: true, ReplicaStatus: ReplicaStatusAvailable,
			ExtraJSON: storage.JSONText("{}"),
		},
		// slot 1: both 模式本地可读且 pending_sync（待补传仍可读，不算失败）
		{
			RelHash: storage.HashKeySHA256("2026/12/28/m1.png"), Rel: "2026/12/28/m1.png", Filename: "m1.png",
			SizeBytes: 200, Width: &w64, Height: &h64, SHA256: "sha-slot-1",
			OwnerKeyID: "key-owner-A", TaskID: taskA.TaskID, ImageIndex: 1, ChannelID: "vivify",
			StorageMode: "both", LocalAvailable: true, WebDAVAvailable: false, WebDAVNodeID: "node-ok",
			ReplicaStatus: ReplicaStatusPendingSync, ExtraJSON: storage.JSONText("{}"),
		},
		// slot 2: 仅远端但绑定已停用节点 -> 不可读，不发 URL
		{
			RelHash: storage.HashKeySHA256("2026/12/28/m2.png"), Rel: "2026/12/28/m2.png", Filename: "m2.png",
			SizeBytes: 300, Width: &w64, Height: &h64, SHA256: "sha-slot-2",
			OwnerKeyID: "key-owner-A", TaskID: taskA.TaskID, ImageIndex: 2, ChannelID: "vivify",
			StorageMode: "webdav", LocalAvailable: false, WebDAVAvailable: true, WebDAVNodeID: "node-disabled",
			ReplicaStatus: ReplicaStatusSynced, ExtraJSON: storage.JSONText("{}"),
		},
		// slot 3: 归属冲突（另一把 key-other 拥有）-> 拒绝展示 rel 与 URL
		{
			RelHash: storage.HashKeySHA256("2026/12/28/m3.png"), Rel: "2026/12/28/m3.png", Filename: "m3.png",
			SizeBytes: 400, Width: &w64, Height: &h64, SHA256: "sha-slot-3",
			OwnerKeyID: "key-other-B", TaskID: taskA.TaskID, ImageIndex: 3, ChannelID: "vivify",
			StorageMode: "local", LocalAvailable: true, ReplicaStatus: ReplicaStatusAvailable,
			ExtraJSON: storage.JSONText("{}"),
		},
	}
	for _, g := range gallerySeeds {
		if err := db.Create(&g).Error; err != nil {
			t.Fatalf("seed gallery slot %d: %v", g.ImageIndex, err)
		}
	}

	// 写入调用日志样本：
	// 1) 原断连失败日志（带 task_id=imgtask_multi_A + trace-shared-1）-> 应出现
	// 2) 恢复成功日志（id="call-imgtask_multi_A"，故意不含 trace_id 以验证 log_id_hash 独立召回）-> 应出现
	// 3) 同 trace_id 但属于另一任务 imgtask_other -> 绝不能混入
	// 4) 同 trace_id 但缺少 detail.task_id -> 绝不能混入
	// 5) 同 trace_id、同 task_id 但 api_key_id 冲突 -> 绝不能混入
	logSeeds := []storage.CallLogRow{
		{
			LogID: "log-fail-orig", LogIDHash: storage.HashKeySHA256("log-fail-orig"),
			LogType: "call", TimeStr: "2026-12-28 19:58:00", CreatedAtMs: (fixedNow.Unix() - 110) * 1000,
			StatusCode: 502, StatusBucket: "failed", Endpoint: "/v1/images/generations",
			Model: "vivify-gpt-image-2", ChannelID: "vivify", TraceID: "trace-shared-1",
			Summary:    "POST /v1/images/generations failed (verification_pending)",
			DetailJSON: storage.JSONText(`{"task_id":"imgtask_multi_A","caller_kind":"api_key","api_key_id":"key-owner-A","channel":"vivify","error_code":"verification_pending"}`),
		},
		{
			LogID: "call-imgtask_multi_A", LogIDHash: storage.HashKeySHA256("call-imgtask_multi_A"),
			LogType: "call", TimeStr: "2026-12-28 19:59:50", CreatedAtMs: (fixedNow.Unix() - 10) * 1000,
			StatusCode: 200, StatusBucket: "success", Endpoint: "/v1/images/generations",
			Model: "vivify-gpt-image-2", ChannelID: "vivify", TraceID: "",
			Summary:    "POST /v1/images/generations success (4 images)",
			DetailJSON: storage.JSONText(`{"task_id":"imgtask_multi_A","caller_kind":"api_key","api_key_id":"key-owner-A","channel":"vivify"}`),
		},
		{
			LogID: "log-other-task-same-trace", LogIDHash: storage.HashKeySHA256("log-other-task-same-trace"),
			LogType: "call", TimeStr: "2026-12-28 19:58:10", CreatedAtMs: (fixedNow.Unix() - 100) * 1000,
			StatusCode: 200, StatusBucket: "success", Endpoint: "/v1/images/generations",
			Model: "vivify-gpt-image-2", ChannelID: "vivify", TraceID: "trace-shared-1",
			Summary:    "other task on same trace",
			DetailJSON: storage.JSONText(`{"task_id":"imgtask_other_B","caller_kind":"api_key","api_key_id":"key-owner-A","channel":"vivify"}`),
		},
		{
			LogID: "log-no-task-id-same-trace", LogIDHash: storage.HashKeySHA256("log-no-task-id-same-trace"),
			LogType: "call", TimeStr: "2026-12-28 19:58:20", CreatedAtMs: (fixedNow.Unix() - 90) * 1000,
			StatusCode: 400, StatusBucket: "failed", Endpoint: "/v1/images/generations",
			Model: "vivify-gpt-image-2", ChannelID: "vivify", TraceID: "trace-shared-1",
			Summary:    "no task id",
			DetailJSON: storage.JSONText(`{"caller_kind":"api_key","api_key_id":"key-owner-A","channel":"vivify"}`),
		},
		{
			LogID: "log-wrong-owner-conflict", LogIDHash: storage.HashKeySHA256("log-wrong-owner-conflict"),
			LogType: "call", TimeStr: "2026-12-28 19:58:30", CreatedAtMs: (fixedNow.Unix() - 80) * 1000,
			StatusCode: 200, StatusBucket: "success", Endpoint: "/v1/images/generations",
			Model: "vivify-gpt-image-2", ChannelID: "vivify", TraceID: "trace-shared-1",
			Summary:    "wrong key conflict",
			DetailJSON: storage.JSONText(`{"task_id":"imgtask_multi_A","caller_kind":"api_key","api_key_id":"key-attacker","channel":"vivify"}`),
		},
	}
	for _, l := range logSeeds {
		if err := db.Create(&l).Error; err != nil {
			t.Fatalf("seed log %s: %v", l.LogID, err)
		}
	}

	reader, err := NewSQLImageTaskReader(store, ImageTaskReaderOptions{
		Clock: func() time.Time { return fixedNow },
		NodeDisabledChecker: func(nodeID string) bool {
			return nodeID == "node-disabled"
		},
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	detail, found, err := reader.GetImageTaskDetail(ctx, taskA.TaskID, signer, 7)
	if err != nil || !found {
		t.Fatalf("GetImageTaskDetail = found:%v err:%v", found, err)
	}

	// 核验严格脱敏：无邮箱、无 sk- 密钥名、无 task_ids 上游号、无代理/指纹。
	detailJSON, _ := json.Marshal(detail)
	detailStr := string(detailJSON)
	for _, forbidden := range []string{
		"alice@secret-domain.com", "sk-should-never-leak-raw", "vivify-secret-job-999",
		"up-internal-secret-A", "127.0.0.1:8888", "key-other-B", "m3.png",
	} {
		if strings.Contains(detailStr, forbidden) {
			t.Fatalf("detail JSON leaked forbidden %q: %s", forbidden, detailStr)
		}
	}
	if !strings.HasPrefix(detail.Item.AccountAlias, "acct:") {
		t.Fatalf("expected hashed AccountAlias for email, got %q", detail.Item.AccountAlias)
	}
	if detail.Item.ResolutionToken != "" {
		t.Fatalf("succeeded task must not issue resolution_token, got %q", detail.Item.ResolutionToken)
	}
	if detail.Recovery.State != RecoveryStateRecoveredUpstream {
		t.Fatalf("Recovery.State = %q, want %q", detail.Recovery.State, RecoveryStateRecoveredUpstream)
	}

	// 核验结算状态：明细被聚合/清理但已结算。
	if detail.Settlement.State != "settled" ||
		!detail.Settlement.TaskUsageRecorded ||
		!detail.Settlement.DedupUsageSettled ||
		detail.Settlement.UsageEntryPresent ||
		!detail.Settlement.UsageEntryAggregatedOrPruned ||
		detail.Settlement.SettledCount != 4 {
		t.Fatalf("unexpected settlement: %+v", detail.Settlement)
	}

	// 核验 4 张槽位产物。
	if len(detail.Artifacts) != 4 {
		t.Fatalf("len(Artifacts) = %d, want 4", len(detail.Artifacts))
	}
	if !detail.Artifacts[0].Readable || detail.Artifacts[0].URL != "/images/2026/12/28/m%200.png" || detail.Artifacts[0].ThumbnailURL != "/image-thumbnails/2026/12/28/m%200.png" {
		t.Fatalf("slot 0 unexpected: %+v", detail.Artifacts[0])
	}
	if !detail.Artifacts[1].Readable || detail.Artifacts[1].StatusCode != ReplicaStatusPendingSync || detail.Artifacts[1].URL != "/images/2026/12/28/m1.png" {
		t.Fatalf("slot 1 (both pending_sync) unexpected: %+v", detail.Artifacts[1])
	}
	if detail.Artifacts[2].Readable || !detail.Artifacts[2].WebDAVNodeDisabled || detail.Artifacts[2].URL != "" || detail.Artifacts[2].StatusCode != "node_disabled" {
		t.Fatalf("slot 2 (node disabled) unexpected: %+v", detail.Artifacts[2])
	}
	if detail.Artifacts[3].Readable || detail.Artifacts[3].URL != "" || detail.Artifacts[3].Rel != "" || detail.Artifacts[3].StatusCode != "ownership_mismatch" {
		t.Fatalf("slot 3 (ownership mismatch) unexpected: %+v", detail.Artifacts[3])
	}

	// 核验相关日志：恰为原失败日志 + 恢复成功日志 2 条，按时间倒序，无串任务与归属冲突日志。
	if detail.RelatedLogs.Truncated || len(detail.RelatedLogs.Items) != 2 {
		t.Fatalf("unexpected related logs: %+v", detail.RelatedLogs)
	}
	if detail.RelatedLogs.Items[0].ID != "call-imgtask_multi_A" || detail.RelatedLogs.Items[0].StatusCode != 200 {
		t.Fatalf("expected newest related log to be recovered success, got %+v", detail.RelatedLogs.Items[0])
	}
	if detail.RelatedLogs.Items[1].ID != "log-fail-orig" || detail.RelatedLogs.Items[1].StatusCode != 502 {
		t.Fatalf("expected older related log to be original failure, got %+v", detail.RelatedLogs.Items[1])
	}

	// 场景 B：已过期原图任务不撤销成功与计量；过期槽位 Readable=false、StatusCode=expired、URL=""；无日志仍可查详情。
	taskExp := storage.ImageTaskRow{
		TaskID:         "imgtask_expired_B",
		CallerKind:     string(CallerAdminDiagnostic),
		CallerID:       "admin",
		Operation:      string(OpGenerate),
		ChannelID:      "chatgpt",
		Model:          "gpt-image-2.6",
		RequestedCount: 1,
		SucceededCount: 1,
		Status:         string(ExecStatusSucceeded),
		UsageRecorded:  true,
		Version:        1,
		CreatedAtS:     fixedNow.Unix() - 500,
		UpdatedAtS:     fixedNow.Unix() - 400,
	}
	if err := db.Create(&taskExp).Error; err != nil {
		t.Fatalf("seed taskExp: %v", err)
	}
	if err := db.Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026/12/01/exp.png"), Rel: "2026/12/01/exp.png", Filename: "exp.png",
		OwnerKeyID: "", TaskID: taskExp.TaskID, ImageIndex: 0, ChannelID: "chatgpt",
		StorageMode: "local", LocalAvailable: false, LocalExpired: true, ReplicaStatus: ReplicaStatusExpired,
		ExtraJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatalf("seed expired gallery: %v", err)
	}

	detailExp, foundExp, err := reader.GetImageTaskDetail(ctx, taskExp.TaskID, signer, 7)
	if err != nil || !foundExp {
		t.Fatalf("GetImageTaskDetail expired = found:%v err:%v", foundExp, err)
	}
	if detailExp.Item.CallerLabel != "管理员单图检测" || detailExp.Item.GenerationState != "succeeded" || detailExp.Settlement.State != "settled" {
		t.Fatalf("expired file must not revoke generation/settlement: item=%+v settlement=%+v", detailExp.Item, detailExp.Settlement)
	}
	if len(detailExp.Artifacts) != 1 || detailExp.Artifacts[0].Readable || detailExp.Artifacts[0].URL != "" || detailExp.Artifacts[0].StatusCode != ReplicaStatusExpired {
		t.Fatalf("expired artifact unexpected: %+v", detailExp.Artifacts)
	}
	if len(detailExp.RelatedLogs.Items) != 0 || detailExp.RelatedLogs.Truncated {
		t.Fatalf("expected 0 logs cleanly, got %+v", detailExp.RelatedLogs)
	}

	// 场景 C：孤立 jm_dedup_facts 在 GetImageTaskDetail 必须返回 found=false，绝不越界暴露。
	if err := db.Create(&storage.DedupFactRow{
		TaskID: "imgtask_orphan_detail", CallerKind: string(CallerAPIKey), CallerID: "key-1",
		ChannelID: "igly", Status: string(ExecStatusPendingVerification), UsageSettled: false,
		SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText("pending"),
	}).Error; err != nil {
		t.Fatalf("seed orphan: %v", err)
	}
	if _, foundOrphan, err := reader.GetImageTaskDetail(ctx, "imgtask_orphan_detail", signer, 7); err != nil || foundOrphan {
		t.Fatalf("orphan dedup fact must return found=false, got found=%v err=%v", foundOrphan, err)
	}

	// 场景 D：同一 trace 下超过 25 条匹配日志时，RelatedLogs 封顶 20 条并置 Truncated=true。
	taskManyLogs := storage.ImageTaskRow{
		TaskID: "imgtask_many_logs", CallerKind: string(CallerAPIKey), CallerID: "key-ml",
		TraceID: "trace-flood-26", Operation: string(OpGenerate), ChannelID: "igly",
		Model: "igly-gpt-image-2", Status: string(ExecStatusPendingVerification), Version: 2,
		CreatedAtS: fixedNow.Unix() - 50, UpdatedAtS: fixedNow.Unix() - 5,
	}
	if err := db.Create(&taskManyLogs).Error; err != nil {
		t.Fatalf("seed taskManyLogs: %v", err)
	}
	for i := 0; i < 26; i++ {
		lid := fmt.Sprintf("log-flood-%02d", i)
		if err := db.Create(&storage.CallLogRow{
			LogID: lid, LogIDHash: storage.HashKeySHA256(lid), LogType: "call",
			TimeStr: "2026-12-28 19:59:00", CreatedAtMs: (fixedNow.Unix() - int64(30-i)) * 1000,
			StatusCode: 502, StatusBucket: "failed", Endpoint: "/v1/images/generations",
			Model: "igly-gpt-image-2", ChannelID: "igly", TraceID: "trace-flood-26",
			Summary:    fmt.Sprintf("attempt %d", i),
			DetailJSON: storage.JSONText(`{"task_id":"imgtask_many_logs","caller_kind":"api_key","api_key_id":"key-ml","channel":"igly"}`),
		}).Error; err != nil {
			t.Fatalf("seed flood log %d: %v", i, err)
		}
	}
	detailML, foundML, err := reader.GetImageTaskDetail(ctx, taskManyLogs.TaskID, signer, 9)
	if err != nil || !foundML {
		t.Fatalf("GetImageTaskDetail many logs: found=%v err=%v", foundML, err)
	}
	if !detailML.RelatedLogs.Truncated || len(detailML.RelatedLogs.Items) != 20 {
		t.Fatalf("expected truncated=true len=20, got truncated=%v len=%d", detailML.RelatedLogs.Truncated, len(detailML.RelatedLogs.Items))
	}
	// pending_verification 任务详情应签发有效 resolution_token（绑定 epoch=9, version=2）。
	cond, err := signer.Verify(detailML.Item.ResolutionToken)
	if err != nil {
		t.Fatalf("verify detail resolution_token failed: %v", err)
	}
	if cond.MaintenanceEpoch != 9 || cond.ExpectedVersion != 2 || cond.Source != PendingSourceImageTask || cond.TaskID != taskManyLogs.TaskID {
		t.Fatalf("unexpected token condition: %+v", cond)
	}
}

func TestOpsP6_SQLImageTaskReader_PendingVerificationsMergeAndTokens(t *testing.T) {
	ctx := context.Background()
	store := openTestSQLStoreForTaskReader(t)
	db := store.DB()
	signer := NewResolutionTokenSigner()
	fixedNow := time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)

	// 1. 可见 pending 任务（同时也在 jm_dedup_facts 中存在 -> 去重后应优先返回 source="image_task"）。
	scopeH := storage.HashKeySHA256("scope-vis-1")
	visTask := storage.ImageTaskRow{
		TaskID: "imgtask_pend_vis", ScopeHash: &scopeH, CallerKind: string(CallerAPIKey), CallerID: "key-v",
		CallerName: "VisibleApp", Operation: string(OpGenerate), ChannelID: "vivify", Model: "vivify-gpt-image-2",
		RequestedCount: 2, OutboundCount: 1, Status: string(ExecStatusPendingVerification),
		ErrorHTTPStatus: 502, ErrorCode: ErrCodeVerificationPending, ErrorType: ErrTypeServer,
		ErrorMessage: storage.JSONText("disconnect after submit"), Version: 4,
		CreatedAtS: fixedNow.Unix() - 200, UpdatedAtS: fixedNow.Unix() - 20,
	}
	if err := db.Create(&visTask).Error; err != nil {
		t.Fatalf("seed visTask: %v", err)
	}
	if err := db.Create(&storage.DedupFactRow{
		TaskID: visTask.TaskID, ScopeHash: &scopeH, CallerKind: visTask.CallerKind, CallerID: visTask.CallerID,
		ChannelID: "vivify", Model: "vivify-gpt-image-2", Operation: string(OpGenerate),
		Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: false,
		SavedImagesJSON: storage.JSONText("[]"), ErrorCode: ErrCodeVerificationPending,
		ErrorMessage: storage.JSONText("dup fact"), CreatedAtS: visTask.CreatedAtS, UpdatedAtS: visTask.UpdatedAtS,
	}).Error; err != nil {
		t.Fatalf("seed dup dedup: %v", err)
	}

	// 2. 孤立未结算 pending 防重事实（仅在 jm_dedup_facts 中）-> 应出现且 source="dedup_fact" 带 digest token。
	orphanScope := storage.HashKeySHA256("scope-orphan-2")
	orphanFact := storage.DedupFactRow{
		TaskID: "imgtask_pend_orphan", ScopeHash: &orphanScope, CallerKind: string(CallerAPIKey), CallerID: "key-o",
		ChannelID: "igly", Model: "igly-gpt-image-2", Operation: string(OpGenerate),
		Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: false,
		SavedImagesJSON: storage.JSONText("[]"), ErrorCode: ErrCodeVerificationPending,
		ErrorMessage: storage.JSONText("orphan fact after restore"), CreatedAtS: fixedNow.Unix() - 150, UpdatedAtS: fixedNow.Unix() - 10,
	}
	if err := db.Create(&orphanFact).Error; err != nil {
		t.Fatalf("seed orphanFact: %v", err)
	}

	// 3. 已结算的孤立防重事实（usage_settled=true）-> 绝不出现在 pending 列表。
	if err := db.Create(&storage.DedupFactRow{
		TaskID: "imgtask_settled_orphan", CallerKind: string(CallerAPIKey), CallerID: "key-s",
		ChannelID: "igly", Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: true,
		SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText(""),
	}).Error; err != nil {
		t.Fatalf("seed settled orphan: %v", err)
	}

	reader, err := NewSQLImageTaskReader(store, ImageTaskReaderOptions{
		Clock: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	res, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{Page: 1, PageSize: 50}, signer, 11)
	if err != nil {
		t.Fatalf("ListPendingVerifications: %v", err)
	}
	if res.Total != 2 || len(res.Items) != 2 {
		t.Fatalf("expected 2 deduplicated pending items, got total=%d items=%+v", res.Total, res.Items)
	}
	// orphan UpdatedAt(-10) 更新，排第 0；vis UpdatedAt(-20) 排第 1。
	if res.Items[0].TaskID != "imgtask_pend_orphan" || res.Items[0].Source != PendingSourceDedupFact {
		t.Fatalf("item[0] unexpected: %+v", res.Items[0])
	}
	if res.Items[1].TaskID != "imgtask_pend_vis" || res.Items[1].Source != PendingSourceImageTask {
		t.Fatalf("item[1] unexpected: %+v", res.Items[1])
	}

	// 验签两条 resolution_token。
	condOrphan, err := signer.Verify(res.Items[0].ResolutionToken)
	if err != nil {
		t.Fatalf("verify orphan token: %v", err)
	}
	wantDigest := ComputeDedupFactDigest(
		orphanFact.SeqID, orphanFact.TaskID, orphanScope, orphanFact.Status,
		orphanFact.UsageSettled, orphanFact.OutboundCount, orphanFact.UpdatedAtS, orphanFact.ErrorCode,
	)
	if condOrphan.MaintenanceEpoch != 11 || condOrphan.Source != PendingSourceDedupFact || condOrphan.ExpectedFactDigest != wantDigest {
		t.Fatalf("orphan token condition mismatch: got %+v want digest=%s", condOrphan, wantDigest)
	}
	condVis, err := signer.Verify(res.Items[1].ResolutionToken)
	if err != nil {
		t.Fatalf("verify vis token: %v", err)
	}
	if condVis.MaintenanceEpoch != 11 || condVis.Source != PendingSourceImageTask || condVis.ExpectedVersion != 4 {
		t.Fatalf("vis token condition mismatch: %+v", condVis)
	}

	// 按渠道筛选仅返回 igly 孤立项。
	iglyOnly, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{ChannelID: "igly", Page: 1, PageSize: 20}, signer, 11)
	if err != nil || iglyOnly.Total != 1 || len(iglyOnly.Items) != 1 || iglyOnly.Items[0].TaskID != "imgtask_pend_orphan" {
		t.Fatalf("igly filter unexpected: res=%+v err=%v", iglyOnly, err)
	}

	// 数据库关闭后必须显式返回错误，绝不静默返回空列表！
	_ = store.Close()
	if _, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{Page: 1, PageSize: 20}, signer, 11); err == nil {
		t.Fatalf("expected error on closed SQLStore, got nil")
	}
}

func TestOpsP6_MemoryImageTaskReader_Parity(t *testing.T) {
	ctx := context.Background()
	execStore, err := NewExecutionStore("")
	if err != nil {
		t.Fatalf("NewExecutionStore: %v", err)
	}
	fixedNow := time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC)

	if err := execStore.SaveSubmitting(ctx, ExecutionRecord{
		TaskID: "imgtask_mem_1", CallerKind: CallerAPIKey, CallerID: "key-m", CallerName: "MemApp",
		Operation: OpGenerate, ChannelID: "chatgpt", LineID: "web", Model: "gpt-image-2.6",
		RequestedCount: 1, OutboundCount: 1, CreatedAt: fixedNow.Unix() - 30, UpdatedAt: fixedNow.Unix() - 20,
	}); err != nil {
		t.Fatalf("SaveSubmitting: %v", err)
	}
	if _, changed, err := execStore.TransitionToPendingVerification(ctx, "imgtask_mem_1", "up-m1", "eof", 1, 500, fixedNow.Unix()-5); err != nil || !changed {
		t.Fatalf("TransitionToPendingVerification: changed=%v err=%v", changed, err)
	}

	cat := NewMemoryCatalog()
	reader := NewMemoryImageTaskReader(execStore, Gallery{Catalog: cat}, ImageTaskReaderOptions{
		Clock: func() time.Time { return fixedNow },
	})
	signer := NewResolutionTokenSigner()

	listRes, err := reader.ListImageTasks(ctx, ImageTaskListQuery{Page: 1, PageSize: 20})
	if err != nil || listRes.Total != 1 || len(listRes.Items) != 1 {
		t.Fatalf("MemoryImageTaskReader.ListImageTasks = %+v err=%v", listRes, err)
	}
	detailRes, found, err := reader.GetImageTaskDetail(ctx, "imgtask_mem_1", signer, 3)
	if err != nil || !found || detailRes.Item.ResolutionToken == "" {
		t.Fatalf("MemoryImageTaskReader.GetImageTaskDetail = found:%v err:%v detail:%+v", found, err, detailRes)
	}
	pendRes, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{Page: 1, PageSize: 50}, signer, 3)
	if err != nil || pendRes.Total != 1 || len(pendRes.Items) != 1 || pendRes.Items[0].ResolutionToken == "" {
		t.Fatalf("MemoryImageTaskReader.ListPendingVerifications = %+v err=%v", pendRes, err)
	}
	cond, err := signer.Verify(pendRes.Items[0].ResolutionToken)
	if err != nil || cond.MaintenanceEpoch != 3 || cond.TaskID != "imgtask_mem_1" {
		t.Fatalf("verify memory resolution token: cond=%+v err=%v", cond, err)
	}
}

func TestOpsP6_SQLImageTaskReader_PendingVerificationsWave2Fixes(t *testing.T) {
	ctx := context.Background()
	store := openTestSQLStoreForTaskReader(t)
	db := store.DB()
	signer := NewResolutionTokenSigner()
	fixedNow := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)

	// 1. 写入 2 条被非 pending 可见任务（failed / succeeded）覆盖的假孤立 jm_dedup_facts 记录：
	//    绝不可出现在 ListPendingVerifications 结果中，也不得计入 Total！
	for idx, status := range []ExecutionStatus{ExecStatusFailed, ExecStatusSucceeded} {
		tid := fmt.Sprintf("imgtask_covered_%s_%d", status, idx)
		if err := db.Create(&storage.ImageTaskRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-cov",
			Operation: string(OpGenerate), ChannelID: "vivify", Model: "vivify-gpt-image-2",
			RequestedCount: 1, OutboundCount: 1, Status: string(status), Version: 2,
			CreatedAtS: fixedNow.Unix() - 500, UpdatedAtS: fixedNow.Unix() - 50,
		}).Error; err != nil {
			t.Fatalf("seed covered visible task %s: %v", tid, err)
		}
		if err := db.Create(&storage.DedupFactRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-cov",
			ChannelID: "vivify", Model: "vivify-gpt-image-2", Operation: string(OpGenerate),
			Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: false,
			SavedImagesJSON: storage.JSONText("[]"), ErrorCode: ErrCodeVerificationPending,
			ErrorMessage: storage.JSONText("stale pending dedup fact"),
			CreatedAtS:   fixedNow.Unix() - 500, UpdatedAtS: fixedNow.Unix() - 5,
		}).Error; err != nil {
			t.Fatalf("seed covered dedup fact %s: %v", tid, err)
		}
	}

	// 2. 写入 25 条真实待核验（15 条可见 vivify + 10 条真孤立 igly）以检验 channel SQL 下推、分页与 O(pageSize) 懒签发。
	for i := 0; i < 15; i++ {
		tid := fmt.Sprintf("imgtask_vis_pend_%02d", i)
		if err := db.Create(&storage.ImageTaskRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-v",
			Operation: string(OpGenerate), ChannelID: "vivify", Model: "vivify-gpt-image-2",
			RequestedCount: 1, OutboundCount: 1, Status: string(ExecStatusPendingVerification), Version: 1,
			CreatedAtS: fixedNow.Unix() - int64(300-i), UpdatedAtS: fixedNow.Unix() - int64(200-i),
		}).Error; err != nil {
			t.Fatalf("seed visible pending %d: %v", i, err)
		}
	}
	for i := 0; i < 10; i++ {
		tid := fmt.Sprintf("imgtask_orp_pend_%02d", i)
		if err := db.Create(&storage.DedupFactRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-o",
			ChannelID: "igly", Model: "igly-gpt-image-2", Operation: string(OpGenerate),
			Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: false,
			SavedImagesJSON: storage.JSONText("[]"), ErrorCode: ErrCodeVerificationPending,
			ErrorMessage: storage.JSONText("true orphan"),
			CreatedAtS:   fixedNow.Unix() - int64(100-i), UpdatedAtS: fixedNow.Unix() - int64(50-i),
		}).Error; err != nil {
			t.Fatalf("seed true orphan %d: %v", i, err)
		}
	}

	reader, err := NewSQLImageTaskReader(store, ImageTaskReaderOptions{
		Clock: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	// 2.1 验证 SQL 层对 jm_dedup_facts 下推 channel_id 过滤。
	var factQuerySawChannelFilter atomic.Bool
	cbName := "test_ops_p6_pending_fact_channel_pushdown"
	if err := db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		sqlStr := strings.ToLower(tx.Statement.SQL.String())
		if strings.Contains(sqlStr, storage.TableDedupFacts) && strings.Contains(sqlStr, "channel_id =") {
			factQuerySawChannelFilter.Store(true)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	defer db.Callback().Query().Remove(cbName)

	vivRes, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{ChannelID: "vivify", Page: 1, PageSize: 50}, signer, 5)
	if err != nil {
		t.Fatalf("ListPendingVerifications vivify: %v", err)
	}
	if !factQuerySawChannelFilter.Load() {
		t.Fatal("expected SQL channel_id pushdown on jm_dedup_facts query")
	}
	// 2 条假孤立记录（被 failed/succeeded 覆盖）必须全部剔除，vivify 总数严格为 15。
	if vivRes.Total != 15 || len(vivRes.Items) != 15 {
		t.Fatalf("expected 15 vivify pending items (excluding covered failed/succeeded facts), got total=%d len=%d", vivRes.Total, len(vivRes.Items))
	}
	for _, it := range vivRes.Items {
		if strings.HasPrefix(it.TaskID, "imgtask_covered_") {
			t.Fatalf("fake orphan covered by non-pending task leaked: %+v", it)
		}
	}

	// 2.2 全量分页检查：总计严格 25 条，第 2 页每页 5 条，每条 token 合法。
	page2, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{Page: 2, PageSize: 5}, signer, 5)
	if err != nil {
		t.Fatalf("ListPendingVerifications page 2: %v", err)
	}
	if page2.Total != 25 || len(page2.Items) != 5 {
		t.Fatalf("expected total=25 len=5 on page 2, got total=%d len=%d", page2.Total, len(page2.Items))
	}
	for _, it := range page2.Items {
		if _, vErr := signer.Verify(it.ResolutionToken); vErr != nil {
			t.Fatalf("invalid page 2 resolution token for %s: %v", it.TaskID, vErr)
		}
	}

	// 2.3 验证仅对当前页签发 HMAC token（O(pageSize)）：
	//     传入未初始化的 &ResolutionTokenSigner{}（一旦调用 Sign 必报错）查询空越界页 page=99，
	//     若提前全量签发必报错，仅对当前页切片签发则成功返回 0 条且 Total=25！
	uninitSigner := &ResolutionTokenSigner{}
	emptyPage, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{Page: 99, PageSize: 20}, uninitSigner, 5)
	if err != nil {
		t.Fatalf("out-of-range page must not invoke Sign for off-page items; got err=%v", err)
	}
	if emptyPage.Total != 25 || len(emptyPage.Items) != 0 {
		t.Fatalf("expected total=25 len=0 on page 99, got total=%d len=%d", emptyPage.Total, len(emptyPage.Items))
	}
}

// TestOpsP6_WaveB_SQLTaskReaderFixes 覆盖 B-W6（SQL 层 UNION ALL + NOT EXISTS 分页）、B-N1（ListImageTasks Session 隔离）
// 与 B-N2（CallerAdminDiagnostic 严格 owner == ""）。
func TestOpsP6_WaveB_SQLTaskReaderFixes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestSQLStoreForTaskReader(t)
	db := store.DB()
	signer := NewResolutionTokenSigner()
	fixedNow := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)

	reader, err := NewSQLImageTaskReader(store, ImageTaskReaderOptions{
		Clock: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	// 1. B-W6: 构造跨源大页数据（60 条可见 pending + 40 条真孤立 pending + 10 条被覆盖 dedup_fact + 5 条已结算 dedup_fact）
	//    包含相同 updated_at_s / created_at_s 的跨源并列排序（按 task_id ASC 决胜）。
	for i := 0; i < 60; i++ {
		tid := fmt.Sprintf("imgtask_wb_vis_%03d", i)
		ts := fixedNow.Unix() - int64(200-i*2)
		if i < 4 {
			ts = fixedNow.Unix() - 10 // 与孤立记录共享相同时间戳，检验 task_id ASC 决胜
		}
		ch := "vivify"
		if i%2 == 1 {
			ch = "igly"
		}
		if err := db.Create(&storage.ImageTaskRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-wb",
			Operation: string(OpGenerate), ChannelID: ch, Model: ch + "-model",
			RequestedCount: 1, OutboundCount: 1, Status: string(ExecStatusPendingVerification), Version: 1,
			CreatedAtS: ts - 5, UpdatedAtS: ts,
		}).Error; err != nil {
			t.Fatalf("seed vis %d: %v", i, err)
		}
	}
	for i := 0; i < 40; i++ {
		tid := fmt.Sprintf("imgtask_wb_orp_%03d", i)
		ts := fixedNow.Unix() - int64(199-i*2)
		if i < 4 {
			ts = fixedNow.Unix() - 10 // 与可见任务共享相同时间戳
		}
		ch := "igly"
		if i%2 == 1 {
			ch = "vivify"
		}
		if err := db.Create(&storage.DedupFactRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-wb-orp",
			ChannelID: ch, Model: ch + "-model", Operation: string(OpGenerate),
			Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: false,
			SavedImagesJSON: storage.JSONText("[]"), ErrorCode: ErrCodeVerificationPending,
			ErrorMessage: storage.JSONText("orphan fact"),
			CreatedAtS:   ts - 5, UpdatedAtS: ts,
		}).Error; err != nil {
			t.Fatalf("seed orphan %d: %v", i, err)
		}
	}
	// 10 条被任意状态可见任务覆盖的 dedup_fact + 5 条已结算 dedup_fact，均不得计入总数或出现在分页结果中
	for i := 0; i < 10; i++ {
		tid := fmt.Sprintf("imgtask_wb_cov_%02d", i)
		if err := db.Create(&storage.ImageTaskRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-wb",
			Operation: string(OpGenerate), ChannelID: "vivify", Model: "vivify-model",
			RequestedCount: 1, OutboundCount: 1, Status: string(ExecStatusSucceeded), UsageRecorded: true, Version: 2,
			CreatedAtS: fixedNow.Unix() - 500, UpdatedAtS: fixedNow.Unix() - 1,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&storage.DedupFactRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-wb",
			ChannelID: "vivify", Model: "vivify-model", Operation: string(OpGenerate),
			Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: false,
			SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText("covered"),
			CreatedAtS: fixedNow.Unix() - 500, UpdatedAtS: fixedNow.Unix() - 1,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		tid := fmt.Sprintf("imgtask_wb_set_%02d", i)
		if err := db.Create(&storage.DedupFactRow{
			TaskID: tid, CallerKind: string(CallerAPIKey), CallerID: "key-wb",
			ChannelID: "vivify", Model: "vivify-model", Operation: string(OpGenerate),
			Status: string(ExecStatusPendingVerification), OutboundCount: 1, UsageSettled: true,
			SavedImagesJSON: storage.JSONText("[]"), ErrorMessage: storage.JSONText("settled"),
			CreatedAtS: fixedNow.Unix() - 10, UpdatedAtS: fixedNow.Unix() - 1,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 拦截 SQL 语句：确认使用 SQL 层 UNION ALL + NOT EXISTS + LIMIT/OFFSET，绝无硬编码 = 0，且回表不超过 pageSize
	var (
		sawUnionAll        atomic.Bool
		sawNotExists       atomic.Bool
		sawSQLPagination   atomic.Bool
		sawHardcodedZero   atomic.Bool
		maxBackfetchRows   atomic.Int64
	)
	cbName := "test_ops_p6_wave_b_union_sql_check"
	if err := db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		sqlStr := strings.ToLower(tx.Statement.SQL.String())
		if strings.Contains(sqlStr, "union all") {
			sawUnionAll.Store(true)
		}
		if strings.Contains(sqlStr, "not exists") {
			sawNotExists.Store(true)
		}
		if strings.Contains(sqlStr, "union all") && strings.Contains(sqlStr, "limit") {
			sawSQLPagination.Store(true)
		}
		if strings.Contains(sqlStr, "usage_settled = 0") {
			sawHardcodedZero.Store(true)
		}
		if strings.Contains(sqlStr, "task_id in") && tx.RowsAffected > maxBackfetchRows.Load() {
			maxBackfetchRows.Store(tx.RowsAffected)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	defer db.Callback().Query().Remove(cbName)

	seenAcrossPages := map[string]struct{}{}
	var prevItem *PendingVerificationItem
	for page := 1; page <= 7; page++ {
		res, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{Page: page, PageSize: 15}, signer, 11)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if res.Total != 100 {
			t.Fatalf("page %d total = %d, want 100", page, res.Total)
		}
		wantLen := 15
		if page == 7 {
			wantLen = 10
		}
		if len(res.Items) != wantLen {
			t.Fatalf("page %d len = %d, want %d", page, len(res.Items), wantLen)
		}
		for idx := range res.Items {
			it := res.Items[idx]
			if strings.HasPrefix(it.TaskID, "imgtask_wb_cov_") || strings.HasPrefix(it.TaskID, "imgtask_wb_set_") {
				t.Fatalf("leaked covered/settled fact: %+v", it)
			}
			if _, dup := seenAcrossPages[it.TaskID]; dup {
				t.Fatalf("duplicate task across pages: %s", it.TaskID)
			}
			seenAcrossPages[it.TaskID] = struct{}{}
			if prevItem != nil {
				ordered := prevItem.UpdatedAt > it.UpdatedAt ||
					(prevItem.UpdatedAt == it.UpdatedAt && prevItem.CreatedAt > it.CreatedAt) ||
					(prevItem.UpdatedAt == it.UpdatedAt && prevItem.CreatedAt == it.CreatedAt && prevItem.TaskID < it.TaskID)
				if !ordered {
					t.Fatalf("global ordering violated between %+v and %+v", *prevItem, it)
				}
			}
			if _, vErr := signer.Verify(it.ResolutionToken); vErr != nil {
				t.Fatalf("invalid token for %s: %v", it.TaskID, vErr)
			}
			cp := it
			prevItem = &cp
		}
	}
	if len(seenAcrossPages) != 100 {
		t.Fatalf("expected 100 unique items across all pages, got %d", len(seenAcrossPages))
	}
	if !sawUnionAll.Load() || !sawNotExists.Load() || !sawSQLPagination.Load() {
		t.Fatalf("expected SQL UNION ALL + NOT EXISTS + LIMIT pagination: union=%v notExists=%v limit=%v",
			sawUnionAll.Load(), sawNotExists.Load(), sawSQLPagination.Load())
	}
	if sawHardcodedZero.Load() {
		t.Fatal("SQL must use parameterized boolean false (never hardcoded usage_settled = 0)")
	}
	if maxBackfetchRows.Load() > 15 {
		t.Fatalf("expected O(pageSize=15) backfetch, got %d rows", maxBackfetchRows.Load())
	}

	// 精确 task_id 与错误大小写核验
	exactRes, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{TaskID: "imgtask_wb_orp_005"}, signer, 11)
	if err != nil || exactRes.Total != 1 || len(exactRes.Items) != 1 || exactRes.Items[0].Source != PendingSourceDedupFact {
		t.Fatalf("exact orphan task_id lookup failed: res=%+v err=%v", exactRes, err)
	}
	wrongCaseRes, err := reader.ListPendingVerifications(ctx, PendingVerificationQuery{TaskID: "IMGTASK_WB_ORP_005"}, signer, 11)
	if err != nil || wrongCaseRes.Total != 0 || len(wrongCaseRes.Items) != 0 {
		t.Fatalf("wrong-case task_id must return empty, got res=%+v err=%v", wrongCaseRes, err)
	}

	// 2. B-N1: ListImageTasks 在 Count 与 Select/Find 之间 Session 隔离，筛选分页计数准确
	startS := fixedNow.Unix() - 250
	endS := fixedNow.Unix() + 10
	listRes, err := reader.ListImageTasks(ctx, ImageTaskListQuery{
		ChannelID:     "vivify",
		Status:        string(ExecStatusPendingVerification),
		StartAtS:      &startS,
		EndExclusiveS: &endS,
		Page:          2,
		PageSize:      10,
	})
	if err != nil {
		t.Fatalf("ListImageTasks B-N1: %v", err)
	}
	if listRes.Total != 30 || len(listRes.Items) != 10 {
		t.Fatalf("expected total=30 page2 len=10 for vivify pending, got total=%d len=%d", listRes.Total, len(listRes.Items))
	}

	// 3. B-N2: matchesGalleryOwnership 对 CallerAdminDiagnostic 严格要求 owner == ""（即使 owner == callerID 也不允许）
	if matchesGalleryOwnership(string(CallerAdminDiagnostic), "admin", "admin") {
		t.Fatal("CallerAdminDiagnostic must reject non-empty owner_key_id even when equal to callerID")
	}
	if matchesGalleryOwnership(string(CallerAdminDiagnostic), "admin", "key-other") {
		t.Fatal("CallerAdminDiagnostic must reject non-empty owner_key_id")
	}
	if !matchesGalleryOwnership(string(CallerAdminDiagnostic), "admin", "") {
		t.Fatal("CallerAdminDiagnostic must accept empty owner_key_id")
	}

	// 端到端详情投影验证：admin_diagnostic 任务的图库条目若带 owner_key_id="admin" 必须判为归属冲突（Readable=false, URL=""）
	diagConflictID := "imgtask_bn2_diag_owner_conflict"
	if err := db.Create(&storage.ImageTaskRow{
		TaskID: diagConflictID, CallerKind: string(CallerAdminDiagnostic), CallerID: "admin",
		Operation: string(OpGenerate), ChannelID: "chatgpt", Model: "gpt-image-2.6",
		RequestedCount: 1, SucceededCount: 1, Status: string(ExecStatusSucceeded), UsageRecorded: true, Version: 1,
		CreatedAtS: fixedNow.Unix() - 30, UpdatedAtS: fixedNow.Unix() - 20,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026/12/28/bn2_conflict.png"), Rel: "2026/12/28/bn2_conflict.png",
		Filename: "bn2_conflict.png", OwnerKeyID: "admin", TaskID: diagConflictID, ImageIndex: 0,
		ChannelID: "chatgpt", StorageMode: "local", LocalAvailable: true, ReplicaStatus: ReplicaStatusAvailable,
		ExtraJSON: storage.JSONText("{}"),
	}).Error; err != nil {
		t.Fatal(err)
	}
	detailBN2, foundBN2, err := reader.GetImageTaskDetail(ctx, diagConflictID, signer, 11)
	if err != nil || !foundBN2 {
		t.Fatalf("GetImageTaskDetail B-N2: found=%v err=%v", foundBN2, err)
	}
	if len(detailBN2.Artifacts) != 1 || detailBN2.Artifacts[0].Readable || detailBN2.Artifacts[0].URL != "" || detailBN2.Artifacts[0].StatusCode != "ownership_mismatch" {
		t.Fatalf("expected ownership_mismatch artifact for admin_diagnostic with non-empty owner_key_id, got %+v", detailBN2.Artifacts)
	}
}
