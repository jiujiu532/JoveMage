package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
)

func TestP4LogicBackupRestorePreservesWebDAVBindingFirstVerifiedStagingAndSyncJobs(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p4", "admin-src-1", "0.9.1", nil)
	dst := newTestLogicInstance(t, "dst-p4", "admin-dst-2", "0.9.1", nil)

	srcStagingDir := filepath.Join(src.dataDir, "image_staging")
	dstStagingDir := filepath.Join(dst.dataDir, "image_staging")
	stagingRel := "2026/12/27/pending_only_staging.png"
	stagingBytes := []byte("fake-png-bytes-unique-staging-original")
	stagingSHA := sha256HexBytes(stagingBytes)
	stagingFullPath := filepath.Join(srcStagingDir, filepath.FromSlash(stagingRel))
	if err := os.MkdirAll(filepath.Dir(stagingFullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagingFullPath, stagingBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	firstVerified := int64(1790000000)
	nowS := time.Now().UTC().Unix()

	// 1. 写入两条 P4 图库记录：
	//    - 一条已核验远端副本（无本地副本，绑定 node_a，带 Q5 first_verified_at_s，完整备份不得下载远端）；
	//    - 一条 webdav 故障暂存唯一原图（local=false, staging=true, webdav=false，完整备份必须打包 staging/ 且关联一条 running 补传任务）。
	if err := src.store.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256("2026/12/27/remote_only.png"),
		Rel:              "2026/12/27/remote_only.png",
		Filename:         "remote_only.png",
		MediaType:        "image",
		DateStr:          "2026-12-27",
		SizeBytes:        4096,
		SHA256:           sha256HexBytes([]byte("remote-only")),
		OwnerKeyID:       "key_owner_a",
		TaskID:           "task_remote_only",
		StorageMode:      "webdav",
		LocalAvailable:   false,
		WebDAVAvailable:  true,
		WebDAVNodeID:     "node_a",
		RemoteObjectPath: "2026/12/27/remote_only.png",
		StagingAvailable: false,
		FirstVerifiedAtS: &firstVerified,
		LocalExpired:     true,
		RemoteExpired:    false,
		ReplicaStatus:    "synced",
		CreatedAtStr:     "2026-09-01 10:00:00",
		MTimeS:           nowS - 100,
		Version:          3,
		ExtraJSON:        `{"api_key_id":"key_owner_a"}`,
	}).Error; err != nil {
		t.Fatalf("seed remote_only row: %v", err)
	}
	if err := src.store.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(stagingRel),
		Rel:              stagingRel,
		Filename:         "pending_only_staging.png",
		MediaType:        "image",
		DateStr:          "2026-12-27",
		SizeBytes:        int64(len(stagingBytes)),
		SHA256:           stagingSHA,
		OwnerKeyID:       "key_owner_a",
		TaskID:           "task_staging_only",
		StorageMode:      "webdav",
		LocalAvailable:   false,
		WebDAVAvailable:  false,
		WebDAVNodeID:     "node_b",
		RemoteObjectPath: stagingRel,
		StagingPath:      stagingRel,
		StagingAvailable: true,
		FirstVerifiedAtS: nil,
		LocalExpired:     false,
		RemoteExpired:    false,
		LastSyncError:    "remote timeout",
		ReplicaStatus:    "pending_sync",
		CreatedAtStr:     "2026-12-27 10:00:00",
		MTimeS:           nowS,
		Version:          2,
		ExtraJSON:        `{"api_key_id":"key_owner_a"}`,
	}).Error; err != nil {
		t.Fatalf("seed staging_only row: %v", err)
	}
	if err := src.store.DB().Create(&storage.MediaSyncJobRow{
		JobID:            "job_staging_1",
		RelHash:          storage.HashKeySHA256(stagingRel),
		Rel:              stagingRel,
		NodeID:           "node_b",
		RemoteObjectPath: stagingRel,
		SourceKind:       storage.MediaSyncSourceStaging,
		BatchID:          "batch_1",
		Status:           storage.MediaSyncStatusRunning,
		Attempts:         2,
		MaxAttempts:      8,
		NextAttemptAtS:   nowS + 30,
		LeaseUntilS:      nowS + 120,
		LastError:        "remote timeout",
		Version:          4,
		CreatedAtS:       nowS - 10,
		UpdatedAtS:       nowS,
	}).Error; err != nil {
		t.Fatalf("seed media_sync_job: %v", err)
	}

	// 2. 创建完整备份（IncludeImages: true, StagingDir 非空）。
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: true,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup full: %v", err)
	}
	if sum.DomainCounts["media_sync_jobs"] != 1 {
		t.Fatalf("expected media_sync_jobs count 1, got %d", sum.DomainCounts["media_sync_jobs"])
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	// 3. 恢复至空白目标，核验 PauseMediaWorkers / ResumeMediaWorkers 钩子被准确调用。
	prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        archivePath,
		Store:              dst.store,
		ExpectedAppVersion: "0.9.1",
		StagingBaseDir:     dst.dataDir,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive: %v", err)
	}
	var pausedCalled, resumedCalled bool
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		StagingDir:            dstStagingDir,
		ExpectedAppVersion:    "0.9.1",
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
		Hooks: LogicRestoreHooks{
			PauseMediaWorkers: func(ctx context.Context) error {
				pausedCalled = true
				return nil
			},
			ResumeMediaWorkers: func(ctx context.Context) error {
				resumedCalled = true
				return nil
			},
		},
	}); err != nil {
		t.Fatalf("RestoreLogicArchive: %v", err)
	}
	if !pausedCalled || !resumedCalled {
		t.Fatalf("expected PauseMediaWorkers & ResumeMediaWorkers called, got paused=%v resumed=%v", pausedCalled, resumedCalled)
	}

	// 4. 校验远端记录的节点绑定、Q5 first_verified_at_s 与本地过期状态完整无篡改。
	var gotRemote storage.GalleryItemRow
	if err := dst.store.DB().Where("rel_hash = ?", storage.HashKeySHA256("2026/12/27/remote_only.png")).First(&gotRemote).Error; err != nil {
		t.Fatalf("query restored remote_only: %v", err)
	}
	if gotRemote.WebDAVNodeID != "node_a" || !gotRemote.WebDAVAvailable || gotRemote.LocalAvailable || !gotRemote.LocalExpired || gotRemote.RemoteExpired {
		t.Fatalf("restored remote_only flags mismatch: %+v", gotRemote)
	}
	if gotRemote.FirstVerifiedAtS == nil || *gotRemote.FirstVerifiedAtS != firstVerified {
		t.Fatalf("Q5 first_verified_at_s altered on restore: got=%v want=%d", gotRemote.FirstVerifiedAtS, firstVerified)
	}

	// 5. 校验唯一暂存原图文件完整恢复至 dstStagingDir，且 running 任务已重置为 pending 以便重启后立即续办。
	restoredBytes, err := os.ReadFile(filepath.Join(dstStagingDir, filepath.FromSlash(stagingRel)))
	if err != nil || !bytes.Equal(restoredBytes, stagingBytes) {
		t.Fatalf("restored staging original mismatch: err=%v len=%d", err, len(restoredBytes))
	}
	var gotStaging storage.GalleryItemRow
	if err := dst.store.DB().Where("rel_hash = ?", storage.HashKeySHA256(stagingRel)).First(&gotStaging).Error; err != nil {
		t.Fatalf("query restored staging_only: %v", err)
	}
	if !gotStaging.StagingAvailable || gotStaging.StagingPath != stagingRel || gotStaging.WebDAVNodeID != "node_b" || gotStaging.ReplicaStatus != "pending_sync" {
		t.Fatalf("restored staging_only metadata mismatch: %+v", gotStaging)
	}
	var gotJob storage.MediaSyncJobRow
	if err := dst.store.DB().Where("job_id = ?", "job_staging_1").First(&gotJob).Error; err != nil {
		t.Fatalf("query restored media_sync_job: %v", err)
	}
	if gotJob.Status != storage.MediaSyncStatusPending || gotJob.LeaseUntilS != 0 || gotJob.NodeID != "node_b" || gotJob.SourceKind != storage.MediaSyncSourceStaging {
		t.Fatalf("restored running media_sync_job must reset to pending with lease=0: %+v", gotJob)
	}
}

func TestP4LogicBackupRestore_StagingFallbackRelCleanupLeaseAndReconcileExpiry(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p4-n4", "admin-src-n4", "0.9.1", nil)
	dst := newTestLogicInstance(t, "dst-p4-n4", "admin-dst-n4", "0.9.1", nil)

	srcStagingDir := filepath.Join(src.dataDir, "image_staging")
	dstStagingDir := filepath.Join(dst.dataDir, "image_staging")
	fallbackRel := "2026/12/27/staging_empty_path_fallback.png"
	fallbackBytes := []byte("unique-staging-with-empty-staging-path")
	fallbackSHA := sha256HexBytes(fallbackBytes)
	fullPath := filepath.Join(srcStagingDir, filepath.FromSlash(fallbackRel))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, fallbackBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	nowS := time.Now().UTC().Unix()
	// 1. StagingPath 为空但 StagingAvailable=true 的唯一暂存件：完整备份须回退 Rel 收集文件。
	if err := src.store.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(fallbackRel),
		Rel:              fallbackRel,
		Filename:         "staging_empty_path_fallback.png",
		MediaType:        "image",
		DateStr:          "2026-12-27",
		SizeBytes:        int64(len(fallbackBytes)),
		SHA256:           fallbackSHA,
		OwnerKeyID:       "key_owner_a",
		StorageMode:      "webdav",
		LocalAvailable:   false,
		WebDAVAvailable:  false,
		WebDAVNodeID:     "node_b",
		RemoteObjectPath: fallbackRel,
		StagingPath:      "",
		StagingAvailable: true,
		ReplicaStatus:    "pending_sync",
		CreatedAtStr:     "2026-12-27 10:00:00",
		MTimeS:           nowS,
		Version:          1,
		ExtraJSON:        `{}`,
	}).Error; err != nil {
		t.Fatalf("seed fallback staging row: %v", err)
	}
	// 2. 仅本地过期的历史记录（LocalAvailable=false, WebDAVAvailable=false, StagingAvailable=false, LocalExpired=true, RemoteExpired=false）：
	//    reconcileLocalBlobsFallback 须与 SQLCatalog.ReconcileLocalBlobs 一致判为 expired。
	expiredRel := "2026/12/27/local_expired_only.png"
	if err := src.store.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(expiredRel),
		Rel:              expiredRel,
		Filename:         "local_expired_only.png",
		MediaType:        "image",
		DateStr:          "2026-12-27",
		SizeBytes:        128,
		SHA256:           sha256HexBytes([]byte("expired")),
		OwnerKeyID:       "key_owner_a",
		StorageMode:      "local",
		LocalAvailable:   false,
		WebDAVAvailable:  false,
		StagingAvailable: false,
		LocalExpired:     true,
		RemoteExpired:    false,
		ReplicaStatus:    "missing_local",
		CreatedAtStr:     "2026-01-01 10:00:00",
		MTimeS:           nowS - 3600,
		Version:          1,
		ExtraJSON:        `{}`,
	}).Error; err != nil {
		t.Fatalf("seed expired row: %v", err)
	}
	// 3. cleanup_staging 任务带旧租约：恢复后须保持 cleanup_staging 状态且清零 lease_until_s。
	if err := src.store.DB().Create(&storage.MediaSyncJobRow{
		JobID:            "job_cleanup_lease",
		RelHash:          storage.HashKeySHA256(fallbackRel),
		Rel:              fallbackRel,
		NodeID:           "node_b",
		RemoteObjectPath: fallbackRel,
		SourceKind:       storage.MediaSyncSourceStaging,
		Status:           storage.MediaSyncStatusCleanupStaging,
		Attempts:         1,
		MaxAttempts:      8,
		LeaseUntilS:      nowS + 600,
		Version:          2,
		CreatedAtS:       nowS - 10,
		UpdatedAtS:       nowS,
	}).Error; err != nil {
		t.Fatalf("seed cleanup_staging job: %v", err)
	}

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: true,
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
		StagingDir:            dstStagingDir,
		ExpectedAppVersion:    "0.9.1",
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
	}); err != nil {
		t.Fatalf("RestoreLogicArchive: %v", err)
	}

	// 验证 StagingPath 为空时已回退 Rel 成功打包并恢复。
	gotBytes, err := os.ReadFile(filepath.Join(dstStagingDir, filepath.FromSlash(fallbackRel)))
	if err != nil || !bytes.Equal(gotBytes, fallbackBytes) {
		t.Fatalf("fallback staging file not restored: err=%v len=%d", err, len(gotBytes))
	}

	// 验证 cleanup_staging 租约清零。
	var gotJob storage.MediaSyncJobRow
	if err := dst.store.DB().Where("job_id = ?", "job_cleanup_lease").First(&gotJob).Error; err != nil {
		t.Fatalf("query cleanup job: %v", err)
	}
	if gotJob.Status != storage.MediaSyncStatusCleanupStaging || gotJob.LeaseUntilS != 0 {
		t.Fatalf("cleanup_staging job must keep status and clear lease_until_s: %+v", gotJob)
	}

	// 验证 reconcileLocalBlobsFallback 将无任何副本且 LocalExpired=true 的记录标为 expired。
	var gotExpired storage.GalleryItemRow
	if err := dst.store.DB().Where("rel_hash = ?", storage.HashKeySHA256(expiredRel)).First(&gotExpired).Error; err != nil {
		t.Fatalf("query expired row: %v", err)
	}
	if gotExpired.ReplicaStatus != "expired" {
		t.Fatalf("reconcileLocalBlobsFallback expected replica_status=expired, got %q", gotExpired.ReplicaStatus)
	}
}

// TestP4_C4_FailedFullRestoreRollbackCleansNewImagesAndStagingWithoutCorruptingTarget 覆盖 C-4 与 C-3：
// 1. full 覆盖恢复在已写盘 images/<rel> 与 image_staging/<rel> 后（TestFailAfterFilesSwitch）失败回滚：
//    - 彻底删除本次失败恢复新建的 image_staging/<rel> 与 images/<rel> 文件（零孤儿残留，且保留根 StagingDir / ImagesDir）；
//    - 精准还原被覆盖的同名既有原图字节；
//    - 原目标库中已过期/缺失记录（local_expired=true 或 missing_local）绝不被回滚对账复活！
func TestP4_C4_FailedFullRestoreRollbackCleansNewImagesAndStagingWithoutCorruptingTarget(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p4-c4", "admin-src-c4", "0.9.1", nil)
	dst := newTestLogicInstance(t, "dst-p4-c4", "admin-dst-c4", "0.9.1", nil)

	srcStagingDir := filepath.Join(src.dataDir, "image_staging")
	dstStagingDir := filepath.Join(dst.dataDir, "image_staging")
	if err := os.MkdirAll(dstStagingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nowS := time.Now().UTC().Unix()

	relExpiredInDst := "2026/12/27/c4_expired_in_dst.png"
	relOverwritten := "2026/12/27/c4_overwritten.png"
	relNewStaging := "2026/12/28/c4_new_staging.png"

	srcActiveBytes := []byte("src-active-image-for-expired-rel")
	srcOverwriteBytes := []byte("src-new-version-of-overwritten")
	dstOriginalBytes := []byte("dst-original-precious-bytes")
	srcStagingBytes := []byte("src-pending-staging-unique-bytes")

	// 1. 在源实例写入两张正式本地原图（relExpiredInDst、relOverwritten）与一张唯一暂存原图（relNewStaging），制作 full 备份。
	writeTestImageFile(t, src.imagesDir, relExpiredInDst, srcActiveBytes)
	writeTestImageFile(t, src.imagesDir, relOverwritten, srcOverwriteBytes)
	stagePathSrc := filepath.Join(srcStagingDir, filepath.FromSlash(relNewStaging))
	if err := os.MkdirAll(filepath.Dir(stagePathSrc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagePathSrc, srcStagingBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, r := range []storage.GalleryItemRow{
		{
			RelHash: storage.HashKeySHA256(relExpiredInDst), Rel: relExpiredInDst, Filename: "c4_expired_in_dst.png",
			MediaType: "image", DateStr: "2026-12-27", SizeBytes: int64(len(srcActiveBytes)), SHA256: sha256HexBytes(srcActiveBytes),
			OwnerKeyID: "key_src", StorageMode: "local", LocalAvailable: true, ReplicaStatus: "available",
			CreatedAtStr: "2026-12-27 10:00:00", MTimeS: nowS, Version: 1, ExtraJSON: `{}`,
		},
		{
			RelHash: storage.HashKeySHA256(relOverwritten), Rel: relOverwritten, Filename: "c4_overwritten.png",
			MediaType: "image", DateStr: "2026-12-27", SizeBytes: int64(len(srcOverwriteBytes)), SHA256: sha256HexBytes(srcOverwriteBytes),
			OwnerKeyID: "key_src", StorageMode: "local", LocalAvailable: true, ReplicaStatus: "available",
			CreatedAtStr: "2026-12-27 10:01:00", MTimeS: nowS, Version: 1, ExtraJSON: `{}`,
		},
		{
			RelHash: storage.HashKeySHA256(relNewStaging), Rel: relNewStaging, Filename: "c4_new_staging.png",
			MediaType: "image", DateStr: "2026-12-28", SizeBytes: int64(len(srcStagingBytes)), SHA256: sha256HexBytes(srcStagingBytes),
			OwnerKeyID: "key_src", StorageMode: "webdav", WebDAVNodeID: "node_a", StagingPath: relNewStaging, StagingAvailable: true,
			ReplicaStatus: "pending_sync", CreatedAtStr: "2026-12-28 10:00:00", MTimeS: nowS, Version: 1, ExtraJSON: `{}`,
		},
	} {
		if err := src.store.DB().Create(&r).Error; err != nil {
			t.Fatalf("seed src gallery row: %v", err)
		}
	}

	fullSum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: true,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup full: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, fullSum.FileName)

	// 2. 在目标实例预置已有业务数据：
	//    - relExpiredInDst 在目标库中已过期（local_available=false, local_expired=true, replica_status="expired"，磁盘无文件）；
	//    - relOverwritten 在目标库中存在且磁盘为 dstOriginalBytes；
	//    - dstStagingDir 为空目录。
	writeTestImageFile(t, dst.imagesDir, relOverwritten, dstOriginalBytes)
	for _, r := range []storage.GalleryItemRow{
		{
			RelHash: storage.HashKeySHA256(relExpiredInDst), Rel: relExpiredInDst, Filename: "c4_expired_in_dst.png",
			MediaType: "image", DateStr: "2026-12-27", SizeBytes: int64(len(srcActiveBytes)), SHA256: sha256HexBytes(srcActiveBytes),
			OwnerKeyID: "key_dst", StorageMode: "local", LocalAvailable: false, LocalExpired: true, ReplicaStatus: "expired",
			CreatedAtStr: "2026-11-01 10:00:00", MTimeS: nowS - 86400, Version: 5, ExtraJSON: `{}`,
		},
		{
			RelHash: storage.HashKeySHA256(relOverwritten), Rel: relOverwritten, Filename: "c4_overwritten.png",
			MediaType: "image", DateStr: "2026-12-27", SizeBytes: int64(len(dstOriginalBytes)), SHA256: sha256HexBytes(dstOriginalBytes),
			OwnerKeyID: "key_dst", StorageMode: "local", LocalAvailable: true, LocalExpired: false, ReplicaStatus: "available",
			CreatedAtStr: "2026-12-27 09:00:00", MTimeS: nowS - 100, Version: 2, ExtraJSON: `{}`,
		},
	} {
		if err := dst.store.DB().Create(&r).Error; err != nil {
			t.Fatalf("seed dst gallery row: %v", err)
		}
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

	injectedErr := errors.New("injected failure after files switch")
	_, restoreErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		StagingDir:            dstStagingDir,
		ExpectedAppVersion:    "0.9.1",
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
		TestFailAfterFilesSwitch: func() error {
			return injectedErr
		},
	})
	if !errors.Is(restoreErr, injectedErr) {
		t.Fatalf("expected injectedErr after clean rollback, got: %v", restoreErr)
	}
	if dst.store.IsMaintenance() {
		t.Fatal("target store should exit maintenance after verified clean rollback")
	}

	// 3. 核验回滚结果：
	// (a) 新落盘的 image_staging/<relNewStaging> 及其空日期子目录必须彻底清除，根 dstStagingDir 仍保留。
	if _, statErr := os.Stat(filepath.Join(dstStagingDir, filepath.FromSlash(relNewStaging))); !os.IsNotExist(statErr) {
		t.Fatalf("failed restore left orphan staging file behind! statErr=%v", statErr)
	}
	if info, statErr := os.Stat(dstStagingDir); statErr != nil || !info.IsDir() {
		t.Fatalf("root dstStagingDir must NOT be deleted on rollback: statErr=%v", statErr)
	}
	// (b) 新落盘的 images/<relExpiredInDst> 必须彻底清除，且原目标库中已过期记录绝未被复活！
	if _, statErr := os.Stat(filepath.Join(dst.imagesDir, filepath.FromSlash(relExpiredInDst))); !os.IsNotExist(statErr) {
		t.Fatalf("failed restore left newly created image file behind! statErr=%v", statErr)
	}
	var dstExpiredAfter storage.GalleryItemRow
	if err := dst.store.DB().Where("rel_hash = ?", storage.HashKeySHA256(relExpiredInDst)).First(&dstExpiredAfter).Error; err != nil {
		t.Fatalf("query dst expired row after rollback: %v", err)
	}
	if dstExpiredAfter.LocalAvailable || !dstExpiredAfter.LocalExpired || dstExpiredAfter.ReplicaStatus != "expired" || dstExpiredAfter.OwnerKeyID != "key_dst" {
		t.Fatalf("rollback corrupted or revived target expired row: %+v", dstExpiredAfter)
	}
	// (c) 被覆写的同名原图精确还原为 dstOriginalBytes。
	gotOrigBytes, err := os.ReadFile(filepath.Join(dst.imagesDir, filepath.FromSlash(relOverwritten)))
	if err != nil || !bytes.Equal(gotOrigBytes, dstOriginalBytes) {
		t.Fatalf("overwritten image was not restored to original bytes: err=%v got=%q", err, string(gotOrigBytes))
	}
}

// TestP4_W6_CreateLogicBackupFullModeHooksAndDataOnlyStagingReconcile 覆盖 W-6 与 N-4：
// 1. W-6：CreateLogicBackup 在 IncludeImages=true（full 模式）导出前调用 PauseMediaWorkers，并在暂存冻结后调用 ResumeMediaWorkers；
//    在 IncludeImages=false（data_only 模式）不暂停媒体工作器；若 PauseMediaWorkers 报错则中止且零调用 Resume；
// 2. N-4：data_only 恢复在缺 StagingDir 文件时，reconcileLocalBlobsFallback 自动将 staging_available 置为 false 并标为 missing_local。
func TestP4_W6_CreateLogicBackupFullModeHooksAndDataOnlyStagingReconcile(t *testing.T) {
	ctx := context.Background()
	src := newTestLogicInstance(t, "src-p4-w6", "admin-src-w6", "0.9.1", nil)
	dst := newTestLogicInstance(t, "dst-p4-w6", "admin-dst-w6", "0.9.1", nil)

	srcStagingDir := filepath.Join(src.dataDir, "image_staging")
	dstStagingDir := filepath.Join(dst.dataDir, "image_staging")
	relStage := "2026/12/27/w6_stage_only.png"
	stageBytes := []byte("w6-unique-staging-bytes")
	stageFullPath := filepath.Join(srcStagingDir, filepath.FromSlash(relStage))
	if err := os.MkdirAll(filepath.Dir(stageFullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stageFullPath, stageBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := src.store.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(relStage),
		Rel:              relStage,
		Filename:         "w6_stage_only.png",
		MediaType:        "image",
		DateStr:          "2026-12-27",
		SizeBytes:        int64(len(stageBytes)),
		SHA256:           sha256HexBytes(stageBytes),
		OwnerKeyID:       "key_w6",
		StorageMode:      "webdav",
		WebDAVNodeID:     "node_a",
		StagingPath:      relStage,
		StagingAvailable: true,
		ReplicaStatus:    "pending_sync",
		CreatedAtStr:     "2026-12-27 12:00:00",
		MTimeS:           time.Now().UTC().Unix(),
		Version:          1,
		ExtraJSON:        `{}`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. full 模式必须按序调用 PauseMediaWorkers -> 导出/冻结 -> ResumeMediaWorkers（恰好各 1 次）。
	var seq atomic.Int32
	var pauseOrder, resumeOrder int32
	if _, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: true,
		Hooks: LogicCreateHooks{
			PauseMediaWorkers: func(context.Context) error {
				pauseOrder = seq.Add(1)
				return nil
			},
			ResumeMediaWorkers: func(context.Context) error {
				resumeOrder = seq.Add(1)
				return nil
			},
		},
	}); err != nil {
		t.Fatalf("CreateLogicBackup full with hooks failed: %v", err)
	}
	if pauseOrder != 1 || resumeOrder != 2 {
		t.Fatalf("expected PauseMediaWorkers(1) -> ResumeMediaWorkers(2), got pause=%d resume=%d", pauseOrder, resumeOrder)
	}

	// W-NEW-1：PauseMediaWorkers 内部已先置 paused=true 再等待排空；若排空超时/取消返回错误，仍须调用 ResumeMediaWorkers 唤醒工作器。
	pauseBoom := errors.New("pause drain timeout")
	var resumedOnPauseFail bool
	if _, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: true,
		Hooks: LogicCreateHooks{
			PauseMediaWorkers:  func(context.Context) error { return pauseBoom },
			ResumeMediaWorkers: func(context.Context) error { resumedOnPauseFail = true; return nil },
		},
	}); !errors.Is(err, pauseBoom) || !resumedOnPauseFail {
		t.Fatalf("expected pauseBoom with ResumeMediaWorkers called, got err=%v resumed=%v", err, resumedOnPauseFail)
	}

	// 2. data_only 模式不触发 PauseMediaWorkers，且恢复到缺暂存文件的目标实例后，
	//    reconcileLocalBlobsFallback（N-4）准确将 staging_available 对账为 false、replica_status="missing_local"。
	var dataOnlyPaused bool
	dataOnlySum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: false,
		Hooks: LogicCreateHooks{
			PauseMediaWorkers: func(context.Context) error {
				dataOnlyPaused = true
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup data_only failed: %v", err)
	}
	if dataOnlyPaused {
		t.Fatal("data_only CreateLogicBackup should not call PauseMediaWorkers")
	}

	dataOnlyPath := filepath.Join(src.backupDir, dataOnlySum.FileName)
	prev, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        dataOnlyPath,
		Store:              dst.store,
		ExpectedAppVersion: "0.9.1",
		StagingBaseDir:     dst.dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           dataOnlyPath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		StagingDir:            dstStagingDir,
		ExpectedAppVersion:    "0.9.1",
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
	}); err != nil {
		t.Fatalf("RestoreLogicArchive data_only: %v", err)
	}

	var restoredStage storage.GalleryItemRow
	if err := dst.store.DB().Where("rel_hash = ?", storage.HashKeySHA256(relStage)).First(&restoredStage).Error; err != nil {
		t.Fatalf("query restored staging row: %v", err)
	}
	if restoredStage.StagingAvailable || restoredStage.ReplicaStatus != "missing_local" {
		t.Fatalf("N-4 reconcileLocalBlobsFallback must mark missing staging file as staging_available=false & missing_local: %+v", restoredStage)
	}

	// W-NEW-1：PauseMediaWorkers 在排空超时/取消时即使返回错误，CreateLogicBackup 与非锁定态 RestoreLogicArchive 仍必须调用 ResumeMediaWorkers。
	var createResumedOnPauseErr bool
	if _, pauseErr := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		StagingDir:    srcStagingDir,
		AppVersion:    "0.9.1",
		IncludeImages: true,
		Hooks: LogicCreateHooks{
			PauseMediaWorkers: func(_ context.Context) error {
				return context.DeadlineExceeded
			},
			ResumeMediaWorkers: func(_ context.Context) error {
				createResumedOnPauseErr = true
				return nil
			},
		},
	}); pauseErr == nil {
		t.Fatal("expected CreateLogicBackup to fail when PauseMediaWorkers fails")
	}
	if !createResumedOnPauseErr {
		t.Fatal("W-NEW-1 violated: CreateLogicBackup did not call ResumeMediaWorkers after PauseMediaWorkers error")
	}

	var restoreResumedOnPauseErr bool
	if _, rErr := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           dataOnlyPath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		StagingDir:            dstStagingDir,
		ExpectedAppVersion:    "0.9.1",
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: prev.ArchiveSHA256,
		ExpectedInstanceID:    dst.store.InstanceID(),
		Hooks: LogicRestoreHooks{
			PauseMediaWorkers: func(_ context.Context) error {
				return context.DeadlineExceeded
			},
			ResumeMediaWorkers: func(_ context.Context) error {
				restoreResumedOnPauseErr = true
				return nil
			},
		},
	}); rErr == nil {
		t.Fatal("expected RestoreLogicArchive to fail when PauseMediaWorkers fails")
	}
	if !restoreResumedOnPauseErr {
		t.Fatal("W-NEW-1 violated: RestoreLogicArchive did not call ResumeMediaWorkers after PauseMediaWorkers error")
	}
}
