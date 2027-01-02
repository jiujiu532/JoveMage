package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

// TaskCatalog 是支持按 task_id 走索引查询图库条目的可选扩展接口（供启动恢复避免全表扫描）。
type TaskCatalog interface {
	ListByTaskID(taskID string) ([]MediaMetadata, error)
}

// ReplicaState 描述单条图库记录的本地与远端（P4 WebDAV）副本可用性状态。
type ReplicaState struct {
	StorageMode     string `json:"storage_mode"`
	LocalAvailable  bool   `json:"local_available"`
	WebDAVAvailable bool   `json:"webdav_available"`
	RemoteURL       string `json:"remote_url,omitempty"`
	ReplicaStatus   string `json:"replica_status"`
}

// SQLCatalog 是基于 *storage.SQLStore（jm_gallery_items）实现的图库元数据仓储：
//   - 保留私图归属（owner_key_id / Extra["api_key_id"]）、任务溯源（task_id / image_index）与 P4 副本契约字段；
//   - 通过 ListPage 提供索引筛选、分组统计与分页读取，避免十万级图库加载整表到内存；
//   - 通过 ReconcileLocalBlobs 支持 Q2 仅业务数据恢复后的缺图标记与原图补齐核验。
type SQLCatalog struct {
	store *storage.SQLStore
}

// NewSQLCatalog 构造关系数据库图库索引仓储。
func NewSQLCatalog(store *storage.SQLStore) (*SQLCatalog, error) {
	if store == nil || store.DB() == nil {
		return nil, errors.New("media: sql catalog requires non-nil SQLStore")
	}
	return &SQLCatalog{store: store}, nil
}

// Store 返回底层共享 *storage.SQLStore。
func (c *SQLCatalog) Store() *storage.SQLStore {
	if c == nil {
		return nil
	}
	return c.store
}

func (c *SQLCatalog) readCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultSQLMediaTimeout)
}

// Get 按规范化相对路径通过 rel_hash 唯一索引读取单条图库元数据。
func (c *SQLCatalog) Get(rel string) (MediaMetadata, bool) {
	item, found, err := c.GetStrict(context.Background(), rel)
	if err != nil || !found {
		return MediaMetadata{}, false
	}
	return item, true
}

// GetStrict 按规范化相对路径通过 rel_hash 唯一索引读取单条图库元数据，
// 严格区分记录不存在（gorm.ErrRecordNotFound -> false, nil）与底层数据库故障（false, err）。
func (c *SQLCatalog) GetStrict(ctx context.Context, rel string) (MediaMetadata, bool, error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return MediaMetadata{}, false, errors.New("media: sql catalog is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return MediaMetadata{}, false, nil
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()

	var row storage.GalleryItemRow
	findErr := c.store.DB().WithContext(qCtx).
		Where("rel_hash = ?", storage.HashKeySHA256(normalized)).
		First(&row).Error
	if errors.Is(findErr, gorm.ErrRecordNotFound) {
		return MediaMetadata{}, false, nil
	}
	if findErr != nil {
		return MediaMetadata{}, false, fmt.Errorf("sql catalog get failed: %w", findErr)
	}
	return galleryRowToMetadata(row), true, nil
}

// CountItems 返回 jm_gallery_items 表中的总记录数。
func (c *SQLCatalog) CountItems(ctx context.Context) (int64, error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return 0, errors.New("media: sql catalog is not initialized")
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()
	var count int64
	if err := c.store.DB().WithContext(qCtx).Model(&storage.GalleryItemRow{}).Count(&count).Error; err != nil {
		return 0, fmt.Errorf("sql catalog count items failed: %w", err)
	}
	return count, nil
}

// Upsert 在短事务内按 rel_hash 原子插入或更新单条图库元数据，完整保留归属、副本字段与 first_verified_at_s 仅首次写入不变量。
func (c *SQLCatalog) Upsert(item MediaMetadata) error {
	if c == nil || c.store == nil {
		return errors.New("media: sql catalog is not initialized")
	}
	ctx, cancel := c.readCtx(context.Background())
	defer cancel()
	return c.store.WithTx(ctx, func(tx *gorm.DB) error {
		return upsertGalleryItemTx(tx, item)
	})
}

// upsertGalleryItemTx 在已有短事务内按 rel_hash 原子插入或更新单条图库元数据。
// 严格遵守 Q5 write-once 不变量：已有非空 first_verified_at_s 绝不被覆盖或清空。
func upsertGalleryItemTx(tx *gorm.DB, item MediaMetadata) error {
	_, prepared, err := prepareMetadata(item)
	if err != nil {
		return err
	}
	row, encErr := metadataToGalleryRow(prepared)
	if encErr != nil {
		return encErr
	}

	values := map[string]any{
		"rel_hash":           row.RelHash,
		"rel":                row.Rel,
		"filename":           row.Filename,
		"media_type":         row.MediaType,
		"date_str":           row.DateStr,
		"size_bytes":         row.SizeBytes,
		"width":              row.Width,
		"height":             row.Height,
		"sha256":             row.SHA256,
		"owner_key_id":       row.OwnerKeyID,
		"task_id":            row.TaskID,
		"image_index":        row.ImageIndex,
		"channel_id":         row.ChannelID,
		"model":              row.Model,
		"operation":          row.Operation,
		"call_id":            row.CallID,
		"trace_id":           row.TraceID,
		"storage_mode":       row.StorageMode,
		"local_available":    row.LocalAvailable,
		"webdav_available":   row.WebDAVAvailable,
		"webdav_node_id":     row.WebDAVNodeID,
		"remote_object_path": row.RemoteObjectPath,
		"remote_url":         row.RemoteURL,
		"staging_path":       row.StagingPath,
		"staging_available":  row.StagingAvailable,
		"local_expired":      row.LocalExpired,
		"remote_expired":     row.RemoteExpired,
		"last_sync_error":    row.LastSyncError,
		"replica_status":     row.ReplicaStatus,
		"created_at_str":     row.CreatedAtStr,
		"mtime_s":            row.MTimeS,
		"extra_json":         row.ExtraJSON,
	}

	var existing storage.GalleryItemRow
	findErr := tx.Where("rel_hash = ?", row.RelHash).First(&existing).Error
	if errors.Is(findErr, gorm.ErrRecordNotFound) {
		values["version"] = uint64(1)
		if row.FirstVerifiedAtS != nil && *row.FirstVerifiedAtS > 0 {
			values["first_verified_at_s"] = *row.FirstVerifiedAtS
		} else {
			values["first_verified_at_s"] = nil
		}
		// 使用显式列 map 写入，防止 GORM 忽略 bool 零值。
		return tx.Model(&storage.GalleryItemRow{}).Create(values).Error
	}
	if findErr != nil {
		return findErr
	}

	delete(values, "rel_hash")
	values["version"] = existing.Version + 1
	// Q5 write-once：仅当原记录 first_verified_at_s 为空且新值有效时才写入，已有值绝不改写。
	if (existing.FirstVerifiedAtS == nil || *existing.FirstVerifiedAtS <= 0) &&
		row.FirstVerifiedAtS != nil && *row.FirstVerifiedAtS > 0 {
		values["first_verified_at_s"] = *row.FirstVerifiedAtS
	}
	return tx.Model(&storage.GalleryItemRow{}).
		Where("rel_hash = ?", row.RelHash).
		Updates(values).Error
}

// Delete 在短事务内按 rel_hash 删除图库索引及对应标签关联。
func (c *SQLCatalog) Delete(rel string) error {
	if c == nil || c.store == nil {
		return errors.New("media: sql catalog is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return err
	}
	relHash := storage.HashKeySHA256(normalized)
	ctx, cancel := c.readCtx(context.Background())
	defer cancel()
	return c.store.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Where("rel_hash = ?", relHash).Delete(&storage.GalleryTagRow{}).Error; err != nil {
			return err
		}
		return tx.Where("rel_hash = ?", relHash).Delete(&storage.GalleryItemRow{}).Error
	})
}

// All 按时间倒序返回全部图库元数据（仅兼容旧端口；大表列表请优先使用 ListPage）。
func (c *SQLCatalog) All() []MediaMetadata {
	items, err := c.AllStrict(context.Background())
	if err != nil {
		return []MediaMetadata{}
	}
	return items
}

// AllStrict 按时间倒序返回全部图库元数据，并在底层数据库故障时显式返回错误。
func (c *SQLCatalog) AllStrict(ctx context.Context) ([]MediaMetadata, error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return nil, errors.New("media: sql catalog is not initialized")
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()
	var rows []storage.GalleryItemRow
	if err := c.store.DB().WithContext(qCtx).
		Order("mtime_s DESC, created_at_str DESC, rel DESC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("sql catalog list all failed: %w", err)
	}
	if len(rows) == 0 {
		return []MediaMetadata{}, nil
	}
	out := make([]MediaMetadata, 0, len(rows))
	for _, row := range rows {
		out = append(out, galleryRowToMetadata(row))
	}
	return out, nil
}

// ListByTaskID 走 idx_jm_gallery_task 索引按 task_id 返回该任务关联的图片元数据。
func (c *SQLCatalog) ListByTaskID(taskID string) ([]MediaMetadata, error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return nil, errors.New("media: sql catalog is not initialized")
	}
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		return []MediaMetadata{}, nil
	}
	ctx, cancel := c.readCtx(context.Background())
	defer cancel()
	var rows []storage.GalleryItemRow
	if err := c.store.DB().WithContext(ctx).
		Where("task_id = ?", tid).
		Order("image_index ASC, mtime_s DESC, rel DESC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("sql catalog list by task_id failed: %w", err)
	}
	out := make([]MediaMetadata, 0, len(rows))
	for _, row := range rows {
		out = append(out, galleryRowToMetadata(row))
	}
	return out, nil
}

// UpdateReplicaState 原子更新指定条目的副本状态字段（供 P4 WebDAV 同步与恢复流程使用），不修改归属与摘要。
func (c *SQLCatalog) UpdateReplicaState(ctx context.Context, rel string, state ReplicaState) error {
	if c == nil || c.store == nil {
		return errors.New("media: sql catalog is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return err
	}
	relHash := storage.HashKeySHA256(normalized)
	status := normalizeReplicaStatus(state.ReplicaStatus, state.LocalAvailable, state.WebDAVAvailable)
	storageMode := strings.TrimSpace(state.StorageMode)
	if storageMode == "" {
		switch {
		case state.LocalAvailable && state.WebDAVAvailable:
			storageMode = "both"
		case state.WebDAVAvailable:
			storageMode = "webdav"
		default:
			storageMode = "local"
		}
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()
	return c.store.WithTx(qCtx, func(tx *gorm.DB) error {
		res := tx.Model(&storage.GalleryItemRow{}).
			Where("rel_hash = ?", relHash).
			Updates(map[string]any{
				"storage_mode":     storageMode,
				"local_available":  state.LocalAvailable,
				"webdav_available": state.WebDAVAvailable,
				"remote_url":       strings.TrimSpace(state.RemoteURL),
				"replica_status":   status,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ListByReplicaStatus 走 idx_jm_gallery_replica 索引分页查询特定副本状态的图库条目（供 P4 补传与运维核查）。
func (c *SQLCatalog) ListByReplicaStatus(ctx context.Context, status string, limit, offset int) ([]MediaMetadata, error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return nil, errors.New("media: sql catalog is not initialized")
	}
	st := strings.TrimSpace(status)
	if st == "" {
		return []MediaMetadata{}, nil
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()

	q := c.store.DB().WithContext(qCtx).
		Where("replica_status = ?", st).
		Order("mtime_s DESC, rel DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if offset > 0 {
		q = q.Offset(offset)
	}
	var rows []storage.GalleryItemRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("sql catalog list by replica status failed: %w", err)
	}
	out := make([]MediaMetadata, 0, len(rows))
	for _, row := range rows {
		out = append(out, galleryRowToMetadata(row))
	}
	return out, nil
}

// CountNodeReferences 统计指定 WebDAV 节点在 jm_gallery_items 中的有效图片绑定数
// 及 jm_media_sync_jobs 中未完成（非 succeeded）补传任务数，供 Q3 节点删除与位置改写前置校验。
func (c *SQLCatalog) CountNodeReferences(ctx context.Context, nodeID string) (galleryCount int64, activeSyncJobCount int64, err error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return 0, 0, errors.New("media: sql catalog is not initialized")
	}
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return 0, 0, nil
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()
	db := c.store.DB().WithContext(qCtx)

	if err := db.Model(&storage.GalleryItemRow{}).
		Where(
			"webdav_node_id = ? AND (webdav_available = ? OR (remote_expired = ? AND (local_available = ? OR staging_available = ? OR replica_status IN ?)))",
			id, true, false, true, true, []string{ReplicaStatusPendingSync, ReplicaStatusSyncFailed},
		).
		Count(&galleryCount).Error; err != nil {
		return 0, 0, fmt.Errorf("sql catalog count node gallery references failed: %w", err)
	}
	if err := db.Model(&storage.MediaSyncJobRow{}).
		Where("node_id = ? AND status <> ?", id, storage.MediaSyncStatusSucceeded).
		Count(&activeSyncJobCount).Error; err != nil {
		return 0, 0, fmt.Errorf("sql catalog count node sync job references failed: %w", err)
	}
	return galleryCount, activeSyncJobCount, nil
}

// ReconcileLocalBlobs 按批次巡检本地原图存在性与流式 SHA-256 完整性（绝不在磁盘哈希期间占用数据库事务）：
//   - 若本地原图缺失或摘要不匹配，且无已核验 WebDAV 副本与私有暂存副本：保留图库索引与 OwnerKeyID 不变，
//     标记 local_available=false、replica_status="missing_local"（已过期条目保留 expired，适配 Q2 仅业务数据恢复）；
//   - 严禁复活 local_expired=true 的已过期本地图，并在事务外幂等续删残留的过期本地文件（保护未同步 both 唯一副本）；
//   - 若存在有效私有暂存（staging_available=true），不误降级为 missing_local；
//   - 全部写回携带 version 乐观 CAS，并发期间已被其他协程推进版本时自动跳过绝不覆盖新状态。
func (c *SQLCatalog) ReconcileLocalBlobs(ctx context.Context, blobs BlobStore) (available, missing int, err error) {
	return c.reconcileLocalBlobsWithMode(ctx, blobs, false)
}

// ReconcileLocalBlobsFast 使用 O(1) Stat 与字节长度核对快速巡检本地原图状态（供大库启动快速对账使用），
// 同样严格执行 version 乐观 CAS、禁止复活已过期本地图并续删残留过期文件。
func (c *SQLCatalog) ReconcileLocalBlobsFast(ctx context.Context, blobs BlobStore) (available, missing int, err error) {
	return c.reconcileLocalBlobsWithMode(ctx, blobs, true)
}

func (c *SQLCatalog) reconcileLocalBlobsWithMode(ctx context.Context, blobs BlobStore, fast bool) (available, missing int, err error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return 0, 0, errors.New("media: sql catalog is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	const batchSize = 500
	var lastSeq uint64

	type replicaPatch struct {
		relHash        string
		version        uint64
		localAvailable bool
		localExpired   bool
		replicaStatus  string
	}

	for {
		if err := ctx.Err(); err != nil {
			return available, missing, err
		}

		// 1. 短查询取出一批元数据，立即归还数据库连接再做本地文件 I/O 与校验。
		rCtx, cancelRead := c.readCtx(ctx)
		var rows []storage.GalleryItemRow
		qErr := c.store.DB().WithContext(rCtx).
			Select("seq_id", "rel_hash", "rel", "size_bytes", "sha256", "storage_mode", "local_available", "webdav_available", "staging_available", "local_expired", "remote_expired", "replica_status", "version").
			Where("seq_id > ?", lastSeq).
			Order("seq_id ASC").
			Limit(batchSize).
			Find(&rows).Error
		cancelRead()
		if qErr != nil {
			return available, missing, fmt.Errorf("sql catalog reconcile query failed: %w", qErr)
		}
		if len(rows) == 0 {
			break
		}

		patches := make([]replicaPatch, 0)
		for _, row := range rows {
			lastSeq = row.SeqID

			var (
				nextLocal        bool
				nextLocalExpired bool
				nextStatus       string
			)

			if row.LocalExpired {
				// C-3：严禁复活已标记 local_expired=true 的过期本地图；
				// 若磁盘仍残留未删文件且非受保护的未同步 both 唯一副本，在事务外幂等续删。
				if blobs != nil && (row.StorageMode != "both" || row.WebDAVAvailable || row.RemoteExpired) && blobs.Exists(row.Rel) {
					_ = blobs.Delete(row.Rel)
				}
				missing++
				nextLocal = false
				nextLocalExpired = true
				switch {
				case row.WebDAVAvailable && !row.RemoteExpired:
					nextStatus = ReplicaStatusSynced
				case row.StagingAvailable:
					if row.ReplicaStatus == ReplicaStatusSyncFailed {
						nextStatus = ReplicaStatusSyncFailed
					} else {
						nextStatus = ReplicaStatusPendingSync
					}
				default:
					nextStatus = ReplicaStatusExpired
				}
			} else {
				var localOK bool
				if fast {
					localOK = verifyLocalBlobFast(blobs, row.Rel, row.SizeBytes)
				} else {
					localOK = verifyLocalBlobIntegrity(blobs, row.Rel, row.SHA256)
				}

				if localOK {
					available++
					nextLocal = true
					nextLocalExpired = false
					switch {
					case row.WebDAVAvailable && !row.RemoteExpired:
						nextStatus = ReplicaStatusSynced
					case row.ReplicaStatus == ReplicaStatusPendingSync:
						nextStatus = ReplicaStatusPendingSync
					case row.ReplicaStatus == ReplicaStatusSyncFailed:
						nextStatus = ReplicaStatusSyncFailed
					default:
						nextStatus = ReplicaStatusAvailable
					}
				} else {
					missing++
					nextLocal = false
					nextLocalExpired = row.LocalExpired
					switch {
					case row.WebDAVAvailable && !row.RemoteExpired:
						nextStatus = ReplicaStatusSynced
					case row.StagingAvailable:
						if row.ReplicaStatus == ReplicaStatusSyncFailed {
							nextStatus = ReplicaStatusSyncFailed
						} else {
							nextStatus = ReplicaStatusPendingSync
						}
					case row.LocalExpired || row.RemoteExpired:
						nextStatus = ReplicaStatusExpired
					default:
						nextStatus = ReplicaStatusMissingLocal
					}
				}
			}

			if row.LocalAvailable != nextLocal || row.LocalExpired != nextLocalExpired || row.ReplicaStatus != nextStatus {
				patches = append(patches, replicaPatch{
					relHash:        row.RelHash,
					version:        row.Version,
					localAvailable: nextLocal,
					localExpired:   nextLocalExpired,
					replicaStatus:  nextStatus,
				})
			}
		}

		// 2. 仅在有状态变化时用单个短事务按乐观版本 CAS 写回；并发期间版本已推进的行自动跳过绝不覆盖新状态。
		if len(patches) > 0 {
			wCtx, cancelWrite := c.readCtx(ctx)
			txErr := c.store.WithTx(wCtx, func(tx *gorm.DB) error {
				for _, p := range patches {
					if uErr := tx.Model(&storage.GalleryItemRow{}).
						Where("rel_hash = ? AND version = ?", p.relHash, p.version).
						Updates(map[string]any{
							"local_available": p.localAvailable,
							"local_expired":   p.localExpired,
							"replica_status":  p.replicaStatus,
							"version":         p.version + 1,
						}).Error; uErr != nil {
						return uErr
					}
				}
				return nil
			})
			cancelWrite()
			if txErr != nil {
				return available, missing, fmt.Errorf("sql catalog reconcile update failed: %w", txErr)
			}
		}

		if len(rows) < batchSize {
			break
		}
	}
	return available, missing, nil
}

// ReconcileStagingBlobs 按批次巡检私有暂存区（image_staging）内待补传原图的存在性与流式 SHA-256 完整性，
// 不在磁盘哈希期间占用数据库事务，写回严格携带 version 乐观 CAS。
func (c *SQLCatalog) ReconcileStagingBlobs(ctx context.Context, staging BlobStore) (available, missing int, err error) {
	return c.reconcileStagingBlobsWithMode(ctx, staging, false)
}

// ReconcileStagingBlobsFast 使用 O(1) Stat 与字节长度核对快速巡检私有暂存区待补传原图状态，写回携带 version 乐观 CAS。
func (c *SQLCatalog) ReconcileStagingBlobsFast(ctx context.Context, staging BlobStore) (available, missing int, err error) {
	return c.reconcileStagingBlobsWithMode(ctx, staging, true)
}

func (c *SQLCatalog) reconcileStagingBlobsWithMode(ctx context.Context, staging BlobStore, fast bool) (available, missing int, err error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return 0, 0, errors.New("media: sql catalog is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	const batchSize = 500
	var lastSeq uint64

	type stagingPatch struct {
		relHash          string
		version          uint64
		stagingAvailable bool
		replicaStatus    string
	}

	for {
		if err := ctx.Err(); err != nil {
			return available, missing, err
		}

		rCtx, cancelRead := c.readCtx(ctx)
		var rows []storage.GalleryItemRow
		qErr := c.store.DB().WithContext(rCtx).
			Select("seq_id", "rel_hash", "rel", "size_bytes", "sha256", "storage_mode", "staging_path", "staging_available", "local_available", "webdav_available", "local_expired", "remote_expired", "replica_status", "version").
			Where("seq_id > ? AND (staging_available = ? OR staging_path <> ?)", lastSeq, true, "").
			Order("seq_id ASC").
			Limit(batchSize).
			Find(&rows).Error
		cancelRead()
		if qErr != nil {
			return available, missing, fmt.Errorf("sql catalog reconcile staging query failed: %w", qErr)
		}
		if len(rows) == 0 {
			break
		}

		patches := make([]stagingPatch, 0)
		for _, row := range rows {
			lastSeq = row.SeqID
			stageRel := firstNonEmpty(strings.TrimSpace(row.StagingPath), row.Rel)
			var ok bool
			if fast {
				ok = verifyLocalBlobFast(staging, stageRel, row.SizeBytes)
			} else {
				ok = verifyLocalBlobIntegrity(staging, stageRel, row.SHA256)
			}

			var (
				nextStaging bool
				nextStatus  string
			)
			if ok {
				available++
				nextStaging = true
				switch {
				case row.WebDAVAvailable && !row.RemoteExpired:
					nextStatus = ReplicaStatusSynced
				case row.ReplicaStatus == ReplicaStatusSyncFailed:
					nextStatus = ReplicaStatusSyncFailed
				default:
					nextStatus = ReplicaStatusPendingSync
				}
			} else {
				missing++
				nextStaging = false
				switch {
				case row.WebDAVAvailable && !row.RemoteExpired:
					nextStatus = ReplicaStatusSynced
				case row.LocalAvailable && !row.LocalExpired:
					if row.ReplicaStatus == ReplicaStatusPendingSync || row.ReplicaStatus == ReplicaStatusSyncFailed {
						nextStatus = row.ReplicaStatus
					} else {
						nextStatus = ReplicaStatusAvailable
					}
				case row.LocalExpired || row.RemoteExpired:
					nextStatus = ReplicaStatusExpired
				default:
					nextStatus = ReplicaStatusMissingLocal
				}
			}

			if row.StagingAvailable != nextStaging || row.ReplicaStatus != nextStatus {
				patches = append(patches, stagingPatch{
					relHash:          row.RelHash,
					version:          row.Version,
					stagingAvailable: nextStaging,
					replicaStatus:    nextStatus,
				})
			}
		}

		if len(patches) > 0 {
			wCtx, cancelWrite := c.readCtx(ctx)
			txErr := c.store.WithTx(wCtx, func(tx *gorm.DB) error {
				for _, p := range patches {
					if uErr := tx.Model(&storage.GalleryItemRow{}).
						Where("rel_hash = ? AND version = ?", p.relHash, p.version).
						Updates(map[string]any{
							"staging_available": p.stagingAvailable,
							"replica_status":    p.replicaStatus,
							"version":           p.version + 1,
						}).Error; uErr != nil {
						return uErr
					}
				}
				return nil
			})
			cancelWrite()
			if txErr != nil {
				return available, missing, fmt.Errorf("sql catalog reconcile staging update failed: %w", txErr)
			}
		}

		if len(rows) < batchSize {
			break
		}
	}
	return available, missing, nil
}

var blobHashBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 32*1024)
		return &buf
	},
}

func verifyLocalBlobFast(blobs BlobStore, rel string, expectedSize int64) bool {
	if blobs == nil {
		return false
	}
	info, err := blobs.Stat(rel)
	if err != nil || info == nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if info.Size() < 0 {
		return false
	}
	return expectedSize <= 0 || info.Size() == expectedSize
}

func verifyLocalBlobIntegrity(blobs BlobStore, rel, expectedSHA256 string) bool {
	if blobs == nil {
		return false
	}
	expected := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if localStore, ok := blobs.(*LocalBlobStore); ok {
		if expected == "" {
			info, err := localStore.Stat(rel)
			return err == nil && info != nil && info.Size() >= 0
		}
		f, _, err := localStore.OpenRead(rel)
		if err != nil {
			return false
		}
		hasher := sha256.New()
		bufPtr := blobHashBufPool.Get().(*[]byte)
		_, copyErr := io.CopyBuffer(hasher, f, *bufPtr)
		blobHashBufPool.Put(bufPtr)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil {
			return false
		}
		return hex.EncodeToString(hasher.Sum(nil)) == expected
	}
	if !blobs.Exists(rel) {
		return false
	}
	if expected == "" {
		info, err := blobs.Stat(rel)
		return err == nil && info != nil && info.Size() >= 0
	}
	raw, err := blobs.Get(rel)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) == expected
}

// ListPage 使用索引条件、单次 GROUP BY 聚合与 LIMIT/OFFSET 分页查询图库列表，
// 避免在十万级以上条目下将全表加载到 Go 内存；同时按当前页 rel_hash 一次性批量装载标签（无 N+1）。
func (c *SQLCatalog) ListPage(ctx context.Context, query ListQuery) (GalleryResponse, error) {
	if c == nil || c.store == nil || c.store.DB() == nil {
		return GalleryResponse{}, errors.New("media: sql catalog is not initialized")
	}
	now := query.Now
	if now.IsZero() {
		now = time.Now()
	}
	qCtx, cancel := c.readCtx(ctx)
	defer cancel()
	db := c.store.DB().WithContext(qCtx)

	channelFilter := normalizeGalleryChannelFilter(query.Channel)
	applyBaseFilters := func(tx *gorm.DB) *gorm.DB {
		if channelFilter != "" {
			tx = tx.Where("LOWER(channel_id) = ?", channelFilter)
		}
		if startDate := strings.TrimSpace(query.StartDate); startDate != "" {
			tx = tx.Where("date_str >= ?", startDate)
		}
		if endDate := strings.TrimSpace(query.EndDate); endDate != "" {
			tx = tx.Where("date_str <= ?", endDate)
		}
		if tagFilter := strings.TrimSpace(query.Tag); tagFilter != "" && tagFilter != "all" {
			tagHash := storage.HashKeySHA256(tagFilter)
			tx = tx.Where(
				"EXISTS (SELECT 1 FROM "+storage.TableGalleryTags+" t WHERE t.rel_hash = "+storage.TableGalleryItems+".rel_hash AND t.tag_hash = ? AND t.tag = ?)",
				tagHash, tagFilter,
			)
		}
		if search := strings.ToLower(strings.TrimSpace(query.Search)); search != "" {
			pattern := "%" + escapeSQLLike(search) + "%"
			tx = tx.Where(
				"(LOWER(filename) LIKE ? ESCAPE '!' OR LOWER(rel) LIKE ? ESCAPE '!' OR LOWER(created_at_str) LIKE ? ESCAPE '!' OR LOWER(storage_mode) LIKE ? ESCAPE '!' OR EXISTS (SELECT 1 FROM "+storage.TableGalleryTags+" st WHERE st.rel_hash = "+storage.TableGalleryItems+".rel_hash AND LOWER(st.tag) LIKE ? ESCAPE '!'))",
				pattern, pattern, pattern, pattern, pattern,
			)
		}
		return tx
	}

	// 1. 聚合各媒体类型数量与大小（与 Gallery.List 语义一致：Counts 基于过滤后、MediaType 筛选前的基础集合）。
	type typeAgg struct {
		MediaType string `gorm:"column:media_type"`
		Cnt       int64  `gorm:"column:cnt"`
		SizeSum   int64  `gorm:"column:size_sum"`
	}
	var aggs []typeAgg
	if err := applyBaseFilters(db.Model(&storage.GalleryItemRow{})).
		Select("media_type, COUNT(*) AS cnt, COALESCE(SUM(size_bytes), 0) AS size_sum").
		Group("media_type").
		Scan(&aggs).Error; err != nil {
		return GalleryResponse{}, fmt.Errorf("sql catalog list aggregate failed: %w", err)
	}

	var (
		counts     Counts
		sizeAll    int64
		sizeByType = map[MediaType]int64{}
	)
	for _, a := range aggs {
		cnt := int(a.Cnt)
		counts.All += cnt
		sizeAll += a.SizeSum
		mt := MediaType(strings.ToLower(strings.TrimSpace(a.MediaType)))
		switch mt {
		case TypeVideo:
			counts.Video += cnt
			sizeByType[TypeVideo] += a.SizeSum
		case TypeMusic:
			counts.Music += cnt
			sizeByType[TypeMusic] += a.SizeSum
		default:
			counts.Image += cnt
			sizeByType[TypeImage] += a.SizeSum
		}
	}

	wanted := MediaType(strings.ToLower(strings.TrimSpace(string(query.MediaType))))
	if wanted == "" {
		wanted = TypeAll
	}
	total := counts.All
	totalSize := sizeAll
	if wanted != TypeAll {
		switch wanted {
		case TypeVideo:
			total = counts.Video
		case TypeMusic:
			total = counts.Music
		default:
			total = counts.Image
		}
		totalSize = sizeByType[wanted]
	}

	page, pageSize, pageCount, offset := pageMeta(total, query.Limit, query.Offset)

	// 2. 仅拉取当前页记录（走索引排序与 LIMIT/OFFSET）。
	var rows []storage.GalleryItemRow
	if total > 0 {
		pageQuery := applyBaseFilters(db.Model(&storage.GalleryItemRow{}))
		if wanted != TypeAll {
			pageQuery = pageQuery.Where("media_type = ?", string(wanted))
		}
		pageQuery = pageQuery.Order("mtime_s DESC, created_at_str DESC, rel DESC")
		if query.Limit > 0 {
			pageQuery = pageQuery.Limit(pageSize).Offset(offset)
		}
		if err := pageQuery.Find(&rows).Error; err != nil {
			return GalleryResponse{}, fmt.Errorf("sql catalog list page query failed: %w", err)
		}
	}

	// 3. 一次性批量加载本页 rel_hash 对应的全部标签（单次 IN 查询，0 次 N+1）。
	tagsByRelHash := make(map[string][]string, len(rows))
	if len(rows) > 0 {
		relHashes := make([]string, 0, len(rows))
		for _, r := range rows {
			relHashes = append(relHashes, r.RelHash)
		}
		var tagRows []storage.GalleryTagRow
		if err := db.Where("rel_hash IN ?", relHashes).Order("seq_id ASC").Find(&tagRows).Error; err != nil {
			return GalleryResponse{}, fmt.Errorf("sql catalog batch load page tags failed: %w", err)
		}
		for _, tr := range tagRows {
			tagsByRelHash[tr.RelHash] = append(tagsByRelHash[tr.RelHash], tr.Tag)
		}
	}

	pageItems := make([]MediaMetadata, 0, len(rows))
	for _, row := range rows {
		item := galleryRowToMetadata(row)
		if tags := tagsByRelHash[row.RelHash]; len(tags) > 0 {
			item.Tags = append([]string{}, tags...)
		} else {
			item.Tags = []string{}
		}
		item.Type = DetectMediaType(string(item.Type), item.Rel)
		item = ApplyReplicaExpiry(item, now, query.RetentionDays, query.WebDAVRetentionDays, query.WebDAVAutoCleanup)
		item = withPublicURLs(item, query.BaseURL)
		pageItems = append(pageItems, item)
	}

	groups := []GalleryGroup{}
	seen := map[string]int{}
	for _, item := range pageItems {
		if idx, ok := seen[item.Date]; ok {
			groups[idx].Items = append(groups[idx].Items, item)
			continue
		}
		seen[item.Date] = len(groups)
		groups = append(groups, GalleryGroup{Date: item.Date, Items: []MediaMetadata{item}})
	}

	return GalleryResponse{
		Items:         pageItems,
		Groups:        groups,
		Total:         total,
		TotalSize:     totalSize,
		Counts:        counts,
		RetentionDays: query.RetentionDays,
		Limit:         pageSize,
		Offset:        offset,
		Page:          page,
		PageSize:      pageSize,
		PageCount:     pageCount,
		HasMore:       page < pageCount,
		MediaType:     wanted,
	}, nil
}

func escapeSQLLike(raw string) string {
	r := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return r.Replace(raw)
}

func normalizeReplicaStatus(explicit string, localAvail, webdavAvail bool) string {
	switch strings.ToLower(strings.TrimSpace(explicit)) {
	case ReplicaStatusAvailable,
		ReplicaStatusMissingLocal,
		ReplicaStatusPendingSync,
		ReplicaStatusSynced,
		ReplicaStatusSyncFailed,
		ReplicaStatusExpired:
		return strings.ToLower(strings.TrimSpace(explicit))
	}
	switch {
	case webdavAvail:
		return ReplicaStatusSynced
	case localAvail:
		return ReplicaStatusAvailable
	default:
		return ReplicaStatusMissingLocal
	}
}

func metadataToGalleryRow(item MediaMetadata) (storage.GalleryItemRow, error) {
	extra := cloneMap(item.Extra)
	ownerKeyID := firstNonEmpty(asString(extra["api_key_id"]), asString(extra["owner_id"]))
	taskID := firstNonEmpty(strings.TrimSpace(item.TaskID), asString(extra["task_id"]))
	shaHex := strings.ToLower(firstNonEmpty(strings.TrimSpace(item.SHA256), asString(extra["sha256"])))
	imageIdx := 0
	if rawIdx, ok := extra["image_index"]; ok && rawIdx != nil {
		imageIdx = int(asInt64(rawIdx))
	}
	if ownerKeyID != "" && asString(extra["api_key_id"]) == "" && asString(extra["owner_id"]) == "" {
		extra["api_key_id"] = ownerKeyID
	}
	if shaHex != "" {
		extra["sha256"] = shaHex
	}
	if taskID != "" {
		extra["task_id"] = taskID
	}
	replicaStatus := normalizeReplicaStatus(firstNonEmpty(item.ReplicaStatus, asString(extra["replica_status"])), item.Local, item.WebDAV)
	extra["replica_status"] = replicaStatus

	mtime := item.MTime
	if mtime == 0 && strings.TrimSpace(item.CreatedAt) != "" {
		if parsed, ok := parseCreatedAt(item.CreatedAt); ok {
			mtime = parsed.Unix()
		}
	}

	extraRaw, err := json.Marshal(extra)
	if err != nil {
		return storage.GalleryItemRow{}, fmt.Errorf("sql catalog encode extra_json: %w", err)
	}
	if len(extraRaw) == 0 {
		extraRaw = []byte("{}")
	}

	var widthPtr, heightPtr *int
	if item.Width != nil {
		w := *item.Width
		widthPtr = &w
	}
	if item.Height != nil {
		h := *item.Height
		heightPtr = &h
	}

	var firstVerifiedPtr *int64
	if item.FirstVerifiedAtS != nil && *item.FirstVerifiedAtS > 0 {
		v := *item.FirstVerifiedAtS
		firstVerifiedPtr = &v
	}

	mediaType := string(DetectMediaType(string(item.Type), item.Rel))
	filename := firstNonEmpty(strings.TrimSpace(item.Filename), strings.TrimSpace(item.Name), path.Base(item.Rel))

	return storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(item.Rel),
		Rel:              item.Rel,
		Filename:         filename,
		MediaType:        mediaType,
		DateStr:          firstNonEmpty(strings.TrimSpace(item.Date), DateFromRel(item.Rel, "")),
		SizeBytes:        item.Size,
		Width:            widthPtr,
		Height:           heightPtr,
		SHA256:           shaHex,
		OwnerKeyID:       ownerKeyID,
		TaskID:           taskID,
		ImageIndex:       imageIdx,
		ChannelID:        mediaItemChannelID(item),
		Model:            strings.TrimSpace(item.Model),
		Operation:        strings.TrimSpace(item.Operation),
		CallID:           strings.TrimSpace(item.CallID),
		TraceID:          strings.TrimSpace(item.TraceID),
		StorageMode:      firstNonEmpty(strings.TrimSpace(item.Storage), "local"),
		LocalAvailable:   item.Local,
		WebDAVAvailable:  item.WebDAV,
		WebDAVNodeID:     strings.TrimSpace(item.WebDAVNodeID),
		RemoteObjectPath: strings.TrimSpace(item.RemoteObjectPath),
		RemoteURL:        strings.TrimSpace(item.RemoteURL),
		StagingPath:      strings.TrimSpace(item.StagingPath),
		StagingAvailable: item.StagingAvailable,
		FirstVerifiedAtS: firstVerifiedPtr,
		LocalExpired:     item.LocalExpired,
		RemoteExpired:    item.RemoteExpired,
		LastSyncError:    strings.TrimSpace(item.LastSyncError),
		Version:          1,
		ReplicaStatus:    replicaStatus,
		CreatedAtStr:     strings.TrimSpace(item.CreatedAt),
		MTimeS:           mtime,
		ExtraJSON:        storage.JSONText(extraRaw),
	}, nil
}

func galleryRowToMetadata(row storage.GalleryItemRow) MediaMetadata {
	extra := map[string]any{}
	if trimmed := strings.TrimSpace(string(row.ExtraJSON)); trimmed != "" && trimmed != "null" {
		_ = jsonio.Unmarshal([]byte(trimmed), &extra)
		if extra == nil {
			extra = map[string]any{}
		}
	}
	if row.OwnerKeyID != "" && asString(extra["api_key_id"]) == "" && asString(extra["owner_id"]) == "" {
		extra["api_key_id"] = row.OwnerKeyID
	}
	if row.SHA256 != "" && asString(extra["sha256"]) == "" {
		extra["sha256"] = row.SHA256
	}
	if row.TaskID != "" && asString(extra["task_id"]) == "" {
		extra["task_id"] = row.TaskID
	}
	if _, hasIdx := extra["image_index"]; !hasIdx && row.TaskID != "" {
		extra["image_index"] = row.ImageIndex
	}
	replicaStatus := normalizeReplicaStatus(row.ReplicaStatus, row.LocalAvailable, row.WebDAVAvailable)
	extra["replica_status"] = replicaStatus

	var widthPtr, heightPtr *int
	if row.Width != nil {
		w := *row.Width
		widthPtr = &w
	}
	if row.Height != nil {
		h := *row.Height
		heightPtr = &h
	}
	var firstVerifiedPtr *int64
	var firstVerifiedStr string
	if row.FirstVerifiedAtS != nil && *row.FirstVerifiedAtS > 0 {
		v := *row.FirstVerifiedAtS
		firstVerifiedPtr = &v
		firstVerifiedStr = time.Unix(v, 0).UTC().Format(time.RFC3339)
	}

	filename := firstNonEmpty(row.Filename, path.Base(row.Rel))
	item := MediaMetadata{
		Rel:              row.Rel,
		Path:             row.Rel,
		Name:             filename,
		Filename:         filename,
		Size:             row.SizeBytes,
		CreatedAt:        row.CreatedAtStr,
		MTime:            row.MTimeS,
		Date:             firstNonEmpty(row.DateStr, DateFromRel(row.Rel, "")),
		Type:             DetectMediaType(row.MediaType, row.Rel),
		Tags:             []string{},
		Storage:          firstNonEmpty(row.StorageMode, "local"),
		Local:            row.LocalAvailable,
		WebDAV:           row.WebDAVAvailable,
		RemoteURL:        row.RemoteURL,
		ReplicaStatus:    replicaStatus,
		StagingPath:      row.StagingPath,
		StagingAvailable: row.StagingAvailable,
		WebDAVNodeID:     row.WebDAVNodeID,
		RemoteObjectPath: row.RemoteObjectPath,
		FirstVerifiedAtS: firstVerifiedPtr,
		FirstVerifiedAt:  firstVerifiedStr,
		LocalExpired:     row.LocalExpired,
		RemoteExpired:    row.RemoteExpired,
		LastSyncError:    row.LastSyncError,
		SHA256:           row.SHA256,
		Width:            widthPtr,
		Height:           heightPtr,
		ChannelID:        row.ChannelID,
		Model:            row.Model,
		Operation:        row.Operation,
		CallID:           row.CallID,
		TraceID:          row.TraceID,
		TaskID:           row.TaskID,
		Extra:            extra,
	}
	syncProvenance(&item)
	return item
}

// SQLTagStore 是基于 *storage.SQLStore（jm_gallery_tags）实现的图库标签仓储，
// 通过 rel_hash + tag_hash（SHA-256）在 SQLite / MySQL / PostgreSQL 三库间保证严格大小写敏感的标签唯一性。
type SQLTagStore struct {
	store *storage.SQLStore
}

// NewSQLTagStore 构造关系数据库图库标签仓储。
func NewSQLTagStore(store *storage.SQLStore) (*SQLTagStore, error) {
	if store == nil || store.DB() == nil {
		return nil, errors.New("media: sql tag store requires non-nil SQLStore")
	}
	return &SQLTagStore{store: store}, nil
}

// Store 返回底层共享 *storage.SQLStore。
func (s *SQLTagStore) Store() *storage.SQLStore {
	if s == nil {
		return nil
	}
	return s.store
}

func (s *SQLTagStore) readCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultSQLMediaTimeout)
}

func (s *SQLTagStore) Get(rel string) []string {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return []string{}
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil
	}
	ctx, cancel := s.readCtx(context.Background())
	defer cancel()

	var rows []storage.GalleryTagRow
	if err := s.store.DB().WithContext(ctx).
		Select("tag").
		Where("rel_hash = ?", storage.HashKeySHA256(normalized)).
		Order("seq_id ASC").
		Find(&rows).Error; err != nil || len(rows) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Tag)
	}
	return out
}

func (s *SQLTagStore) Set(rel string, tags []string) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("media: sql tag store is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil, err
	}
	cleaned := NormalizeTags(tags)
	relHash := storage.HashKeySHA256(normalized)
	nowMs := time.Now().UTC().UnixMilli()

	ctx, cancel := s.readCtx(context.Background())
	defer cancel()
	err = s.store.WithTx(ctx, func(tx *gorm.DB) error {
		return replaceRelTagsTx(tx, relHash, normalized, cleaned, nowMs)
	})
	if err != nil {
		return nil, err
	}
	return append([]string{}, cleaned...), nil
}

func (s *SQLTagStore) Add(rel string, tags ...string) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("media: sql tag store is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil, err
	}
	relHash := storage.HashKeySHA256(normalized)
	nowMs := time.Now().UTC().UnixMilli()

	var merged []string
	ctx, cancel := s.readCtx(context.Background())
	defer cancel()
	err = s.store.WithTx(ctx, func(tx *gorm.DB) error {
		existing, loadErr := loadRelTagsTx(tx, relHash)
		if loadErr != nil {
			return loadErr
		}
		existingSet := make(map[string]struct{}, len(existing))
		for _, t := range existing {
			existingSet[t] = struct{}{}
		}
		merged = NormalizeTags(append(append([]string{}, existing...), tags...))
		toInsert := make([]storage.GalleryTagRow, 0)
		for _, tag := range merged {
			if _, ok := existingSet[tag]; ok {
				continue
			}
			toInsert = append(toInsert, storage.GalleryTagRow{
				RelHash:     relHash,
				Rel:         normalized,
				TagHash:     storage.HashKeySHA256(tag),
				Tag:         tag,
				CreatedAtMs: nowMs,
			})
		}
		if len(toInsert) > 0 {
			return tx.Create(&toInsert).Error
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return append([]string{}, merged...), nil
}

func (s *SQLTagStore) Remove(rel string, tags ...string) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("media: sql tag store is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil, err
	}
	relHash := storage.HashKeySHA256(normalized)
	drop := NormalizeTags(tags)
	dropHashes := make([]string, 0, len(drop))
	for _, t := range drop {
		dropHashes = append(dropHashes, storage.HashKeySHA256(t))
	}

	var remaining []string
	ctx, cancel := s.readCtx(context.Background())
	defer cancel()
	err = s.store.WithTx(ctx, func(tx *gorm.DB) error {
		if len(dropHashes) > 0 {
			if delErr := tx.Where("rel_hash = ? AND tag_hash IN ?", relHash, dropHashes).
				Delete(&storage.GalleryTagRow{}).Error; delErr != nil {
				return delErr
			}
		}
		var loadErr error
		remaining, loadErr = loadRelTagsTx(tx, relHash)
		return loadErr
	})
	if err != nil {
		return nil, err
	}
	return append([]string{}, remaining...), nil
}

func (s *SQLTagStore) Delete(rel string) error {
	if s == nil || s.store == nil {
		return errors.New("media: sql tag store is not initialized")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return err
	}
	relHash := storage.HashKeySHA256(normalized)
	ctx, cancel := s.readCtx(context.Background())
	defer cancel()
	return s.store.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Where("rel_hash = ?", relHash).Delete(&storage.GalleryTagRow{}).Error
	})
}

func (s *SQLTagStore) DeleteTag(tag string) (int, error) {
	if s == nil || s.store == nil {
		return 0, errors.New("media: sql tag store is not initialized")
	}
	wanted := strings.TrimSpace(tag)
	if wanted == "" {
		return 0, nil
	}
	tagHash := storage.HashKeySHA256(wanted)
	var removed int
	ctx, cancel := s.readCtx(context.Background())
	defer cancel()
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		res := tx.Where("tag_hash = ? AND tag = ?", tagHash, wanted).Delete(&storage.GalleryTagRow{})
		if res.Error != nil {
			return res.Error
		}
		removed = int(res.RowsAffected)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// List 返回全部去重且严格区分大小写的标签列表（按 Go 词典序升序）。
// 使用 DISTINCT (tag_hash, tag) 避免 MySQL 默认大小写不敏感排序规则折叠 "Go" 与 "go"。
func (s *SQLTagStore) List() []string {
	tags, err := s.ListStrict(context.Background())
	if err != nil {
		return []string{}
	}
	return tags
}

// ListStrict 返回全部去重且严格区分大小写的标签列表（按 Go 词典序升序），
// 并在底层数据库不可用或查询失败时显式返回错误，不以空切片遮蔽故障。
func (s *SQLTagStore) ListStrict(ctx context.Context) ([]string, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil, errors.New("media: sql tag store is not initialized")
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()

	type distinctTag struct {
		TagHash string `gorm:"column:tag_hash"`
		Tag     string `gorm:"column:tag"`
	}
	var rows []distinctTag
	if err := s.store.DB().WithContext(qCtx).
		Model(&storage.GalleryTagRow{}).
		Select("DISTINCT tag_hash, tag").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("sql tag store list failed: %w", err)
	}
	if len(rows) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(rows))
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.Tag == "" {
			continue
		}
		if _, ok := seen[r.Tag]; ok {
			continue
		}
		seen[r.Tag] = struct{}{}
		out = append(out, r.Tag)
	}
	sort.Strings(out)
	return out, nil
}

func (s *SQLTagStore) All() map[string][]string {
	all, err := s.AllStrict(context.Background())
	if err != nil {
		return map[string][]string{}
	}
	return all
}

// AllStrict 返回全部图片的标签映射，并在底层数据库不可用或查询失败时显式返回错误。
func (s *SQLTagStore) AllStrict(ctx context.Context) (map[string][]string, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil, errors.New("media: sql tag store is not initialized")
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()
	var rows []storage.GalleryTagRow
	if err := s.store.DB().WithContext(qCtx).
		Select("rel", "tag").
		Order("seq_id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("sql tag store load all failed: %w", err)
	}
	out := make(map[string][]string)
	for _, r := range rows {
		out[r.Rel] = append(out[r.Rel], r.Tag)
	}
	return out, nil
}

func loadRelTagsTx(tx *gorm.DB, relHash string) ([]string, error) {
	var rows []storage.GalleryTagRow
	if err := tx.Select("tag").Where("rel_hash = ?", relHash).Order("seq_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Tag)
	}
	return out, nil
}

func replaceRelTagsTx(tx *gorm.DB, relHash, rel string, tags []string, nowMs int64) error {
	if err := tx.Where("rel_hash = ?", relHash).Delete(&storage.GalleryTagRow{}).Error; err != nil {
		return err
	}
	if len(tags) == 0 {
		return nil
	}
	rows := make([]storage.GalleryTagRow, 0, len(tags))
	for _, tag := range tags {
		rows = append(rows, storage.GalleryTagRow{
			RelHash:     relHash,
			Rel:         rel,
			TagHash:     storage.HashKeySHA256(tag),
			Tag:         tag,
			CreatedAtMs: nowMs,
		})
	}
	return tx.Create(&rows).Error
}

// SQLGalleryTagDomain 是基于 *storage.SQLStore（jm_gallery_items / jm_gallery_tags / jm_domain_meta）
// 实现的 GalleryTagRepository：
//   - 核验目标图片存在于 jm_gallery_items；
//   - 在单个原子短事务内执行 expected_generation CAS、标签替换/全局删除与 jm_domain_meta(gallery) generation 递增；
//   - 真正 no-op（标签无变化或删除未命中任何图片）不写库、不递增 generation、不占用幂等键；
//   - 维护有界 FIFO 写幂等缓存并在 Reload 时与数据库持久化 generation 同步。
type SQLGalleryTagDomain struct {
	store *storage.SQLStore

	mu        sync.Mutex
	gen       uint64
	idem      map[string]galleryIdemRecord
	idemOrder []string
	audit     GalleryAuditFunc
}

// NewSQLGalleryTagDomain 构造基于关系数据库的图库标签写事务域并从 jm_domain_meta 加载当前 generation。
func NewSQLGalleryTagDomain(store *storage.SQLStore) (*SQLGalleryTagDomain, error) {
	if store == nil || store.DB() == nil {
		return nil, errors.New("media: sql gallery tag domain requires non-nil SQLStore")
	}
	d := &SQLGalleryTagDomain{
		store: store,
		idem:  map[string]galleryIdemRecord{},
	}
	if err := d.Reload(context.Background()); err != nil {
		return nil, err
	}
	return d, nil
}

// SetAuditFunc 绑定可选审计回调（与 GalleryDomain 语义一致：在锁外同步调用）。
func (d *SQLGalleryTagDomain) SetAuditFunc(fn GalleryAuditFunc) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.audit = fn
	d.mu.Unlock()
}

func (d *SQLGalleryTagDomain) emitAudit(ev *GalleryAuditEvent) {
	if d == nil || ev == nil {
		return
	}
	d.mu.Lock()
	fn := d.audit
	current := d.gen
	d.mu.Unlock()
	if fn != nil {
		emitted := *ev
		emitted.CurrentGeneration = current
		fn(emitted)
	}
}

// Reload 从 jm_domain_meta(gallery) 刷新持久化 generation 并清空旧幂等缓存（用于恢复后切换）。
func (d *SQLGalleryTagDomain) Reload(ctx context.Context) error {
	if d == nil || d.store == nil {
		return &GalleryWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gen, err := d.store.GetDomainGeneration(ctx, storage.DomainGallery)
	if err != nil {
		return &GalleryUnavailableError{Err: err}
	}
	d.mu.Lock()
	d.gen = gen
	d.idem = map[string]galleryIdemRecord{}
	d.idemOrder = nil
	d.mu.Unlock()
	return nil
}

// Generation 返回当前 gallery 域持久化 generation。
func (d *SQLGalleryTagDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// SetTags 在原子短事务内设置单张图库图片的标签集合（空集合删除全部标签），仅在真实变更时推进 generation。
func (d *SQLGalleryTagDomain) SetTags(
	ctx context.Context,
	rel string,
	tags []string,
	meta GalleryWriteMeta,
	actor GalleryActor,
) (GalleryTagResult, error) {
	if d == nil || d.store == nil {
		return GalleryTagResult{}, &GalleryWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, err
	}
	result, auditEv, err := d.setTagsLocked(ctx, rel, tags, meta, actor)
	if err != nil {
		return GalleryTagResult{}, err
	}
	d.emitAudit(auditEv)
	return result, nil
}

// DeleteTag 在原子短事务内从所有图库条目删除指定大小写敏感标签，仅在命中至少 1 条时推进 generation。
func (d *SQLGalleryTagDomain) DeleteTag(
	ctx context.Context,
	tag string,
	meta GalleryWriteMeta,
	actor GalleryActor,
) (GalleryTagResult, error) {
	if d == nil || d.store == nil {
		return GalleryTagResult{}, &GalleryWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, err
	}
	result, auditEv, err := d.deleteTagLocked(ctx, tag, meta, actor)
	if err != nil {
		return GalleryTagResult{}, err
	}
	d.emitAudit(auditEv)
	return result, nil
}

func (d *SQLGalleryTagDomain) setTagsLocked(
	ctx context.Context,
	rel string,
	tags []string,
	meta GalleryWriteMeta,
	actor GalleryActor,
) (GalleryTagResult, *GalleryAuditEvent, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	normRel, err := NormalizeRelativePath(rel)
	if err != nil {
		return GalleryTagResult{}, nil, &GalleryValidationError{Message: "invalid image path"}
	}
	normTags := NormalizeTags(tags)
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := galleryFingerprint(actor.ID, "set_tags", map[string]any{"rel": normRel, "tags": normTags})

	if rec, idemErr := d.checkIdemLocked(key, actor.ID, fp); idemErr != nil {
		return GalleryTagResult{}, nil, idemErr
	} else if rec != nil {
		return d.replayIdemLocked(rec, normTags), nil, nil
	}

	relHash := storage.HashKeySHA256(normRel)
	nowMs := time.Now().UTC().UnixMilli()

	var (
		domainErr  error
		result     GalleryTagResult
		auditEv    *GalleryAuditEvent
		changed    bool
		finalGen   uint64
		snapshotID string
	)

	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		curGen, genErr := readDomainGenerationTx(tx, storage.DomainGallery)
		if genErr != nil {
			return genErr
		}
		finalGen = curGen

		var itemRow storage.GalleryItemRow
		findErr := tx.Select("rel_hash").
			Where("rel_hash = ?", relHash).
			First(&itemRow).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			domainErr = &GalleryNotFoundError{Message: "image not found"}
			return domainErr
		}
		if findErr != nil {
			return findErr
		}

		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != curGen {
			domainErr = &GalleryGenerationConflictError{
				Domain:   storage.DomainGallery,
				Expected: *meta.ExpectedGeneration,
				Current:  curGen,
			}
			return domainErr
		}

		existingTags, loadErr := loadRelTagsTx(tx, relHash)
		if loadErr != nil {
			return loadErr
		}
		if tagsEqual(existingTags, normTags) {
			result = GalleryTagResult{
				Tags:               append([]string{}, normTags...),
				Generation:         curGen,
				CurrentGeneration:  curGen,
				PreviousGeneration: curGen,
			}
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "image",
				TargetID:    normRel,
				TargetLabel: normRel,
				ScopeKind:   "single",
				Diff: map[string]any{
					"tags":      map[string]any{"before": existingTags, "after": normTags},
					"unchanged": true,
				},
				Summary:            fmt.Sprintf("设置图片标签 %s（无变化）", normRel),
				SkipIdempotencyKey: true,
			})
		}

		if repErr := replaceRelTagsTx(tx, relHash, normRel, normTags, nowMs); repErr != nil {
			return repErr
		}
		prevGen, nextGen, nextErr := d.store.NextDomainGeneration(tx, storage.DomainGallery, nowMs)
		if nextErr != nil {
			return nextErr
		}
		if auditErr := storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "image",
			TargetID:    normRel,
			TargetLabel: normRel,
			ScopeKind:   "single",
			Diff: map[string]any{
				"tags": map[string]any{"before": existingTags, "after": normTags},
			},
			Summary: fmt.Sprintf("设置图片 %s 标签（%d 项）", normRel, len(normTags)),
		}); auditErr != nil {
			return auditErr
		}
		finalGen = nextGen
		changed = true
		snapshotID, _ = jsonio.Checksum(map[string]any{
			"domain":     storage.DomainGallery,
			"op":         "set_tags",
			"rel_hash":   relHash,
			"tags":       normTags,
			"generation": nextGen,
		})
		result = GalleryTagResult{
			Tags:               append([]string{}, normTags...),
			Generation:         nextGen,
			CurrentGeneration:  nextGen,
			PreviousGeneration: prevGen,
			SnapshotID:         snapshotID,
		}
		auditEv = &GalleryAuditEvent{
			Domain:             storage.DomainGallery,
			Action:             "set_tags",
			Actor:              actor.ID,
			Fingerprint:        fp,
			Count:              len(normTags),
			Generation:         nextGen,
			CurrentGeneration:  nextGen,
			PreviousGeneration: prevGen,
			SnapshotID:         snapshotID,
			RequestID:          actor.RequestID,
			TraceID:            actor.TraceID,
			Result:             "ok",
		}
		return nil
	})
	if domainErr != nil {
		d.gen = finalGen
		return GalleryTagResult{}, nil, domainErr
	}
	if txErr != nil {
		if errors.Is(txErr, context.Canceled) || errors.Is(txErr, context.DeadlineExceeded) ||
			errors.Is(txErr, storage.ErrAuditUnavailable) || errors.Is(txErr, storage.ErrAuditIdempotencyConflict) {
			return GalleryTagResult{}, nil, txErr
		}
		return GalleryTagResult{}, nil, &GalleryUnavailableError{Err: txErr}
	}

	d.gen = finalGen
	if changed && key != "" {
		d.storeIdemLocked(key, galleryIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "set_tags",
			Generation:         result.Generation,
			PreviousGeneration: result.PreviousGeneration,
			SnapshotID:         snapshotID,
		})
	}
	return result, auditEv, nil
}

func (d *SQLGalleryTagDomain) deleteTagLocked(
	ctx context.Context,
	tag string,
	meta GalleryWriteMeta,
	actor GalleryActor,
) (GalleryTagResult, *GalleryAuditEvent, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return GalleryTagResult{}, nil, err
	}
	wanted := strings.TrimSpace(tag)
	if wanted == "" {
		return GalleryTagResult{}, nil, &GalleryValidationError{Message: "tag is required"}
	}
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := galleryFingerprint(actor.ID, "delete_tag", map[string]any{"tag": wanted})

	if rec, idemErr := d.checkIdemLocked(key, actor.ID, fp); idemErr != nil {
		return GalleryTagResult{}, nil, idemErr
	} else if rec != nil {
		return d.replayIdemLocked(rec, nil), nil, nil
	}

	tagHash := storage.HashKeySHA256(wanted)
	nowMs := time.Now().UTC().UnixMilli()

	var (
		domainErr  error
		result     GalleryTagResult
		auditEv    *GalleryAuditEvent
		changed    bool
		finalGen   uint64
		snapshotID string
	)

	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		curGen, genErr := readDomainGenerationTx(tx, storage.DomainGallery)
		if genErr != nil {
			return genErr
		}
		finalGen = curGen

		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != curGen {
			domainErr = &GalleryGenerationConflictError{
				Domain:   storage.DomainGallery,
				Expected: *meta.ExpectedGeneration,
				Current:  curGen,
			}
			return domainErr
		}

		res := tx.Where("tag_hash = ? AND tag = ?", tagHash, wanted).Delete(&storage.GalleryTagRow{})
		if res.Error != nil {
			return res.Error
		}
		removedFrom := int(res.RowsAffected)
		if removedFrom == 0 {
			result = GalleryTagResult{
				RemovedFrom:        0,
				Generation:         curGen,
				CurrentGeneration:  curGen,
				PreviousGeneration: curGen,
			}
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "image_tag",
				TargetID:    wanted,
				TargetLabel: wanted,
				ScopeKind:   "global",
				Diff: map[string]any{
					"tag":          wanted,
					"removed_from": 0,
				},
				Summary:            fmt.Sprintf("全局删除图片标签 %s（未命中图片）", wanted),
				SkipIdempotencyKey: true,
			})
		}

		prevGen, nextGen, nextErr := d.store.NextDomainGeneration(tx, storage.DomainGallery, nowMs)
		if nextErr != nil {
			return nextErr
		}
		if auditErr := storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "image_tag",
			TargetID:    wanted,
			TargetLabel: wanted,
			ScopeKind:   "global",
			Diff: map[string]any{
				"tag":          wanted,
				"removed_from": removedFrom,
			},
			Summary: fmt.Sprintf("全局删除图片标签 %s（影响 %d 张图片）", wanted, removedFrom),
		}); auditErr != nil {
			return auditErr
		}
		finalGen = nextGen
		changed = true
		snapshotID, _ = jsonio.Checksum(map[string]any{
			"domain":       storage.DomainGallery,
			"op":           "delete_tag",
			"tag_hash":     tagHash,
			"removed_from": removedFrom,
			"generation":   nextGen,
		})
		result = GalleryTagResult{
			RemovedFrom:        removedFrom,
			Generation:         nextGen,
			CurrentGeneration:  nextGen,
			PreviousGeneration: prevGen,
			SnapshotID:         snapshotID,
		}
		auditEv = &GalleryAuditEvent{
			Domain:             storage.DomainGallery,
			Action:             "delete_tag",
			Actor:              actor.ID,
			Fingerprint:        fp,
			Count:              removedFrom,
			Generation:         nextGen,
			CurrentGeneration:  nextGen,
			PreviousGeneration: prevGen,
			SnapshotID:         snapshotID,
			RequestID:          actor.RequestID,
			TraceID:            actor.TraceID,
			Result:             "ok",
		}
		return nil
	})
	if domainErr != nil {
		d.gen = finalGen
		return GalleryTagResult{}, nil, domainErr
	}
	if txErr != nil {
		if errors.Is(txErr, context.Canceled) || errors.Is(txErr, context.DeadlineExceeded) ||
			errors.Is(txErr, storage.ErrAuditUnavailable) || errors.Is(txErr, storage.ErrAuditIdempotencyConflict) {
			return GalleryTagResult{}, nil, txErr
		}
		return GalleryTagResult{}, nil, &GalleryUnavailableError{Err: txErr}
	}

	d.gen = finalGen
	if changed && key != "" {
		d.storeIdemLocked(key, galleryIdemRecord{
			Actor:              actor.ID,
			Fingerprint:        fp,
			Op:                 "delete_tag",
			RemovedFrom:        result.RemovedFrom,
			Generation:         result.Generation,
			PreviousGeneration: result.PreviousGeneration,
			SnapshotID:         snapshotID,
		})
	}
	return result, auditEv, nil
}

func readDomainGenerationTx(tx *gorm.DB, domain string) (uint64, error) {
	var row storage.DomainMetaRow
	err := tx.Where("domain = ?", strings.ToLower(strings.TrimSpace(domain))).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.Generation, nil
}

func (d *SQLGalleryTagDomain) checkIdemLocked(key, actorID, fp string) (*galleryIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			cp := rec
			return &cp, nil
		}
		return nil, &GalleryIdempotencyConflictError{Key: key}
	}
	return nil, nil
}

func (d *SQLGalleryTagDomain) storeIdemLocked(key string, rec galleryIdemRecord) {
	if d.idem == nil {
		d.idem = map[string]galleryIdemRecord{}
	}
	d.idem[key] = rec
	d.idemOrder = append(d.idemOrder, key)
	for len(d.idem) > galleryIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

func (d *SQLGalleryTagDomain) replayIdemLocked(rec *galleryIdemRecord, replayTags []string) GalleryTagResult {
	result := GalleryTagResult{
		RemovedFrom:        rec.RemovedFrom,
		Generation:         rec.Generation,
		CurrentGeneration:  d.gen,
		PreviousGeneration: rec.PreviousGeneration,
		Idempotent:         true,
		Degraded:           rec.Degraded,
		SnapshotID:         rec.SnapshotID,
	}
	if rec.Op == "set_tags" {
		result.Tags = append([]string{}, replayTags...)
	}
	return result
}

func canDelegatePagedTags(cat Catalog, tags TagStore) bool {
	if tags == nil {
		return true
	}
	sqlCat, okCat := cat.(*SQLCatalog)
	if !okCat || sqlCat == nil {
		return false
	}
	sqlTags, okTags := tags.(*SQLTagStore)
	if !okTags {
		return false
	}
	if sqlTags == nil {
		return true
	}
	return sqlCat.store != nil && sqlCat.store == sqlTags.store
}

var (
	_ Catalog              = (*SQLCatalog)(nil)
	_ PagedCatalog         = (*SQLCatalog)(nil)
	_ TaskCatalog          = (*SQLCatalog)(nil)
	_ TagStore             = (*SQLTagStore)(nil)
	_ GalleryTagRepository = (*SQLGalleryTagDomain)(nil)
)
