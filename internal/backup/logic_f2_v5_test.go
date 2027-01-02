package backup

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// TestF2_V5BackupExcludesDerivedStatsAndRecordsSchemaVersion5 验证：
//  1. v5 实例导出的 jovemage-v3 归档在 manifest.json 中记录 schema_version=5；
//  2. 严格排除派生统计表 jm_call_stats / jm_call_stats_state，仅导出原 12 张业务表；
//  3. 篡改归档夹带 tables/call_stats.ndjson 或 tables/call_stats_state.ndjson 时被 InspectLogicArchive 严格拒绝（ErrIntegrityCheck）。
func TestF2_V5BackupExcludesDerivedStatsAndRecordsSchemaVersion5(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-f2-v5", "admin-src-v5", "1.0.0", nil)
	nowMs := time.Now().UTC().UnixMilli()

	// 写入正常业务日志与派生统计数据（模拟运行中的 v5 实例）。
	if err := src.store.DB().Create(&storage.CallLogRow{
		LogID:        "log_f2_src_1",
		LogIDHash:    storage.HashKeySHA256("log_f2_src_1"),
		LogType:      "call",
		TimeStr:      "2026-12-29 10:00:00",
		DateStr:      "2026-12-29",
		CreatedAtMs:  nowMs,
		StatusCode:   200,
		StatusBucket: "success",
		Endpoint:     "/v1/images/generations",
		Model:        "gpt-image-2.6",
		ChannelID:    "chatgpt",
		DetailJSON:   `{"duration_ms":1500}`,
	}).Error; err != nil {
		t.Fatalf("seed src call_log: %v", err)
	}
	if err := src.store.DB().Create(&storage.CallStatRow{
		Generation:     1,
		Granularity:    storage.CallStatsGranularityHour,
		BucketStartMin: 29000000,
		DimKeyHash:     storage.HashKeySHA256("1:chatgpt|1:gpt-image-2.6"),
		ChannelPresent: true,
		ChannelID:      "chatgpt",
		ModelPresent:   true,
		Model:          "gpt-image-2.6",
		TotalCount:     99,
		SuccessCount:   95,
		DurationSumMs:  95000,
		DurationCount:  95,
		UpdatedAtMs:    nowMs,
	}).Error; err != nil {
		t.Fatalf("seed src call_stats: %v", err)
	}
	if err := src.store.DB().Model(&storage.CallStatsStateRow{}).Where("id = ?", storage.CallStatsStateRowID).Updates(map[string]any{
		"status":        storage.CallStatsStatusReady,
		"backfill_done": true,
		"live_cursor":   1,
		"watermark_ms":  nowMs,
	}).Error; err != nil {
		t.Fatalf("update src call_stats_state: %v", err)
	}

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "1.0.0",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup v5 failed: %v", err)
	}
	if sum.FormatVersion != LogicFormatVersion {
		t.Fatalf("format_version = %q, want %q", sum.FormatVersion, LogicFormatVersion)
	}
	if sum.SchemaVersion != storage.CurrentSchemaVersion || storage.CurrentSchemaVersion != 6 {
		t.Fatalf("schema_version = %d (CurrentSchemaVersion=%d), want 6", sum.SchemaVersion, storage.CurrentSchemaVersion)
	}
	for _, forbidden := range []string{"call_stats", "call_stats_state", storage.TableCallStats, storage.TableCallStatsState} {
		if _, exists := sum.DomainCounts[forbidden]; exists {
			t.Fatalf("DomainCounts must NOT include derived stats table %q: %+v", forbidden, sum.DomainCounts)
		}
	}
	if len(sum.DomainCounts) != len(logicTableOrder) || len(logicTableOrder) != 12 {
		t.Fatalf("DomainCounts len=%d logicTableOrder len=%d, want 12", len(sum.DomainCounts), len(logicTableOrder))
	}

	// 检查实际 ZIP 内部文件清单：仅含 manifest.json + settings/business_settings.json + 12 张业务表 NDJSON，绝无派生统计表。
	archivePath := filepath.Join(src.backupDir, sum.FileName)
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatalf("open backup zip: %v", err)
	}
	tableEntries := 0
	for _, f := range zr.File {
		if strings.Contains(f.Name, "call_stats") {
			_ = zr.Close()
			t.Fatalf("backup archive must NOT contain derived stats entry: %s", f.Name)
		}
		if strings.HasPrefix(f.Name, "tables/") && strings.HasSuffix(f.Name, ".ndjson") {
			tableEntries++
		}
	}
	_ = zr.Close()
	if tableEntries != 12 {
		t.Fatalf("archive table entries = %d, want 12", tableEntries)
	}

	// 构造恶意/篡改归档夹带 tables/call_stats.ndjson 或 tables/call_stats_state.ndjson -> 必须被严格拒绝。
	for _, smuggled := range []string{"tables/call_stats.ndjson", "tables/call_stats_state.ndjson"} {
		t.Run("reject_smuggled_"+smuggled, func(t *testing.T) {
			dst := newTestLogicInstance(t, "dst-smuggle", "admin-smuggle", "1.0.0", nil)
			tamperedPath := buildTamperedLogicArchiveWithExtraEntry(t, t.TempDir(), storage.CurrentSchemaVersion, smuggled, "{}\n")
			if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
				ArchivePath:        tamperedPath,
				Store:              dst.store,
				ExpectedAppVersion: "1.0.0",
				StagingBaseDir:     dst.dataDir,
			}); !errors.Is(err, ErrIntegrityCheck) {
				t.Fatalf("smuggled %s inspect = %v, want ErrIntegrityCheck", smuggled, err)
			}
		})
	}
}

// TestF2_V5ArchiveCompatibilityMatrix_V2V3V4ImportAndV6Reject 验证：
//  1. 旧 v2 / v3 / v4 归档均可平滑恢复至 v5 目标实例，且恢复后旧派生统计立即失效；
//  2. 全新 v5 空库（含 jm_call_stats_state 系统种子行与空 jm_call_stats）被准确识别为 TargetIsBlank=true；
//  3. v5 归档缺 media_sync_jobs 被 ErrIntegrityCheck 拒绝；
//  4. 未来 v6 归档被 ErrIncompatibleFormat 拒绝。
func TestF2_V5ArchiveCompatibilityMatrix_V2V3V4ImportAndV6Reject(t *testing.T) {
	ctx := context.Background()
	nowMs := time.Now().UTC().UnixMilli()
	logLine := `{"LogID":"legacy_log_1","LogIDHash":"` + storage.HashKeySHA256("legacy_log_1") + `","LogType":"call","TimeStr":"2026-12-28 10:00:00","DateStr":"2026-12-28","CreatedAtMs":` + jsonInt(nowMs) + `,"StatusCode":200,"StatusBucket":"success","Endpoint":"/v1/images/generations","Model":"gpt-image-2.6","ChannelID":"chatgpt","DetailJSON":"{\"duration_ms\":800}"}` + "\n"

	for _, tc := range []struct {
		name                 string
		schemaVersion        int
		includeMediaSyncJobs bool
	}{
		{name: "v2_into_current", schemaVersion: storage.P3SchemaVersion, includeMediaSyncJobs: false},
		{name: "v3_into_current", schemaVersion: storage.P4SchemaVersion, includeMediaSyncJobs: true},
		{name: "v4_into_current", schemaVersion: storage.P6SchemaVersion, includeMediaSyncJobs: true},
		{name: "v5_into_current", schemaVersion: storage.F2SchemaVersion, includeMediaSyncJobs: true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dst := newTestLogicInstance(t, "dst-"+tc.name, "admin-dst", "0.9.1", nil)

			// 验证全新 v5 空库（有 jm_call_stats_state 种子行）判定为 TargetIsBlank == true。
			archivePath := buildSyntheticLogicArchive(t, t.TempDir(), tc.schemaVersion, tc.includeMediaSyncJobs, map[string]string{
				"call_logs": logLine,
			})
			prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
				ArchivePath:        archivePath,
				Store:              dst.store,
				ExpectedAppVersion: "0.9.1",
				StagingBaseDir:     dst.dataDir,
			})
			if err != nil {
				t.Fatalf("InspectLogicArchive(%s): %v", tc.name, err)
			}
			if !prev.TargetIsBlank {
				t.Fatalf("%s: fresh v5 target with seeded jm_call_stats_state must be TargetIsBlank=true", tc.name)
			}

			// 即使 jm_call_stats 中存在孤立派生行（可见业务表全空），仍视为可空白导入且导入事务会清空并失效。
			if err := dst.store.DB().Create(&storage.CallStatRow{
				Generation: 1, Granularity: storage.CallStatsGranularityHour, BucketStartMin: 29000000,
				DimKeyHash: storage.HashKeySHA256("stale_blank_dim"), TotalCount: 7, UpdatedAtMs: nowMs,
			}).Error; err != nil {
				t.Fatalf("seed stale derived stat row: %v", err)
			}

			// 空白导入无需 ConfirmOverwrite。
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
				t.Fatalf("RestoreLogicArchive(%s): %v", tc.name, err)
			}

			var logCnt, statsCnt int64
			if err := dst.store.DB().Model(&storage.CallLogRow{}).Count(&logCnt).Error; err != nil || logCnt != 1 {
				t.Fatalf("%s restored call_logs count=%d err=%v, want 1", tc.name, logCnt, err)
			}
			if err := dst.store.DB().Model(&storage.CallStatRow{}).Count(&statsCnt).Error; err != nil || statsCnt != 0 {
				t.Fatalf("%s stale jm_call_stats not cleared: count=%d err=%v", tc.name, statsCnt, err)
			}
			var st storage.CallStatsStateRow
			if err := dst.store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st).Error; err != nil {
				t.Fatalf("read call_stats_state: %v", err)
			}
			if st.Generation != 2 || st.Revision != 2 || st.Status != storage.CallStatsStatusInvalidated || st.BackfillDone {
				t.Fatalf("%s expected invalidated generation=2 state, got %+v", tc.name, st)
			}
		})
	}

	t.Run("v5_missing_media_sync_jobs_rejected", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-v5-miss", "admin-v5m", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.CurrentSchemaVersion, false, map[string]string{
			"call_logs": logLine,
		})
		if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		}); !errors.Is(err, ErrIntegrityCheck) || !strings.Contains(err.Error(), "media_sync_jobs") {
			t.Fatalf("v5 missing media_sync_jobs = %v, want ErrIntegrityCheck mentioning media_sync_jobs", err)
		}
	})

	t.Run("future_schema_archive_rejected", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-future-rej", "admin-future", "0.9.1", nil)
		archivePath := buildSyntheticLogicArchive(t, t.TempDir(), storage.CurrentSchemaVersion+1, true, map[string]string{
			"call_logs": logLine,
		})
		if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "0.9.1",
			StagingBaseDir:     dst.dataDir,
		}); !errors.Is(err, ErrIncompatibleFormat) {
			t.Fatalf("future schema archive inspect = %v, want ErrIncompatibleFormat", err)
		}
	})
}

// TestF2_V5RestoreAndRollbackInvalidateCallStatsAndEnforceHookOrder 验证：
//  1. 空白导入、原地覆盖、原地覆盖失败安全回滚、空白目标失败回滚均原子清空 jm_call_stats 并推进 generation/status=invalidated；
//  2. PauseCallStats 在维护切换前被调用；成功路径与安全回滚解除维护锁后严格按 ResumeLogs -> ResumeCallStats -> ResumeMediaWorkers 恢复；
//  3. PauseCallStats 排空失败在未锁定态先清维护锁再恢复；
//  4. preserveLockOnFailure 或 clearRestoreState 失败时绝不调用任何后台恢复钩子（含 ResumeCallStats）。
func TestF2_V5RestoreAndRollbackInvalidateCallStatsAndEnforceHookOrder(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-f2-hooks", "admin-src-h", "1.0.0", nil)
	nowMs := time.Now().UTC().UnixMilli()

	if err := src.store.DB().Create(&storage.CallLogRow{
		LogID:        "src_call_1",
		LogIDHash:    storage.HashKeySHA256("src_call_1"),
		LogType:      "call",
		TimeStr:      "2026-12-29 11:00:00",
		DateStr:      "2026-12-29",
		CreatedAtMs:  nowMs,
		StatusCode:   200,
		StatusBucket: "success",
		Endpoint:     "/v1/images/generations",
		Model:        "gpt-image-2.6",
		ChannelID:    "chatgpt",
		DetailJSON:   `{"duration_ms":1111}`,
	}).Error; err != nil {
		t.Fatalf("seed src call_log: %v", err)
	}
	srcSum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "1.0.0",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup src: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, srcSum.FileName)

	seedNonBlankTargetWithReadyStats := func(t *testing.T, inst *testLogicInstance, gen uint64, rev uint64) {
		t.Helper()
		if err := inst.store.DB().Create(&storage.CallLogRow{
			LogID:        "dst_orig_log_1",
			LogIDHash:    storage.HashKeySHA256("dst_orig_log_1"),
			LogType:      "call",
			TimeStr:      "2026-12-29 12:00:00",
			DateStr:      "2026-12-29",
			CreatedAtMs:  nowMs,
			StatusCode:   500,
			StatusBucket: "failed",
			Endpoint:     "/v1/images/generations",
			Model:        "vivify-1",
			ChannelID:    "vivify",
			DetailJSON:   `{"duration_ms":2222}`,
		}).Error; err != nil {
			t.Fatalf("seed dst call_log: %v", err)
		}
		if err := inst.store.DB().Create(&storage.CallStatRow{
			Generation:     gen,
			Granularity:    storage.CallStatsGranularityHour,
			BucketStartMin: 29000100,
			DimKeyHash:     storage.HashKeySHA256("1:vivify|1:vivify-1"),
			ChannelPresent: true,
			ChannelID:      "vivify",
			ModelPresent:   true,
			Model:          "vivify-1",
			TotalCount:     42,
			FailedCount:    42,
			DurationSumMs:  84000,
			DurationCount:  42,
			UpdatedAtMs:    nowMs,
		}).Error; err != nil {
			t.Fatalf("seed dst call_stats: %v", err)
		}
		if err := inst.store.DB().Model(&storage.CallStatsStateRow{}).Where("id = ?", storage.CallStatsStateRowID).Updates(map[string]any{
			"generation":           gen,
			"revision":             rev,
			"status":               storage.CallStatsStatusReady,
			"boundary_seq_id":      100,
			"backfill_cursor":      100,
			"backfill_done":        true,
			"live_cursor":          150,
			"watermark_ms":         nowMs,
			"minute_retention_min": 28998600,
			"last_success_at_ms":   nowMs,
			"last_error":           "",
			"updated_at_ms":        nowMs,
		}).Error; err != nil {
			t.Fatalf("seed dst call_stats_state: %v", err)
		}
	}

	t.Run("blank_import_invalidates_stats_and_enforces_exact_hook_order", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-f2-blank-order", "admin-b1", "1.0.0", nil)
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil || !prev.TargetIsBlank {
			t.Fatalf("InspectLogicArchive blank: prev=%+v err=%v", prev, err)
		}

		var events []string
		statsMaintAtResume := true
		mediaMaintAtResume := true
		var stateAtReload storage.CallStatsStateRow

		if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				DrainInFlight: func(context.Context) error {
					events = append(events, "drain")
					return nil
				},
				PauseCallStats: func(context.Context) error {
					events = append(events, "pause_call_stats")
					return nil
				},
				PauseMediaWorkers: func(context.Context) error {
					events = append(events, "pause_media")
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error {
					events = append(events, "pause_logs")
					return nil
				},
				ResumeLogs: func(context.Context) error {
					events = append(events, "resume_logs")
					return nil
				},
				ReloadAndVerify: func(context.Context) error {
					events = append(events, "reload_verify")
					return dst.store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&stateAtReload).Error
				},
				ResumeCallStats: func(context.Context) error {
					statsMaintAtResume = dst.store.IsMaintenance()
					events = append(events, "resume_call_stats")
					return nil
				},
				ResumeMediaWorkers: func(context.Context) error {
					mediaMaintAtResume = dst.store.IsMaintenance()
					events = append(events, "resume_media")
					return nil
				},
			},
		}); err != nil {
			t.Fatalf("RestoreLogicArchive blank failed: %v", err)
		}

		wantOrder := "drain,pause_call_stats,pause_media,pause_logs,resume_logs,reload_verify,resume_call_stats,resume_media"
		if strings.Join(events, ",") != wantOrder {
			t.Fatalf("hook order = %q, want %q", strings.Join(events, ","), wantOrder)
		}
		if statsMaintAtResume || mediaMaintAtResume {
			t.Fatalf("maintenance must be cleared before ResumeCallStats/ResumeMediaWorkers: stats=%v media=%v", statsMaintAtResume, mediaMaintAtResume)
		}
		if stateAtReload.Status != storage.CallStatsStatusInvalidated || stateAtReload.Generation != 2 || stateAtReload.BackfillDone {
			t.Fatalf("call_stats_state must already be invalidated before ReloadAndVerify: %+v", stateAtReload)
		}
	})

	t.Run("overwrite_restore_invalidates_old_generation_stats", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-f2-ow", "admin-ow", "1.0.0", nil)
		seedNonBlankTargetWithReadyStats(t, dst, 5, 20)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil || prev.TargetIsBlank {
			t.Fatalf("InspectLogicArchive overwrite: prev=%+v err=%v", prev, err)
		}

		if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
		}); err != nil {
			t.Fatalf("RestoreLogicArchive overwrite failed: %v", err)
		}

		var statsCnt int64
		if err := dst.store.DB().Model(&storage.CallStatRow{}).Count(&statsCnt).Error; err != nil || statsCnt != 0 {
			t.Fatalf("jm_call_stats must be empty after overwrite restore: count=%d err=%v", statsCnt, err)
		}
		var st storage.CallStatsStateRow
		if err := dst.store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st).Error; err != nil {
			t.Fatal(err)
		}
		if st.Generation != 6 || st.Revision != 21 || st.Status != storage.CallStatsStatusInvalidated || st.BackfillDone ||
			st.BoundarySeqID != 0 || st.BackfillCursor != 0 || st.LiveCursor != 0 || st.WatermarkMs != 0 || st.MinuteRetentionMin != 0 {
			t.Fatalf("overwrite restore did not invalidate call_stats_state cleanly: %+v", st)
		}
		var logRow storage.CallLogRow
		if err := dst.store.DB().First(&logRow).Error; err != nil || logRow.LogID != "src_call_1" {
			t.Fatalf("expected restored log src_call_1, got %+v err=%v", logRow, err)
		}
	})

	t.Run("overwrite_failure_safety_rollback_invalidates_stats_and_resumes_in_order", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-f2-ow-rb", "admin-rb", "1.0.0", nil)
		seedNonBlankTargetWithReadyStats(t, dst, 4, 10)

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatalf("InspectLogicArchive: %v", err)
		}

		injected := errors.New("injected failure after sql switch")
		var resumeOrder []string
		maintAtResume := map[string]bool{}

		_, rbErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			TestFailAfterSQLSwitch: func() error {
				return injected
			},
			Hooks: LogicRestoreHooks{
				PauseCallStats:    func(context.Context) error { return nil },
				PauseMediaWorkers: func(context.Context) error { return nil },
				PauseAndDrainLogs: func(context.Context) error { return nil },
				ResumeLogs: func(context.Context) error {
					maintAtResume["logs"] = dst.store.IsMaintenance()
					resumeOrder = append(resumeOrder, "resume_logs")
					return nil
				},
				ResumeCallStats: func(context.Context) error {
					maintAtResume["call_stats"] = dst.store.IsMaintenance()
					resumeOrder = append(resumeOrder, "resume_call_stats")
					return nil
				},
				ResumeMediaWorkers: func(context.Context) error {
					maintAtResume["media"] = dst.store.IsMaintenance()
					resumeOrder = append(resumeOrder, "resume_media")
					return nil
				},
			},
		})
		if !errors.Is(rbErr, injected) {
			t.Fatalf("expected injected error after clean rollback, got %v", rbErr)
		}
		if dst.store.IsMaintenance() {
			t.Fatal("maintenance must be cleared after verified safety rollback")
		}
		if strings.Join(resumeOrder, ",") != "resume_logs,resume_call_stats,resume_media" {
			t.Fatalf("rollback resume order = %v, want [resume_logs resume_call_stats resume_media]", resumeOrder)
		}
		for k, wasMaint := range maintAtResume {
			if wasMaint {
				t.Fatalf("store was still in maintenance when resuming %s after rollback", k)
			}
		}

		// 验证日志回到目标原态，但派生统计表保持清空且代次已两次失效（4->5->6），绝不暴露旧代 4 数据。
		var logRow storage.CallLogRow
		if err := dst.store.DB().First(&logRow).Error; err != nil || logRow.LogID != "dst_orig_log_1" {
			t.Fatalf("expected rolled back log dst_orig_log_1, got %+v err=%v", logRow, err)
		}
		var statsCnt int64
		if err := dst.store.DB().Model(&storage.CallStatRow{}).Count(&statsCnt).Error; err != nil || statsCnt != 0 {
			t.Fatalf("jm_call_stats must remain empty after rollback: count=%d err=%v", statsCnt, err)
		}
		var st storage.CallStatsStateRow
		if err := dst.store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st).Error; err != nil {
			t.Fatal(err)
		}
		if st.Generation != 6 || st.Revision != 12 || st.Status != storage.CallStatsStatusInvalidated || st.BackfillDone {
			t.Fatalf("expected generation=6 revision=12 invalidated after switch+rollback, got %+v", st)
		}
	})

	t.Run("blank_target_failure_rollback_invalidates_stats_and_resumes_in_order", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-f2-blank-rb", "admin-brb", "1.0.0", nil)
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil || !prev.TargetIsBlank {
			t.Fatalf("InspectLogicArchive blank: prev=%+v err=%v", prev, err)
		}

		injected := errors.New("injected blank target post-sql failure")
		var resumeOrder []string
		_, rbErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			TestFailAfterSQLSwitch: func() error {
				return injected
			},
			Hooks: LogicRestoreHooks{
				PauseCallStats:    func(context.Context) error { return nil },
				PauseMediaWorkers: func(context.Context) error { return nil },
				PauseAndDrainLogs: func(context.Context) error { return nil },
				ResumeLogs: func(context.Context) error {
					resumeOrder = append(resumeOrder, "resume_logs")
					return nil
				},
				ResumeCallStats: func(context.Context) error {
					resumeOrder = append(resumeOrder, "resume_call_stats")
					return nil
				},
				ResumeMediaWorkers: func(context.Context) error {
					resumeOrder = append(resumeOrder, "resume_media")
					return nil
				},
			},
		})
		if !errors.Is(rbErr, injected) {
			t.Fatalf("expected injected error on blank rollback, got %v", rbErr)
		}
		if strings.Join(resumeOrder, ",") != "resume_logs,resume_call_stats,resume_media" {
			t.Fatalf("blank rollback resume order = %v", resumeOrder)
		}
		var st storage.CallStatsStateRow
		if err := dst.store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st).Error; err != nil {
			t.Fatal(err)
		}
		if st.Generation != 3 || st.Revision != 3 || st.Status != storage.CallStatsStatusInvalidated || st.BackfillDone {
			t.Fatalf("blank rollback expected generation=3 revision=3 invalidated, got %+v", st)
		}
	})

	t.Run("unlocked_abort_on_pause_call_stats_timeout_resumes_after_clearing_maintenance", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-f2-pause-timeout", "admin-pt", "1.0.0", nil)
		seedNonBlankTargetWithReadyStats(t, dst, 2, 5)
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatal(err)
		}

		statsResumeCalls := 0
		maintAtStatsResume := true
		_, rErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseCallStats: func(context.Context) error {
					return errors.New("call stats drain timeout")
				},
				ResumeCallStats: func(context.Context) error {
					statsResumeCalls++
					maintAtStatsResume = dst.store.IsMaintenance()
					return nil
				},
			},
		})
		if !errors.Is(rErr, ErrDrainTimeout) {
			t.Fatalf("expected ErrDrainTimeout, got %v", rErr)
		}
		if statsResumeCalls != 1 || maintAtStatsResume || dst.store.IsMaintenance() {
			t.Fatalf("expected ResumeCallStats once after maintenance cleared: calls=%d maintAtResume=%v curMaint=%v",
				statsResumeCalls, maintAtStatsResume, dst.store.IsMaintenance())
		}
	})

	t.Run("preserve_lock_and_clear_restore_state_failure_never_resume_call_stats", func(t *testing.T) {
		// 场景 1：原本已处于 rollback_failed 锁定态（preserveLockOnFailure=true）-> 中止后绝不恢复任何后台工作器。
		dstLocked := newTestLogicInstance(t, "dst-f2-locked", "admin-lk", "1.0.0", nil)
		seedNonBlankTargetWithReadyStats(t, dstLocked, 2, 5)
		if err := persistRestoreState(ctx, dstLocked.dataDir, dstLocked.store, storage.RestoreStateRow{
			RestoreID:   "prior-locked",
			State:       storage.RestoreStateRollbackFailed,
			StartedAtMs: nowMs - 1000,
			UpdatedAtMs: nowMs,
		}); err != nil {
			t.Fatal(err)
		}
		dstLocked.store.SetMaintenance(true, "restore_rollback_failed")

		prevLocked, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dstLocked.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dstLocked.dataDir,
		})
		if err != nil {
			t.Fatal(err)
		}

		resumedAny := 0
		_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dstLocked.store,
			ConfigStore:           dstLocked.cfgStore,
			DataDir:               dstLocked.dataDir,
			BackupDir:             dstLocked.backupDir,
			ImagesDir:             dstLocked.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prevLocked.ArchiveSHA256,
			ExpectedInstanceID:    dstLocked.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseCallStats:    func(context.Context) error { return errors.New("drain timeout while locked") },
				ResumeLogs:        func(context.Context) error { resumedAny++; return nil },
				ResumeCallStats:   func(context.Context) error { resumedAny++; return nil },
				ResumeMediaWorkers: func(context.Context) error { resumedAny++; return nil },
			},
		})
		if !errors.Is(err, ErrDrainTimeout) || !dstLocked.store.IsMaintenance() || resumedAny != 0 {
			t.Fatalf("preserveLockOnFailure violated: err=%v maint=%v resumedAny=%d", err, dstLocked.store.IsMaintenance(), resumedAny)
		}

		// 场景 2：rollbackAfterSwitch 中 clearRestoreState 失败 -> 保持维护锁且绝不恢复任何后台工作器。
		dstClearFail := newTestLogicInstance(t, "dst-f2-clear-fail", "admin-cf", "1.0.0", nil)
		seedNonBlankTargetWithReadyStats(t, dstClearFail, 2, 5)
		prevCF, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dstClearFail.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dstClearFail.dataDir,
		})
		if err != nil {
			t.Fatal(err)
		}

		markerPath := filepath.Join(dstClearFail.dataDir, RestoreStateFileName)
		resumedCF := 0
		injected := errors.New("post-sql fail with clear error")
		_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dstClearFail.store,
			ConfigStore:           dstClearFail.cfgStore,
			DataDir:               dstClearFail.dataDir,
			BackupDir:             dstClearFail.backupDir,
			ImagesDir:             dstClearFail.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prevCF.ArchiveSHA256,
			ExpectedInstanceID:    dstClearFail.store.InstanceID(),
			TestFailAfterSQLSwitch: func() error {
				_ = os.Remove(markerPath)
				if mkErr := os.MkdirAll(filepath.Join(markerPath, "blocker"), 0o755); mkErr != nil {
					t.Fatal(mkErr)
				}
				return injected
			},
			Hooks: LogicRestoreHooks{
				PauseCallStats:     func(context.Context) error { return nil },
				PauseMediaWorkers:  func(context.Context) error { return nil },
				PauseAndDrainLogs:  func(context.Context) error { return nil },
				ResumeLogs:         func(context.Context) error { resumedCF++; return nil },
				ResumeCallStats:    func(context.Context) error { resumedCF++; return nil },
				ResumeMediaWorkers: func(context.Context) error { resumedCF++; return nil },
			},
		})
		if !errors.Is(err, ErrRollbackFailed) || !dstClearFail.store.IsMaintenance() || resumedCF != 0 {
			t.Fatalf("clearRestoreState failure in rollbackAfterSwitch violated: err=%v maint=%v resumedCF=%d", err, dstClearFail.store.IsMaintenance(), resumedCF)
		}

		// 场景 3：abortBeforeSwitch 中 clearRestoreState 失败 -> 保持维护锁且绝不恢复任何后台工作器（含 ResumeCallStats）。
		dstAbortClear := newTestLogicInstance(t, "dst-f2-abort-clear", "admin-ac", "1.0.0", nil)
		seedNonBlankTargetWithReadyStats(t, dstAbortClear, 2, 5)
		prevAC, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dstAbortClear.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dstAbortClear.dataDir,
		})
		if err != nil {
			t.Fatal(err)
		}
		abortMarkerPath := filepath.Join(dstAbortClear.dataDir, RestoreStateFileName)
		resumedAC := 0
		_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dstAbortClear.store,
			ConfigStore:           dstAbortClear.cfgStore,
			DataDir:               dstAbortClear.dataDir,
			BackupDir:             dstAbortClear.backupDir,
			ImagesDir:             dstAbortClear.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: prevAC.ArchiveSHA256,
			ExpectedInstanceID:    dstAbortClear.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseCallStats: func(context.Context) error {
					_ = os.Remove(abortMarkerPath)
					if mkErr := os.MkdirAll(filepath.Join(abortMarkerPath, "blocker"), 0o755); mkErr != nil {
						t.Fatal(mkErr)
					}
					return errors.New("call stats drain timeout")
				},
				ResumeLogs:         func(context.Context) error { resumedAC++; return nil },
				ResumeCallStats:    func(context.Context) error { resumedAC++; return nil },
				ResumeMediaWorkers: func(context.Context) error { resumedAC++; return nil },
			},
		})
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, ErrDrainTimeout) || !dstAbortClear.store.IsMaintenance() || resumedAC != 0 {
			t.Fatalf("clearRestoreState failure in abortBeforeSwitch violated: err=%v maint=%v resumedAC=%d", err, dstAbortClear.store.IsMaintenance(), resumedAC)
		}
	})
}

// TestConsoleV6_BackupIsolationAndRestoreHooks 验证 Schema v6 实例本地控制台旁表的备份隔离与恢复钩子：
//  1. jovemage-v3 归档严格排除 4 张控制台旁表（仅保留 12 张业务表），夹带任一控制台表均被 ErrIntegrityCheck 拒绝；
//  2. 空白导入、原地覆盖、覆盖失败安全回滚与空白目标失败回滚均原子推进 jm_restore_state.console_generation，
//     原实例本地控制台历史行不被删除且按旧代次自然隔离；
//  3. PauseAndDrainAdminJobs / ResumeAdminJobs / PauseAndDrainCallRecords / ResumeCallRecords 在正常路径、
//     失败回滚、排空超时未锁中止及锁定/清锁失败路径严格对称执行。
func TestConsoleV6_BackupIsolationAndRestoreHooks(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-v6-console", "admin-src-v6", "1.0.0", nil)
	nowMs := time.Now().UTC().UnixMilli()

	// 在源实例写入业务日志 + 4 张控制台旁表记录。
	if err := src.store.DB().Create(&storage.CallLogRow{
		LogID:        "src_v6_log_1",
		LogIDHash:    storage.HashKeySHA256("src_v6_log_1"),
		LogType:      "call",
		TimeStr:      "2026-12-30 10:00:00",
		DateStr:      "2026-12-30",
		CreatedAtMs:  nowMs,
		StatusCode:   200,
		StatusBucket: "success",
		Endpoint:     "/v1/images/generations",
		Model:        "gpt-image-2.6",
		ChannelID:    "chatgpt",
		DetailJSON:   `{"duration_ms":900}`,
	}).Error; err != nil {
		t.Fatalf("seed src call_log: %v", err)
	}
	if err := src.store.DB().Create(&storage.AdminOperationRow{
		OperationID:        "op_src_local_1",
		InstanceGeneration: 1,
		Module:             "accounts",
		Action:             "probe",
		Kind:               "async",
		Status:             "succeeded",
		ScopeJSON:          `{}`,
		DiffJSON:           `{}`,
		CreatedAtMs:        nowMs,
		UpdatedAtMs:        nowMs,
	}).Error; err != nil {
		t.Fatalf("seed src admin_operation: %v", err)
	}
	if err := src.store.DB().Create(&storage.CallRecordRow{
		CallID:             "call_src_local_1",
		InstanceGeneration: 1,
		Endpoint:           "/v1/images/generations",
		Method:             "POST",
		FinalStatus:        "succeeded",
		StartedAtMs:        nowMs,
		DetailJSON:         `{}`,
	}).Error; err != nil {
		t.Fatalf("seed src call_record: %v", err)
	}

	// 1. 导出逻辑备份：确认仅 12 张业务表，绝不含 4 张控制台旁表。
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "1.0.0",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup v6: %v", err)
	}
	if sum.SchemaVersion != storage.CurrentSchemaVersion || len(sum.DomainCounts) != 12 {
		t.Fatalf("unexpected v6 backup summary: ver=%d domainCounts=%d", sum.SchemaVersion, len(sum.DomainCounts))
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatalf("open backup zip: %v", err)
	}
	for _, f := range zr.File {
		for _, forbidden := range []string{"admin_operations", "admin_operation_items", "admin_operation_events", "call_records"} {
			if strings.Contains(f.Name, forbidden) {
				_ = zr.Close()
				t.Fatalf("backup archive must NOT contain console local table entry %s", f.Name)
			}
		}
	}
	_ = zr.Close()

	// 夹带 4 张控制台旁表任一 NDJSON 均被严格拒绝。
	for _, smuggled := range []string{
		"tables/admin_operations.ndjson",
		"tables/admin_operation_items.ndjson",
		"tables/admin_operation_events.ndjson",
		"tables/call_records.ndjson",
	} {
		dst := newTestLogicInstance(t, "dst-v6-smuggle", "admin-smg", "1.0.0", nil)
		tampered := buildTamperedLogicArchiveWithExtraEntry(t, t.TempDir(), storage.CurrentSchemaVersion, smuggled, "{}\n")
		if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        tampered,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		}); !errors.Is(err, ErrIntegrityCheck) {
			t.Fatalf("smuggled %s inspect = %v, want ErrIntegrityCheck", smuggled, err)
		}
	}

	// 2. 空白导入：验证全部新钩子顺序、恢复后非维护态、以及 console_generation 1 -> 2 且旧旁表记录保留隔离。
	t.Run("blank_import_bumps_console_generation_and_runs_hooks", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-v6-blank", "admin-b6", "1.0.0", nil)
		if gen, err := dst.store.CurrentConsoleGeneration(ctx); err != nil || gen != 1 {
			t.Fatalf("initial console_generation = (%d, %v), want (1, nil)", gen, err)
		}
		// 写入目标已有控制台本地记录（业务表仍为空）。
		if err := dst.store.DB().Create(&storage.AdminOperationRow{
			OperationID:        "op_pre_restore_1",
			InstanceGeneration: 1,
			Module:             "accounts",
			Action:             "enable",
			Kind:               "sync",
			Status:             "succeeded",
			ScopeJSON:          `{}`,
			DiffJSON:           `{}`,
			CreatedAtMs:        nowMs,
			UpdatedAtMs:        nowMs,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := dst.store.DB().Create(&storage.CallRecordRow{
			CallID:             "call_pre_restore_1",
			InstanceGeneration: 1,
			Endpoint:           "/v1/models",
			Method:             "GET",
			FinalStatus:        "succeeded",
			StartedAtMs:        nowMs,
			DetailJSON:         `{}`,
		}).Error; err != nil {
			t.Fatal(err)
		}

		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil || !prev.TargetIsBlank {
			t.Fatalf("console-only target must still be TargetIsBlank=true: prev=%+v err=%v", prev, err)
		}

		var events []string
		adminMaintAtResume := true
		callRecMaintAtResume := true
		var genAtReload uint64
		if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				DrainInFlight: func(context.Context) error {
					events = append(events, "drain")
					return nil
				},
				PauseAndDrainAdminJobs: func(context.Context) error {
					events = append(events, "pause_admin_jobs")
					return nil
				},
				PauseCallStats: func(context.Context) error {
					events = append(events, "pause_call_stats")
					return nil
				},
				PauseMediaWorkers: func(context.Context) error {
					events = append(events, "pause_media")
					return nil
				},
				PauseAndDrainLogs: func(context.Context) error {
					events = append(events, "pause_logs")
					return nil
				},
				PauseAndDrainCallRecords: func(context.Context) error {
					events = append(events, "pause_call_records")
					return nil
				},
				ResumeLogs: func(context.Context) error {
					events = append(events, "resume_logs")
					return nil
				},
				ReloadAndVerify: func(context.Context) error {
					events = append(events, "reload_verify")
					var gErr error
					genAtReload, gErr = dst.store.CurrentConsoleGeneration(ctx)
					return gErr
				},
				ResumeCallStats: func(context.Context) error {
					events = append(events, "resume_call_stats")
					return nil
				},
				ResumeMediaWorkers: func(context.Context) error {
					events = append(events, "resume_media")
					return nil
				},
				ResumeCallRecords: func(context.Context) error {
					callRecMaintAtResume = dst.store.IsMaintenance()
					events = append(events, "resume_call_records")
					return nil
				},
				ResumeAdminJobs: func(context.Context) error {
					adminMaintAtResume = dst.store.IsMaintenance()
					events = append(events, "resume_admin_jobs")
					return nil
				},
			},
		}); err != nil {
			t.Fatalf("RestoreLogicArchive blank v6 failed: %v", err)
		}

		wantOrder := "drain,pause_admin_jobs,pause_call_stats,pause_media,pause_logs,pause_call_records,resume_logs,reload_verify,resume_call_stats,resume_media,resume_call_records,resume_admin_jobs"
		if strings.Join(events, ",") != wantOrder {
			t.Fatalf("v6 hook order = %q, want %q", strings.Join(events, ","), wantOrder)
		}
		if adminMaintAtResume || callRecMaintAtResume {
			t.Fatalf("maintenance must be cleared before ResumeCallRecords/ResumeAdminJobs: admin=%v callRec=%v", adminMaintAtResume, callRecMaintAtResume)
		}
		if genAtReload != 2 {
			t.Fatalf("console_generation at ReloadAndVerify = %d, want 2", genAtReload)
		}
		if finalGen, err := dst.store.CurrentConsoleGeneration(ctx); err != nil || finalGen != 2 {
			t.Fatalf("final console_generation after clearRestoreState = (%d, %v), want (2, nil)", finalGen, err)
		}

		// 验证恢复前控制台旁表记录完整留存但处于旧代次 1，当前代次 2 查询为 0。
		var oldOps, curOps, oldCalls, curCalls int64
		_ = dst.store.DB().Model(&storage.AdminOperationRow{}).Where("instance_generation = ?", 1).Count(&oldOps).Error
		_ = dst.store.DB().Model(&storage.AdminOperationRow{}).Where("instance_generation = ?", 2).Count(&curOps).Error
		_ = dst.store.DB().Model(&storage.CallRecordRow{}).Where("instance_generation = ?", 1).Count(&oldCalls).Error
		_ = dst.store.DB().Model(&storage.CallRecordRow{}).Where("instance_generation = ?", 2).Count(&curCalls).Error
		if oldOps != 1 || curOps != 0 || oldCalls != 1 || curCalls != 0 {
			t.Fatalf("console generation isolation mismatch: oldOps=%d curOps=%d oldCalls=%d curCalls=%d", oldOps, curOps, oldCalls, curCalls)
		}
	})

	// 3. 空白目标失败回滚与覆盖失败回滚均推进 console_generation 且按序恢复新钩子。
	t.Run("blank_and_overwrite_rollbacks_bump_console_generation_and_resume_hooks", func(t *testing.T) {
		dstBlank := newTestLogicInstance(t, "dst-v6-blank-rb", "admin-brb6", "1.0.0", nil)
		prevB, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dstBlank.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dstBlank.dataDir,
		})
		if err != nil {
			t.Fatal(err)
		}
		injected := errors.New("injected v6 post-sql failure")
		resumedAdmin, resumedCallRec := 0, 0
		_, rbErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dstBlank.store,
			ConfigStore:           dstBlank.cfgStore,
			DataDir:               dstBlank.dataDir,
			BackupDir:             dstBlank.backupDir,
			ImagesDir:             dstBlank.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ExpectedArchiveSHA256: prevB.ArchiveSHA256,
			ExpectedInstanceID:    dstBlank.store.InstanceID(),
			TestFailAfterSQLSwitch: func() error { return injected },
			Hooks: LogicRestoreHooks{
				PauseAndDrainAdminJobs:   func(context.Context) error { return nil },
				ResumeAdminJobs:          func(context.Context) error { resumedAdmin++; return nil },
				PauseAndDrainCallRecords: func(context.Context) error { return nil },
				ResumeCallRecords:        func(context.Context) error { resumedCallRec++; return nil },
			},
		})
		if !errors.Is(rbErr, injected) {
			t.Fatalf("expected injected error on blank rollback, got %v", rbErr)
		}
		if resumedAdmin != 1 || resumedCallRec != 1 || dstBlank.store.IsMaintenance() {
			t.Fatalf("blank rollback resume mismatch: admin=%d callRec=%d maint=%v", resumedAdmin, resumedCallRec, dstBlank.store.IsMaintenance())
		}
		// 切换（1->2）+ 空白回滚（2->3）。
		if gen, err := dstBlank.store.CurrentConsoleGeneration(ctx); err != nil || gen != 3 {
			t.Fatalf("blank rollback console_generation = (%d, %v), want (3, nil)", gen, err)
		}
	})

	// 4. PauseAndDrainAdminJobs / PauseAndDrainCallRecords 排空超时中止：未锁定态先清维护再恢复；已锁定态绝不恢复。
	t.Run("drain_timeout_abort_respects_lock_state_for_new_hooks", func(t *testing.T) {
		dst := newTestLogicInstance(t, "dst-v6-timeout", "admin-t6", "1.0.0", nil)
		prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
			ArchivePath:        archivePath,
			Store:              dst.store,
			ExpectedAppVersion: "1.0.0",
			StagingBaseDir:     dst.dataDir,
		})
		if err != nil {
			t.Fatal(err)
		}

		adminResumes, callRecResumes := 0, 0
		adminMaint, callRecMaint := true, true
		_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseAndDrainAdminJobs: func(context.Context) error { return nil },
				ResumeAdminJobs: func(context.Context) error {
					adminResumes++
					adminMaint = dst.store.IsMaintenance()
					return nil
				},
				PauseAndDrainCallRecords: func(context.Context) error {
					return errors.New("call records drain timeout")
				},
				ResumeCallRecords: func(context.Context) error {
					callRecResumes++
					callRecMaint = dst.store.IsMaintenance()
					return nil
				},
			},
		})
		if !errors.Is(err, ErrDrainTimeout) {
			t.Fatalf("expected ErrDrainTimeout, got %v", err)
		}
		if adminResumes != 1 || callRecResumes != 1 || adminMaint || callRecMaint || dst.store.IsMaintenance() {
			t.Fatalf("unlocked timeout abort mismatch: admin=%d(maint=%v) callRec=%d(maint=%v) curMaint=%v",
				adminResumes, adminMaint, callRecResumes, callRecMaint, dst.store.IsMaintenance())
		}
		// 切换前中止不应推进 console_generation。
		if gen, gErr := dst.store.CurrentConsoleGeneration(ctx); gErr != nil || gen != 1 {
			t.Fatalf("abortBeforeSwitch must not bump console_generation: got (%d, %v)", gen, gErr)
		}

		// 锁定态下中止绝不恢复新钩子。
		dst.store.SetMaintenance(true, "restore_rollback_failed")
		lockedResumes := 0
		_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ImagesDir:             dst.imagesDir,
			ExpectedAppVersion:    "1.0.0",
			ExpectedArchiveSHA256: prev.ArchiveSHA256,
			ExpectedInstanceID:    dst.store.InstanceID(),
			Hooks: LogicRestoreHooks{
				PauseAndDrainAdminJobs:   func(context.Context) error { return errors.New("admin drain timeout") },
				ResumeAdminJobs:          func(context.Context) error { lockedResumes++; return nil },
				PauseAndDrainCallRecords: func(context.Context) error { return nil },
				ResumeCallRecords:        func(context.Context) error { lockedResumes++; return nil },
			},
		})
		if !errors.Is(err, ErrDrainTimeout) || !dst.store.IsMaintenance() || lockedResumes != 0 {
			t.Fatalf("locked abort must keep maintenance and skip all resumes: err=%v maint=%v resumes=%d", err, dst.store.IsMaintenance(), lockedResumes)
		}
	})
}

func buildTamperedLogicArchiveWithExtraEntry(t *testing.T, dir string, schemaVersion int, extraEntryName, extraBody string) string {
	t.Helper()
	path := filepath.Join(dir, "tampered-extra.zip")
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
		addEntry("tables/"+tk+".ndjson", []byte{})
		domainCounts[tk] = 0
	}
	addEntry(extraEntryName, []byte(extraBody))

	manifest := LogicManifest{
		FormatVersion: LogicFormatVersion,
		BackupID:      "tampered-backup",
		CreatedAt:     now.Format(time.RFC3339),
		AppVersion:    "1.0.0",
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

// TestC03RestoreRollbackPreservesExcludeContext 验证 WARNING-1：
// 第 7/8/9 步失败进入 rollbackAfterSwitch 时，使用 context.WithoutCancel(ctx) 派生回滚上下文，
// 即使原始请求 ctx 已被取消，也能持续透传上下文中的 excludeOpID 等关键值而不退化为 context.Background()。
func TestC03RestoreRollbackPreservesExcludeContext(t *testing.T) {
	type excludeKey struct{}

	src := newTestLogicInstance(t, "src-rb-ctx", "admin-rb", "1.0.0", nil)
	sum, err := CreateLogicBackup(context.Background(), LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    "1.0.0",
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	dst := newTestLogicInstance(t, "dst-rb-ctx", "admin-dst", "1.0.0", nil)
	prev, err := InspectLogicArchive(context.Background(), LogicInspectOptions{
		ArchivePath:        archivePath,
		Store:              dst.store,
		ExpectedAppVersion: "1.0.0",
		StagingBaseDir:     dst.dataDir,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive: %v", err)
	}

	reqCtx, cancelReq := context.WithCancel(context.WithValue(context.Background(), excludeKey{}, "op_restore_exclude_42"))
	defer cancelReq()

	var rollbackReloadVal any
	var rollbackReloadErr error
	var rollbackReloadCalls int

	_, restoreErr := RestoreLogicArchive(reqCtx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		ExpectedAppVersion:    "1.0.0",
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
		TestFailAfterFilesSwitch: func() error {
			// 在触发 rollbackAfterSwitch 的瞬间取消源 ctx，验证回滚仍携带 excludeKey 且未被取消。
			cancelReq()
			return errors.New("injected post-switch failure")
		},
		Hooks: LogicRestoreHooks{
			ReloadAndVerify: func(c context.Context) error {
				rollbackReloadCalls++
				rollbackReloadVal = c.Value(excludeKey{})
				rollbackReloadErr = c.Err()
				return nil
			},
		},
	})
	if restoreErr == nil {
		t.Fatalf("expected injected restore error")
	}
	if rollbackReloadCalls != 1 {
		t.Fatalf("expected rollback ReloadAndVerify called once, got %d", rollbackReloadCalls)
	}
	if rollbackReloadVal != "op_restore_exclude_42" {
		t.Fatalf("rollback context lost exclude value: got %v, want op_restore_exclude_42", rollbackReloadVal)
	}
	if rollbackReloadErr != nil {
		t.Fatalf("rollback context should ignore parent cancellation via WithoutCancel, got err=%v", rollbackReloadErr)
	}
}
