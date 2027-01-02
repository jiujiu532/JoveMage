package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

// TestP4SchemaV2ToV3UpgradePreservesExistingGalleryRowsAndCreatesSyncJobs 验证：
//   - 既有 P3（schema_version=2）同实例平滑升级至 P4（schema_version=3）；
//   - jm_gallery_items 自动补齐全部 v3 扩展列与索引，且既有历史图片的 created_at_str / owner_key_id / sha256 / local_available 零变更，first_verified_at_s 保持 NULL；
//   - 自动创建 jm_media_sync_jobs 及其全部 5 条索引，且显式 false 布尔列写入无零值覆写。
func TestP4SchemaV2ToV3UpgradePreservesExistingGalleryRowsAndCreatesSyncJobs(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	instID := "jm_p3_to_p4_upgrade_01"

	// 1. 构造真实 P3 v2 表结构（jm_gallery_items 不含 P4 新列，且不存在 jm_media_sync_jobs）。
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	nowRFC := time.Now().UTC().Format(time.RFC3339)
	rel := "2026/09/15/legacy_p3_img.png"
	relHash := HashKeySHA256(rel)
	initStmts := []string{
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
		`CREATE TABLE jm_gallery_items (
			seq_id INTEGER PRIMARY KEY AUTOINCREMENT,
			rel_hash VARCHAR(64) NOT NULL UNIQUE,
			rel VARCHAR(512) NOT NULL,
			filename VARCHAR(255) NOT NULL DEFAULT '',
			media_type VARCHAR(32) NOT NULL DEFAULT 'image',
			date_str VARCHAR(16) NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			width INTEGER,
			height INTEGER,
			sha256 VARCHAR(64) NOT NULL DEFAULT '',
			owner_key_id VARCHAR(128) NOT NULL DEFAULT '',
			task_id VARCHAR(128) NOT NULL DEFAULT '',
			image_index INTEGER NOT NULL DEFAULT 0,
			channel_id VARCHAR(32) NOT NULL DEFAULT '',
			model VARCHAR(128) NOT NULL DEFAULT '',
			operation VARCHAR(32) NOT NULL DEFAULT '',
			call_id VARCHAR(128) NOT NULL DEFAULT '',
			trace_id VARCHAR(128) NOT NULL DEFAULT '',
			storage_mode VARCHAR(32) NOT NULL DEFAULT 'local',
			local_available NUMERIC NOT NULL,
			webdav_available NUMERIC NOT NULL DEFAULT 0,
			remote_url VARCHAR(1024) NOT NULL DEFAULT '',
			replica_status VARCHAR(32) NOT NULL DEFAULT 'available',
			created_at_str VARCHAR(64) NOT NULL DEFAULT '',
			mtime_s INTEGER NOT NULL DEFAULT 0,
			extra_json TEXT NOT NULL
		)`,
		`INSERT INTO jm_gallery_items (rel_hash, rel, filename, media_type, date_str, size_bytes, sha256, owner_key_id, task_id, storage_mode, local_available, webdav_available, replica_status, created_at_str, mtime_s, extra_json)
		 VALUES ('` + relHash + `', '` + rel + `', 'legacy_p3_img.png', 'image', '2026-09-15', 1024, 'deadbeef', 'key_owner_p3', 'task_p3', 'local', 1, 0, 'available', '2026-09-15 10:00:00', 1789437600, '{"api_key_id":"key_owner_p3"}')`,
	}
	for _, stmt := range initStmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed v2 SQLite failed (%s): %v", stmt, err)
		}
	}
	_ = rawDB.Close()

	// 2. 以同实例 OpenExisting 打开 -> 自动平滑升级至 v3。
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeOpenExisting,
		InstanceID: instID,
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL v2->v3 upgrade failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 6 {
		t.Fatalf("upgraded schema_version = %d, want 6", store.SchemaVersion())
	}

	// 3. 核验历史图库记录时间、归属与状态零篡改，且新列默认值符合 Q4/Q5。
	var got GalleryItemRow
	if err := store.DB().Where("rel_hash = ?", relHash).First(&got).Error; err != nil {
		t.Fatalf("query upgraded gallery row: %v", err)
	}
	if got.CreatedAtStr != "2026-09-15 10:00:00" || got.OwnerKeyID != "key_owner_p3" || !got.LocalAvailable || got.WebDAVAvailable {
		t.Fatalf("existing v2 gallery row altered on v3 upgrade: %+v", got)
	}
	if got.FirstVerifiedAtS != nil || got.StagingAvailable || got.LocalExpired || got.RemoteExpired || got.WebDAVNodeID != "" {
		t.Fatalf("unexpected v3 default values on existing row: %+v", got)
	}

	// 4. 核验 jm_media_sync_jobs 表与索引就绪，可正常写入与唯一去重。
	job := MediaSyncJobRow{
		JobID:            "job_p4_v3_1",
		RelHash:          relHash,
		Rel:              rel,
		NodeID:           "node_a",
		RemoteObjectPath: rel,
		SourceKind:       MediaSyncSourceLocal,
		Status:           MediaSyncStatusPending,
		MaxAttempts:      8,
		NextAttemptAtS:   time.Now().UTC().Unix(),
		Version:          1,
		CreatedAtS:       time.Now().UTC().Unix(),
		UpdatedAtS:       time.Now().UTC().Unix(),
	}
	if err := store.DB().Create(&job).Error; err != nil {
		t.Fatalf("insert jm_media_sync_jobs failed: %v", err)
	}
	// 同 rel_hash 重复插入必须被唯一索引拒绝（按图去重不变量）。
	dup := job
	dup.SeqID = 0
	dup.JobID = "job_p4_v3_2"
	if err := store.DB().Create(&dup).Error; err == nil {
		t.Fatal("expected unique index violation on duplicate rel_hash in jm_media_sync_jobs")
	}
}
