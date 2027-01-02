//go:build dbintegration

package storage

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
)

// TestP3ExternalV1ToV2UpgradeAndIndexPlansLive 保留原 CI 名称；覆盖外库 v1/v2/v3 → v4、
// 迁移中断续办、存量记录、真实索引列序与带数据的任务查询计划。
func TestP3ExternalV1ToV2UpgradeAndIndexPlansLive(t *testing.T) {
	cases := []struct {
		name    string
		backend string
		envKey  string
	}{
		{name: "mysql", backend: BackendMySQL, envKey: "JOVEMAGE_TEST_MYSQL_DSN"},
		{name: "postgres", backend: BackendPostgres, envKey: "JOVEMAGE_TEST_POSTGRES_DSN"},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if strings.TrimSpace(os.Getenv(tc.envKey)) == "" {
				t.Skipf("%s not set; live %s v1->v4 upgrade verification skipped", tc.envKey, tc.backend)
			}
			dsn := p7db.Require(t, tc.backend, false)
			ctx := context.Background()
			instID, err := GenerateInstanceID()
			if err != nil {
				t.Fatal(err)
			}

			// 先以当前版本初始化获取连接，再用纯 SQL 回置为 P2 schema_version=1（仅保留 jovemage_install_meta），
			// 随后重新以 OpenModeOpenExisting 打开验证真实外部数据库 v1 -> v4 显式升级路径。
			bootStore, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    tc.backend,
				DSN:        dsn,
				Mode:       OpenModeInitializeFresh,
				InstanceID: instID,
				AppVersion: "0.9.1",
			})
			if err != nil {
				t.Fatalf("bootstrap open(%s): %v", tc.backend, err)
			}
			defer bootStore.Close()
			// 本用例独占一次性数据库，不以重新打开并迁移数据库的方式清理失败现场。
			// 清除业务表并将 install_meta.schema_version 回置为 1（模拟升级前既有 P2 实例）。
			for _, tbl := range KnownSchemaTableNames() {
				if tbl == InstallMetaTableName {
					continue
				}
				if err := bootStore.DB().Exec("DROP TABLE IF EXISTS " + tbl).Error; err != nil {
					_ = bootStore.Close()
					t.Fatalf("drop %s(%s): %v", tbl, tc.backend, err)
				}
			}
			if err := bootStore.DB().Model(&InstallMeta{}).Where("id = ?", installMetaRowID).Update("schema_version", 1).Error; err != nil {
				_ = bootStore.Close()
				t.Fatalf("downgrade install_meta to v1(%s): %v", tc.backend, err)
			}
			_ = bootStore.Close()

			// 1. 以 OpenModeOpenExisting 打开既有 P2 实例 -> 自动显式升级到 schema_version=4。
			upgraded, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:      tc.backend,
				DSN:          dsn,
				Mode:         OpenModeOpenExisting,
				InstanceID:   instID,
				AppVersion:   "0.9.1",
				QueryTimeout: 10 * time.Second,
			})
			if err != nil {
				t.Fatalf("v1->v4 OpenExisting(%s) failed: %v", tc.backend, err)
			}
			if upgraded.SchemaVersion() != CurrentSchemaVersion {
				_ = upgraded.Close()
				t.Fatalf("%s schema_version = %d, want %d", tc.backend, upgraded.SchemaVersion(), CurrentSchemaVersion)
			}

			// 2. 此处仅检验查询兼容性，任务索引计划在存量升级、重新打开并填充样本后核对。
			defer upgraded.Close()
			checkV4IndexColumns(t, upgraded)
			explainQueries := []string{
				"EXPLAIN SELECT key_id, enabled FROM jm_auth_keys WHERE key_hash = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'",
				"EXPLAIN SELECT rel, owner_key_id FROM jm_gallery_items WHERE owner_key_id = 'k1' ORDER BY mtime_s DESC LIMIT 50",
				"EXPLAIN SELECT rel, webdav_node_id FROM jm_gallery_items WHERE webdav_node_id = 'node_a' LIMIT 50",
				"EXPLAIN SELECT rel, first_verified_at_s FROM jm_gallery_items WHERE webdav_available = true AND remote_expired = false AND first_verified_at_s <= 1700000000 LIMIT 50",
				"EXPLAIN SELECT job_id, rel FROM jm_media_sync_jobs WHERE status = 'pending' AND next_attempt_at_s <= 1700000000 LIMIT 50",
				"EXPLAIN SELECT job_id, status FROM jm_media_sync_jobs WHERE rel_hash = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'",
				"EXPLAIN SELECT log_id, status_bucket FROM jm_call_logs WHERE date_str = '2026-12-27' ORDER BY created_at_ms DESC LIMIT 50",
			}
			for _, q := range explainQueries {
				rows, qErr := upgraded.DB().WithContext(ctx).Raw(q).Rows()
				if qErr != nil {
					_ = upgraded.Close()
					t.Fatalf("%s %q failed: %v", tc.backend, q, qErr)
				}
				rowCount := 0
				for rows.Next() {
					rowCount++
				}
				_ = rows.Close()
				if rows.Err() != nil {
					t.Fatal(rows.Err())
				}
				if rowCount == 0 {
					_ = upgraded.Close()
					t.Fatalf("%s %q returned empty plan", tc.backend, q)
				}
			}
			t.Logf("%s v1->v4 upgrade & %d EXPLAIN checks PASSED (server=%q)", tc.backend, len(explainQueries), upgraded.ServerVersion())

			// 3. 模拟既有 P3（schema_version=2）含存量图库行 -> 增量升级到当前 v6：
			//    删除控制台旁表、派生统计表、jm_media_sync_jobs、jm_restore_state.console_generation 与 jm_gallery_items 的 9 个 v3 增量列并回置 schema_version=2，
			//    插入一条 v2 存量图库记录后重新以 OpenModeOpenExisting 打开，验证增量列/表/索引齐全且存量行零丢失。
			dropV2Tables := append(append([]string{}, KnownConsoleLocalTableNames()...), TableCallStats, TableCallStatsState, TableMediaSyncJobs)
			for _, tbl := range dropV2Tables {
				if err := upgraded.DB().Exec("DROP TABLE IF EXISTS " + tbl).Error; err != nil {
					_ = upgraded.Close()
					t.Fatalf("drop %s(%s): %v", tbl, tc.backend, err)
				}
			}
			if err := upgraded.DB().Migrator().DropColumn(&RestoreStateRow{}, "console_generation"); err != nil {
				_ = upgraded.Close()
				t.Fatalf("drop restore_state.console_generation(%s): %v", tc.backend, err)
			}
			for _, idx := range []string{"idx_jm_gallery_remote_retention", "idx_jm_gallery_webdav_node", "idx_jm_gallery_first_verified"} {
				if err := upgraded.DB().Migrator().DropIndex(&GalleryItemRow{}, idx); err != nil {
					t.Fatalf("drop gallery index %s: %v", idx, err)
				}
			}
			v3Cols := []string{
				"webdav_node_id", "remote_object_path", "staging_path", "staging_available",
				"first_verified_at_s", "local_expired", "remote_expired", "last_sync_error", "version",
			}
			for _, col := range v3Cols {
				if err := upgraded.DB().Migrator().DropColumn(&GalleryItemRow{}, col); err != nil {
					_ = upgraded.Close()
					t.Fatalf("drop v3 col %s(%s): %v", col, tc.backend, err)
				}
			}
			seedExternalPreV4Task(t, upgraded, "task_v2_existing")
			v2Rel := "2026-12-27/pre_v3_existing.png"
			v2Hash := HashKeySHA256(v2Rel)
			if err := upgraded.DB().Exec(
				"INSERT INTO jm_gallery_items (rel_hash, rel, filename, media_type, date_str, size_bytes, sha256, owner_key_id, task_id, image_index, channel_id, model, operation, call_id, trace_id, storage_mode, local_available, webdav_available, remote_url, replica_status, created_at_str, mtime_s, extra_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				v2Hash, v2Rel, "pre_v3_existing.png", "image", "2026-12-27", 2048, "deadbeef", "key_v2", "task_v2", 0, "chatgpt", "gpt-image-2.6", "generate", "call_v2", "trace_v2", "local", true, false, "", "available", "2026-12-27T00:00:00Z", 1735257600, "{}",
			).Error; err != nil {
				_ = upgraded.Close()
				t.Fatalf("seed v2 gallery row(%s): %v", tc.backend, err)
			}
			if err := upgraded.DB().Model(&InstallMeta{}).Where("id = ?", installMetaRowID).Update("schema_version", 2).Error; err != nil {
				_ = upgraded.Close()
				t.Fatalf("downgrade install_meta to v2(%s): %v", tc.backend, err)
			}
			_ = upgraded.Close()

			v3Upgraded, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:      tc.backend,
				DSN:          dsn,
				Mode:         OpenModeOpenExisting,
				InstanceID:   instID,
				AppVersion:   "0.9.1",
				QueryTimeout: 10 * time.Second,
			})
			if err != nil {
				t.Fatalf("v2->v4 OpenExisting(%s) failed: %v", tc.backend, err)
			}
			defer v3Upgraded.Close()
			if v3Upgraded.SchemaVersion() != CurrentSchemaVersion {
				_ = v3Upgraded.Close()
				t.Fatalf("%s v2->v4 schema_version = %d, want %d", tc.backend, v3Upgraded.SchemaVersion(), CurrentSchemaVersion)
			}
			checkExternalLegacyTask(t, v3Upgraded, "task_v2_existing")
			checkV4IndexColumns(t, v3Upgraded)
			var preserved GalleryItemRow
			if err := v3Upgraded.DB().WithContext(ctx).Where("rel_hash = ?", v2Hash).First(&preserved).Error; err != nil {
				_ = v3Upgraded.Close()
				t.Fatalf("%s v2->v4 lost pre-existing gallery row: %v", tc.backend, err)
			}
			if preserved.Rel != v2Rel || !preserved.LocalAvailable || preserved.WebDAVAvailable || preserved.FirstVerifiedAtS != nil {
				_ = v3Upgraded.Close()
				t.Fatalf("%s v2->v4 corrupted row: %+v", tc.backend, preserved)
			}
			if !v3Upgraded.DB().Migrator().HasTable(&MediaSyncJobRow{}) {
				_ = v3Upgraded.Close()
				t.Fatalf("%s v2->v4 did not create %s", tc.backend, TableMediaSyncJobs)
			}
			t.Logf("%s v2->v4 additive upgrade preserved existing row & created %s PASSED", tc.backend, TableMediaSyncJobs)

			// 4. 模拟既有 P4（schema_version=3）含存量 jm_image_tasks 行 -> 增量升级到当前 v6：
			//    删除控制台旁表、派生统计表、jm_restore_state.console_generation 与 jm_image_tasks 的 4 条 v4 索引与 2 个增量列并回置 schema_version=3，插入存量任务后重启升级。
			dropV3Tables := append(append([]string{}, KnownConsoleLocalTableNames()...), TableCallStats, TableCallStatsState)
			for _, tbl := range dropV3Tables {
				if err := v3Upgraded.DB().Exec("DROP TABLE IF EXISTS " + tbl).Error; err != nil {
					_ = v3Upgraded.Close()
					t.Fatalf("drop %s(%s): %v", tbl, tc.backend, err)
				}
			}
			if err := v3Upgraded.DB().Migrator().DropColumn(&RestoreStateRow{}, "console_generation"); err != nil {
				_ = v3Upgraded.Close()
				t.Fatalf("drop restore_state.console_generation(%s): %v", tc.backend, err)
			}
			seedExternalPreV4Task(t, v3Upgraded, "task_v3_existing")
			if err := v3Upgraded.DB().Model(&InstallMeta{}).Where("id = ?", installMetaRowID).Update("schema_version", P4SchemaVersion).Error; err != nil {
				_ = v3Upgraded.Close()
				t.Fatalf("downgrade install_meta to v3(%s): %v", tc.backend, err)
			}
			// 单独连接模拟 DDL 后中断，旧连接只读核验：不能提前推进版本，重开必须能续办。
			opts := SQLOpenOptions{Backend: tc.backend, DSN: dsn, Mode: OpenModeOpenExisting, InstanceID: instID, AppVersion: "0.9.1", QueryTimeout: 10 * time.Second}
			func() {
				testFailAfterV2Table = TableImageTasks
				defer func() { testFailAfterV2Table = "" }()
				partial, err := OpenSQL(ctx, opts)
				if partial != nil {
					_ = partial.Close()
				}
				if !errors.Is(err, ErrDatabaseUnavailable) || !strings.Contains(err.Error(), "injected migration interruption") {
					t.Fatalf("expected interrupted v3->v5: %v", err)
				}
			}()
			var meta InstallMeta
			if err := v3Upgraded.DB().Take(&meta).Error; err != nil || meta.SchemaVersion != P4SchemaVersion {
				t.Fatalf("interruption advanced schema version to %d: %v", meta.SchemaVersion, err)
			}
			if err := v3Upgraded.Close(); err != nil {
				t.Fatal(err)
			}
			v4Upgraded, err := OpenSQL(ctx, opts)
			if err != nil {
				t.Fatalf("v3->v5 OpenExisting(%s) failed: %v", tc.backend, err)
			}
			defer v4Upgraded.Close()
			if v4Upgraded.SchemaVersion() != CurrentSchemaVersion || v4Upgraded.SchemaVersion() != 6 {
				_ = v4Upgraded.Close()
				t.Fatalf("%s v3->v6 schema_version = %d, want 6", tc.backend, v4Upgraded.SchemaVersion())
			}
			checkExternalLegacyTask(t, v4Upgraded, "task_v2_existing")
			checkExternalLegacyTask(t, v4Upgraded, "task_v3_existing")

			// 4b. 模拟既有 P6（schema_version=4）含历史调用日志 -> 中断续办升级至当前 v6：
			//     删除控制台旁表、jm_call_stats / jm_call_stats_state、jm_restore_state.console_generation 并回置 schema_version=4，验证升级不扫描日志且播种 building 状态与两索引列序正确。
			dropV4Tables := append(append([]string{}, KnownConsoleLocalTableNames()...), TableCallStats, TableCallStatsState)
			for _, tbl := range dropV4Tables {
				if err := v4Upgraded.DB().Exec("DROP TABLE IF EXISTS " + tbl).Error; err != nil {
					_ = v4Upgraded.Close()
					t.Fatalf("drop %s for v4->v6(%s): %v", tbl, tc.backend, err)
				}
			}
			if err := v4Upgraded.DB().Migrator().DropColumn(&RestoreStateRow{}, "console_generation"); err != nil {
				_ = v4Upgraded.Close()
				t.Fatalf("drop restore_state.console_generation for v4->v6(%s): %v", tc.backend, err)
			}
			if err := v4Upgraded.DB().Model(&InstallMeta{}).Where("id = ?", installMetaRowID).Update("schema_version", P6SchemaVersion).Error; err != nil {
				_ = v4Upgraded.Close()
				t.Fatalf("downgrade install_meta to v4(%s): %v", tc.backend, err)
			}
			func() {
				testFailAfterV2Table = TableCallStats
				defer func() { testFailAfterV2Table = "" }()
				partial, err := OpenSQL(ctx, opts)
				if partial != nil {
					_ = partial.Close()
				}
				if !errors.Is(err, ErrDatabaseUnavailable) || !strings.Contains(err.Error(), "injected migration interruption") {
					t.Fatalf("expected interrupted v4->v6: %v", err)
				}
			}()
			if err := v4Upgraded.DB().Take(&meta).Error; err != nil || meta.SchemaVersion != P6SchemaVersion {
				t.Fatalf("v4->v6 interruption advanced schema version to %d: %v", meta.SchemaVersion, err)
			}
			if err := v4Upgraded.Close(); err != nil {
				t.Fatal(err)
			}
			v5Upgraded, err := OpenSQL(ctx, opts)
			if err != nil {
				t.Fatalf("v4->v6 OpenExisting(%s) failed: %v", tc.backend, err)
			}
			defer v5Upgraded.Close()
			if v5Upgraded.SchemaVersion() != CurrentSchemaVersion || v5Upgraded.SchemaVersion() != 6 {
				t.Fatalf("%s v4->v6 schema_version = %d, want 6", tc.backend, v5Upgraded.SchemaVersion())
			}
			var statsState CallStatsStateRow
			if err := v5Upgraded.DB().Where("id = ?", CallStatsStateRowID).First(&statsState).Error; err != nil {
				t.Fatalf("%s v4->v5 missing call_stats_state seed: %v", tc.backend, err)
			}
			if statsState.Status != CallStatsStatusBuilding || statsState.BackfillDone || statsState.Generation != 1 || statsState.Revision != 1 {
				t.Fatalf("%s v4->v5 unexpected call_stats_state seed: %+v", tc.backend, statsState)
			}
			if err := v5Upgraded.Close(); err != nil {
				t.Fatal(err)
			}
			// 5. 再次重启后检查列序（含 v4 与 v5 索引）与实际查询计划。
			reopened, err := OpenSQL(ctx, opts)
			if err != nil {
				t.Fatalf("second OpenExisting(%s) failed: %v", tc.backend, err)
			}
			defer reopened.Close()
			checkV4IndexColumns(t, reopened)
			checkV5IndexColumns(t, reopened)
			checkV4TaskPlans(t, reopened, true)
		})
	}
}

// v2、v3 都没有恢复列和这四条索引。使用旧列显式写入待核验记录，避免 GORM 自动携带新列。
func seedExternalPreV4Task(t *testing.T, store *SQLStore, taskID string) {
	t.Helper()
	m := store.DB().Migrator()
	for _, idx := range []string{"idx_jm_image_tasks_recovery_due", "idx_jm_image_tasks_created_seq", "idx_jm_image_tasks_status_created", "idx_jm_image_tasks_channel_created"} {
		if err := m.DropIndex(&ImageTaskRow{}, idx); err != nil {
			t.Fatalf("drop %s: %v", idx, err)
		}
	}
	for _, col := range requiredImageTasksV4Columns {
		if err := m.DropColumn(&ImageTaskRow{}, col); err != nil {
			t.Fatalf("drop %s: %v", col, err)
		}
	}
	if err := store.DB().Exec(`INSERT INTO jm_image_tasks
 (task_id,caller_kind,caller_id,operation,channel_id,line_id,model,upstream_id,requested_count,outbound_count,status,saved_images_json,error_message,version,created_at_s,updated_at_s)
 VALUES (?, 'api_key','key_old','generate','vivify','vivify','vivify-1',?,1,1,'pending_verification','[]','disconnected',2,1735257600,1735257605)`, taskID, "up_"+taskID).Error; err != nil {
		t.Fatalf("seed legacy task %s: %v", taskID, err)
	}
}

func checkExternalLegacyTask(t *testing.T, store *SQLStore, taskID string) {
	t.Helper()
	var row ImageTaskRow
	if err := store.DB().Where("task_id = ?", taskID).Take(&row).Error; err != nil {
		t.Fatalf("missing legacy task %s: %v", taskID, err)
	}
	if row.TaskID != taskID || row.Status != "pending_verification" || row.ChannelID != "vivify" || row.UpstreamID != "up_"+taskID || row.Version != 2 || row.RecoveryJSON != "" || row.RecoveryNextAtS != 0 {
		t.Fatalf("legacy task %s changed during migration", taskID)
	}
}
