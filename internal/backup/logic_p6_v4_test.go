package backup

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// TestOpsP6_V4BackupExportsRecoveryColumnsAndDisablesExternalOnNormalImport 验证：
//  1. v4 逻辑备份导出记录 schema_version=4，并在 tables/image_tasks.ndjson 中完整导出 recovery_json 与 recovery_next_at_s；
//  2. 普通导入（包括外部伪装携带 is_safety_snapshot=true 的归档！）写入 jm_image_tasks 时：
//     - 强制将所有行 recovery_next_at_s 清零；
//     - 空 recovery_json 保持空串；
//     - 非空 recovery_json（含合法外查凭据与损坏 JSON）均规范替换为最小禁用外查结构，清除 task_ids、
//       provider_base_url_hash、account_subject_hash、complete 等字段，绝不激活上游出站查询；
//  3. 恢复完成后推进目标 SQLStore 维护世代 MaintenanceEpoch。
func TestOpsP6_V4BackupExportsRecoveryColumnsAndDisablesExternalOnNormalImport(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p6-v4", "admin-src-p6", "0.9.1", nil)
	dstNormal := newTestLogicInstance(t, "dst-p6-normal", "admin-dst-1", "0.9.1", nil)
	dstSpoofedSafety := newTestLogicInstance(t, "dst-p6-spoof", "admin-dst-2", "0.9.1", nil)

	nowS := time.Now().UTC().Unix()
	vivifyRecovery := `{"v":1,"mode":"vivify_task","capability":"vivify_poll","provider_base_url_hash":"abc123","account_subject_hash":"sub456","task_ids":["viv_task_01"],"complete":true,"external_attempts":2,"deadline_at_s":1899999999}`
	iglyRecovery := `{"v":1,"mode":"igly_queued","capability":"igly_poll","provider_base_url_hash":"def789","account_subject_hash":"sub999","task_ids":["job_1","job_2"],"complete":true,"external_attempts":1}`

	seedRows := []storage.ImageTaskRow{
		{
			TaskID:          "imgtask_vivify_pending",
			CallerKind:      "api_key",
			CallerID:        "key_a",
			Operation:       "generate",
			ChannelID:       "vivify",
			LineID:          "vivify",
			Model:           "vivify-1",
			Status:          "pending_verification",
			SavedImagesJSON: "[]",
			ErrorMessage:    "disconnected",
			RecoveryJSON:    storage.JSONText(vivifyRecovery),
			RecoveryNextAtS: nowS + 60,
			Version:         2,
			CreatedAtS:      nowS - 30,
			UpdatedAtS:      nowS,
		},
		{
			TaskID:          "imgtask_igly_pending",
			CallerKind:      "api_key",
			CallerID:        "key_a",
			Operation:       "generate",
			ChannelID:       "igly",
			LineID:          "igly",
			Model:           "igly-1",
			RequestedCount:  2,
			Status:          "pending_verification",
			SavedImagesJSON: "[]",
			ErrorMessage:    "timeout",
			RecoveryJSON:    storage.JSONText(iglyRecovery),
			RecoveryNextAtS: nowS + 120,
			Version:         3,
			CreatedAtS:      nowS - 20,
			UpdatedAtS:      nowS,
		},
		{
			TaskID:          "imgtask_corrupt_recovery",
			CallerKind:      "api_key",
			CallerID:        "key_a",
			Operation:       "generate",
			ChannelID:       "vivify",
			LineID:          "vivify",
			Model:           "vivify-1",
			Status:          "pending_verification",
			SavedImagesJSON: "[]",
			ErrorMessage:    "bad recovery json",
			RecoveryJSON:    `{corrupt-json`,
			RecoveryNextAtS: nowS + 90,
			Version:         1,
			CreatedAtS:      nowS - 10,
			UpdatedAtS:      nowS,
		},
		{
			TaskID:          "imgtask_empty_recovery",
			CallerKind:      "api_key",
			CallerID:        "key_a",
			Operation:       "generate",
			ChannelID:       "chatgpt",
			LineID:          "web",
			Model:           "gpt-image-2.6",
			Status:          "succeeded",
			UsageRecorded:   true,
			SavedImagesJSON: "[]",
			ErrorMessage:    "",
			RecoveryJSON:    "",
			RecoveryNextAtS: 0,
			Version:         2,
			CreatedAtS:      nowS - 5,
			UpdatedAtS:      nowS,
		},
	}
	for _, r := range seedRows {
		if err := src.store.DB().Create(&r).Error; err != nil {
			t.Fatalf("seed task %s: %v", r.TaskID, err)
		}
	}

	// 1. 创建普通 v4 逻辑备份，校验 schema_version=4 且归档原样导出 recovery_json / recovery_next_at_s。
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "0.9.1",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup v4: %v", err)
	}
	if sum.SchemaVersion != storage.CurrentSchemaVersion || storage.CurrentSchemaVersion != 6 {
		t.Fatalf("backup summary schema_version = %d (CurrentSchemaVersion=%d), want 6", sum.SchemaVersion, storage.CurrentSchemaVersion)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	exportedRows := readExportedImageTasksFromZip(t, archivePath)
	if len(exportedRows) != len(seedRows) {
		t.Fatalf("exported image_tasks count = %d, want %d", len(exportedRows), len(seedRows))
	}
	if string(exportedRows["imgtask_vivify_pending"].RecoveryJSON) != vivifyRecovery ||
		exportedRows["imgtask_vivify_pending"].RecoveryNextAtS != nowS+60 {
		t.Fatalf("exported vivify row lost recovery columns: %+v", exportedRows["imgtask_vivify_pending"])
	}

	// 2. 创建一份带 is_safety_snapshot=true 的归档用于模拟“外部用户把安全快照文件拿去普通导入”，
	//    证明 RestoreLogicArchive 绝不读取 manifest.IsSafetySnapshot 放开外查限制。
	safetySum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:            src.store,
		ConfigStore:      src.cfgStore,
		BackupDir:        src.backupDir,
		ImagesDir:        src.imagesDir,
		AppVersion:       "0.9.1",
		IncludeImages:    false,
		IsSafetySnapshot: true,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup safety: %v", err)
	}
	safetyArchivePath := filepath.Join(src.backupDir, safetySum.FileName)

	verifyImportedDisabled := func(t *testing.T, dst *testLogicInstance, path string) {
		t.Helper()
		epochBefore := dst.store.MaintenanceEpoch()
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        path,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}
		if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           path,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
		}); err != nil {
			t.Fatalf("RestoreLogicArchive: %v", err)
		}
		if dst.store.MaintenanceEpoch() <= epochBefore {
			t.Fatalf("MaintenanceEpoch did not advance on restore: before=%d after=%d", epochBefore, dst.store.MaintenanceEpoch())
		}

		for _, id := range []string{"imgtask_vivify_pending", "imgtask_igly_pending", "imgtask_corrupt_recovery"} {
			var got storage.ImageTaskRow
			if err := dst.store.DB().Where("task_id = ?", id).First(&got).Error; err != nil {
				t.Fatalf("query imported %s: %v", id, err)
			}
			if got.RecoveryNextAtS != 0 {
				t.Fatalf("imported %s recovery_next_at_s = %d, want 0", id, got.RecoveryNextAtS)
			}
			if string(got.RecoveryJSON) != importedBackupDisabledRecoveryJSON {
				t.Fatalf("imported %s recovery_json = %q, want %q", id, got.RecoveryJSON, importedBackupDisabledRecoveryJSON)
			}
			var parsed map[string]any
			if err := json.Unmarshal([]byte(got.RecoveryJSON), &parsed); err != nil {
				t.Fatalf("unmarshal sanitized recovery_json for %s: %v", id, err)
			}
			if parsed["external_disabled"] != true || parsed["mode"] != "local_only" ||
				parsed["capability"] != "none" || parsed["reason_code"] != "imported_backup_disabled" {
				t.Fatalf("unexpected sanitized payload for %s: %+v", id, parsed)
			}
			for _, forbidden := range []string{"task_ids", "provider_base_url_hash", "account_subject_hash", "complete"} {
				if _, exists := parsed[forbidden]; exists {
					t.Fatalf("sanitized recovery_json for %s must strip %q: %+v", id, forbidden, parsed)
				}
			}
		}

		var emptyRow storage.ImageTaskRow
		if err := dst.store.DB().Where("task_id = ?", "imgtask_empty_recovery").First(&emptyRow).Error; err != nil {
			t.Fatalf("query imported empty task: %v", err)
		}
		if emptyRow.RecoveryNextAtS != 0 || emptyRow.RecoveryJSON != "" {
			t.Fatalf("empty recovery row should remain empty/0, got json=%q next=%d", emptyRow.RecoveryJSON, emptyRow.RecoveryNextAtS)
		}
	}

	verifyImportedDisabled(t, dstNormal, archivePath)
	verifyImportedDisabled(t, dstSpoofedSafety, safetyArchivePath)
}

// TestOpsP6_LegacyV2AndV3ArchiveImportAndStrictMediaSyncJobsGate 验证：
//  1. v2 旧格式归档（无 media_sync_jobs、image_tasks 缺 v4 列）可正常导入 v4 库；
//  2. v3 完整归档（含 media_sync_jobs、image_tasks 缺 v4 列）可正常导入 v4 库；
//  3. v3 归档缺失 media_sync_jobs 时仍被严格拒绝（绝不因 CurrentSchemaVersion 升至 4 而放宽）；
//  4. v4 归档缺失 media_sync_jobs 被严格拒绝；
//  5. v5 未来版本归档被 ErrIncompatibleFormat 拒绝。
func TestOpsP6_LegacyV2AndV3ArchiveImportAndStrictMediaSyncJobsGate(t *testing.T) {
	ctx := context.Background()
	nowS := time.Now().UTC().Unix()

	legacyTaskLine := `{"TaskID":"legacy_imported_task","CallerKind":"api_key","CallerID":"k1","Operation":"generate","ChannelID":"vivify","LineID":"vivify","Model":"vivify-1","RequestedCount":1,"OutboundCount":1,"Status":"pending_verification","SavedImagesJSON":"[]","UsageRecorded":false,"ErrorMessage":"timeout","Version":1,"CreatedAtS":1735257000,"UpdatedAtS":1735257005}` + "\n"
	syncJobLine := `{"JobID":"job_v3_1","RelHash":"` + storage.HashKeySHA256("2026-12-27/a.png") + `","Rel":"2026-12-27/a.png","NodeID":"node_a","RemoteObjectPath":"2026-12-27/a.png","SourceKind":"local","Status":"pending","MaxAttempts":8,"Version":1,"CreatedAtS":` + jsonInt(nowS) + `,"UpdatedAtS":` + jsonInt(nowS) + `}` + "\n"

	// 1. v2 归档（无 media_sync_jobs，image_tasks 缺 v4 两列）正常导入 v4 目标库。
	t.Run("v2_archive_imports_into_v4", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-v2-imp", "admin-v2", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.P3SchemaVersion, false, map[string]string{
			"image_tasks": legacyTaskLine,
		})
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive v2: %v", err)
		}
		if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
		}); err != nil {
			t.Fatalf("RestoreLogicArchive v2: %v", err)
		}
		var got storage.ImageTaskRow
		if err := dst.store.DB().Where("task_id = ?", "legacy_imported_task").First(&got).Error; err != nil {
			t.Fatalf("query imported v2 task: %v", err)
		}
		if got.RecoveryNextAtS != 0 || got.RecoveryJSON != "" {
			t.Fatalf("v2 imported task expected empty recovery & 0 next_at, got json=%q next=%d", got.RecoveryJSON, got.RecoveryNextAtS)
		}
	})

	// 2. v3 完整归档（含 media_sync_jobs，image_tasks 缺 v4 两列）正常导入 v4 目标库。
	t.Run("v3_complete_archive_imports_into_v4", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-v3-imp", "admin-v3", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.P4SchemaVersion, true, map[string]string{
			"image_tasks":     legacyTaskLine,
			"media_sync_jobs": syncJobLine,
		})
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive v3: %v", err)
		}
		if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
		}); err != nil {
			t.Fatalf("RestoreLogicArchive v3: %v", err)
		}
		var got storage.ImageTaskRow
		if err := dst.store.DB().Where("task_id = ?", "legacy_imported_task").First(&got).Error; err != nil {
			t.Fatalf("query imported v3 task: %v", err)
		}
		if got.RecoveryNextAtS != 0 || got.RecoveryJSON != "" {
			t.Fatalf("v3 imported task expected empty recovery & 0 next_at, got json=%q next=%d", got.RecoveryJSON, got.RecoveryNextAtS)
		}
		var job storage.MediaSyncJobRow
		if err := dst.store.DB().Where("job_id = ?", "job_v3_1").First(&job).Error; err != nil {
			t.Fatalf("query imported v3 media_sync_job: %v", err)
		}
	})

	// 3. v3 归档缺失 media_sync_jobs -> 严格拒绝（ErrIntegrityCheck）。
	t.Run("v3_missing_media_sync_jobs_rejected", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-v3-miss", "admin-v3m", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.P4SchemaVersion, false, map[string]string{
			"image_tasks": legacyTaskLine,
		})
		if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		}); !errors.Is(err, ErrIntegrityCheck) || !strings.Contains(err.Error(), "media_sync_jobs") {
			t.Fatalf("v3 missing media_sync_jobs inspect = %v, want ErrIntegrityCheck mentioning media_sync_jobs", err)
		}
	})

	// 4. v4 归档缺失 media_sync_jobs -> 严格拒绝（ErrIntegrityCheck）。
	t.Run("v4_missing_media_sync_jobs_rejected", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-v4-miss", "admin-v4m", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.P6SchemaVersion, false, map[string]string{
			"image_tasks": legacyTaskLine,
		})
		if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		}); !errors.Is(err, ErrIntegrityCheck) || !strings.Contains(err.Error(), "media_sync_jobs") {
			t.Fatalf("v4 missing media_sync_jobs inspect = %v, want ErrIntegrityCheck mentioning media_sync_jobs", err)
		}
	})

	// 5. 未来版本归档（CurrentSchemaVersion+1）-> 严格拒绝（ErrIncompatibleFormat）。
	t.Run("future_version_archive_rejected", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-future-rej", "admin-future", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.CurrentSchemaVersion+1, true, map[string]string{
			"image_tasks": legacyTaskLine,
		})
		if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		}); !errors.Is(err, ErrIncompatibleFormat) {
			t.Fatalf("future archive inspect = %v, want ErrIncompatibleFormat", err)
		}
	})
}

// TestOpsP6_OverwriteRestoreFailureRollbackPreservesSafetyRecoveryAndDedupFactsAndBumpsEpoch 验证：
//  1. 同实例原地覆盖恢复在 SQL 切换后失败并自动回滚内部安全快照时：
//     - 目标实例原有 jm_image_tasks 的 recovery_json 与 recovery_next_at_s 原样完整还原（不被禁用或清零）；
//     - 目标实例原有独立 Q5 jm_dedup_facts 完整保留不丢失；
//     - SQLStore.MaintenanceEpoch 严格递增且最终退出维护态；
//  2. 随后正常执行原地覆盖恢复成功后：
//     - 外部归档中的任务强制禁用外查且清零 recovery_next_at_s；
//     - 目标实例原有 Q5 jm_dedup_facts 继续保留不丢失；
//     - MaintenanceEpoch 再次严格递增。
func TestOpsP6_OverwriteRestoreFailureRollbackPreservesSafetyRecoveryAndDedupFactsAndBumpsEpoch(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p6-rb", "admin-src-rb", "0.9.1", nil)
	dst := newTestLogicInstance(t, "dst-p6-rb", "admin-dst-rb", "0.9.1", nil)

	nowS := time.Now().UTC().Unix()

	// 源实例数据（待覆盖导入的外部归档）。
	srcRecovery := `{"v":1,"mode":"vivify_task","capability":"vivify_poll","task_ids":["src_external_id"],"complete":true}`
	if err := src.store.DB().Create(&storage.ImageTaskRow{
		TaskID:          "imgtask_from_src_backup",
		CallerKind:      "api_key",
		CallerID:        "key_src",
		Operation:       "generate",
		ChannelID:       "vivify",
		LineID:          "vivify",
		Model:           "vivify-1",
		Status:          "pending_verification",
		SavedImagesJSON: "[]",
		ErrorMessage:    "src pending",
		RecoveryJSON:    storage.JSONText(srcRecovery),
		RecoveryNextAtS: nowS + 300,
		Version:         1,
		CreatedAtS:      nowS - 500,
		UpdatedAtS:      nowS - 490,
	}).Error; err != nil {
		t.Fatalf("seed src task: %v", err)
	}

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "0.9.1",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup src: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	// 目标实例预置：待核验任务（含有效回查凭据与非零 recovery_next_at_s）+ 独立 Q5 jm_dedup_facts 事实。
	dstOrigRecovery := `{"v":1,"mode":"igly_queued","capability":"igly_poll","provider_base_url_hash":"dst_base_hash","account_subject_hash":"dst_sub_hash","task_ids":["igly_orig_1","igly_orig_2"],"complete":true,"external_attempts":3}`
	dstOrigNextAt := int64(1800000123)
	if err := dst.store.DB().Create(&storage.ImageTaskRow{
		TaskID:          "imgtask_dst_original",
		CallerKind:      "api_key",
		CallerID:        "key_dst",
		Operation:       "generate",
		ChannelID:       "igly",
		LineID:          "igly",
		Model:           "igly-1",
		RequestedCount:  2,
		Status:          "pending_verification",
		SavedImagesJSON: "[]",
		ErrorMessage:    "dst pending",
		RecoveryJSON:    storage.JSONText(dstOrigRecovery),
		RecoveryNextAtS: dstOrigNextAt,
		Version:         5,
		CreatedAtS:      nowS - 60,
		UpdatedAtS:      nowS - 10,
	}).Error; err != nil {
		t.Fatalf("seed dst original task: %v", err)
	}
	q5Scope := storage.HashKeySHA256("api_key|key_dst|idem_q5_keep")
	if err := dst.store.DB().Create(&storage.DedupFactRow{
		TaskID:          "imgtask_q5_dedup_only",
		ScopeHash:       &q5Scope,
		SettleKey:       "img-imgtask_q5_dedup_only",
		CallerKind:      "api_key",
		CallerID:        "key_dst",
		IdempotencyKey:  "idem_q5_keep",
		ChannelID:       "vivify",
		Model:           "vivify-1",
		Operation:       "generate",
		Status:          "pending_verification",
		OutboundCount:   1,
		UsageSettled:    false,
		SavedImagesJSON: "[]",
		ErrorCode:       "verification_pending",
		ErrorMessage:    "q5 must survive overwrite and rollback",
		CreatedAtS:      nowS - 30,
		UpdatedAtS:      nowS - 5,
	}).Error; err != nil {
		t.Fatalf("seed dst q5 dedup fact: %v", err)
	}

	prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        archivePath,
		Store:              dst.store,
		ExpectedAppVersion: "0.9.1",
		StagingBaseDir:     dst.dataDir,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive: %v", err)
	}

	// 1. 注入 SQL 切换后失败，触发内部安全快照回滚。
	epochBeforeRollback := dst.store.MaintenanceEpoch()
	injected := errors.New("injected post-sql failure")
	_, rbErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		ExpectedAppVersion:    "0.9.1",
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
		TestFailAfterSQLSwitch: func() error {
			return injected
		},
	})
	if !errors.Is(rbErr, injected) {
		t.Fatalf("expected injected error after clean rollback, got %v", rbErr)
	}
	if dst.store.IsMaintenance() {
		t.Fatal("store must exit maintenance after verified rollback")
	}
	epochAfterRollback := dst.store.MaintenanceEpoch()
	if epochAfterRollback <= epochBeforeRollback {
		t.Fatalf("MaintenanceEpoch must advance across rollback: before=%d after=%d", epochBeforeRollback, epochAfterRollback)
	}

	// 核验内部安全快照回滚原样保留了 recovery_json 与 recovery_next_at_s！
	var rolledBackTask storage.ImageTaskRow
	if err := dst.store.DB().Where("task_id = ?", "imgtask_dst_original").First(&rolledBackTask).Error; err != nil {
		t.Fatalf("query rolled back original task: %v", err)
	}
	if string(rolledBackTask.RecoveryJSON) != dstOrigRecovery || rolledBackTask.RecoveryNextAtS != dstOrigNextAt {
		t.Fatalf("internal safety rollback must preserve recovery state verbatim: got json=%q next=%d, want json=%q next=%d",
			rolledBackTask.RecoveryJSON, rolledBackTask.RecoveryNextAtS, dstOrigRecovery, dstOrigNextAt)
	}

	// 核验独立 Q5 jm_dedup_facts 完好保留。
	var q5Fact storage.DedupFactRow
	if err := dst.store.DB().Where("task_id = ?", "imgtask_q5_dedup_only").First(&q5Fact).Error; err != nil {
		t.Fatalf("Q5 dedup fact lost after rollback: %v", err)
	}
	if q5Fact.Status != "pending_verification" || q5Fact.IdempotencyKey != "idem_q5_keep" {
		t.Fatalf("Q5 dedup fact corrupted after rollback: %+v", q5Fact)
	}

	// 2. 再次正常执行覆盖恢复成功：验证外部任务禁外查、Q5 dedup 事实保留、MaintenanceEpoch 再次递增。
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		ExpectedAppVersion:    "0.9.1",
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
	}); err != nil {
		t.Fatalf("overwrite RestoreLogicArchive failed: %v", err)
	}
	if dst.store.MaintenanceEpoch() <= epochAfterRollback {
		t.Fatalf("MaintenanceEpoch must advance on overwrite restore: before=%d after=%d", epochAfterRollback, dst.store.MaintenanceEpoch())
	}

	var importedSrc storage.ImageTaskRow
	if err := dst.store.DB().Where("task_id = ?", "imgtask_from_src_backup").First(&importedSrc).Error; err != nil {
		t.Fatalf("query imported src task: %v", err)
	}
	if importedSrc.RecoveryNextAtS != 0 || string(importedSrc.RecoveryJSON) != importedBackupDisabledRecoveryJSON {
		t.Fatalf("overwrite imported task must disable external recovery: json=%q next=%d", importedSrc.RecoveryJSON, importedSrc.RecoveryNextAtS)
	}

	// Q5 防重事实（原孤立事实 + 原目标可见任务收割出的事实）在覆盖恢复后继续保留。
	var q5AfterOverwrite storage.DedupFactRow
	if err := dst.store.DB().Where("task_id = ?", "imgtask_q5_dedup_only").First(&q5AfterOverwrite).Error; err != nil {
		t.Fatalf("Q5 dedup fact lost after overwrite restore: %v", err)
	}
	var harvestedOrig storage.DedupFactRow
	if err := dst.store.DB().Where("task_id = ?", "imgtask_dst_original").First(&harvestedOrig).Error; err != nil {
		t.Fatalf("target pre-overwrite pending task must be preserved in jm_dedup_facts: %v", err)
	}
}

// TestOpsP6_AbortBeforeSwitchResumesWorkersAfterMaintenanceClearedAndRespectsLockedState 验证：
//  1. 非锁定态在 SQL 切换前中止（如第 5 步安全快照失败或第 4 步暂停工作器超时）时，
//     abortBeforeSwitch 必须先清除恢复状态并解除维护模式，再调用 ResumeMediaWorkers，
//     避免上层 IsMaintenance() 守卫（sql_wiring.go:943）将 3 个后台工作器永久锁死在暂停态；
//  2. 实例原本已处于维护锁定态（preserveLockOnFailure == true）时触发切换前中止，
//     必须保持维护锁定并绝不调用 ResumeMediaWorkers。
func TestOpsP6_AbortBeforeSwitchResumesWorkersAfterMaintenanceClearedAndRespectsLockedState(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p6-abort", "admin-src-abort", "0.9.1", nil)

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "0.9.1",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup src: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	seedNonBlankTarget := func(t *testing.T, inst *testLogicInstance) {
		t.Helper()
		nowS := time.Now().UTC().Unix()
		if err := inst.store.DB().Create(&storage.ImageTaskRow{
			TaskID:          "imgtask_target_nonblank",
			CallerKind:      "api_key",
			CallerID:        "key_t",
			Operation:       "generate",
			ChannelID:       "chatgpt",
			LineID:          "web",
			Model:           "gpt-image-2.6",
			Status:          "succeeded",
			SavedImagesJSON: "[]",
			ErrorMessage:    "",
			Version:         1,
			CreatedAtS:      nowS - 10,
			UpdatedAtS:      nowS,
		}).Error; err != nil {
			t.Fatalf("seed nonblank target task: %v", err)
		}
	}

	t.Run("unlocked_abort_at_safety_snapshot_clears_maintenance_before_resuming_workers", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-abort-snap", "admin-dst-1", "0.9.1", nil)
		seedNonBlankTarget(t, dst)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		workersPaused := false
		workersActive := true
		resumeCalls := 0
		maintenanceAtResume := true
		logsResumed := false

		_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             "", // 第 5 步缺 backup_dir 确定性触发 abortBeforeSwitch
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseMediaWorkers: func(context.Context) error {
					workersPaused = true
					workersActive = false
					return nil
				},
				ResumeMediaWorkers: func(context.Context) error {
					resumeCalls++
					maintenanceAtResume = dst.store.IsMaintenance()
					// 与 sql_wiring.go:943 保持一致的真实守卫语义：维护态下直接跳过恢复。
					if dst.store.IsMaintenance() {
						return nil
					}
					workersActive = true
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error {
					return nil
				},
				ResumeLogs: func(context.Context) error {
					logsResumed = true
					return nil
				},
			},
		})
		if !errors.Is(restoreErr, ErrSafetySnapshotFailed) {
			t.Fatalf("restore error = %v, want ErrSafetySnapshotFailed", restoreErr)
		}
		if !workersPaused {
			t.Fatal("expected PauseMediaWorkers to be invoked before abort")
		}
		if resumeCalls != 1 {
			t.Fatalf("ResumeMediaWorkers calls = %d, want 1", resumeCalls)
		}
		if maintenanceAtResume {
			t.Fatal("store.IsMaintenance() was still true when ResumeMediaWorkers was invoked")
		}
		if !workersActive {
			t.Fatal("media workers remained stuck paused after abortBeforeSwitch")
		}
		if !logsResumed {
			t.Fatal("expected ResumeLogs to be invoked on abortBeforeSwitch")
		}
		if dst.store.IsMaintenance() {
			t.Fatal("store must not remain in maintenance after unlocked abortBeforeSwitch")
		}
		st, err := dst.store.ReadRestoreState(ctx)
		if err != nil {
			t.Fatalf("ReadRestoreState: %v", err)
		}
		if st.State != storage.RestoreStateIdle {
			t.Fatalf("restore_state = %q, want %q", st.State, storage.RestoreStateIdle)
		}
	})

	t.Run("unlocked_abort_on_pause_media_timeout_resumes_workers_after_clearing_maintenance", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-abort-drain", "admin-dst-2", "0.9.1", nil)
		seedNonBlankTarget(t, dst)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		workersActive := true
		resumeCalls := 0
		maintenanceAtResume := true

		_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseMediaWorkers: func(context.Context) error {
					workersActive = false
					return errors.New("sync worker drain timeout")
				},
				ResumeMediaWorkers: func(context.Context) error {
					resumeCalls++
					maintenanceAtResume = dst.store.IsMaintenance()
					if dst.store.IsMaintenance() {
						return nil
					}
					workersActive = true
					return nil
				},
			},
		})
		if !errors.Is(restoreErr, ErrDrainTimeout) {
			t.Fatalf("restore error = %v, want ErrDrainTimeout", restoreErr)
		}
		if resumeCalls != 1 || maintenanceAtResume || !workersActive {
			t.Fatalf("expected ResumeMediaWorkers after maintenance cleared: calls=%d maintAtResume=%v active=%v",
				resumeCalls, maintenanceAtResume, workersActive)
		}
		if dst.store.IsMaintenance() {
			t.Fatal("store must exit maintenance after unlocked drain abort")
		}
	})

	t.Run("preserve_lock_on_failure_never_resumes_workers_and_keeps_maintenance_locked", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-abort-locked", "admin-dst-3", "0.9.1", nil)
		seedNonBlankTarget(t, dst)

		// 模拟目标实例原本就因上次失败处于 rollback_failed + 维护锁定态。
		nowMs := time.Now().UTC().UnixMilli()
		lockedRow := storage.RestoreStateRow{
			RestoreID:          "prior-failed-restore",
			State:              storage.RestoreStateRollbackFailed,
			ArchiveSHA256:      "prior-sha",
			SafetySnapshotPath: "/tmp/prior-safety.zip",
			StartedAtMs:        nowMs - 5000,
			UpdatedAtMs:        nowMs,
		}
		if err := persistRestoreState(ctx, dst.dataDir, dst.store, lockedRow); err != nil {
			t.Fatalf("seed prior locked restore state: %v", err)
		}
		dst.store.SetMaintenance(true, "restore_rollback_failed")

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		workersPaused := false
		workersActive := false
		resumeCalls := 0
		logsResumeCalls := 0

		_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseMediaWorkers: func(context.Context) error {
					workersPaused = true
					workersActive = false
					return nil
				},
				ResumeMediaWorkers: func(context.Context) error {
					resumeCalls++
					workersActive = true
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error {
					return errors.New("log drain timeout while locked")
				},
				ResumeLogs: func(context.Context) error {
					logsResumeCalls++
					return nil
				},
			},
		})
		if !errors.Is(restoreErr, ErrDrainTimeout) {
			t.Fatalf("restore error = %v, want ErrDrainTimeout", restoreErr)
		}
		if !workersPaused {
			t.Fatal("expected PauseMediaWorkers to run before log drain failure")
		}
		if resumeCalls != 0 || workersActive {
			t.Fatalf("preserveLockOnFailure must never resume media workers: calls=%d active=%v", resumeCalls, workersActive)
		}
		if logsResumeCalls != 0 {
			t.Fatalf("preserveLockOnFailure must never resume logs (symmetric with rollbackAfterSwitch): calls=%d", logsResumeCalls)
		}
		if !dst.store.IsMaintenance() {
			t.Fatal("store must stay in maintenance when preserveLockOnFailure is true")
		}
		st, err := dst.store.ReadRestoreState(ctx)
		if err != nil {
			t.Fatalf("ReadRestoreState: %v", err)
		}
		if st.State != storage.RestoreStateRollbackFailed {
			t.Fatalf("restore_state = %q, want %q", st.State, storage.RestoreStateRollbackFailed)
		}
	})

	t.Run("unlocked_abort_on_pause_logs_timeout_resumes_logs_and_workers_after_clearing_maintenance", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-abort-logs-timeout", "admin-dst-4", "0.9.1", nil)
		seedNonBlankTarget(t, dst)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		logsResumeCalls := 0
		logsMaintAtResume := true
		mediaResumeCalls := 0
		mediaMaintAtResume := true

		_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseMediaWorkers: func(context.Context) error { return nil },
				ResumeMediaWorkers: func(context.Context) error {
					mediaResumeCalls++
					mediaMaintAtResume = dst.store.IsMaintenance()
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error {
					return errors.New("async log drain timeout")
				},
				ResumeLogs: func(context.Context) error {
					logsResumeCalls++
					logsMaintAtResume = dst.store.IsMaintenance()
					return nil
				},
			},
		})
		if !errors.Is(restoreErr, ErrDrainTimeout) {
			t.Fatalf("restore error = %v, want ErrDrainTimeout", restoreErr)
		}
		if logsResumeCalls != 1 || logsMaintAtResume {
			t.Fatalf("expected ResumeLogs once after maintenance cleared: calls=%d maintAtResume=%v", logsResumeCalls, logsMaintAtResume)
		}
		if mediaResumeCalls != 1 || mediaMaintAtResume {
			t.Fatalf("expected ResumeMediaWorkers once after maintenance cleared: calls=%d maintAtResume=%v", mediaResumeCalls, mediaMaintAtResume)
		}
		if dst.store.IsMaintenance() {
			t.Fatal("store must exit maintenance after unlocked log drain abort")
		}
	})

	t.Run("abort_before_switch_clear_restore_state_error_keeps_lock_and_skips_resume", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-abort-clear-err", "admin-dst-5", "0.9.1", nil)
		seedNonBlankTarget(t, dst)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		logsResumeCalls := 0
		mediaResumeCalls := 0
		markerPath := filepath.Join(dst.dataDir, RestoreStateFileName)

		_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseMediaWorkers: func(context.Context) error { return nil },
				ResumeMediaWorkers: func(context.Context) error {
					mediaResumeCalls++
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error {
					// 将本地标记替换为非空目录，确定性导致 clearRestoreState 中的 os.Remove 失败。
					_ = os.Remove(markerPath)
					if mkErr := os.MkdirAll(filepath.Join(markerPath, "blocker"), 0o755); mkErr != nil {
						t.Fatalf("replace marker with non-empty dir: %v", mkErr)
					}
					return errors.New("log drain timeout")
				},
				ResumeLogs: func(context.Context) error {
					logsResumeCalls++
					return nil
				},
			},
		})
		if !errors.Is(restoreErr, ErrRollbackFailed) || !errors.Is(restoreErr, ErrDrainTimeout) {
			t.Fatalf("restore error = %v, want ErrRollbackFailed wrapping ErrDrainTimeout", restoreErr)
		}
		if !dst.store.IsMaintenance() {
			t.Fatal("store must stay locked in maintenance when clearRestoreState fails in abortBeforeSwitch")
		}
		if logsResumeCalls != 0 || mediaResumeCalls != 0 {
			t.Fatalf("must not resume logs or media workers when clearRestoreState fails: logs=%d media=%d", logsResumeCalls, mediaResumeCalls)
		}
		st, err := dst.store.ReadRestoreState(ctx)
		if err != nil {
			t.Fatalf("ReadRestoreState: %v", err)
		}
		if st.State != storage.RestoreStateRollbackFailed {
			t.Fatalf("restore_state = %q, want %q", st.State, storage.RestoreStateRollbackFailed)
		}
		if blocked, state, _, _ := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); !blocked || state != storage.RestoreStateRollbackFailed {
			t.Fatalf("CheckPendingRestoreOnStartup(with unreadable marker) = (blocked=%v, state=%q), want (true, rollback_failed)", blocked, state)
		}
		// 即使手工移走损坏标记目录，DB 中的 rollback_failed 仍持续阻断重启放行。
		_ = os.RemoveAll(markerPath)
		if blocked, state, _, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); err != nil || !blocked || state != storage.RestoreStateRollbackFailed {
			t.Fatalf("CheckPendingRestoreOnStartup(db lock after marker removed) = (blocked=%v, state=%q, err=%v), want (true, rollback_failed, nil)", blocked, state, err)
		}
	})

	t.Run("rollback_after_switch_clear_restore_state_error_keeps_lock_and_skips_resume", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-p6-rb-clear-err", "admin-dst-6", "0.9.1", nil)
		seedNonBlankTarget(t, dst)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		logsResumeCalls := 0
		mediaResumeCalls := 0
		markerPath := filepath.Join(dst.dataDir, RestoreStateFileName)
		injected := errors.New("injected post-sql failure")

		_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "0.9.1",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			TestFailAfterSQLSwitch: func() error {
				_ = os.Remove(markerPath)
				if mkErr := os.MkdirAll(filepath.Join(markerPath, "blocker"), 0o755); mkErr != nil {
					t.Fatalf("replace marker with non-empty dir: %v", mkErr)
				}
				return injected
			},
			Hooks: LogicRestoreHooks{
				PauseMediaWorkers: func(context.Context) error { return nil },
				ResumeMediaWorkers: func(context.Context) error {
					mediaResumeCalls++
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error { return nil },
				ResumeLogs: func(context.Context) error {
					logsResumeCalls++
					return nil
				},
			},
		})
		if !errors.Is(restoreErr, ErrRollbackFailed) || !errors.Is(restoreErr, injected) {
			t.Fatalf("restore error = %v, want ErrRollbackFailed wrapping injected error", restoreErr)
		}
		if !dst.store.IsMaintenance() {
			t.Fatal("store must stay locked in maintenance when clearRestoreState fails in rollbackAfterSwitch")
		}
		if logsResumeCalls != 0 || mediaResumeCalls != 0 {
			t.Fatalf("must not resume logs or media workers when clearRestoreState fails: logs=%d media=%d", logsResumeCalls, mediaResumeCalls)
		}
		st, err := dst.store.ReadRestoreState(ctx)
		if err != nil {
			t.Fatalf("ReadRestoreState: %v", err)
		}
		if st.State != storage.RestoreStateRollbackFailed {
			t.Fatalf("restore_state = %q, want %q", st.State, storage.RestoreStateRollbackFailed)
		}
	})
}

// TestOpsP6_SanitizeImportedImageTaskRecoveryClearsTerminalRows 验证 A-N3：
// 已终态行（succeeded / failed）在普通导入时直接将 recovery_json 置空串且清零 recovery_next_at_s，
// 非终态非空行则替换为最小禁用外查结构。
func TestOpsP6_SanitizeImportedImageTaskRecoveryClearsTerminalRows(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p6-term-san", "admin-src-ts", "0.9.1", nil)
	dst := newTestLogicInstance(t, "dst-p6-term-san", "admin-dst-ts", "0.9.1", nil)

	nowS := time.Now().UTC().Unix()
	staleRecovery := `{"v":1,"mode":"vivify_task","capability":"vivify_poll","task_ids":["stale_1"],"complete":true}`
	rows := []storage.ImageTaskRow{
		{
			TaskID:          "imgtask_succeeded_with_recovery",
			CallerKind:      "api_key",
			CallerID:        "key_1",
			Operation:       "generate",
			ChannelID:       "vivify",
			LineID:          "vivify",
			Model:           "vivify-1",
			Status:          "succeeded",
			UsageRecorded:   true,
			SavedImagesJSON: "[]",
			ErrorMessage:    "",
			RecoveryJSON:    storage.JSONText(staleRecovery),
			RecoveryNextAtS: nowS + 100,
			Version:         2,
			CreatedAtS:      nowS - 20,
			UpdatedAtS:      nowS,
		},
		{
			TaskID:          "imgtask_failed_with_recovery",
			CallerKind:      "api_key",
			CallerID:        "key_1",
			Operation:       "generate",
			ChannelID:       "igly",
			LineID:          "igly",
			Model:           "igly-1",
			Status:          "failed",
			SavedImagesJSON: "[]",
			ErrorMessage:    "upstream failed",
			RecoveryJSON:    storage.JSONText(staleRecovery),
			RecoveryNextAtS: nowS + 200,
			Version:         2,
			CreatedAtS:      nowS - 15,
			UpdatedAtS:      nowS,
		},
		{
			TaskID:          "imgtask_result_saved_with_recovery",
			CallerKind:      "api_key",
			CallerID:        "key_1",
			Operation:       "generate",
			ChannelID:       "vivify",
			LineID:          "vivify",
			Model:           "vivify-1",
			Status:          "result_saved",
			SavedImagesJSON: "[]",
			ErrorMessage:    "",
			RecoveryJSON:    storage.JSONText(staleRecovery),
			RecoveryNextAtS: nowS + 300,
			Version:         2,
			CreatedAtS:      nowS - 10,
			UpdatedAtS:      nowS,
		},
	}
	for _, r := range rows {
		if err := src.store.DB().Create(&r).Error; err != nil {
			t.Fatalf("seed %s: %v", r.TaskID, err)
		}
	}

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "0.9.1",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)
	prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        archivePath,
		Store:              dst.store,
		ExpectedAppVersion: "0.9.1",
		StagingBaseDir:     dst.dataDir,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive: %v", err)
	}
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		ExpectedAppVersion:    "0.9.1",
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
	}); err != nil {
		t.Fatalf("RestoreLogicArchive: %v", err)
	}

	for _, id := range []string{"imgtask_succeeded_with_recovery", "imgtask_failed_with_recovery"} {
		var got storage.ImageTaskRow
		if err := dst.store.DB().Where("task_id = ?", id).First(&got).Error; err != nil {
			t.Fatalf("query %s: %v", id, err)
		}
		if got.RecoveryNextAtS != 0 || got.RecoveryJSON != "" {
			t.Fatalf("terminal task %s expected empty recovery_json and 0 next_at, got json=%q next=%d", id, got.RecoveryJSON, got.RecoveryNextAtS)
		}
	}

	var nonTerm storage.ImageTaskRow
	if err := dst.store.DB().Where("task_id = ?", "imgtask_result_saved_with_recovery").First(&nonTerm).Error; err != nil {
		t.Fatalf("query result_saved task: %v", err)
	}
	if nonTerm.RecoveryNextAtS != 0 || string(nonTerm.RecoveryJSON) != importedBackupDisabledRecoveryJSON {
		t.Fatalf("non-terminal task expected disabled recovery JSON and 0 next_at, got json=%q next=%d", nonTerm.RecoveryJSON, nonTerm.RecoveryNextAtS)
	}
}

func readExportedImageTasksFromZip(t *testing.T, zipPath string) map[string]storage.ImageTaskRow {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open zip %s: %v", zipPath, err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.Name != "tables/image_tasks.ndjson" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		out := make(map[string]storage.ImageTaskRow)
		sc := bufio.NewScanner(rc)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var r storage.ImageTaskRow
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatalf("unmarshal exported image_tasks line: %v", err)
			}
			out[r.TaskID] = r
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Fatalf("tables/image_tasks.ndjson not found in %s", zipPath)
	return nil
}

// buildSyntheticLogicArchive 构造指定 schema_version 且可选包含 media_sync_jobs 的合成 jovemage-v3 逻辑归档。
func buildSyntheticLogicArchive(
	t *testing.T,
	dir string,
	schemaVersion int,
	includeMediaSyncJobs bool,
	tableContents map[string]string,
) string {
	t.Helper()
	path := filepath.Join(dir, "synthetic-v"+jsonInt(int64(schemaVersion))+".zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	now := time.Now().UTC()

	var entries []ManifestEntry
	domainCounts := make(map[string]int64)

	addEntry := func(name string, content []byte) {
		sum := sha256.Sum256(content)
		entries = append(entries, ManifestEntry{
			Name:   name,
			Size:   int64(len(content)),
			SHA256: hex.EncodeToString(sum[:]),
		})
		if err := writeZIPFile(zw, name, content, now); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}

	addEntry(logicBusinessSettingsEntry, []byte("{}\n"))
	for _, tk := range logicTableOrder {
		if tk == "media_sync_jobs" && !includeMediaSyncJobs {
			continue
		}
		body := tableContents[tk]
		addEntry("tables/"+tk+".ndjson", []byte(body))
		var cnt int64
		for _, line := range strings.Split(body, "\n") {
			if strings.TrimSpace(line) != "" {
				cnt++
			}
		}
		domainCounts[tk] = cnt
	}

	manifest := LogicManifest{
		FormatVersion: LogicFormatVersion,
		BackupID:      "synthetic-backup",
		CreatedAt:     now.Format(time.RFC3339),
		AppVersion:    "0.9.1",
		SchemaVersion: schemaVersion,
		SourceBackend: storage.BackendSQLite,
		Mode:          LogicModeDataOnly,
		IncludeImages: false,
		DomainCounts:  domainCounts,
		Files:         entries,
	}
	manifestBytes, err := marshalLogicManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeZIPFile(zw, ManifestFileName, manifestBytes, now); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(bytes.TrimSpace(b))
}
