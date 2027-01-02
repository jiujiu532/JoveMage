package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

// TestOpsP6_SchemaV4FreshInitColumnsIndexesAndExplainPlans 验证 Schema v4 全新初始化：
//  1. schema_version == 4，全部受管表（1 张安装元数据表 + 13 张业务表）与必需列、索引齐全；
//  2. jm_image_tasks 新增 recovery_json（可空，SQL NULL 安全读作空串）与 recovery_next_at_s（默认 0）；
//  3. 4 条新增复合索引的精确列序核验与 SQLite EXPLAIN QUERY PLAN 命中验证。
func TestOpsP6_SchemaV4FreshInitColumnsIndexesAndExplainPlans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)

	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_p6_v4_fresh_01",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL InitializeFresh v4 failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
		t.Fatalf("schema_version = %d, want 6", store.SchemaVersion())
	}
	if store.MaintenanceEpoch() != 1 {
		t.Fatalf("initial MaintenanceEpoch = %d, want 1", store.MaintenanceEpoch())
	}

	tables, err := ListUserTables(ctx, store.DB(), BackendSQLite)
	if err != nil {
		t.Fatalf("ListUserTables: %v", err)
	}
	if missing := missingBusinessTables(tables); len(missing) > 0 {
		t.Fatalf("missing business tables: %v", missing)
	}
	if len(tables) != len(KnownSchemaTableNames()) {
		t.Fatalf("table count = %d (%v), want %d", len(tables), tables, len(KnownSchemaTableNames()))
	}

	if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
		t.Fatalf("verifyRequiredSchemaColumns: %v", err)
	}
	if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
		t.Fatalf("verifyRequiredSchemaIndexes: %v", err)
	}

	checkV4IndexColumns(t, store)

	// 核验 recovery_json 允许 SQL NULL 且可被 GORM 安全扫描为空串，recovery_next_at_s 默认为 0。
	if err := store.DB().Exec(
		"INSERT INTO jm_image_tasks (task_id, caller_kind, caller_id, status, saved_images_json, error_message, recovery_json, created_at_s, updated_at_s) VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?)",
		"imgtask_null_recovery", "api_key", "key_1", "pending_verification", "[]", "", int64(1735257600), int64(1735257600),
	).Error; err != nil {
		t.Fatalf("insert NULL recovery_json row failed: %v", err)
	}
	var nullRow ImageTaskRow
	if err := store.DB().Where("task_id = ?", "imgtask_null_recovery").First(&nullRow).Error; err != nil {
		t.Fatalf("scan NULL recovery_json row failed: %v", err)
	}
	if nullRow.RecoveryJSON != "" || nullRow.RecoveryNextAtS != 0 {
		t.Fatalf("unexpected NULL recovery row values: json=%q next=%d", nullRow.RecoveryJSON, nullRow.RecoveryNextAtS)
	}

	checkV4TaskPlans(t, store, false)
}

// 独立读取实库索引元数据，避免同名但列序错误的索引蒙混过关。
func checkV4IndexColumns(t *testing.T, store *SQLStore) {
	t.Helper()
	var query string
	switch store.BackendName() {
	case BackendSQLite:
		query = `SELECT name FROM pragma_index_info(?) ORDER BY seqno`
	case BackendMySQL:
		query = `SELECT column_name FROM information_schema.statistics
 WHERE table_schema = DATABASE() AND table_name = 'jm_image_tasks' AND index_name = ? ORDER BY seq_in_index`
	case BackendPostgres:
		query = `SELECT a.attname FROM pg_index i JOIN pg_class idx ON idx.oid=i.indexrelid
 CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum,pos)
 JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum
 WHERE i.indrelid='jm_image_tasks'::regclass AND idx.relname=? AND i.indisvalid ORDER BY k.pos`
	default:
		t.Fatalf("unexpected backend %q", store.BackendName())
	}
	for name, want := range map[string][]string{
		"idx_jm_image_tasks_recovery_due":    {"status", "recovery_next_at_s", "seq_id"},
		"idx_jm_image_tasks_created_seq":     {"created_at_s", "seq_id"},
		"idx_jm_image_tasks_status_created":  {"status", "created_at_s", "seq_id"},
		"idx_jm_image_tasks_channel_created": {"channel_id", "created_at_s", "seq_id"},
	} {
		var cols []string
		if err := store.DB().Raw(query, name).Scan(&cols).Error; err != nil || !slices.Equal(cols, want) {
			t.Fatalf("%s %s columns=%v want=%v err=%v", store.BackendName(), name, cols, want, err)
		}
	}
}

// 三库共用分页和领取样本：同秒任务跨页，以 seq_id 决胜；历史任务更早且不可领取。
func checkV4TaskPlans(t *testing.T, store *SQLStore, migrated bool) {
	t.Helper()
	db := store.DB()
	const sampleCount = 2048
	tasks := make([]ImageTaskRow, sampleCount)
	var all, pending, channel, due []string
	for i := range tasks {
		id := fmt.Sprintf("imgtask_plan_%04d", i)
		ch := []string{"chatgpt", "vivify", "igly", "ChatGPT", "IGLY"}[i%5]
		row := ImageTaskRow{
			TaskID: id, CallerKind: "api_key", CallerID: "key_plan", Operation: "generate",
			ChannelID: ch, Model: "model-x", Status: "succeeded", SavedImagesJSON: "[]",
			CreatedAtS: int64(1800000000 + i/16),
		}
		all = append(all, id)
		if ch == "vivify" {
			channel = append(channel, id)
		}
		if i%8 == 0 {
			row.Status = "pending_verification"
			pending = append(pending, id)
			if i%32 != 0 {
				row.RecoveryNextAtS = int64(1800000000 + i/32)
				if row.RecoveryNextAtS <= 1800000031 {
					due = append(due, id)
				}
			}
		}
		tasks[i] = row
	}
	if err := db.CreateInBatches(tasks, 64).Error; err != nil {
		t.Fatalf("seed tasks: %v", err)
	}
	analyze := "ANALYZE jm_image_tasks"
	if store.BackendName() == BackendMySQL {
		analyze = "ANALYZE TABLE jm_image_tasks"
	}
	if err := db.Exec(analyze).Error; err != nil {
		t.Fatal(err)
	}
	var total int64
	if err := db.Model(&ImageTaskRow{}).Count(&total).Error; err != nil || total < sampleCount {
		t.Fatalf("task count=%d err=%v", total, err)
	}
	slices.Reverse(all)
	slices.Reverse(pending)
	slices.Reverse(channel)
	for _, tc := range []struct {
		name, clause string
		want         []string
	}{
		{"recovery_due", "WHERE status = 'pending_verification' AND recovery_next_at_s > 0 AND recovery_next_at_s <= 1800000031 ORDER BY recovery_next_at_s ASC, seq_id ASC LIMIT 32", due[:32]},
		{"created_seq", "ORDER BY created_at_s DESC, seq_id DESC LIMIT 20 OFFSET 20", all[20:40]},
		{"status_created", "WHERE status = 'pending_verification' ORDER BY created_at_s DESC, seq_id DESC LIMIT 20 OFFSET 20", pending[20:40]},
		{"channel_created", "WHERE channel_id = 'vivify' ORDER BY created_at_s DESC, seq_id DESC LIMIT 20 OFFSET 20", channel[20:40]},
	} {
		query := "SELECT * FROM jm_image_tasks " + tc.clause
		var result []ImageTaskRow
		if err := db.Raw(query).Scan(&result).Error; err != nil || len(result) != len(tc.want) {
			t.Fatalf("%s rows=%d want=%d err=%v", tc.name, len(result), len(tc.want), err)
		}
		for i, r := range result {
			if r.TaskID != tc.want[i] {
				t.Fatalf("%s row %d: %s want %s", tc.name, i, r.TaskID, tc.want[i])
			}
		}
		scan, index, sorted := v4TaskPlan(t, store, query)
		if index == "" {
			index = "none"
		}
		if valid := regexp.MustCompile(`^[A-Za-z0-9_]+$`); !valid.MatchString(scan) || !valid.MatchString(index) {
			t.Fatal("invalid migration plan metric")
		}
		if migrated {
			t.Logf("P7_METRIC backend=%s query=migration_%s rows=%d limit=%d scan=%s index=%s sort=%t", store.BackendName(), tc.name, total, len(result), scan, index, sorted)
		}
		if store.BackendName() == BackendSQLite && index != "idx_jm_image_tasks_"+tc.name {
			t.Fatalf("SQLite %s missed expected index: %s", tc.name, index)
		}
	}
}

// 记录实际扫描、选中索引与排序信息；不把 MySQL possible_keys 当成使用结果，也不强制各优化器做相同选择。
func v4TaskPlan(t *testing.T, store *SQLStore, query string) (scan, index string, sorted bool) {
	t.Helper()
	db := store.DB()
	switch store.BackendName() {
	case BackendMySQL:
		var plans []struct {
			Access string         `gorm:"column:type"`
			Index  sql.NullString `gorm:"column:key"`
			Extra  sql.NullString `gorm:"column:Extra"`
		}
		if err := db.Raw("EXPLAIN FORMAT=TRADITIONAL " + query).Scan(&plans).Error; err != nil || len(plans) != 1 || plans[0].Access == "" {
			t.Fatalf("invalid MySQL task plan: rows=%d err=%v", len(plans), err)
		}
		p := plans[0]
		return p.Access, p.Index.String, strings.Contains(p.Extra.String, "Using filesort")
	case BackendPostgres:
		var lines []string
		if err := db.Raw("EXPLAIN " + query).Scan(&lines).Error; err != nil {
			t.Fatal(err)
		}
		plan := strings.Join(lines, " | ")
		match := regexp.MustCompile(`(Seq|Bitmap Heap|Index Only|Index) Scan`).FindStringSubmatch(plan)
		if len(match) == 0 || !strings.Contains(plan, "Limit") {
			t.Fatal("invalid PostgreSQL task plan")
		}
		if m := regexp.MustCompile(`(?:using|Bitmap Index Scan on) (\w+)`).FindStringSubmatch(plan); len(m) > 0 {
			index = m[1]
		}
		return strings.ReplaceAll(match[1], " ", "_"), index, strings.Contains(plan, "Sort")
	default:
		var rows []struct{ Detail string }
		if err := db.Raw("EXPLAIN QUERY PLAN " + query).Scan(&rows).Error; err != nil {
			t.Fatal(err)
		}
		var details []string
		for _, row := range rows {
			details = append(details, row.Detail)
		}
		plan := strings.Join(details, " | ")
		if len(details) == 0 || len(strings.Fields(details[0])) == 0 {
			t.Fatal("empty SQLite task plan")
		}
		if m := regexp.MustCompile(`USING (?:COVERING )?INDEX (\w+)`).FindStringSubmatch(plan); len(m) > 0 {
			index = m[1]
		}
		return strings.Fields(details[0])[0], index, strings.Contains(plan, "TEMP B-TREE")
	}
}

// TestOpsP6_SchemaV1V2V3ToV4UpgradesPreserveExistingTasksAndSurviveCrash 验证：
//   - v1 -> v4 平滑升级；
//   - v2 -> v4 平滑升级保留既有 jm_gallery_items 与 jm_image_tasks 行；
//   - v3 -> v4 中途故障注入中断不提前推进版本号，同实例重启续办至 v4 并完整保留存量 jm_image_tasks 行。
func TestOpsP6_SchemaV1V2V3ToV4UpgradesPreserveExistingTasksAndSurviveCrash(t *testing.T) {
	ctx := context.Background()

	t.Run("v1_to_v4", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_p6_v1_to_v4"
		seedP2V1SQLite(t, dbPath, instID, false)

		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("v1->v4 OpenExisting failed: %v", err)
		}
		defer func() { _ = store.Close() }()

		if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
			t.Fatalf("v1->current schema_version = %d, want 6", store.SchemaVersion())
		}
		if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
			t.Fatalf("v1->v4 missing columns: %v", err)
		}
		if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
			t.Fatalf("v1->v4 missing indexes: %v", err)
		}
	})

	t.Run("v2_to_v4_preserves_existing_gallery_and_tasks", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_p6_v2_to_v4"
		seedLegacyV2SQLiteWithTask(t, dbPath, instID)

		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("v2->v4 OpenExisting failed: %v", err)
		}
		defer func() { _ = store.Close() }()

		if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
			t.Fatalf("v2->current schema_version = %d, want 6", store.SchemaVersion())
		}
		var task ImageTaskRow
		if err := store.DB().Where("task_id = ?", "legacy_v2_task_01").First(&task).Error; err != nil {
			t.Fatalf("query upgraded v2 image_task: %v", err)
		}
		if task.Status != "pending_verification" || task.ChannelID != "vivify" || task.UpstreamID != "up_v2_01" ||
			task.RecoveryJSON != "" || task.RecoveryNextAtS != 0 || task.Version != 2 {
			t.Fatalf("v2->v4 altered existing image_task row: %+v", task)
		}
	})

	t.Run("v3_to_v4_interrupt_resume_and_preserve_tasks", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_p6_v3_to_v4"
		seedLegacyV3SQLiteWithTasks(t, dbPath, instID)

		// 1. 注入故障：在 jm_image_tasks 增量加列/建索引后中断 -> schema_version 仍须保持 3。
		testFailAfterV2Table = TableImageTasks
		_, crashErr := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		testFailAfterV2Table = ""
		if crashErr == nil {
			t.Fatal("expected injected migration crash after jm_image_tasks")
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
		if ver != P4SchemaVersion {
			t.Fatalf("schema_version after v3->v4 crash = %d, want %d", ver, P4SchemaVersion)
		}

		// 2. 重启同实例续办升级至 v4。
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("resume v3->v4 upgrade failed: %v", err)
		}
		if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
			_ = store.Close()
			t.Fatalf("resumed v3->current schema_version = %d, want 6", store.SchemaVersion())
		}
		if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
			_ = store.Close()
			t.Fatalf("v3->v4 missing columns: %v", err)
		}
		if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
			_ = store.Close()
			t.Fatalf("v3->v4 missing indexes: %v", err)
		}

		// 验证两条存量 v3 任务原样保留且新列默认值安全。
		var tasks []ImageTaskRow
		if err := store.DB().Order("task_id ASC").Find(&tasks).Error; err != nil {
			_ = store.Close()
			t.Fatalf("query v3->v4 tasks: %v", err)
		}
		if len(tasks) != 2 {
			_ = store.Close()
			t.Fatalf("preserved task count = %d, want 2", len(tasks))
		}
		if tasks[0].TaskID != "legacy_v3_pending" || tasks[0].Status != "pending_verification" ||
			tasks[0].RecoveryJSON != "" || tasks[0].RecoveryNextAtS != 0 || tasks[0].Version != 4 {
			_ = store.Close()
			t.Fatalf("preserved pending task altered: %+v", tasks[0])
		}
		if tasks[1].TaskID != "legacy_v3_succeeded" || tasks[1].Status != "succeeded" || !tasks[1].UsageRecorded ||
			tasks[1].SavedImagesJSON != `[{"rel":"2026-12-27/a.png"}]` || tasks[1].RecoveryJSON != "" || tasks[1].RecoveryNextAtS != 0 {
			_ = store.Close()
			t.Fatalf("preserved succeeded task altered: %+v", tasks[1])
		}
		_ = store.Close()

		// 3. 再次重启幂等打开。
		reopened, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("reopen v4 failed: %v", err)
		}
		defer reopened.Close()
		checkV4IndexColumns(t, reopened)
		checkV4TaskPlans(t, reopened, true)
	})
}

// TestOpsP6_SchemaV4FailClosedGuardsAndFutureVersionReject 验证：
//  1. schema_version=5（未来高版本）拒绝降级启动且零字节改写非 WAL SQLite 文件；
//  2. 已标 v4 却缺 recovery_json 或 recovery_next_at_s 或 v3 图库必需列时，
//     OpenModeOpenExisting 与 OpenModeResumeInstall 均返回 ErrTargetNotInitialized（fail-closed）且零字节改写文件。
func TestOpsP6_SchemaV4FailClosedGuardsAndFutureVersionReject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("future_version_rejected_zero_byte_mutation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "future_schema.db")
		instID := "jm_p6_future_ver"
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
			t.Fatalf("future version open = %v, want ErrSchemaVersionUnsupported", err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatal("rejected future version database file was mutated")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("unexpected sidecar created on future version rejection: %s", sidecar)
			}
		}
	})

	missingColCases := []struct {
		name     string
		mode     OpenMode
		state    string
		dropSQL  []string
		wantHint string
	}{
		{
			name:  "open_existing_missing_recovery_json",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"ALTER TABLE jm_image_tasks DROP COLUMN recovery_json",
			},
			wantHint: "recovery_json",
		},
		{
			name:  "open_existing_missing_recovery_next_at_s",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"DROP INDEX IF EXISTS idx_jm_image_tasks_recovery_due",
				"ALTER TABLE jm_image_tasks DROP COLUMN recovery_next_at_s",
			},
			wantHint: "recovery_next_at_s",
		},
		{
			name:  "resume_install_missing_recovery_json",
			mode:  OpenModeResumeInstall,
			state: InstallStateInstalling,
			dropSQL: []string{
				"ALTER TABLE jm_image_tasks DROP COLUMN recovery_json",
			},
			wantHint: "recovery_json",
		},
		{
			name:  "open_existing_missing_v3_gallery_col",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"ALTER TABLE jm_gallery_items DROP COLUMN last_sync_error",
			},
			wantHint: "last_sync_error",
		},
		{
			name:  "open_existing_missing_v4_recovery_due_index",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"DROP INDEX idx_jm_image_tasks_recovery_due",
			},
			wantHint: "idx_jm_image_tasks_recovery_due",
		},
		{
			name:  "resume_install_missing_v4_recovery_due_index",
			mode:  OpenModeResumeInstall,
			state: InstallStateInstalling,
			dropSQL: []string{
				"DROP INDEX idx_jm_image_tasks_recovery_due",
			},
			wantHint: "idx_jm_image_tasks_recovery_due",
		},
	}

	for _, tc := range missingColCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.name+".db")
			instID := "jm_p6_" + tc.name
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
				t.Fatalf("%s: rejected v4 database file was mutated", tc.name)
			}
			for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
				if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
					t.Fatalf("%s: unexpected sidecar created on rejection: %s", tc.name, sidecar)
				}
			}
		})
	}
}

// TestOpsP6_MaintenanceEpochLifecycleAndConcurrency 验证进程内维护世代的单调性、nil/零值安全、
// SetMaintenance 每次切换推进与并发无碰撞语义。
func TestOpsP6_MaintenanceEpochLifecycleAndConcurrency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var nilStore *SQLStore
	if nilStore.MaintenanceEpoch() != 1 || nilStore.BumpMaintenanceEpoch() != 1 {
		t.Fatalf("nil SQLStore epoch methods must safely return 1")
	}

	// 零值构造的 SQLStore：首次读取返回 1，首次递增必须前进到 2（不可停留在 1）。
	zeroStore := &SQLStore{}
	if got := zeroStore.MaintenanceEpoch(); got != 1 {
		t.Fatalf("zero SQLStore MaintenanceEpoch = %d, want 1", got)
	}
	if got := zeroStore.BumpMaintenanceEpoch(); got != 2 {
		t.Fatalf("zero SQLStore first BumpMaintenanceEpoch = %d, want 2", got)
	}

	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_p6_epoch_01",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	if store.MaintenanceEpoch() != 1 {
		t.Fatalf("OpenSQL MaintenanceEpoch = %d, want 1", store.MaintenanceEpoch())
	}
	if next := store.BumpMaintenanceEpoch(); next != 2 || store.MaintenanceEpoch() != 2 {
		t.Fatalf("BumpMaintenanceEpoch = %d (cur=%d), want 2", next, store.MaintenanceEpoch())
	}

	// 进入维护、保持维护再次调用、退出维护均严格推进世代。
	store.SetMaintenance(true, "restore_in_progress")
	if store.MaintenanceEpoch() != 3 || !store.IsMaintenance() {
		t.Fatalf("after enter maintenance: epoch=%d active=%v, want 3/true", store.MaintenanceEpoch(), store.IsMaintenance())
	}
	store.SetMaintenance(true, "restore_rollback_failed")
	if store.MaintenanceEpoch() != 4 || !store.IsMaintenance() {
		t.Fatalf("after re-assert maintenance: epoch=%d active=%v, want 4/true", store.MaintenanceEpoch(), store.IsMaintenance())
	}
	store.SetMaintenance(false, "")
	if store.MaintenanceEpoch() != 5 || store.IsMaintenance() {
		t.Fatalf("after exit maintenance: epoch=%d active=%v, want 5/false", store.MaintenanceEpoch(), store.IsMaintenance())
	}

	// 并发递增严格唯一且无丢失。
	const workers = 16
	const perWorker = 50
	seen := make(chan uint64, workers*perWorker)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				seen <- store.BumpMaintenanceEpoch()
			}
		}()
	}
	wg.Wait()
	close(seen)

	uniq := make(map[uint64]struct{}, workers*perWorker)
	for ep := range seen {
		if _, dup := uniq[ep]; dup {
			t.Fatalf("duplicate epoch observed: %d", ep)
		}
		uniq[ep] = struct{}{}
	}
	wantFinal := uint64(5 + workers*perWorker)
	if store.MaintenanceEpoch() != wantFinal || len(uniq) != workers*perWorker {
		t.Fatalf("concurrent epoch final=%d uniq=%d, want %d/%d", store.MaintenanceEpoch(), len(uniq), wantFinal, workers*perWorker)
	}
}

func createNonWALV4SQLite(t *testing.T, dbPath, instID, state string) {
	t.Helper()
	ctx := context.Background()
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: instID,
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("init v4 sqlite: %v", err)
	}
	if state != InstallStateInstalled {
		if err := store.DB().Model(&InstallMeta{}).Where("id = ?", installMetaRowID).Update("state", state).Error; err != nil {
			_ = store.Close()
			t.Fatalf("set state=%s: %v", state, err)
		}
	}
	// 切回 DELETE 日志模式并关闭，清理 -wal/-shm，确保后续可精确核验只读拒绝零字节修改。
	if err := store.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.DB().Exec("PRAGMA journal_mode=DELETE").Error; err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
}

func seedLegacyV2SQLiteWithTask(t *testing.T, dbPath, instID string) {
	t.Helper()
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawDB.Close() }()
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	stmts := []string{
		`CREATE TABLE jovemage_install_meta (
			id INTEGER PRIMARY KEY,
			instance_id TEXT NOT NULL,
			schema_version INTEGER NOT NULL,
			backend TEXT NOT NULL,
			state TEXT NOT NULL,
			app_version TEXT NOT NULL,
			created_at DATETIME NOT NULL,
			updated_at DATETIME NOT NULL
		)`,
		`INSERT INTO jovemage_install_meta (id, instance_id, schema_version, backend, state, app_version, created_at, updated_at)
		 VALUES (1, '` + instID + `', 2, 'sqlite', 'installed', '0.9.1', '` + nowRFC + `', '` + nowRFC + `')`,
		`CREATE TABLE jm_image_tasks (
			seq_id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id VARCHAR(128) NOT NULL UNIQUE,
			scope_hash VARCHAR(64) UNIQUE,
			scope_key VARCHAR(512) NOT NULL DEFAULT '',
			caller_kind VARCHAR(32) NOT NULL,
			caller_id VARCHAR(128) NOT NULL,
			caller_name VARCHAR(255) NOT NULL DEFAULT '',
			idempotency_key VARCHAR(255) NOT NULL DEFAULT '',
			fingerprint VARCHAR(128) NOT NULL DEFAULT '',
			request_id VARCHAR(128) NOT NULL DEFAULT '',
			trace_id VARCHAR(128) NOT NULL DEFAULT '',
			operation VARCHAR(32) NOT NULL DEFAULT '',
			channel_id VARCHAR(32) NOT NULL DEFAULT '',
			line_id VARCHAR(32) NOT NULL DEFAULT '',
			model VARCHAR(128) NOT NULL DEFAULT '',
			response_format VARCHAR(32) NOT NULL DEFAULT '',
			account_id VARCHAR(128) NOT NULL DEFAULT '',
			proxy_source VARCHAR(128) NOT NULL DEFAULT '',
			upstream_id VARCHAR(255) NOT NULL DEFAULT '',
			requested_count INTEGER NOT NULL DEFAULT 1,
			outbound_count INTEGER NOT NULL DEFAULT 0,
			succeeded_count INTEGER NOT NULL DEFAULT 0,
			status VARCHAR(32) NOT NULL,
			saved_images_json TEXT NOT NULL,
			usage_recorded NUMERIC NOT NULL DEFAULT 0,
			error_http_status INTEGER NOT NULL DEFAULT 0,
			error_code VARCHAR(64) NOT NULL DEFAULT '',
			error_type VARCHAR(64) NOT NULL DEFAULT '',
			error_message TEXT NOT NULL,
			retry_after_secs INTEGER NOT NULL DEFAULT 0,
			elapsed_ms INTEGER NOT NULL DEFAULT 0,
			version INTEGER NOT NULL DEFAULT 1,
			created_at_s INTEGER NOT NULL DEFAULT 0,
			updated_at_s INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO jm_image_tasks (task_id, caller_kind, caller_id, operation, channel_id, line_id, model, upstream_id, requested_count, outbound_count, status, saved_images_json, error_message, version, created_at_s, updated_at_s)
		 VALUES ('legacy_v2_task_01', 'api_key', 'key_v2', 'generate', 'vivify', 'vivify', 'vivify-1', 'up_v2_01', 1, 1, 'pending_verification', '[]', 'timeout', 2, 1735257000, 1735257005)`,
	}
	for _, stmt := range stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed v2 stmt failed (%s): %v", stmt, err)
		}
	}
}

func seedLegacyV3SQLiteWithTasks(t *testing.T, dbPath, instID string) {
	t.Helper()
	// 先建完整 v4 库，再显式回退 jm_image_tasks 至真实 v3（删除 4 条 v4 索引与 2 个增量列，置 schema_version=3），
	// 并写入两条存量 v3 任务记录。
	createNonWALV4SQLite(t, dbPath, instID, InstallStateInstalled)

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawDB.Close() }()
	stmts := []string{
		`DROP TABLE IF EXISTS jm_admin_operations`,
		`DROP TABLE IF EXISTS jm_admin_operation_items`,
		`DROP TABLE IF EXISTS jm_admin_operation_events`,
		`DROP TABLE IF EXISTS jm_call_records`,
		`ALTER TABLE jm_restore_state DROP COLUMN console_generation`,
		`DROP TABLE IF EXISTS jm_call_stats`,
		`DROP TABLE IF EXISTS jm_call_stats_state`,
		`DROP INDEX IF EXISTS idx_jm_image_tasks_recovery_due`,
		`DROP INDEX IF EXISTS idx_jm_image_tasks_created_seq`,
		`DROP INDEX IF EXISTS idx_jm_image_tasks_status_created`,
		`DROP INDEX IF EXISTS idx_jm_image_tasks_channel_created`,
		`ALTER TABLE jm_image_tasks DROP COLUMN recovery_json`,
		`ALTER TABLE jm_image_tasks DROP COLUMN recovery_next_at_s`,
		`UPDATE jovemage_install_meta SET schema_version = 3 WHERE id = 1`,
		`INSERT INTO jm_image_tasks (task_id, caller_kind, caller_id, operation, channel_id, line_id, model, upstream_id, requested_count, outbound_count, succeeded_count, status, saved_images_json, usage_recorded, error_message, version, created_at_s, updated_at_s)
		 VALUES ('legacy_v3_pending', 'api_key', 'key_v3', 'generate', 'igly', 'igly', 'igly-1', 'up_v3_p', 2, 2, 0, 'pending_verification', '[]', 0, 'disconnected', 4, 1735257100, 1735257110)`,
		`INSERT INTO jm_image_tasks (task_id, caller_kind, caller_id, operation, channel_id, line_id, model, upstream_id, requested_count, outbound_count, succeeded_count, status, saved_images_json, usage_recorded, error_message, version, created_at_s, updated_at_s)
		 VALUES ('legacy_v3_succeeded', 'api_key', 'key_v3', 'generate', 'chatgpt', 'web', 'gpt-image-2.6', 'up_v3_s', 1, 1, 1, 'succeeded', '[{"rel":"2026-12-27/a.png"}]', 1, '', 2, 1735257200, 1735257220)`,
	}
	for _, stmt := range stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed v3 stmt failed (%s): %v", stmt, err)
		}
	}
}

// TestOpsP6_BatchSchemaMetadataVerificationAndErrorClassification 验证 A-W1：
//  1. 批量元数据校验在 SQLite 上精准识别缺列与缺索引并返回 ErrTargetNotInitialized；
//  2. 上下文取消/超时或底层数据库连接关闭时，严禁伪装成 ErrTargetNotInitialized，必须显式返回 ctx 错误或 ErrDatabaseUnavailable；
//  3. 非 WAL SQLite 只读预检在正常通过与拒绝场景下均保持零字节修改且不产生 -wal/-shm。
func TestOpsP6_BatchSchemaMetadataVerificationAndErrorClassification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("canceled_expired_and_closed_db_never_masquerade_as_uninitialized", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "batch_meta_err.db")
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: "jm_p6_meta_err",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("OpenSQL init: %v", err)
		}

		// 1. 已取消上下文 -> 必须返回 context.Canceled，绝不可误判为 ErrTargetNotInitialized。
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if err := verifyRequiredSchemaColumns(canceledCtx, store.DB(), BackendSQLite); !errors.Is(err, context.Canceled) || errors.Is(err, ErrTargetNotInitialized) {
			_ = store.Close()
			t.Fatalf("verifyRequiredSchemaColumns(canceled) = %v, want context.Canceled (not ErrTargetNotInitialized)", err)
		}
		if err := verifyRequiredSchemaIndexes(canceledCtx, store.DB(), BackendSQLite); !errors.Is(err, context.Canceled) || errors.Is(err, ErrTargetNotInitialized) {
			_ = store.Close()
			t.Fatalf("verifyRequiredSchemaIndexes(canceled) = %v, want context.Canceled (not ErrTargetNotInitialized)", err)
		}

		// 2. 已超时上下文 -> 必须返回 context.DeadlineExceeded，绝不可误判为 ErrTargetNotInitialized。
		expiredCtx, cancelExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer cancelExpired()
		if err := verifyRequiredSchemaColumns(expiredCtx, store.DB(), BackendSQLite); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTargetNotInitialized) {
			_ = store.Close()
			t.Fatalf("verifyRequiredSchemaColumns(expired) = %v, want context.DeadlineExceeded", err)
		}
		if err := verifyRequiredSchemaIndexes(expiredCtx, store.DB(), BackendSQLite); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTargetNotInitialized) {
			_ = store.Close()
			t.Fatalf("verifyRequiredSchemaIndexes(expired) = %v, want context.DeadlineExceeded", err)
		}

		// 3. 底层 DB 已关闭 -> 必须返回 ErrDatabaseUnavailable，绝不可误判为 ErrTargetNotInitialized。
		gormDB := store.DB()
		if err := store.Close(); err != nil {
			t.Fatalf("store.Close: %v", err)
		}
		if err := verifyRequiredSchemaColumns(ctx, gormDB, BackendSQLite); !errors.Is(err, ErrDatabaseUnavailable) || errors.Is(err, ErrTargetNotInitialized) {
			t.Fatalf("verifyRequiredSchemaColumns(closed) = %v, want ErrDatabaseUnavailable", err)
		}
		if err := verifyRequiredSchemaIndexes(ctx, gormDB, BackendSQLite); !errors.Is(err, ErrDatabaseUnavailable) || errors.Is(err, ErrTargetNotInitialized) {
			t.Fatalf("verifyRequiredSchemaIndexes(closed) = %v, want ErrDatabaseUnavailable", err)
		}
	})

	t.Run("sqlite_missing_column_and_index_detected_precisely", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "batch_meta_missing.db")
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: "jm_p6_meta_missing",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("OpenSQL init: %v", err)
		}
		defer func() { _ = store.Close() }()

		if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
			t.Fatalf("intact v4 columns verify failed: %v", err)
		}
		if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
			t.Fatalf("intact v4 indexes verify failed: %v", err)
		}

		if err := store.DB().Exec("DROP INDEX idx_jm_image_tasks_recovery_due").Error; err != nil {
			t.Fatalf("drop index: %v", err)
		}
		if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); !errors.Is(err, ErrTargetNotInitialized) || !strings.Contains(err.Error(), "idx_jm_image_tasks_recovery_due") {
			t.Fatalf("missing index verify = %v, want ErrTargetNotInitialized mentioning idx_jm_image_tasks_recovery_due", err)
		}

		if err := store.DB().Exec("ALTER TABLE jm_image_tasks DROP COLUMN recovery_json").Error; err != nil {
			t.Fatalf("drop column: %v", err)
		}
		if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); !errors.Is(err, ErrTargetNotInitialized) || !strings.Contains(err.Error(), "recovery_json") {
			t.Fatalf("missing column verify = %v, want ErrTargetNotInitialized mentioning recovery_json", err)
		}
	})

	t.Run("non_wal_sqlite_readonly_probe_zero_byte_mutation_on_valid_v4", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "readonly_valid_v4.db")
		instID := "jm_p6_ro_valid_v4"
		createNonWALV4SQLite(t, dbPath, instID, InstallStateInstalled)

		beforeBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		beforeSum := sha256.Sum256(beforeBytes)

		if err := probeSQLiteReadOnly(ctx, dbPath, OpenModeOpenExisting, instID); err != nil {
			t.Fatalf("probeSQLiteReadOnly valid v4 failed: %v", err)
		}

		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatal("probeSQLiteReadOnly mutated valid non-WAL SQLite file")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("probeSQLiteReadOnly created unexpected sidecar: %s", sidecar)
			}
		}
	})
}

// TestOpsP6_BatchSchemaMetadataDialectSQLAndMigrationTimeout 验证三库方言批量元数据 SQL 构造、
// 增量列字段名解析与独立迁移超时上下文边界。
func TestOpsP6_BatchSchemaMetadataDialectSQLAndMigrationTimeout(t *testing.T) {
	t.Parallel()

	t.Run("dialect_columns_and_indexes_sql", func(t *testing.T) {
		mysqlCols, err := schemaColumnsQuery(BackendMySQL)
		if err != nil || !strings.Contains(mysqlCols, "information_schema.columns") || !strings.Contains(mysqlCols, "DATABASE()") {
			t.Fatalf("mysql columns SQL = %q err=%v", mysqlCols, err)
		}
		mysqlIdx, err := schemaIndexesQuery(BackendMySQL)
		if err != nil || !strings.Contains(mysqlIdx, "information_schema.statistics") || !strings.Contains(mysqlIdx, "DATABASE()") {
			t.Fatalf("mysql indexes SQL = %q err=%v", mysqlIdx, err)
		}

		pgCols, err := schemaColumnsQuery(BackendPostgres)
		if err != nil || !strings.Contains(pgCols, "information_schema.columns") || !strings.Contains(pgCols, "current_schema()") {
			t.Fatalf("postgres columns SQL = %q err=%v", pgCols, err)
		}
		pgIdx, err := schemaIndexesQuery(BackendPostgres)
		if err != nil || !strings.Contains(pgIdx, "pg_indexes") || !strings.Contains(pgIdx, "current_schema()") {
			t.Fatalf("postgres indexes SQL = %q err=%v", pgIdx, err)
		}

		sqliteCols, err := schemaColumnsQuery(BackendSQLite)
		if err != nil || sqliteCols != "" {
			t.Fatalf("sqlite columns SQL = %q err=%v, want empty (uses PRAGMA table_info)", sqliteCols, err)
		}
		sqliteIdx, err := schemaIndexesQuery(BackendSQLite)
		if err != nil || !strings.Contains(sqliteIdx, "sqlite_master") || !strings.Contains(sqliteIdx, "type = 'index'") {
			t.Fatalf("sqlite indexes SQL = %q err=%v", sqliteIdx, err)
		}
		pragmaSQL, err := sqliteTableInfoQuery(TableImageTasks)
		if err != nil || pragmaSQL != `PRAGMA table_info("jm_image_tasks")` {
			t.Fatalf("sqliteTableInfoQuery = %q err=%v", pragmaSQL, err)
		}
		if _, err := sqliteTableInfoQuery(`jm_image_tasks"; DROP TABLE x; --`); !errors.Is(err, ErrInvalidStorageConfig) {
			t.Fatalf("unsafe sqlite table identifier err = %v, want ErrInvalidStorageConfig", err)
		}
		if _, err := schemaColumnsQuery("oracle"); !errors.Is(err, ErrUnsupportedBackend) {
			t.Fatalf("unsupported backend columns SQL err = %v, want ErrUnsupportedBackend", err)
		}
		if _, err := schemaIndexesQuery("oracle"); !errors.Is(err, ErrUnsupportedBackend) {
			t.Fatalf("unsupported backend indexes SQL err = %v, want ErrUnsupportedBackend", err)
		}
	})

	t.Run("additive_columns_resolve_to_exact_db_names", func(t *testing.T) {
		ctx := context.Background()
		dbPath := filepath.Join(t.TempDir(), "resolve_cols.db")
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: "jm_p6_resolve_cols",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()

		expected := map[string][]string{
			TableGalleryItems: requiredGalleryV3Columns,
			TableImageTasks:   requiredImageTasksV4Columns,
			TableRestoreState: requiredRestoreStateV6Columns,
		}
		for _, spec := range businessSchemaSpecs() {
			if len(spec.AdditiveColumns) == 0 {
				continue
			}
			got := make([]string, 0, len(spec.AdditiveColumns))
			for _, field := range spec.AdditiveColumns {
				colName, err := resolveModelColumnName(store.DB(), spec.Model, field)
				if err != nil {
					t.Fatalf("resolveModelColumnName(%s.%s): %v", spec.TableName, field, err)
				}
				got = append(got, colName)
			}
			want := expected[spec.TableName]
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("%s resolved additive columns = %v, want %v", spec.TableName, got, want)
			}
		}
	})

	t.Run("migration_timeout_bounded_and_respects_parent_cancel", func(t *testing.T) {
		migCtx, cancel := withMigrationTimeout(context.Background(), 10*time.Second)
		defer cancel()
		dl, ok := migCtx.Deadline()
		if !ok {
			t.Fatal("expected bounded migration deadline")
		}
		rem := time.Until(dl)
		if rem < 60*time.Second || rem > defaultMigrationTimeout+time.Second {
			t.Fatalf("migration timeout remaining = %v, want in [60s, %v]", rem, defaultMigrationTimeout)
		}

		parentCtx, parentCancel := context.WithCancel(context.Background())
		childMigCtx, childCancel := withMigrationTimeout(parentCtx, 10*time.Second)
		defer childCancel()
		parentCancel()
		if !errors.Is(childMigCtx.Err(), context.Canceled) {
			t.Fatalf("migration context must respect parent cancellation, got %v", childMigCtx.Err())
		}

		shortParent, shortCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer shortCancel()
		shortMigCtx, shortMigCancel := withMigrationTimeout(shortParent, 10*time.Second)
		defer shortMigCancel()
		shortDL, ok := shortMigCtx.Deadline()
		if !ok || time.Until(shortDL) > time.Second {
			t.Fatalf("migration context must preserve shorter parent deadline, got remaining=%v", time.Until(shortDL))
		}
	})
}
