package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"
)

// checkV6IndexColumns 独立核验 4 张 Schema v6 实例本地控制台旁表全部 20 条索引的精确列序与唯一性，
// 防止同名但列序错误的索引蒙混过关。
func checkV6IndexColumns(t *testing.T, store *SQLStore) {
	t.Helper()
	type indexExpect struct {
		table  string
		name   string
		unique bool
		cols   []string
	}
	wantIndexes := []indexExpect{
		// jm_admin_operations (6)
		{TableAdminOperations, "uk_jm_admin_ops_id", true, []string{"operation_id"}},
		{TableAdminOperations, "uk_jm_admin_ops_idem", true, []string{"idempotency_key_hash"}},
		{TableAdminOperations, "idx_jm_admin_ops_gen_created", false, []string{"instance_generation", "created_at_ms", "seq_id"}},
		{TableAdminOperations, "idx_jm_admin_ops_mod_status_created", false, []string{"module", "status", "created_at_ms", "seq_id"}},
		{TableAdminOperations, "idx_jm_admin_ops_target_created", false, []string{"target_type", "target_id", "created_at_ms", "seq_id"}},
		{TableAdminOperations, "idx_jm_admin_ops_status_updated", false, []string{"status", "updated_at_ms", "seq_id"}},
		// jm_admin_operation_items (3)
		{TableAdminOperationItems, "uk_jm_admin_op_items_op_target", true, []string{"operation_id", "target_id_hash"}},
		{TableAdminOperationItems, "idx_jm_admin_op_items_op_seq", false, []string{"operation_id", "target_index", "seq_id"}},
		{TableAdminOperationItems, "idx_jm_admin_op_items_op_status", false, []string{"operation_id", "status", "target_index", "seq_id"}},
		// jm_admin_operation_events (1)
		{TableAdminOperationEvents, "idx_jm_admin_op_events_op_seq", false, []string{"operation_id", "seq_id"}},
		// jm_call_records (10)
		{TableCallRecords, "uk_jm_call_records_id", true, []string{"call_id"}},
		{TableCallRecords, "idx_jm_call_records_gen_started", false, []string{"instance_generation", "started_at_ms", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_status_started", false, []string{"final_status", "started_at_ms", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_key_started", false, []string{"api_key_id", "started_at_ms", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_acct_started", false, []string{"account_id", "started_at_ms", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_channel_started", false, []string{"channel_id", "line_id", "started_at_ms", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_model_started", false, []string{"model", "started_at_ms", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_task", false, []string{"task_id", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_trace", false, []string{"trace_id", "seq_id"}},
		{TableCallRecords, "idx_jm_call_records_req", false, []string{"request_id", "seq_id"}},
	}

	uniqueByTable := map[string]map[string]bool{}
	for _, tbl := range KnownConsoleLocalTableNames() {
		type idxListRow struct {
			Name   string `gorm:"column:name"`
			Unique int    `gorm:"column:unique"`
		}
		var rows []idxListRow
		if err := store.DB().Raw("PRAGMA index_list('" + tbl + "')").Scan(&rows).Error; err != nil {
			t.Fatalf("PRAGMA index_list(%s): %v", tbl, err)
		}
		m := map[string]bool{}
		for _, r := range rows {
			m[r.Name] = r.Unique != 0
		}
		uniqueByTable[tbl] = m
	}

	for _, exp := range wantIndexes {
		var cols []string
		if err := store.DB().Raw(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, exp.name).Scan(&cols).Error; err != nil {
			t.Fatalf("pragma_index_info(%s.%s): %v", exp.table, exp.name, err)
		}
		if !slices.Equal(cols, exp.cols) {
			t.Fatalf("%s.%s columns = %v, want %v", exp.table, exp.name, cols, exp.cols)
		}
		gotUnique, ok := uniqueByTable[exp.table][exp.name]
		if !ok || gotUnique != exp.unique {
			t.Fatalf("%s.%s unique = %v (found=%v), want %v", exp.table, exp.name, gotUnique, ok, exp.unique)
		}
	}
}

// TestConsole_SchemaV6FreshInitTablesColumnsIndexesAndConstraints 验证 Schema v6 全新初始化：
//  1. 版本常量演进完整（P2=1, P3=2, P4=3, P6=4, F2=5, Current=6）；
//  2. KnownConsoleLocalTableNames() 与 KnownBusinessTableNames() / KnownDerivedTableNames() 严格分离，
//     同时完整并入 KnownSchemaTableNames()；
//  3. 4 张新表及 20 条索引列序/唯一性完整无缺，jm_restore_state.console_generation 初始为 1；
//  4. 显式 false 布尔写入不被翻转，IdempotencyKeyHash 允许多 NULL 且非 NULL 唯一，(operation_id, target_id_hash) 严格区分大小写唯一；
//  5. SQLite EXPLAIN QUERY PLAN 证实热点分页与关联查询均命中新建复合索引。
func TestConsole_SchemaV6FreshInitTablesColumnsIndexesAndConstraints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if P2SchemaVersion != 1 || P3SchemaVersion != 2 || P4SchemaVersion != 3 ||
		P6SchemaVersion != 4 || F2SchemaVersion != 5 || CurrentSchemaVersion != 6 {
		t.Fatalf("unexpected schema version constants: P2=%d P3=%d P4=%d P6=%d F2=%d Current=%d",
			P2SchemaVersion, P3SchemaVersion, P4SchemaVersion, P6SchemaVersion, F2SchemaVersion, CurrentSchemaVersion)
	}

	consoleTables := KnownConsoleLocalTableNames()
	wantConsoleTables := []string{
		TableAdminOperations,
		TableAdminOperationItems,
		TableAdminOperationEvents,
		TableCallRecords,
	}
	if !slices.Equal(consoleTables, wantConsoleTables) {
		t.Fatalf("KnownConsoleLocalTableNames = %v, want %v", consoleTables, wantConsoleTables)
	}

	biz := KnownBusinessTableNames()
	derived := KnownDerivedTableNames()
	for _, ct := range consoleTables {
		if slices.Contains(biz, ct) {
			t.Fatalf("KnownBusinessTableNames must NOT contain console local table %q", ct)
		}
		if slices.Contains(derived, ct) {
			t.Fatalf("KnownDerivedTableNames must NOT contain console local table %q", ct)
		}
	}

	managed := KnownSchemaTableNames()
	if len(managed) != 1+len(biz)+len(derived)+len(consoleTables) {
		t.Fatalf("KnownSchemaTableNames len=%d, want %d", len(managed), 1+len(biz)+len(derived)+len(consoleTables))
	}
	for _, ct := range consoleTables {
		if !slices.Contains(managed, ct) {
			t.Fatalf("KnownSchemaTableNames missing console local table %q", ct)
		}
	}

	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_v6_fresh_01",
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL InitializeFresh v6 failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
		t.Fatalf("schema_version = %d, want 6", store.SchemaVersion())
	}
	tables, err := ListUserTables(ctx, store.DB(), BackendSQLite)
	if err != nil {
		t.Fatalf("ListUserTables: %v", err)
	}
	if missing := missingManagedTables(tables); len(missing) > 0 {
		t.Fatalf("missing managed tables: %v", missing)
	}
	if len(tables) != len(managed) {
		t.Fatalf("table count = %d (%v), want %d", len(tables), tables, len(managed))
	}
	if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
		t.Fatalf("verifyRequiredSchemaColumns: %v", err)
	}
	if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
		t.Fatalf("verifyRequiredSchemaIndexes: %v", err)
	}
	checkV6IndexColumns(t, store)

	// 初始 console_generation 必须为 1。
	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
		t.Fatalf("initial CurrentConsoleGeneration = (%d, %v), want (1, nil)", gen, err)
	}
	rs, err := store.ReadRestoreState(ctx)
	if err != nil || rs.State != RestoreStateIdle || rs.ConsoleGeneration != 1 {
		t.Fatalf("initial RestoreStateRow = %+v err=%v", rs, err)
	}

	// 验证显式 false 布尔写入与 IdempotencyKeyHash 多 NULL + 非 NULL 唯一约束。
	idemHash := HashKeySHA256("admin|idem-key-1")
	ops := []AdminOperationRow{
		{
			OperationID: "op_null_1", InstanceGeneration: 1, Module: "accounts", Action: "probe", Kind: "async",
			Status: "queued", ScopeKind: "filter", ScopeJSON: `{}`, IdempotencyKeyHash: nil,
			CanCancel: false, CancelRequested: false, DiffJSON: `{}`, CreatedAtMs: 1740000001000, UpdatedAtMs: 1740000001000,
		},
		{
			OperationID: "op_null_2", InstanceGeneration: 1, Module: "accounts", Action: "refresh", Kind: "async",
			Status: "running", ScopeKind: "ids", ScopeJSON: `{}`, IdempotencyKeyHash: nil,
			CanCancel: true, CancelRequested: false, DiffJSON: `{}`, CreatedAtMs: 1740000002000, UpdatedAtMs: 1740000002000,
		},
		{
			OperationID: "op_idem_1", InstanceGeneration: 1, Module: "keys", Action: "rotate", Kind: "sync",
			Status: "succeeded", TargetType: "api_key", TargetID: "key_1", ScopeKind: "single", ScopeJSON: `{}`,
			IdempotencyKeyHash: &idemHash, CanCancel: false, CancelRequested: false, DiffJSON: `{"rotated":true}`,
			CreatedAtMs: 1740000003000, UpdatedAtMs: 1740000003000,
		},
	}
	for i := range ops {
		if err := store.DB().Create(&ops[i]).Error; err != nil {
			t.Fatalf("create AdminOperationRow[%d]: %v", i, err)
		}
	}
	var gotOp AdminOperationRow
	if err := store.DB().Where("operation_id = ?", "op_null_1").First(&gotOp).Error; err != nil {
		t.Fatal(err)
	}
	if gotOp.CanCancel || gotOp.CancelRequested {
		t.Fatalf("AdminOperationRow explicit false bools flipped: %+v", gotOp)
	}
	dupIdem := idemHash
	if err := store.DB().Create(&AdminOperationRow{
		OperationID: "op_idem_dup", InstanceGeneration: 1, ScopeJSON: `{}`, DiffJSON: `{}`, IdempotencyKeyHash: &dupIdem,
	}).Error; err == nil {
		t.Fatal("duplicate non-NULL IdempotencyKeyHash must fail uk_jm_admin_ops_idem")
	}

	// 验证 (operation_id, target_id_hash) 大小写敏感唯一与同目标防重。
	upperTarget := HashKeySHA256("acc-ABC")
	lowerTarget := HashKeySHA256("acc-abc")
	for i, item := range []AdminOperationItemRow{
		{OperationID: "op_null_1", TargetIndex: 0, TargetType: "account", TargetID: "acc-ABC", TargetIDHash: upperTarget, Status: "queued", ResultJSON: `{}`},
		{OperationID: "op_null_1", TargetIndex: 1, TargetType: "account", TargetID: "acc-abc", TargetIDHash: lowerTarget, Status: "failed", ResultJSON: `{}`},
	} {
		if err := store.DB().Create(&item).Error; err != nil {
			t.Fatalf("create AdminOperationItemRow[%d]: %v", i, err)
		}
	}
	if err := store.DB().Create(&AdminOperationItemRow{
		OperationID: "op_null_1", TargetIndex: 2, TargetType: "account", TargetID: "acc-ABC", TargetIDHash: upperTarget, Status: "queued", ResultJSON: `{}`,
	}).Error; err == nil {
		t.Fatal("duplicate (operation_id, target_id_hash) must fail uk_jm_admin_op_items_op_target")
	}

	if err := store.DB().Create(&AdminOperationEventRow{
		OperationID: "op_null_1", Level: "info", EventType: "queued", Message: "frozen 2 targets", MetaJSON: `{}`, CreatedAtMs: 1740000001000,
	}).Error; err != nil {
		t.Fatalf("create AdminOperationEventRow: %v", err)
	}

	// 验证 CallRecordRow 显式 false 布尔写入与唯一 call_id。
	rec := CallRecordRow{
		CallID: "call_v6_1", InstanceGeneration: 1, RequestID: "req_1", TraceID: "trace_1",
		Endpoint: "/v1/images/generations", Method: "POST", Operation: "generate", CallerKind: "api_key",
		APIKeyID: "key_1", ChannelID: "chatgpt", LineID: "codex", Model: "gpt-image-2.6",
		AccountID: "acc_1", TaskID: "task_1", FinalStatus: "succeeded", HTTPStatus: 200,
		StartedAtMs: 1740000004000, EndedAtMs: 1740000005000, DurationMs: 1000,
		HasImages: false, StagesTruncated: false, SnapshotTruncated: false, DetailJSON: `{}`,
	}
	if err := store.DB().Create(&rec).Error; err != nil {
		t.Fatalf("create CallRecordRow: %v", err)
	}
	var gotRec CallRecordRow
	if err := store.DB().Where("call_id = ?", "call_v6_1").First(&gotRec).Error; err != nil {
		t.Fatal(err)
	}
	if gotRec.HasImages || gotRec.StagesTruncated || gotRec.SnapshotTruncated {
		t.Fatalf("CallRecordRow explicit false bools flipped: %+v", gotRec)
	}
	dupRec := rec
	dupRec.SeqID = 0
	if err := store.DB().Create(&dupRec).Error; err == nil {
		t.Fatal("duplicate call_id must fail uk_jm_call_records_id")
	}

	// 核验 SQLite EXPLAIN QUERY PLAN 命中全部关键新索引。
	checkV6ExplainPlans(t, store)
}

func checkV6ExplainPlans(t *testing.T, store *SQLStore) {
	t.Helper()
	db := store.DB()
	// 填充适量样本并 ANALYZE，确保查询优化器稳定选用复合索引。
	const n = 64
	ops := make([]AdminOperationRow, n)
	items := make([]AdminOperationItemRow, n)
	events := make([]AdminOperationEventRow, n)
	calls := make([]CallRecordRow, n)
	for i := 0; i < n; i++ {
		ts := int64(1741000000000 + i*1000)
		opID := fmt.Sprintf("op_plan_%03d", i)
		ops[i] = AdminOperationRow{
			OperationID:        opID,
			InstanceGeneration: 1,
			Module:             []string{"accounts", "keys", "gallery", "backup"}[i%4],
			Action:             "probe",
			Kind:               "async",
			Status:             []string{"running", "succeeded", "failed", "cancelled"}[i%4],
			TargetType:         "account",
			TargetID:           fmt.Sprintf("acc_%02d", i%8),
			ScopeJSON:          `{}`,
			DiffJSON:           `{}`,
			CreatedAtMs:        ts,
			UpdatedAtMs:        ts + 100,
		}
		items[i] = AdminOperationItemRow{
			OperationID:  fmt.Sprintf("op_plan_%03d", i%4),
			TargetIndex:  i / 4,
			TargetType:   "account",
			TargetID:     fmt.Sprintf("target_%03d", i),
			TargetIDHash: HashKeySHA256(fmt.Sprintf("target_%03d", i)),
			Status:       []string{"queued", "succeeded", "failed", "skipped"}[i%4],
			ResultJSON:   `{}`,
		}
		events[i] = AdminOperationEventRow{
			OperationID: fmt.Sprintf("op_plan_%03d", i%8),
			Level:       "info",
			EventType:   "progress",
			Message:     "step",
			MetaJSON:    `{}`,
			CreatedAtMs: ts,
		}
		calls[i] = CallRecordRow{
			CallID:             fmt.Sprintf("call_plan_%03d", i),
			InstanceGeneration: 1,
			RequestID:          fmt.Sprintf("req_plan_%03d", i),
			TraceID:            fmt.Sprintf("trace_plan_%03d", i),
			Endpoint:           "/v1/images/generations",
			Method:             "POST",
			Operation:          "generate",
			APIKeyID:           fmt.Sprintf("key_%02d", i%4),
			ChannelID:          []string{"chatgpt", "vivify", "igly"}[i%3],
			LineID:             []string{"web", "codex"}[i%2],
			Model:              []string{"gpt-image-2.6", "vivify-1", "igly-1"}[i%3],
			AccountID:          fmt.Sprintf("acc_%02d", i%8),
			TaskID:             fmt.Sprintf("task_plan_%03d", i),
			FinalStatus:        []string{"succeeded", "failed", "pending_verification"}[i%3],
			HTTPStatus:         200,
			StartedAtMs:        ts,
			DetailJSON:         `{}`,
		}
	}
	if err := db.CreateInBatches(ops, 32).Error; err != nil {
		t.Fatalf("seed ops: %v", err)
	}
	if err := db.CreateInBatches(items, 32).Error; err != nil {
		t.Fatalf("seed items: %v", err)
	}
	if err := db.CreateInBatches(events, 32).Error; err != nil {
		t.Fatalf("seed events: %v", err)
	}
	if err := db.CreateInBatches(calls, 32).Error; err != nil {
		t.Fatalf("seed calls: %v", err)
	}
	for _, tbl := range KnownConsoleLocalTableNames() {
		if err := db.Exec("ANALYZE " + tbl).Error; err != nil {
			t.Fatalf("ANALYZE %s: %v", tbl, err)
		}
	}

	planChecks := []struct {
		name      string
		query     string
		wantIndex string
	}{
		{
			name:      "admin_ops_gen_created",
			query:     "SELECT * FROM jm_admin_operations WHERE instance_generation = 1 ORDER BY created_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_admin_ops_gen_created",
		},
		{
			name:      "admin_ops_mod_status_created",
			query:     "SELECT * FROM jm_admin_operations WHERE module = 'accounts' AND status = 'running' ORDER BY created_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_admin_ops_mod_status_created",
		},
		{
			name:      "admin_ops_target_created",
			query:     "SELECT * FROM jm_admin_operations WHERE target_type = 'account' AND target_id = 'acc_01' ORDER BY created_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_admin_ops_target_created",
		},
		{
			name:      "admin_ops_status_updated",
			query:     "SELECT * FROM jm_admin_operations WHERE status = 'running' ORDER BY updated_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_admin_ops_status_updated",
		},
		{
			name:      "admin_op_items_op_seq",
			query:     "SELECT * FROM jm_admin_operation_items WHERE operation_id = 'op_plan_000' ORDER BY target_index ASC, seq_id ASC LIMIT 20",
			wantIndex: "idx_jm_admin_op_items_op_seq",
		},
		{
			name:      "admin_op_items_op_status",
			query:     "SELECT * FROM jm_admin_operation_items WHERE operation_id = 'op_plan_000' AND status = 'failed' ORDER BY target_index ASC, seq_id ASC LIMIT 20",
			wantIndex: "idx_jm_admin_op_items_op_status",
		},
		{
			name:      "admin_op_events_op_seq",
			query:     "SELECT * FROM jm_admin_operation_events WHERE operation_id = 'op_plan_000' AND seq_id > 5 ORDER BY seq_id ASC LIMIT 20",
			wantIndex: "idx_jm_admin_op_events_op_seq",
		},
		{
			name:      "call_records_gen_started",
			query:     "SELECT * FROM jm_call_records WHERE instance_generation = 1 ORDER BY started_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_gen_started",
		},
		{
			name:      "call_records_status_started",
			query:     "SELECT * FROM jm_call_records WHERE final_status = 'failed' ORDER BY started_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_status_started",
		},
		{
			name:      "call_records_key_started",
			query:     "SELECT * FROM jm_call_records WHERE api_key_id = 'key_01' ORDER BY started_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_key_started",
		},
		{
			name:      "call_records_acct_started",
			query:     "SELECT * FROM jm_call_records WHERE account_id = 'acc_01' ORDER BY started_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_acct_started",
		},
		{
			name:      "call_records_channel_started",
			query:     "SELECT * FROM jm_call_records WHERE channel_id = 'chatgpt' AND line_id = 'codex' ORDER BY started_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_channel_started",
		},
		{
			name:      "call_records_model_started",
			query:     "SELECT * FROM jm_call_records WHERE model = 'gpt-image-2.6' ORDER BY started_at_ms DESC, seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_model_started",
		},
		{
			name:      "call_records_task",
			query:     "SELECT * FROM jm_call_records WHERE task_id = 'task_plan_005' ORDER BY seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_task",
		},
		{
			name:      "call_records_trace",
			query:     "SELECT * FROM jm_call_records WHERE trace_id = 'trace_plan_005' ORDER BY seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_trace",
		},
		{
			name:      "call_records_req",
			query:     "SELECT * FROM jm_call_records WHERE request_id = 'req_plan_005' ORDER BY seq_id DESC LIMIT 20",
			wantIndex: "idx_jm_call_records_req",
		},
	}

	for _, tc := range planChecks {
		var rows []struct{ Detail string }
		if err := db.Raw("EXPLAIN QUERY PLAN " + tc.query).Scan(&rows).Error; err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN %s: %v", tc.name, err)
		}
		var details []string
		for _, r := range rows {
			details = append(details, r.Detail)
		}
		plan := strings.Join(details, " | ")
		if !strings.Contains(plan, tc.wantIndex) {
			t.Fatalf("%s missed index %s; got plan: %s", tc.name, tc.wantIndex, plan)
		}
	}
}

// TestConsole_SchemaV5ToV6UpgradeInterruptResumeAndIdempotentReopen 验证：
//  1. 既有 F2 v5 库（无 4 张控制台旁表、jm_restore_state 无 console_generation 列）升级到 v6；
//  2. 迁移中途故障注入（建完 jm_admin_operation_items 后中断）不提前推进 schema_version，重启幂等续办至 v6；
//  3. 存量 jm_restore_state / jm_call_logs / jm_call_stats / jm_call_stats_state 原样保留，
//     jm_restore_state.console_generation 自动回填为 1；
//  4. 再次关闭并重新打开 v6 库幂等通过；
//  5. 含陌生表的 v5 库拒绝升级且对非 WAL SQLite 零字节改写（SHA-256 守恒）。
func TestConsole_SchemaV5ToV6UpgradeInterruptResumeAndIdempotentReopen(t *testing.T) {
	ctx := context.Background()

	t.Run("v5_to_v6_interrupt_resume_and_reopen", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_v5_to_v6_01"
		seedLegacyV5SQLite(t, dbPath, instID, false)

		// 1. 注入中途中断：在建完 jm_admin_operation_items 后失败 -> schema_version 必须保持 5。
		testFailAfterV2Table = TableAdminOperationItems
		_, crashErr := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "1.0.0",
		})
		testFailAfterV2Table = ""
		if crashErr == nil {
			t.Fatal("expected injected migration crash after jm_admin_operation_items")
		}

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		var ver int
		if err := rawDB.QueryRow("SELECT schema_version FROM jovemage_install_meta WHERE id = 1").Scan(&ver); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()
		if ver != F2SchemaVersion {
			t.Fatalf("schema_version after v5->v6 crash = %d, want %d", ver, F2SchemaVersion)
		}

		// 2. 重启同实例幂等续办至 v6。
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "1.0.0",
		})
		if err != nil {
			t.Fatalf("resume v5->v6 upgrade failed: %v", err)
		}
		if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
			_ = store.Close()
			t.Fatalf("resumed v5->v6 schema_version = %d, want 6", store.SchemaVersion())
		}
		if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
			_ = store.Close()
			t.Fatalf("v5->v6 missing columns: %v", err)
		}
		if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
			_ = store.Close()
			t.Fatalf("v5->v6 missing indexes: %v", err)
		}
		checkV6IndexColumns(t, store)

		// 核验既有 jm_restore_state 与存量 v5 日志/统计状态零丢失，console_generation=1。
		rs, err := store.ReadRestoreState(ctx)
		if err != nil || rs.State != RestoreStateIdle || rs.RestoreID != "v5_last_restore" || rs.ConsoleGeneration != 1 {
			_ = store.Close()
			t.Fatalf("upgraded jm_restore_state = %+v err=%v", rs, err)
		}
		if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
			_ = store.Close()
			t.Fatalf("upgraded CurrentConsoleGeneration = (%d, %v), want (1, nil)", gen, err)
		}
		var logCnt int64
		if err := store.DB().Model(&CallLogRow{}).Count(&logCnt).Error; err != nil || logCnt != 1 {
			_ = store.Close()
			t.Fatalf("v5->v6 preserved call_logs = %d err=%v, want 1", logCnt, err)
		}
		var st CallStatsStateRow
		if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&st).Error; err != nil || st.Status != CallStatsStatusReady || !st.BackfillDone {
			_ = store.Close()
			t.Fatalf("v5->v6 altered call_stats_state: %+v err=%v", st, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		// 3. 幂等重开 v6。
		reopened, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "1.0.0",
		})
		if err != nil {
			t.Fatalf("idempotent reopen v6 failed: %v", err)
		}
		defer func() { _ = reopened.Close() }()
		if reopened.SchemaVersion() != CurrentSchemaVersion {
			t.Fatalf("reopened schema_version = %d, want %d", reopened.SchemaVersion(), CurrentSchemaVersion)
		}
		checkV6IndexColumns(t, reopened)
	})

	t.Run("v5_with_foreign_table_rejected_zero_byte_mutation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v5_foreign.db")
		instID := "jm_v5_foreign_01"
		seedLegacyV5SQLite(t, dbPath, instID, true)

		beforeBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		beforeSum := sha256.Sum256(beforeBytes)

		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		})
		if store != nil {
			_ = store.Close()
		}
		if !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("v5 with foreign table = %v, want ErrTargetNotEmpty", err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatal("rejected v5 database with foreign table was mutated")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("unexpected sidecar created on rejection: %s", sidecar)
			}
		}
	})
}

// TestConsole_SchemaV6FailClosedGuardsAndFutureVersionReject 验证：
//  1. schema_version=7（未来版本）返回 ErrSchemaVersionUnsupported 且非 WAL SQLite 零字节修改；
//  2. 已标 v6 但缺失 jm_restore_state.console_generation、任一新表、关键列或索引时，
//     OpenModeOpenExisting 与 OpenModeResumeInstall 均返回 ErrTargetNotInitialized 且零字节修改原文件。
func TestConsole_SchemaV6FailClosedGuardsAndFutureVersionReject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("future_v7_rejected_zero_byte_mutation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "future_v7.db")
		instID := "jm_v6_future_v7"
		createNonWALV4SQLite(t, dbPath, instID, InstallStateInstalled)

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB.Exec("UPDATE jovemage_install_meta SET schema_version = ? WHERE id = 1", CurrentSchemaVersion+1); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()

		beforeBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		beforeSum := sha256.Sum256(beforeBytes)

		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		})
		if store != nil {
			_ = store.Close()
		}
		if !errors.Is(err, ErrSchemaVersionUnsupported) {
			t.Fatalf("v7 open = %v, want ErrSchemaVersionUnsupported", err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatal("rejected v7 database file was mutated")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("unexpected sidecar created on v7 rejection: %s", sidecar)
			}
		}
	})

	cases := []struct {
		name     string
		mode     OpenMode
		state    string
		dropSQL  []string
		wantHint string
	}{
		{
			name:     "open_existing_missing_console_generation_col",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"ALTER TABLE jm_restore_state DROP COLUMN console_generation"},
			wantHint: "console_generation",
		},
		{
			name:     "resume_install_missing_console_generation_col",
			mode:     OpenModeResumeInstall,
			state:    InstallStateInstalling,
			dropSQL:  []string{"ALTER TABLE jm_restore_state DROP COLUMN console_generation"},
			wantHint: "console_generation",
		},
		{
			name:     "open_existing_missing_admin_operations_table",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP TABLE jm_admin_operations"},
			wantHint: TableAdminOperations,
		},
		{
			name:     "open_existing_missing_admin_operation_items_table",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP TABLE jm_admin_operation_items"},
			wantHint: TableAdminOperationItems,
		},
		{
			name:     "open_existing_missing_admin_operation_events_table",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP TABLE jm_admin_operation_events"},
			wantHint: TableAdminOperationEvents,
		},
		{
			name:     "open_existing_missing_call_records_table",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP TABLE jm_call_records"},
			wantHint: TableCallRecords,
		},
		{
			name:     "resume_install_missing_call_records_table",
			mode:     OpenModeResumeInstall,
			state:    InstallStateInstalling,
			dropSQL:  []string{"DROP TABLE jm_call_records"},
			wantHint: TableCallRecords,
		},
		{
			name:     "open_existing_missing_admin_ops_index",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP INDEX idx_jm_admin_ops_gen_created"},
			wantHint: "idx_jm_admin_ops_gen_created",
		},
		{
			name:     "open_existing_missing_call_records_index",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP INDEX idx_jm_call_records_channel_started"},
			wantHint: "idx_jm_call_records_channel_started",
		},
		{
			name:  "open_existing_missing_admin_op_col",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"DROP INDEX uk_jm_admin_ops_idem",
				"ALTER TABLE jm_admin_operations DROP COLUMN idempotency_key_hash",
			},
			wantHint: "idempotency_key_hash",
		},
		{
			name:  "open_existing_missing_call_record_col",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"ALTER TABLE jm_call_records DROP COLUMN snapshot_truncated",
			},
			wantHint: "snapshot_truncated",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.name+".db")
			instID := "jm_v6_" + tc.name
			createNonWALV4SQLite(t, dbPath, instID, tc.state)

			rawDB, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range tc.dropSQL {
				if _, err := rawDB.Exec(stmt); err != nil {
					_ = rawDB.Close()
					t.Fatalf("prep %q failed: %v", stmt, err)
				}
			}
			_ = rawDB.Close()

			beforeBytes, err := os.ReadFile(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			beforeSum := sha256.Sum256(beforeBytes)

			store, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    BackendSQLite,
				SQLitePath: dbPath,
				Mode:       tc.mode,
				InstanceID: instID,
			})
			if store != nil {
				_ = store.Close()
			}
			if !errors.Is(err, ErrTargetNotInitialized) {
				t.Fatalf("%s error = %v, want ErrTargetNotInitialized", tc.name, err)
			}
			if !strings.Contains(err.Error(), tc.wantHint) {
				t.Fatalf("%s error = %q, want mention %q", tc.name, err.Error(), tc.wantHint)
			}
			afterBytes, err := os.ReadFile(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if sha256.Sum256(afterBytes) != beforeSum {
				t.Fatalf("%s: rejected v6 database file was mutated", tc.name)
			}
			for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
				if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
					t.Fatalf("%s: unexpected sidecar created on rejection: %s", tc.name, sidecar)
				}
			}
		})
	}
}

// TestConsole_BumpConsoleGenerationTxAndReadGuard 验证 CurrentConsoleGeneration 与 BumpConsoleGenerationTx：
//  1. nil tx 返回 ErrDatabaseUnavailable；
//  2. 外层事务回滚时，代次递增同步回滚；
//  3. 正常提交连续递增（1 -> 2 -> 3），且 SaveRestoreState 更新恢复态绝不覆写已推进的 console_generation；
//  4. console_generation=0 异常值时，CurrentConsoleGeneration 返回 1、BumpConsoleGenerationTx 直接跃迁至 2；
//  5. jm_restore_state(id=1) 缺失时，CurrentConsoleGeneration 返回 1，BumpConsoleGenerationTx 经 OnConflict DoNothing 安全播种并推进至 2。
func TestConsole_BumpConsoleGenerationTxAndReadGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if _, err := BumpConsoleGenerationTx(nil, 1000); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("BumpConsoleGenerationTx(nil) = %v, want ErrDatabaseUnavailable", err)
	}

	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_v6_console_gen_01",
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL init: %v", err)
	}
	defer func() { _ = store.Close() }()

	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
		t.Fatalf("initial CurrentConsoleGeneration = (%d, %v), want (1, nil)", gen, err)
	}

	// 1. 事务回滚不推进代次。
	abortErr := errors.New("abort console gen tx")
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		next, bErr := store.BumpConsoleGenerationTx(tx, 1740000100000)
		if bErr != nil {
			return bErr
		}
		if next != 2 {
			t.Fatalf("in-tx bumped generation = %d, want 2", next)
		}
		return abortErr
	}); !errors.Is(err, abortErr) {
		t.Fatalf("expected abortErr, got %v", err)
	}
	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
		t.Fatalf("generation after rollback = (%d, %v), want (1, nil)", gen, err)
	}

	// 2. 连续两次提交：1 -> 2 -> 3。
	var got2, got3 uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var bErr error
		got2, bErr = store.BumpConsoleGenerationTx(tx, 1740000200000)
		return bErr
	}); err != nil || got2 != 2 {
		t.Fatalf("first bump = (%d, %v), want (2, nil)", got2, err)
	}
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var bErr error
		got3, bErr = BumpConsoleGenerationTx(tx, 1740000300000)
		return bErr
	}); err != nil || got3 != 3 {
		t.Fatalf("second bump = (%d, %v), want (3, nil)", got3, err)
	}
	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 3 {
		t.Fatalf("CurrentConsoleGeneration = (%d, %v), want (3, nil)", gen, err)
	}

	// 3. SaveRestoreState 绝不覆写已推进的 console_generation。
	if err := store.SaveRestoreState(ctx, RestoreStateRow{
		RestoreID:   "r-keep-gen",
		State:       RestoreStateIdle,
		UpdatedAtMs: 1740000400000,
	}); err != nil {
		t.Fatalf("SaveRestoreState: %v", err)
	}
	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 3 {
		t.Fatalf("SaveRestoreState clobbered console_generation: got (%d, %v), want (3, nil)", gen, err)
	}

	// 4. 异常 0 值保护：CurrentConsoleGeneration 返回 1，BumpConsoleGenerationTx 原子跃迁至 2。
	if err := store.DB().Exec("UPDATE "+TableRestoreState+" SET console_generation = 0 WHERE id = ?", restoreStateRowID).Error; err != nil {
		t.Fatal(err)
	}
	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
		t.Fatalf("CurrentConsoleGeneration(0) = (%d, %v), want (1, nil)", gen, err)
	}
	var fromZero uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var bErr error
		fromZero, bErr = store.BumpConsoleGenerationTx(tx, 1740000500000)
		return bErr
	}); err != nil || fromZero != 2 {
		t.Fatalf("BumpConsoleGenerationTx from 0 = (%d, %v), want (2, nil)", fromZero, err)
	}

	// 5. 缺失单例行自愈：CurrentConsoleGeneration 返回 1，BumpConsoleGenerationTx 播种并推进至 2。
	if err := store.DB().Exec("DELETE FROM " + TableRestoreState).Error; err != nil {
		t.Fatal(err)
	}
	if gen, err := store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
		t.Fatalf("CurrentConsoleGeneration(missing) = (%d, %v), want (1, nil)", gen, err)
	}
	var healed uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var bErr error
		healed, bErr = store.BumpConsoleGenerationTx(tx, 1740000600000)
		return bErr
	}); err != nil || healed != 2 {
		t.Fatalf("BumpConsoleGenerationTx(missing row) = (%d, %v), want (2, nil)", healed, err)
	}
}

// seedLegacyV5SQLite 构造真实历史 F2 v5 非 WAL SQLite 库（无 4 张控制台旁表与 jm_restore_state.console_generation）。
func seedLegacyV5SQLite(t *testing.T, dbPath, instID string, withForeignTable bool) {
	t.Helper()
	createNonWALV4SQLite(t, dbPath, instID, InstallStateInstalled)

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawDB.Close() }()

	nowMs := time.Now().UTC().UnixMilli()
	stmts := []string{
		`PRAGMA journal_mode=DELETE`,
		`DROP TABLE IF EXISTS jm_admin_operations`,
		`DROP TABLE IF EXISTS jm_admin_operation_items`,
		`DROP TABLE IF EXISTS jm_admin_operation_events`,
		`DROP TABLE IF EXISTS jm_call_records`,
		`ALTER TABLE jm_restore_state DROP COLUMN console_generation`,
		`UPDATE jm_restore_state SET restore_id = 'v5_last_restore', state = 'idle' WHERE id = 1`,
		`UPDATE jm_call_stats_state SET status = 'ready', backfill_done = 1, live_cursor = 1 WHERE id = 1`,
		`UPDATE jovemage_install_meta SET schema_version = 5 WHERE id = 1`,
		`INSERT INTO jm_call_logs (log_id, log_id_hash, log_type, time_str, date_str, created_at_ms, status_code, status_bucket, endpoint, model, channel_id, account_id, conversation_id, trace_id, summary, detail_json)
		 VALUES ('v5_log_1', '` + HashKeySHA256("v5_log_1") + `', 'call', '2026-12-29 10:00:00', '2026-12-29', ` + formatInt64(nowMs-60000) + `, 200, 'success', '/v1/images/generations', 'gpt-image-2.6', 'chatgpt', 'acc_1', '', 'tr_v5_1', 'ok', '{"duration_ms":999}')`,
	}
	if withForeignTable {
		stmts = append(stmts, `CREATE TABLE stray_v5_foreign (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO stray_v5_foreign(note) VALUES ('keep_v5');`)
	}
	for _, stmt := range stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed v5 stmt failed (%s): %v", stmt, err)
		}
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
}
