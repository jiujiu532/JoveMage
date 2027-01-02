package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"
)

// checkV5IndexColumns 独立核验三库 jm_call_stats 两条必需索引的精确列序，
// 避免同名但列序错误的索引蒙混过关（SQLite / MySQL / PostgreSQL 集成测试共用）。
func checkV5IndexColumns(t *testing.T, store *SQLStore) {
	t.Helper()
	var query string
	switch store.BackendName() {
	case BackendSQLite:
		query = `SELECT name FROM pragma_index_info(?) ORDER BY seqno`
	case BackendMySQL:
		query = `SELECT column_name FROM information_schema.statistics
 WHERE table_schema = DATABASE() AND table_name = 'jm_call_stats' AND index_name = ? ORDER BY seq_in_index`
	case BackendPostgres:
		query = `SELECT a.attname FROM pg_index i JOIN pg_class idx ON idx.oid=i.indexrelid
 CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum,pos)
 JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum
 WHERE i.indrelid='jm_call_stats'::regclass AND idx.relname=? AND i.indisvalid ORDER BY k.pos`
	default:
		t.Fatalf("unexpected backend %q", store.BackendName())
	}
	for name, want := range map[string][]string{
		"uk_jm_call_stats_dim":   {"generation", "granularity", "bucket_start_min", "dim_key_hash"},
		"idx_jm_call_stats_read": {"generation", "granularity", "bucket_start_min"},
	} {
		var cols []string
		if err := store.DB().Raw(query, name).Scan(&cols).Error; err != nil || !slices.Equal(cols, want) {
			t.Fatalf("%s %s columns=%v want=%v err=%v", store.BackendName(), name, cols, want, err)
		}
	}
}

// TestF2_SchemaV5FreshInitTablesColumnsIndexesAndBoolPersistence 验证 Schema v5 全新安装：
//  1. 版本常量演进完整（P2=1, P3=2, P4=3, P6=4, Current=5）；
//  2. 物理受管表集合（KnownSchemaTableNames）、核心业务表集合（KnownBusinessTableNames）与派生表集合（KnownDerivedTableNames）严格分离；
//  3. jm_call_stats 两条索引列序与唯一性准确，范围读命中 idx_jm_call_stats_read；
//  4. jm_call_stats_state 单例种子行（id=1）安全置为 building / backfill_done=false / generation=1 / revision=1；
//  5. 所有 bool 列无 default:true，显式 false 写入不翻转为 true；DimKeyHash 严格区分大小写唯一。
func TestF2_SchemaV5FreshInitTablesColumnsIndexesAndBoolPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if P2SchemaVersion != 1 || P3SchemaVersion != 2 || P4SchemaVersion != 3 || P6SchemaVersion != 4 || F2SchemaVersion != 5 || CurrentSchemaVersion != 6 {
		t.Fatalf("unexpected schema version constants: P2=%d P3=%d P4=%d P6=%d F2=%d Current=%d",
			P2SchemaVersion, P3SchemaVersion, P4SchemaVersion, P6SchemaVersion, F2SchemaVersion, CurrentSchemaVersion)
	}

	derived := KnownDerivedTableNames()
	if !slices.Equal(derived, []string{TableCallStats, TableCallStatsState}) {
		t.Fatalf("KnownDerivedTableNames = %v, want [%s %s]", derived, TableCallStats, TableCallStatsState)
	}
	consoleLocal := KnownConsoleLocalTableNames()
	biz := KnownBusinessTableNames()
	for _, d := range derived {
		if slices.Contains(biz, d) {
			t.Fatalf("KnownBusinessTableNames must NOT contain derived table %q", d)
		}
	}
	managed := KnownSchemaTableNames()
	if len(managed) != 1+len(biz)+len(derived)+len(consoleLocal) {
		t.Fatalf("KnownSchemaTableNames len=%d, want %d (1 + %d + %d + %d)", len(managed), 1+len(biz)+len(derived)+len(consoleLocal), len(biz), len(derived), len(consoleLocal))
	}

	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_f2_v5_fresh_01",
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL InitializeFresh v5 failed: %v", err)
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
	checkV5IndexColumns(t, store)

	// 校验 uk_jm_call_stats_dim 为唯一索引、idx_jm_call_stats_read 为普通读索引。
	type idxListRow struct {
		Name   string `gorm:"column:name"`
		Unique int    `gorm:"column:unique"`
	}
	var idxRows []idxListRow
	if err := store.DB().Raw("PRAGMA index_list('jm_call_stats')").Scan(&idxRows).Error; err != nil {
		t.Fatalf("PRAGMA index_list: %v", err)
	}
	idxUnique := map[string]bool{}
	for _, r := range idxRows {
		idxUnique[r.Name] = r.Unique != 0
	}
	if unique, ok := idxUnique["uk_jm_call_stats_dim"]; !ok || !unique {
		t.Fatalf("uk_jm_call_stats_dim unique=%v ok=%v, want true", unique, ok)
	}
	if unique, ok := idxUnique["idx_jm_call_stats_read"]; !ok || unique {
		t.Fatalf("idx_jm_call_stats_read unique=%v ok=%v, want false", unique, ok)
	}

	// 校验 jm_call_stats_state 单例种子行绝不谎称 ready。
	var st CallStatsStateRow
	if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&st).Error; err != nil {
		t.Fatalf("read initial call_stats_state: %v", err)
	}
	if st.ID != CallStatsStateRowID || st.Generation != 1 || st.Revision != 1 ||
		st.Status != CallStatsStatusBuilding || st.BackfillDone ||
		st.BoundarySeqID != 0 || st.BackfillCursor != 0 || st.LiveCursor != 0 ||
		st.WatermarkMs != 0 || st.MinuteRetentionMin != 0 || st.LastSuccessAtMs != 0 || st.LastError != "" {
		t.Fatalf("unexpected initial call_stats_state: %+v", st)
	}

	// 校验 bool 列显式 false 不被翻转为 true，且 DimKeyHash 大小写敏感唯一共存。
	upperDim := HashKeySHA256("1:chatgpt|1:GPT-Image")
	lowerDim := HashKeySHA256("1:chatgpt|1:gpt-image")
	emptyDim := HashKeySHA256("0:|0:")
	rows := []CallStatRow{
		{
			Generation: 1, Granularity: CallStatsGranularityHour, BucketStartMin: 29000000,
			DimKeyHash: upperDim, ChannelPresent: true, ChannelID: "chatgpt", ModelPresent: true, Model: "GPT-Image",
			TotalCount: 10, SuccessCount: 8, FailedCount: 1, LimitedCount: 1, UnknownCount: 0,
			DurationSumMs: 12000, DurationCount: 9, UpdatedAtMs: 1740000000000,
		},
		{
			Generation: 1, Granularity: CallStatsGranularityHour, BucketStartMin: 29000000,
			DimKeyHash: lowerDim, ChannelPresent: true, ChannelID: "chatgpt", ModelPresent: true, Model: "gpt-image",
			TotalCount: 5, SuccessCount: 5, UpdatedAtMs: 1740000000000,
		},
		{
			Generation: 1, Granularity: CallStatsGranularityMinute, BucketStartMin: 29000001,
			DimKeyHash: emptyDim, ChannelPresent: false, ChannelID: "", ModelPresent: false, Model: "",
			TotalCount: 2, UnknownCount: 2, UpdatedAtMs: 1740000060000,
		},
	}
	for i := range rows {
		if err := store.DB().Create(&rows[i]).Error; err != nil {
			t.Fatalf("create CallStatRow[%d]: %v", i, err)
		}
	}
	var gotEmpty CallStatRow
	if err := store.DB().Where("dim_key_hash = ?", emptyDim).First(&gotEmpty).Error; err != nil {
		t.Fatalf("query empty-dim CallStatRow: %v", err)
	}
	if gotEmpty.ChannelPresent || gotEmpty.ModelPresent || gotEmpty.TotalCount != 2 || gotEmpty.UnknownCount != 2 {
		t.Fatalf("explicit false bools flipped or counts altered: %+v", gotEmpty)
	}

	// 同代次+粒度+桶起点+维度哈希重复写入必须被 uk_jm_call_stats_dim 拒绝。
	dup := rows[0]
	dup.SeqID = 0
	if err := store.DB().Create(&dup).Error; err == nil {
		t.Fatal("expected unique index violation on duplicate uk_jm_call_stats_dim")
	}

	// 验证范围查询走 idx_jm_call_stats_read 索引。
	var planRows []struct{ Detail string }
	if err := store.DB().Raw(
		"EXPLAIN QUERY PLAN SELECT * FROM jm_call_stats WHERE generation = 1 AND granularity = 'hour' AND bucket_start_min >= 29000000 AND bucket_start_min < 29001440",
	).Scan(&planRows).Error; err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	var details []string
	for _, r := range planRows {
		details = append(details, r.Detail)
	}
	planStr := strings.Join(details, " | ")
	if !strings.Contains(planStr, "idx_jm_call_stats_read") && !strings.Contains(planStr, "uk_jm_call_stats_dim") {
		t.Fatalf("expected jm_call_stats range read to hit composite index, got plan: %s", planStr)
	}
}

// TestF2_SchemaV1V2V3V4ToV5UpgradesAndInterruptResume 验证：
//  1. v1/v2/v3 -> v5 平滑升级；
//  2. v4 -> v5 升级中途中断（建完 jm_call_stats 后故障注入）不提前推进版本号，重启幂等续办至 v5；
//  3. v4 -> v5 升级绝不扫描历史 jm_call_logs，历史日志原样保留，jm_call_stats 为空，jm_call_stats_state 为 building / backfill_done=false；
//  4. 含未知表的 v4 库拒绝升级且对非 WAL SQLite 文件零字节修改（SHA-256 守恒）。
func TestF2_SchemaV1V2V3V4ToV5UpgradesAndInterruptResume(t *testing.T) {
	ctx := context.Background()

	t.Run("v1_v2_v3_to_v5", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			seed func(t *testing.T, dbPath, instID string)
		}{
			{
				name: "v1",
				seed: func(t *testing.T, dbPath, instID string) { seedP2V1SQLite(t, dbPath, instID, false) },
			},
			{
				name: "v2",
				seed: seedLegacyV2SQLiteWithTask,
			},
			{
				name: "v3",
				seed: seedLegacyV3SQLiteWithTasks,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
				instID := "jm_f2_up_" + tc.name
				tc.seed(t, dbPath, instID)

				store, err := OpenSQL(ctx, SQLOpenOptions{
					Backend:    BackendSQLite,
					SQLitePath: dbPath,
					Mode:       OpenModeOpenExisting,
					InstanceID: instID,
					AppVersion: "1.0.0",
				})
				if err != nil {
					t.Fatalf("%s->v5 upgrade failed: %v", tc.name, err)
				}
				defer func() { _ = store.Close() }()

				if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
					t.Fatalf("%s->current schema_version = %d, want 6", tc.name, store.SchemaVersion())
				}
				if err := verifyRequiredSchemaColumns(ctx, store.DB(), BackendSQLite); err != nil {
					t.Fatalf("%s->v5 missing columns: %v", tc.name, err)
				}
				if err := verifyRequiredSchemaIndexes(ctx, store.DB(), BackendSQLite); err != nil {
					t.Fatalf("%s->v5 missing indexes: %v", tc.name, err)
				}
				checkV5IndexColumns(t, store)

				var st CallStatsStateRow
				if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&st).Error; err != nil {
					t.Fatalf("%s->v5 missing call_stats_state seed: %v", tc.name, err)
				}
				if st.Status != CallStatsStatusBuilding || st.BackfillDone || st.Generation != 1 || st.Revision != 1 {
					t.Fatalf("%s->v5 unexpected seed state: %+v", tc.name, st)
				}
			})
		}
	})

	t.Run("v4_to_v5_interrupt_resume_and_no_log_scan", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_f2_v4_to_v5"
		seedLegacyV4SQLiteWithLogs(t, dbPath, instID, false)

		// 1. 注入故障：创建 jm_call_stats 后立即中断 -> schema_version 必须保持 4。
		testFailAfterV2Table = TableCallStats
		_, crashErr := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "1.0.0",
		})
		testFailAfterV2Table = ""
		if crashErr == nil {
			t.Fatal("expected injected migration crash after jm_call_stats")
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
		if ver != P6SchemaVersion {
			t.Fatalf("schema_version after v4->v5 crash = %d, want %d", ver, P6SchemaVersion)
		}

		// 2. 重启同实例幂等续办至 v5。
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "1.0.0",
		})
		if err != nil {
			t.Fatalf("resume v4->v5 upgrade failed: %v", err)
		}
		defer func() { _ = store.Close() }()

		if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
			t.Fatalf("resumed v4->current schema_version = %d, want 6", store.SchemaVersion())
		}
		checkV5IndexColumns(t, store)

		// 3. 验证历史调用日志原封不动，派生统计表为空（迁移未扫描历史日志），且控制行绝不对非空库谎称 ready。
		var logCount, statsCount int64
		if err := store.DB().Model(&CallLogRow{}).Count(&logCount).Error; err != nil || logCount != 2 {
			t.Fatalf("preserved call_logs count = %d err=%v, want 2", logCount, err)
		}
		if err := store.DB().Model(&CallStatRow{}).Count(&statsCount).Error; err != nil || statsCount != 0 {
			t.Fatalf("jm_call_stats must stay empty during migration: count=%d err=%v", statsCount, err)
		}
		var st CallStatsStateRow
		if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&st).Error; err != nil {
			t.Fatalf("query call_stats_state: %v", err)
		}
		if st.Status != CallStatsStatusBuilding || st.BackfillDone || st.Generation != 1 || st.Revision != 1 || st.LiveCursor != 0 || st.BoundarySeqID != 0 {
			t.Fatalf("v4->v5 must seed building/not-done state without claiming ready: %+v", st)
		}

		// 4. 再次重启幂等打开。
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "1.0.0",
		})
		if err != nil {
			t.Fatalf("reopen v5 failed: %v", err)
		}
		_ = reopened.Close()
	})

	t.Run("v4_with_foreign_table_rejected_zero_byte_mutation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v4_foreign.db")
		instID := "jm_f2_v4_foreign"
		seedLegacyV4SQLiteWithLogs(t, dbPath, instID, true)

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
			t.Fatalf("v4 with foreign table open = %v, want ErrTargetNotEmpty", err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatal("rejected v4 database with foreign table was mutated")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("unexpected sidecar created on rejection: %s", sidecar)
			}
		}
	})
}

// TestF2_SchemaV5FailClosedGuardsAndFutureV6Reject 验证 Schema v5 fail-closed 保护：
//  1. 未来高版本 schema_version=6 拒绝降级启动，非 WAL SQLite SHA-256 零字节变更且无 -wal/-shm；
//  2. 已标 v5 但缺失 jm_call_stats / jm_call_stats_state 表、uk_jm_call_stats_dim / idx_jm_call_stats_read 索引或关键列时，
//     OpenModeOpenExisting 与 OpenModeResumeInstall 均返回 ErrTargetNotInitialized 且零字节修改原文件。
func TestF2_SchemaV5FailClosedGuardsAndFutureV6Reject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("future_v6_rejected_zero_byte_mutation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "future_v6.db")
		instID := "jm_f2_future_v6"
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
			t.Fatalf("v6 open = %v, want ErrSchemaVersionUnsupported", err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != beforeSum {
			t.Fatal("rejected v6 database file was mutated")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("unexpected sidecar created on v6 rejection: %s", sidecar)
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
			name:     "open_existing_missing_call_stats_table",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP TABLE jm_call_stats"},
			wantHint: TableCallStats,
		},
		{
			name:     "open_existing_missing_call_stats_state_table",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP TABLE jm_call_stats_state"},
			wantHint: TableCallStatsState,
		},
		{
			name:     "resume_install_missing_call_stats_table",
			mode:     OpenModeResumeInstall,
			state:    InstallStateInstalling,
			dropSQL:  []string{"DROP TABLE jm_call_stats"},
			wantHint: TableCallStats,
		},
		{
			name:     "resume_install_missing_call_stats_state_table",
			mode:     OpenModeResumeInstall,
			state:    InstallStateInstalling,
			dropSQL:  []string{"DROP TABLE jm_call_stats_state"},
			wantHint: TableCallStatsState,
		},
		{
			name:     "open_existing_missing_uk_jm_call_stats_dim",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP INDEX uk_jm_call_stats_dim"},
			wantHint: "uk_jm_call_stats_dim",
		},
		{
			name:     "open_existing_missing_idx_jm_call_stats_read",
			mode:     OpenModeOpenExisting,
			state:    InstallStateInstalled,
			dropSQL:  []string{"DROP INDEX idx_jm_call_stats_read"},
			wantHint: "idx_jm_call_stats_read",
		},
		{
			name:     "resume_install_missing_uk_jm_call_stats_dim",
			mode:     OpenModeResumeInstall,
			state:    InstallStateInstalling,
			dropSQL:  []string{"DROP INDEX uk_jm_call_stats_dim"},
			wantHint: "uk_jm_call_stats_dim",
		},
		{
			name:     "resume_install_missing_idx_jm_call_stats_read",
			mode:     OpenModeResumeInstall,
			state:    InstallStateInstalling,
			dropSQL:  []string{"DROP INDEX idx_jm_call_stats_read"},
			wantHint: "idx_jm_call_stats_read",
		},
		{
			name:  "open_existing_missing_dim_key_hash_col",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"DROP INDEX uk_jm_call_stats_dim",
				"ALTER TABLE jm_call_stats DROP COLUMN dim_key_hash",
			},
			wantHint: "dim_key_hash",
		},
		{
			name:  "open_existing_missing_backfill_done_col",
			mode:  OpenModeOpenExisting,
			state: InstallStateInstalled,
			dropSQL: []string{
				"ALTER TABLE jm_call_stats_state DROP COLUMN backfill_done",
			},
			wantHint: "backfill_done",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), tc.name+".db")
			instID := "jm_f2_" + tc.name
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
				t.Fatalf("%s: rejected v5 database file was mutated", tc.name)
			}
			for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
				if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
					t.Fatalf("%s: unexpected sidecar created on rejection: %s", tc.name, sidecar)
				}
			}
		})
	}
}

// TestF2_InvalidateCallStatsTxAtomicGenerationSwitch 验证事务内安全失效辅助函数：
//  1. 原子清空 jm_call_stats 并推进 generation += 1 / revision += 1，重置状态为 invalidated、backfill_done=false 及全游标清零；
//  2. 外层事务回滚时，清空与代次切换一并回滚；
//  3. 单例行缺失时通过 OnConflict DoNothing 安全播种并切换代次（无错误，免疫 PG 25P02）；
//  4. nil tx 返回 ErrDatabaseUnavailable。
func TestF2_InvalidateCallStatsTxAtomicGenerationSwitch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if _, err := InvalidateCallStatsTx(nil, 1000); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("InvalidateCallStatsTx(nil) = %v, want ErrDatabaseUnavailable", err)
	}

	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_f2_invalidate_01",
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL init: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 预置 ready 状态（generation=3, revision=17, backfill_done=true）与两条派生统计行。
	if err := store.DB().Model(&CallStatsStateRow{}).Where("id = ?", CallStatsStateRowID).Updates(map[string]any{
		"generation":           3,
		"revision":             17,
		"status":               CallStatsStatusReady,
		"boundary_seq_id":      500,
		"backfill_cursor":      500,
		"backfill_done":        true,
		"live_cursor":          750,
		"watermark_ms":         1740000000000,
		"minute_retention_min": 28998500,
		"last_success_at_ms":   1740000000000,
		"last_error":           "stale error",
		"updated_at_ms":        1740000000000,
	}).Error; err != nil {
		t.Fatalf("seed ready call_stats_state: %v", err)
	}
	for i, dim := range []string{"dim_a", "dim_b"} {
		if err := store.DB().Create(&CallStatRow{
			Generation: 3, Granularity: CallStatsGranularityHour, BucketStartMin: int64(29000000 + i),
			DimKeyHash: HashKeySHA256(dim), ChannelPresent: true, ChannelID: "chatgpt",
			ModelPresent: true, Model: "gpt-image-2.6", TotalCount: 12, SuccessCount: 10,
			DurationSumMs: 5000, DurationCount: 10, UpdatedAtMs: 1740000000000,
		}).Error; err != nil {
			t.Fatalf("seed CallStatRow %s: %v", dim, err)
		}
	}

	// 1. 回滚验证：事务返回错误时，旧统计行与 ready 状态完全保持不变。
	abortErr := errors.New("abort tx after invalidate")
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		newGen, invErr := InvalidateCallStatsTx(tx, 1740000100000)
		if invErr != nil {
			return invErr
		}
		if newGen != 4 {
			t.Fatalf("in-tx newGen = %d, want 4", newGen)
		}
		return abortErr
	}); !errors.Is(err, abortErr) {
		t.Fatalf("expected abortErr, got %v", err)
	}
	var cntAfterRollback int64
	if err := store.DB().Model(&CallStatRow{}).Count(&cntAfterRollback).Error; err != nil || cntAfterRollback != 2 {
		t.Fatalf("rolled-back tx must preserve 2 stats rows, got count=%d err=%v", cntAfterRollback, err)
	}
	var stateAfterRollback CallStatsStateRow
	if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&stateAfterRollback).Error; err != nil {
		t.Fatal(err)
	}
	if stateAfterRollback.Generation != 3 || stateAfterRollback.Revision != 17 || stateAfterRollback.Status != CallStatsStatusReady || !stateAfterRollback.BackfillDone {
		t.Fatalf("rolled-back tx mutated state: %+v", stateAfterRollback)
	}

	// 2. 提交验证：清空 jm_call_stats、原子切换代次 3->4、revision 17->18、status=invalidated、backfill_done=false、全游标清零。
	const invalidateTs = int64(1740000200000)
	var committedGen uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var invErr error
		committedGen, invErr = InvalidateCallStatsTx(tx, invalidateTs)
		return invErr
	}); err != nil {
		t.Fatalf("InvalidateCallStatsTx commit failed: %v", err)
	}
	if committedGen != 4 {
		t.Fatalf("committedGen = %d, want 4", committedGen)
	}
	var cntAfterCommit int64
	if err := store.DB().Model(&CallStatRow{}).Count(&cntAfterCommit).Error; err != nil || cntAfterCommit != 0 {
		t.Fatalf("jm_call_stats count after invalidate = %d err=%v, want 0", cntAfterCommit, err)
	}
	var st CallStatsStateRow
	if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&st).Error; err != nil {
		t.Fatal(err)
	}
	if st.Generation != 4 || st.Revision != 18 || st.Status != CallStatsStatusInvalidated || st.BackfillDone ||
		st.BoundarySeqID != 0 || st.BackfillCursor != 0 || st.LiveCursor != 0 ||
		st.WatermarkMs != 0 || st.MinuteRetentionMin != 0 || st.LastSuccessAtMs != 0 ||
		st.LastError != "" || st.UpdatedAtMs != invalidateTs {
		t.Fatalf("unexpected invalidated call_stats_state: %+v", st)
	}

	// 3. 连续二次失效：代次与修订号继续严格单调递增（4->5, 18->19）。
	var secondGen uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var invErr error
		secondGen, invErr = InvalidateCallStatsTx(tx, invalidateTs+1000)
		return invErr
	}); err != nil || secondGen != 5 {
		t.Fatalf("second InvalidateCallStatsTx = (%d, %v), want (5, nil)", secondGen, err)
	}

	// 4. 缺失单例行自愈验证（模拟行缺失后通过 OnConflict DoNothing 安全播种并切换代次）。
	if err := store.DB().Exec("DELETE FROM " + TableCallStatsState).Error; err != nil {
		t.Fatal(err)
	}
	var healedGen uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var invErr error
		healedGen, invErr = InvalidateCallStatsTx(tx, invalidateTs+2000)
		return invErr
	}); err != nil {
		t.Fatalf("InvalidateCallStatsTx on missing singleton row failed: %v", err)
	}
	if healedGen != 2 {
		t.Fatalf("healedGen = %d, want 2", healedGen)
	}
	var healed CallStatsStateRow
	if err := store.DB().Where("id = ?", CallStatsStateRowID).First(&healed).Error; err != nil {
		t.Fatal(err)
	}
	if healed.Generation != 2 || healed.Revision != 2 || healed.Status != CallStatsStatusInvalidated || healed.BackfillDone {
		t.Fatalf("unexpected healed state: %+v", healed)
	}
}

// seedLegacyV4SQLiteWithLogs 构造真实历史 P6 v4 非 WAL SQLite 库（无 jm_call_stats / jm_call_stats_state，
// 含 2 条存量 jm_call_logs，可选注入陌生未知表用于验证拒绝迁移时零字节改写）。
func seedLegacyV4SQLiteWithLogs(t *testing.T, dbPath, instID string, withForeignTable bool) {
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
		`DROP TABLE IF EXISTS jm_call_stats`,
		`DROP TABLE IF EXISTS jm_call_stats_state`,
		`UPDATE jovemage_install_meta SET schema_version = 4 WHERE id = 1`,
		`INSERT INTO jm_call_logs (log_id, log_id_hash, log_type, time_str, date_str, created_at_ms, status_code, status_bucket, endpoint, model, channel_id, account_id, conversation_id, trace_id, summary, detail_json)
		 VALUES ('v4_log_1', '` + HashKeySHA256("v4_log_1") + `', 'call', '2026-12-28 10:00:00', '2026-12-28', ` + formatInt64(nowMs-60000) + `, 200, 'success', '/v1/images/generations', 'gpt-image-2.6', 'chatgpt', 'acc_1', '', 'tr_1', 'ok', '{"duration_ms":1234}')`,
		`INSERT INTO jm_call_logs (log_id, log_id_hash, log_type, time_str, date_str, created_at_ms, status_code, status_bucket, endpoint, model, channel_id, account_id, conversation_id, trace_id, summary, detail_json)
		 VALUES ('v4_log_2', '` + HashKeySHA256("v4_log_2") + `', 'call', '2026-12-28 10:05:00', '2026-12-28', ` + formatInt64(nowMs-30000) + `, 429, 'limited', '/v1/images/generations', 'vivify-1', 'vivify', 'acc_2', '', 'tr_2', 'limited', '{"duration_ms":567}')`,
	}
	if withForeignTable {
		stmts = append(stmts, `CREATE TABLE stray_v4_foreign (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO stray_v4_foreign(note) VALUES ('keep_v4');`)
	}
	for _, stmt := range stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed v4 stmt failed (%s): %v", stmt, err)
		}
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
}

func formatInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
