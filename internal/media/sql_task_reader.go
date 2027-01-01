package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const (
	defaultImageTaskListPageSize = 20
	maxImageTaskListPageSize     = 500
	defaultPendingListPageSize   = 50
	maxPendingListPageSize       = 500

	maxRelatedLogTraceCandidates = 25
	maxRelatedLogReturnedItems   = 20
	sqlTaskBatchChunkSize        = 200
)

// ImageTaskReaderOptions 配置图片任务只读查询仓储的可选依赖与测试钩子。
type ImageTaskReaderOptions struct {
	// NodeDisabledChecker 零网络 I/O 检查远端 WebDAV 节点是否已停用或缺失。
	NodeDisabledChecker func(nodeID string) bool
	// Clock 允许单测固定 as_of 与过期判断时钟；缺省 time.Now().UTC()。
	Clock func() time.Time
	// MemoryLogsProvider 仅用于非 SQL 内存夹具（MemoryImageTaskReader）注入调用日志样本。
	MemoryLogsProvider func() []map[string]any
	// MemoryOrphanDedupFacts 仅用于非 SQL 内存夹具注入孤立 pending_verification 防重事实。
	MemoryOrphanDedupFacts func() []ExecutionRecord
}

// ResolvedPendingTaskItem 是人工裁决（POST /api/diagnostics/pending-verifications/:id/resolve）
// 成功后返回的严格脱敏任务摘要 DTO（剥离 scope_key、idempotency_key、fingerprint、upstream_id、proxy_source 与提示词）。
type ResolvedPendingTaskItem struct {
	TaskID          string `json:"task_id"`
	Source          string `json:"source"`
	CallerKind      string `json:"caller_kind"`
	CallerLabel     string `json:"caller_label"`
	Operation       string `json:"operation"`
	ChannelID       string `json:"channel_id"`
	LineID          string `json:"line_id,omitempty"`
	Model           string `json:"model"`
	AccountAlias    string `json:"account_alias,omitempty"`
	RequestedCount  int    `json:"requested_count"`
	OutboundCount   int    `json:"outbound_count"`
	SucceededCount  int    `json:"succeeded_count"`
	Status          string `json:"status"`
	UsageRecorded   bool   `json:"usage_recorded"`
	ErrorHTTPStatus int    `json:"error_http_status,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
	ErrorType       string `json:"error_type,omitempty"`
	ErrorMessage    string `json:"error_message,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	ElapsedMS       int64  `json:"elapsed_ms"`
}

// SQLImageTaskReader 是基于 *storage.SQLStore 的只读图片任务查询与待核验投影仓储：
//   - 列表仅查询 jm_image_tasks 显式所需列，绝不加载大对象或敏感字段，绝不并入孤立 jm_dedup_facts；
//   - 当前页图库、防重与用量摘要通过 O(1) 批量 IN 查询完成（0 N+1、0 磁盘读图、0 上游出站）；
//   - 详情反查调用日志严格使用 log_id_hash 与已索引 trace_id 有限候选并在 Go 侧精确核验 detail.task_id 与归属。
type SQLImageTaskReader struct {
	store *storage.SQLStore
	opts  ImageTaskReaderOptions
}

// NewSQLImageTaskReader 构造 SQL 只读图片任务查询仓储。
func NewSQLImageTaskReader(store *storage.SQLStore, opts ...ImageTaskReaderOptions) (*SQLImageTaskReader, error) {
	if store == nil || store.DB() == nil {
		return nil, errors.New("media: sql image task reader requires non-nil SQLStore")
	}
	var cfg ImageTaskReaderOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	return &SQLImageTaskReader{
		store: store,
		opts:  cfg,
	}, nil
}

func (r *SQLImageTaskReader) nowUTC() time.Time {
	if r != nil && r.opts.Clock != nil {
		return r.opts.Clock().UTC()
	}
	return time.Now().UTC()
}

func (r *SQLImageTaskReader) isNodeDisabled(nodeID string) bool {
	id := strings.TrimSpace(nodeID)
	if id == "" || r == nil || r.opts.NodeDisabledChecker == nil {
		return false
	}
	return r.opts.NodeDisabledChecker(id)
}

func (r *SQLImageTaskReader) readCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultSQLMediaTimeout)
}

// 列表显式列投影：严格不读取 saved_images_json、error_message、fingerprint、scope_key、idempotency_key、upstream_id、proxy_source。
var imageTaskListColumns = []string{
	"seq_id",
	"task_id",
	"caller_kind",
	"caller_id",
	"caller_name",
	"operation",
	"channel_id",
	"line_id",
	"model",
	"requested_count",
	"succeeded_count",
	"status",
	"usage_recorded",
	"elapsed_ms",
	"recovery_json",
	"recovery_next_at_s",
	"created_at_s",
	"updated_at_s",
}

type imageTaskListRow struct {
	SeqID           uint64           `gorm:"column:seq_id"`
	TaskID          string           `gorm:"column:task_id"`
	CallerKind      string           `gorm:"column:caller_kind"`
	CallerID        string           `gorm:"column:caller_id"`
	CallerName      string           `gorm:"column:caller_name"`
	Operation       string           `gorm:"column:operation"`
	ChannelID       string           `gorm:"column:channel_id"`
	LineID          string           `gorm:"column:line_id"`
	Model           string           `gorm:"column:model"`
	RequestedCount  int              `gorm:"column:requested_count"`
	SucceededCount  int              `gorm:"column:succeeded_count"`
	Status          string           `gorm:"column:status"`
	UsageRecorded   bool             `gorm:"column:usage_recorded"`
	ElapsedMs       int64            `gorm:"column:elapsed_ms"`
	RecoveryJSON    storage.JSONText `gorm:"column:recovery_json"`
	RecoveryNextAtS int64            `gorm:"column:recovery_next_at_s"`
	CreatedAtS      int64            `gorm:"column:created_at_s"`
	UpdatedAtS      int64            `gorm:"column:updated_at_s"`
}

// 详情显式列投影：不读取 fingerprint、scope_key、idempotency_key、upstream_id、proxy_source、error_message。
var imageTaskDetailColumns = []string{
	"seq_id",
	"task_id",
	"caller_kind",
	"caller_id",
	"caller_name",
	"trace_id",
	"operation",
	"channel_id",
	"line_id",
	"model",
	"account_id",
	"requested_count",
	"succeeded_count",
	"status",
	"saved_images_json",
	"usage_recorded",
	"error_http_status",
	"error_code",
	"elapsed_ms",
	"recovery_json",
	"recovery_next_at_s",
	"version",
	"created_at_s",
	"updated_at_s",
}

type imageTaskDetailRow struct {
	SeqID           uint64           `gorm:"column:seq_id"`
	TaskID          string           `gorm:"column:task_id"`
	CallerKind      string           `gorm:"column:caller_kind"`
	CallerID        string           `gorm:"column:caller_id"`
	CallerName      string           `gorm:"column:caller_name"`
	TraceID         string           `gorm:"column:trace_id"`
	Operation       string           `gorm:"column:operation"`
	ChannelID       string           `gorm:"column:channel_id"`
	LineID          string           `gorm:"column:line_id"`
	Model           string           `gorm:"column:model"`
	AccountID       string           `gorm:"column:account_id"`
	RequestedCount  int              `gorm:"column:requested_count"`
	SucceededCount  int              `gorm:"column:succeeded_count"`
	Status          string           `gorm:"column:status"`
	SavedImagesJSON storage.JSONText `gorm:"column:saved_images_json"`
	UsageRecorded   bool             `gorm:"column:usage_recorded"`
	ErrorHTTPStatus int              `gorm:"column:error_http_status"`
	ErrorCode       string           `gorm:"column:error_code"`
	ElapsedMs       int64            `gorm:"column:elapsed_ms"`
	RecoveryJSON    storage.JSONText `gorm:"column:recovery_json"`
	RecoveryNextAtS int64            `gorm:"column:recovery_next_at_s"`
	Version         uint64           `gorm:"column:version"`
	CreatedAtS      int64            `gorm:"column:created_at_s"`
	UpdatedAtS      int64            `gorm:"column:updated_at_s"`
}

var pendingImageTaskColumns = []string{
	"seq_id",
	"task_id",
	"caller_kind",
	"caller_id",
	"caller_name",
	"operation",
	"channel_id",
	"line_id",
	"model",
	"account_id",
	"requested_count",
	"outbound_count",
	"succeeded_count",
	"status",
	"usage_recorded",
	"error_http_status",
	"error_code",
	"error_type",
	"error_message",
	"elapsed_ms",
	"recovery_json",
	"recovery_next_at_s",
	"version",
	"created_at_s",
	"updated_at_s",
}

type pendingImageTaskRow struct {
	SeqID           uint64           `gorm:"column:seq_id"`
	TaskID          string           `gorm:"column:task_id"`
	CallerKind      string           `gorm:"column:caller_kind"`
	CallerID        string           `gorm:"column:caller_id"`
	CallerName      string           `gorm:"column:caller_name"`
	Operation       string           `gorm:"column:operation"`
	ChannelID       string           `gorm:"column:channel_id"`
	LineID          string           `gorm:"column:line_id"`
	Model           string           `gorm:"column:model"`
	AccountID       string           `gorm:"column:account_id"`
	RequestedCount  int              `gorm:"column:requested_count"`
	OutboundCount   int              `gorm:"column:outbound_count"`
	SucceededCount  int              `gorm:"column:succeeded_count"`
	Status          string           `gorm:"column:status"`
	UsageRecorded   bool             `gorm:"column:usage_recorded"`
	ErrorHTTPStatus int              `gorm:"column:error_http_status"`
	ErrorCode       string           `gorm:"column:error_code"`
	ErrorType       string           `gorm:"column:error_type"`
	ErrorMessage    storage.JSONText `gorm:"column:error_message"`
	ElapsedMs       int64            `gorm:"column:elapsed_ms"`
	RecoveryJSON    storage.JSONText `gorm:"column:recovery_json"`
	RecoveryNextAtS int64            `gorm:"column:recovery_next_at_s"`
	Version         uint64           `gorm:"column:version"`
	CreatedAtS      int64            `gorm:"column:created_at_s"`
	UpdatedAtS      int64            `gorm:"column:updated_at_s"`
}

var pendingDedupFactColumns = []string{
	"seq_id",
	"task_id",
	"scope_hash",
	"caller_kind",
	"caller_id",
	"channel_id",
	"model",
	"operation",
	"status",
	"outbound_count",
	"usage_settled",
	"error_code",
	"error_message",
	"created_at_s",
	"updated_at_s",
}

type pendingDedupFactRow struct {
	SeqID         uint64           `gorm:"column:seq_id"`
	TaskID        string           `gorm:"column:task_id"`
	ScopeHash     *string          `gorm:"column:scope_hash"`
	CallerKind    string           `gorm:"column:caller_kind"`
	CallerID      string           `gorm:"column:caller_id"`
	ChannelID     string           `gorm:"column:channel_id"`
	Model         string           `gorm:"column:model"`
	Operation     string           `gorm:"column:operation"`
	Status        string           `gorm:"column:status"`
	OutboundCount int              `gorm:"column:outbound_count"`
	UsageSettled  bool             `gorm:"column:usage_settled"`
	ErrorCode     string           `gorm:"column:error_code"`
	ErrorMessage  storage.JSONText `gorm:"column:error_message"`
	CreatedAtS    int64            `gorm:"column:created_at_s"`
	UpdatedAtS    int64            `gorm:"column:updated_at_s"`
}

var gallerySummaryColumns = []string{
	"task_id",
	"image_index",
	"owner_key_id",
	"channel_id",
	"local_available",
	"staging_available",
	"webdav_available",
	"webdav_node_id",
	"local_expired",
	"remote_expired",
	"replica_status",
}

type gallerySummaryRow struct {
	TaskID           string `gorm:"column:task_id"`
	ImageIndex       int    `gorm:"column:image_index"`
	OwnerKeyID       string `gorm:"column:owner_key_id"`
	ChannelID        string `gorm:"column:channel_id"`
	LocalAvailable   bool   `gorm:"column:local_available"`
	StagingAvailable bool   `gorm:"column:staging_available"`
	WebDAVAvailable  bool   `gorm:"column:webdav_available"`
	WebDAVNodeID     string `gorm:"column:webdav_node_id"`
	LocalExpired     bool   `gorm:"column:local_expired"`
	RemoteExpired    bool   `gorm:"column:remote_expired"`
	ReplicaStatus    string `gorm:"column:replica_status"`
}

var galleryArtifactColumns = []string{
	"seq_id",
	"rel",
	"size_bytes",
	"width",
	"height",
	"sha256",
	"owner_key_id",
	"task_id",
	"image_index",
	"channel_id",
	"storage_mode",
	"local_available",
	"staging_available",
	"webdav_available",
	"webdav_node_id",
	"local_expired",
	"remote_expired",
	"replica_status",
}

type galleryArtifactRow struct {
	SeqID            uint64 `gorm:"column:seq_id"`
	Rel              string `gorm:"column:rel"`
	SizeBytes        int64  `gorm:"column:size_bytes"`
	Width            *int   `gorm:"column:width"`
	Height           *int   `gorm:"column:height"`
	SHA256           string `gorm:"column:sha256"`
	OwnerKeyID       string `gorm:"column:owner_key_id"`
	TaskID           string `gorm:"column:task_id"`
	ImageIndex       int    `gorm:"column:image_index"`
	ChannelID        string `gorm:"column:channel_id"`
	StorageMode      string `gorm:"column:storage_mode"`
	LocalAvailable   bool   `gorm:"column:local_available"`
	StagingAvailable bool   `gorm:"column:staging_available"`
	WebDAVAvailable  bool   `gorm:"column:webdav_available"`
	WebDAVNodeID     string `gorm:"column:webdav_node_id"`
	LocalExpired     bool   `gorm:"column:local_expired"`
	RemoteExpired    bool   `gorm:"column:remote_expired"`
	ReplicaStatus    string `gorm:"column:replica_status"`
}

type dedupSettlementRow struct {
	TaskID       string `gorm:"column:task_id"`
	CallerKind   string `gorm:"column:caller_kind"`
	CallerID     string `gorm:"column:caller_id"`
	Status       string `gorm:"column:status"`
	UsageSettled bool   `gorm:"column:usage_settled"`
}

type usageSettlementRow struct {
	EntryID     string `gorm:"column:entry_id"`
	EntryIDHash string `gorm:"column:entry_id_hash"`
	Channel     string `gorm:"column:channel"`
	APIKeyID    string `gorm:"column:api_key_id"`
	Result      string `gorm:"column:result"`
	IsAggregate bool   `gorm:"column:is_aggregate"`
}

var relatedLogColumns = []string{
	"seq_id",
	"log_id",
	"time_str",
	"created_at_ms",
	"status_code",
	"status_bucket",
	"endpoint",
	"model",
	"channel_id",
	"trace_id",
	"summary",
	"detail_json",
}

type relatedLogRow struct {
	SeqID        uint64           `gorm:"column:seq_id"`
	LogID        string           `gorm:"column:log_id"`
	TimeStr      string           `gorm:"column:time_str"`
	CreatedAtMs  int64            `gorm:"column:created_at_ms"`
	StatusCode   int              `gorm:"column:status_code"`
	StatusBucket string           `gorm:"column:status_bucket"`
	Endpoint     string           `gorm:"column:endpoint"`
	Model        string           `gorm:"column:model"`
	ChannelID    string           `gorm:"column:channel_id"`
	TraceID      string           `gorm:"column:trace_id"`
	Summary      string           `gorm:"column:summary"`
	DetailJSON   storage.JSONText `gorm:"column:detail_json"`
}

// ListImageTasks 分页查询可见图片任务列表（仅查 jm_image_tasks，绝不并入孤立 jm_dedup_facts），
// 对当前页批量汇总图库副本与计量结算状态，保证 O(1) 查询次数（零 N+1）。
func (r *SQLImageTaskReader) ListImageTasks(ctx context.Context, q ImageTaskListQuery) (ImageTaskListResult, error) {
	if r == nil || r.store == nil || r.store.DB() == nil {
		return ImageTaskListResult{}, errors.New("media: sql image task reader is not initialized")
	}
	qCtx, cancel := r.readCtx(ctx)
	defer cancel()

	now := r.nowUTC()
	nowUnix := now.Unix()
	asOf := now.Format(time.RFC3339)

	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = defaultImageTaskListPageSize
	}
	if pageSize > maxImageTaskListPageSize {
		pageSize = maxImageTaskListPageSize
	}
	offset := (page - 1) * pageSize

	channel := strings.ToLower(strings.TrimSpace(q.ChannelID))
	if channel == "all" {
		channel = ""
	}
	status := strings.ToLower(strings.TrimSpace(q.Status))
	if status == "all" {
		status = ""
	}
	taskID := strings.TrimSpace(q.TaskID)

	db := r.store.DB().WithContext(qCtx)
	base := db.Table(storage.TableImageTasks)
	if channel != "" {
		// 使用规范小写等值筛选直接命中 idx_jm_image_tasks_channel_created (channel_id, created_at_s, seq_id)。
		base = base.Where("channel_id = ?", channel)
	}
	if status != "" {
		base = base.Where("status = ?", status)
	}
	if q.StartAtS != nil {
		base = base.Where("created_at_s >= ?", *q.StartAtS)
	}
	if q.EndExclusiveS != nil {
		base = base.Where("created_at_s < ?", *q.EndExclusiveS)
	}

	var (
		total int64
		rows  []imageTaskListRow
	)

	if taskID != "" {
		// 精确大小写匹配：先走 task_id 索引取极小候选集，再在 Go 侧逐字符核对，避免 MySQL 默认排序规则大小写折叠。
		var candidates []imageTaskListRow
		if err := base.Where("task_id = ?", taskID).
			Select(imageTaskListColumns).
			Order("created_at_s DESC, seq_id DESC").
			Limit(16).
			Find(&candidates).Error; err != nil {
			return ImageTaskListResult{}, fmt.Errorf("media: list image tasks by id failed: %w", err)
		}
		exact := make([]imageTaskListRow, 0, len(candidates))
		for _, cand := range candidates {
			if cand.TaskID == taskID {
				exact = append(exact, cand)
			}
		}
		total = int64(len(exact))
		if offset < len(exact) {
			end := offset + pageSize
			if end > len(exact) {
				end = len(exact)
			}
			rows = exact[offset:end]
		}
	} else {
		if err := base.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			return ImageTaskListResult{}, fmt.Errorf("media: count image tasks failed: %w", err)
		}
		if total > 0 && int64(offset) < total {
			if err := base.Session(&gorm.Session{}).
				Select(imageTaskListColumns).
				Order("created_at_s DESC, seq_id DESC").
				Limit(pageSize).
				Offset(offset).
				Find(&rows).Error; err != nil {
				return ImageTaskListResult{}, fmt.Errorf("media: list image tasks failed: %w", err)
			}
		}
	}

	if len(rows) == 0 {
		return ImageTaskListResult{
			Items:    []ImageTaskListItem{},
			Total:    total,
			Page:     page,
			PageSize: pageSize,
			AsOf:     asOf,
		}, nil
	}

	// 当前页 O(1) 批量查询图库、防重结算与用量明细（零 N+1、零磁盘读取、零上游请求）。
	taskIDs := make([]string, 0, len(rows))
	entryHashes := make([]string, 0, len(rows))
	for _, row := range rows {
		taskIDs = append(taskIDs, row.TaskID)
		entryHashes = append(entryHashes, storage.HashKeySHA256(settleKeyForTask(row.TaskID)))
	}

	galleryByTask, err := r.batchLoadGallerySummary(qCtx, taskIDs)
	if err != nil {
		return ImageTaskListResult{}, err
	}
	dedupByTask, err := r.batchLoadDedupSettlement(qCtx, taskIDs)
	if err != nil {
		return ImageTaskListResult{}, err
	}
	usageByEntryID, err := r.batchLoadUsageSettlement(qCtx, entryHashes)
	if err != nil {
		return ImageTaskListResult{}, err
	}

	items := make([]ImageTaskListItem, 0, len(rows))
	for _, row := range rows {
		dedupRow, hasDedup := dedupByTask[row.TaskID]
		usageRow, hasUsage := usageByEntryID[settleKeyForTask(row.TaskID)]
		settlement := buildSettlementView(
			row.TaskID,
			row.Status,
			row.UsageRecorded,
			row.SucceededCount,
			row.CallerKind,
			row.CallerID,
			dedupRow,
			hasDedup,
			usageRow,
			hasUsage,
		)
		storageSum := summarizeGalleryRows(
			row.TaskID,
			row.CallerKind,
			row.CallerID,
			row.ChannelID,
			row.SucceededCount,
			galleryByTask[row.TaskID],
			r.isNodeDisabled,
		)
		meta, _, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON))
		recovery := buildRecoveryView(row.Status, meta, row.RecoveryNextAtS, nowUnix)

		items = append(items, ImageTaskListItem{
			TaskID:             row.TaskID,
			CreatedAt:          row.CreatedAtS,
			UpdatedAt:          row.UpdatedAtS,
			Operation:          row.Operation,
			ChannelID:          strings.ToLower(strings.TrimSpace(row.ChannelID)),
			LineID:             strings.ToLower(strings.TrimSpace(row.LineID)),
			Model:              row.Model,
			CallerKind:         row.CallerKind,
			CallerLabel:        formatCallerLabel(row.CallerKind, row.CallerID, row.CallerName),
			Status:             row.Status,
			RequestedCount:     row.RequestedCount,
			SucceededCount:     row.SucceededCount,
			ElapsedMS:          row.ElapsedMs,
			GenerationState:    normalizeGenerationState(row.Status),
			SettlementState:    settlement.State,
			StorageSummary:     storageSum,
			RecoveryState:      recovery.State,
			RecoveryReasonCode: recovery.ReasonCode,
		})
	}

	return ImageTaskListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
		AsOf:     asOf,
	}, nil
}

// GetImageTaskDetail 按精确大小写 task_id 查询单条可见图片任务详情（绝不回退至孤立 jm_dedup_facts）。
func (r *SQLImageTaskReader) GetImageTaskDetail(
	ctx context.Context,
	taskID string,
	signer *ResolutionTokenSigner,
	maintenanceEpoch uint64,
) (ImageTaskDetailResult, bool, error) {
	if r == nil || r.store == nil || r.store.DB() == nil {
		return ImageTaskDetailResult{}, false, errors.New("media: sql image task reader is not initialized")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ImageTaskDetailResult{}, false, nil
	}
	qCtx, cancel := r.readCtx(ctx)
	defer cancel()

	now := r.nowUTC()
	nowUnix := now.Unix()
	asOf := now.Format(time.RFC3339)
	db := r.store.DB().WithContext(qCtx)

	var candidates []imageTaskDetailRow
	if err := db.Table(storage.TableImageTasks).
		Select(imageTaskDetailColumns).
		Where("task_id = ?", id).
		Limit(8).
		Find(&candidates).Error; err != nil {
		return ImageTaskDetailResult{}, false, fmt.Errorf("media: get image task detail failed: %w", err)
	}
	var (
		row   imageTaskDetailRow
		found bool
	)
	for _, cand := range candidates {
		if cand.TaskID == id {
			row = cand
			found = true
			break
		}
	}
	if !found {
		return ImageTaskDetailResult{}, false, nil
	}

	// 1. 按 (task_id, image_index) 查图库，对照 SavedImagesJSON、归属、渠道与摘要生成安全产物视图。
	var gRows []galleryArtifactRow
	if err := db.Table(storage.TableGalleryItems).
		Select(galleryArtifactColumns).
		Where("task_id = ?", row.TaskID).
		Order("image_index ASC, seq_id ASC").
		Find(&gRows).Error; err != nil {
		return ImageTaskDetailResult{}, false, fmt.Errorf("media: load task gallery artifacts failed: %w", err)
	}
	exactGalleryRows := make([]galleryArtifactRow, 0, len(gRows))
	for _, g := range gRows {
		if g.TaskID == row.TaskID {
			exactGalleryRows = append(exactGalleryRows, g)
		}
	}
	savedRefs := decodeSavedImagesJSON(row.SavedImagesJSON)
	artifacts, storageSum := buildTaskArtifactsAndSummary(
		row.TaskID,
		row.CallerKind,
		row.CallerID,
		row.ChannelID,
		row.SucceededCount,
		savedRefs,
		exactGalleryRows,
		r.isNodeDisabled,
	)

	// 2. 独立核验结算状态：task.usage_recorded、jm_dedup_facts.usage_settled、jm_channel_usage 非聚合明细。
	var (
		dedupRow dedupSettlementRow
		hasDedup bool
	)
	var dedupCands []dedupSettlementRow
	if err := db.Table(storage.TableDedupFacts).
		Select("task_id, caller_kind, caller_id, status, usage_settled").
		Where("task_id = ?", row.TaskID).
		Limit(8).
		Find(&dedupCands).Error; err != nil {
		return ImageTaskDetailResult{}, false, fmt.Errorf("media: load task dedup settlement failed: %w", err)
	}
	for _, d := range dedupCands {
		if d.TaskID == row.TaskID {
			dedupRow = d
			hasDedup = true
			break
		}
	}

	var (
		usageRow usageSettlementRow
		hasUsage bool
	)
	settleKey := settleKeyForTask(row.TaskID)
	var usageCands []usageSettlementRow
	if err := db.Table(storage.TableChannelUsage).
		Select("entry_id, entry_id_hash, channel, api_key_id, result, is_aggregate").
		Where("entry_id_hash = ? AND is_aggregate = ?", storage.HashKeySHA256(settleKey), false).
		Limit(4).
		Find(&usageCands).Error; err != nil {
		return ImageTaskDetailResult{}, false, fmt.Errorf("media: load task usage settlement failed: %w", err)
	}
	for _, u := range usageCands {
		if u.EntryID == settleKey && !u.IsAggregate {
			usageRow = u
			hasUsage = true
			break
		}
	}
	settlement := buildSettlementView(
		row.TaskID,
		row.Status,
		row.UsageRecorded,
		row.SucceededCount,
		row.CallerKind,
		row.CallerID,
		dedupRow,
		hasDedup,
		usageRow,
		hasUsage,
	)

	// 3. 安全解码恢复元数据视图（绝不暴露 task_ids / 哈希锚点 / 凭据）。
	meta, _, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON))
	recovery := buildRecoveryView(row.Status, meta, row.RecoveryNextAtS, nowUnix)

	// 4. 仅走 log_id_hash 与已索引 trace_id 有限候选反查相关日志，绝不做 detail_json LIKE 全库扫描。
	relatedLogs, err := r.loadVerifiedRelatedLogs(qCtx, row)
	if err != nil {
		return ImageTaskDetailResult{}, false, err
	}

	// 5. 仅 pending_verification 时签发绑定维护世代与版本的 resolution_token。
	var resToken string
	if ExecutionStatus(row.Status) == ExecStatusPendingVerification && signer != nil {
		tok, signErr := signer.Sign(ResolutionCondition{
			RequireCondition: true,
			MaintenanceEpoch: maintenanceEpoch,
			Source:           PendingSourceImageTask,
			TaskID:           row.TaskID,
			CallerKind:       CallerKind(row.CallerKind),
			CallerID:         row.CallerID,
			ExpectedVersion:  row.Version,
		})
		if signErr != nil {
			return ImageTaskDetailResult{}, false, fmt.Errorf("media: sign task detail resolution token failed: %w", signErr)
		}
		resToken = tok
	}

	detailItem := ImageTaskDetailItem{
		ImageTaskListItem: ImageTaskListItem{
			TaskID:             row.TaskID,
			CreatedAt:          row.CreatedAtS,
			UpdatedAt:          row.UpdatedAtS,
			Operation:          row.Operation,
			ChannelID:          strings.ToLower(strings.TrimSpace(row.ChannelID)),
			LineID:             strings.ToLower(strings.TrimSpace(row.LineID)),
			Model:              row.Model,
			CallerKind:         row.CallerKind,
			CallerLabel:        formatCallerLabel(row.CallerKind, row.CallerID, row.CallerName),
			Status:             row.Status,
			RequestedCount:     row.RequestedCount,
			SucceededCount:     row.SucceededCount,
			ElapsedMS:          row.ElapsedMs,
			GenerationState:    normalizeGenerationState(row.Status),
			SettlementState:    settlement.State,
			StorageSummary:     storageSum,
			RecoveryState:      recovery.State,
			RecoveryReasonCode: recovery.ReasonCode,
		},
		AccountAlias:    safeAccountAlias(row.AccountID),
		ErrorCode:       row.ErrorCode,
		ErrorHTTPStatus: row.ErrorHTTPStatus,
		ResolutionToken: resToken,
	}

	return ImageTaskDetailResult{
		Item:        detailItem,
		Artifacts:   artifacts,
		Settlement:  settlement,
		Recovery:    recovery,
		RelatedLogs: relatedLogs,
		AsOf:        asOf,
	}, true, nil
}

// ListPendingVerifications 合并可见 pending_verification 任务与未结算孤立 jm_dedup_facts，
// 按 task_id 去重（可见任务优先）、稳定排序分页并签发条件令牌；DB 故障显式向上传播。
func (r *SQLImageTaskReader) ListPendingVerifications(
	ctx context.Context,
	q PendingVerificationQuery,
	signer *ResolutionTokenSigner,
	maintenanceEpoch uint64,
) (PendingVerificationListResult, error) {
	if r == nil || r.store == nil || r.store.DB() == nil {
		return PendingVerificationListResult{}, errors.New("media: sql image task reader is not initialized")
	}
	qCtx, cancel := r.readCtx(ctx)
	defer cancel()

	now := r.nowUTC()
	nowUnix := now.Unix()
	asOf := now.Format(time.RFC3339)

	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = defaultPendingListPageSize
	}
	if pageSize > maxPendingListPageSize {
		pageSize = maxPendingListPageSize
	}
	channel := strings.ToLower(strings.TrimSpace(q.ChannelID))
	if channel == "all" {
		channel = ""
	}
	taskID := strings.TrimSpace(q.TaskID)

	db := r.store.DB().WithContext(qCtx)
	offset := (page - 1) * pageSize

	type pendingPageKey struct {
		TaskID     string `gorm:"column:task_id"`
		Source     string `gorm:"column:source"`
		UpdatedAtS int64  `gorm:"column:updated_at_s"`
		CreatedAtS int64  `gorm:"column:created_at_s"`
	}

	buildPendingUnionSQL := func(withTaskID bool, withChannel bool) (string, []any) {
		var (
			taskWhere strings.Builder
			factWhere strings.Builder
			args      []any
		)
		taskWhere.WriteString("t.status = ?")
		args = append(args, string(ExecStatusPendingVerification))
		if withTaskID {
			taskWhere.WriteString(" AND t.task_id = ?")
			args = append(args, taskID)
		}
		if withChannel {
			taskWhere.WriteString(" AND t.channel_id = ?")
			args = append(args, channel)
		}

		// 参数化布尔 false 严格兼容 SQLite / MySQL 8 / PostgreSQL（严禁硬编码 = 0）。
		factWhere.WriteString("f.status = ? AND f.usage_settled = ? AND f.task_id <> ''")
		args = append(args, string(ExecStatusPendingVerification), false)
		if withTaskID {
			factWhere.WriteString(" AND f.task_id = ?")
			args = append(args, taskID)
		}
		if withChannel {
			factWhere.WriteString(" AND f.channel_id = ?")
			args = append(args, channel)
		}
		factWhere.WriteString(" AND NOT EXISTS (SELECT 1 FROM " + storage.TableImageTasks + " t2 WHERE t2.task_id = f.task_id)")

		unionSQL := fmt.Sprintf(
			"SELECT t.task_id AS task_id, '%s' AS source, t.updated_at_s AS updated_at_s, t.created_at_s AS created_at_s FROM %s t WHERE %s "+
				"UNION ALL "+
				"SELECT f.task_id AS task_id, '%s' AS source, f.updated_at_s AS updated_at_s, f.created_at_s AS created_at_s FROM %s f WHERE %s",
			PendingSourceImageTask, storage.TableImageTasks, taskWhere.String(),
			PendingSourceDedupFact, storage.TableDedupFacts, factWhere.String(),
		)
		return unionSQL, args
	}

	var (
		total    int64
		pageKeys []pendingPageKey
	)

	if taskID != "" {
		// 精确大小写匹配：SQL 层按索引取极小候选集，再在 Go 侧逐字符核对，防 MySQL 默认大小写不敏感折叠。
		unionSQL, unionArgs := buildPendingUnionSQL(true, channel != "")
		var rawKeys []pendingPageKey
		if err := db.Session(&gorm.Session{}).
			Table("(?) AS pending_union", gorm.Expr(unionSQL, unionArgs...)).
			Select("task_id, source, updated_at_s, created_at_s").
			Order("updated_at_s DESC, created_at_s DESC, task_id ASC").
			Limit(16).
			Find(&rawKeys).Error; err != nil {
			return PendingVerificationListResult{}, fmt.Errorf("media: list pending verifications by id failed: %w", err)
		}
		seen := make(map[string]struct{}, len(rawKeys))
		exact := make([]pendingPageKey, 0, len(rawKeys))
		for _, cand := range rawKeys {
			if cand.TaskID != taskID {
				continue
			}
			if _, dup := seen[cand.TaskID]; dup {
				continue
			}
			seen[cand.TaskID] = struct{}{}
			exact = append(exact, cand)
		}
		total = int64(len(exact))
		if offset < len(exact) {
			end := offset + pageSize
			if end > len(exact) {
				end = len(exact)
			}
			pageKeys = exact[offset:end]
		}
	} else {
		unionSQL, unionArgs := buildPendingUnionSQL(false, channel != "")
		if err := db.Session(&gorm.Session{}).
			Table("(?) AS pending_union", gorm.Expr(unionSQL, unionArgs...)).
			Count(&total).Error; err != nil {
			return PendingVerificationListResult{}, fmt.Errorf("media: count pending verifications failed: %w", err)
		}
		if total > 0 && int64(offset) < total {
			if err := db.Session(&gorm.Session{}).
				Table("(?) AS pending_union", gorm.Expr(unionSQL, unionArgs...)).
				Select("task_id, source, updated_at_s, created_at_s").
				Order("updated_at_s DESC, created_at_s DESC, task_id ASC").
				Limit(pageSize).
				Offset(offset).
				Find(&pageKeys).Error; err != nil {
				return PendingVerificationListResult{}, fmt.Errorf("media: list pending verification page failed: %w", err)
			}
		}
	}

	if len(pageKeys) == 0 {
		return PendingVerificationListResult{
			Items:    []PendingVerificationItem{},
			Total:    total,
			Page:     page,
			PageSize: pageSize,
			AsOf:     asOf,
		}, nil
	}

	// 仅对当前页 O(pageSize) 条主键批量回表读取完整列，避免全表加载进 Go 内存。
	taskIDs := make([]string, 0, len(pageKeys))
	factIDs := make([]string, 0, len(pageKeys))
	for _, key := range pageKeys {
		if key.Source == PendingSourceImageTask {
			taskIDs = append(taskIDs, key.TaskID)
		} else if key.Source == PendingSourceDedupFact {
			factIDs = append(factIDs, key.TaskID)
		}
	}

	taskByID := make(map[string]pendingImageTaskRow, len(taskIDs))
	for start := 0; start < len(taskIDs); start += sqlTaskBatchChunkSize {
		end := start + sqlTaskBatchChunkSize
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		var taskRows []pendingImageTaskRow
		if err := db.Session(&gorm.Session{}).
			Table(storage.TableImageTasks).
			Select(pendingImageTaskColumns).
			Where("task_id IN ? AND status = ?", taskIDs[start:end], string(ExecStatusPendingVerification)).
			Find(&taskRows).Error; err != nil {
			return PendingVerificationListResult{}, fmt.Errorf("media: batch load pending image tasks failed: %w", err)
		}
		for _, row := range taskRows {
			taskByID[row.TaskID] = row
		}
	}

	factByID := make(map[string]pendingDedupFactRow, len(factIDs))
	for start := 0; start < len(factIDs); start += sqlTaskBatchChunkSize {
		end := start + sqlTaskBatchChunkSize
		if end > len(factIDs) {
			end = len(factIDs)
		}
		var factRows []pendingDedupFactRow
		if err := db.Session(&gorm.Session{}).
			Table(storage.TableDedupFacts).
			Select(pendingDedupFactColumns).
			Where("task_id IN ? AND status = ? AND usage_settled = ?", factIDs[start:end], string(ExecStatusPendingVerification), false).
			Find(&factRows).Error; err != nil {
			return PendingVerificationListResult{}, fmt.Errorf("media: batch load pending dedup facts failed: %w", err)
		}
		for _, fact := range factRows {
			factByID[fact.TaskID] = fact
		}
	}

	paged := make([]PendingVerificationItem, 0, len(pageKeys))
	for _, key := range pageKeys {
		switch key.Source {
		case PendingSourceImageTask:
			row, ok := taskByID[key.TaskID]
			if !ok {
				continue
			}
			meta, _, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON))
			recovery := buildRecoveryView(row.Status, meta, row.RecoveryNextAtS, nowUnix)
			item := PendingVerificationItem{
				TaskID:             row.TaskID,
				Source:             PendingSourceImageTask,
				CallerKind:         row.CallerKind,
				CallerLabel:        formatCallerLabel(row.CallerKind, row.CallerID, row.CallerName),
				Operation:          row.Operation,
				ChannelID:          strings.ToLower(strings.TrimSpace(row.ChannelID)),
				LineID:             strings.ToLower(strings.TrimSpace(row.LineID)),
				Model:              row.Model,
				AccountAlias:       safeAccountAlias(row.AccountID),
				RequestedCount:     row.RequestedCount,
				OutboundCount:      row.OutboundCount,
				SucceededCount:     row.SucceededCount,
				Status:             row.Status,
				UsageRecorded:      row.UsageRecorded,
				ErrorHTTPStatus:    row.ErrorHTTPStatus,
				ErrorCode:          row.ErrorCode,
				ErrorType:          row.ErrorType,
				ErrorMessage:       sanitizePublicErrorMessage(string(row.ErrorMessage)),
				CreatedAt:          row.CreatedAtS,
				UpdatedAt:          row.UpdatedAtS,
				ElapsedMS:          row.ElapsedMs,
				RecoveryState:      recovery.State,
				RecoveryReasonCode: recovery.ReasonCode,
			}
			if signer != nil {
				tok, signErr := signer.Sign(ResolutionCondition{
					RequireCondition: true,
					MaintenanceEpoch: maintenanceEpoch,
					Source:           PendingSourceImageTask,
					TaskID:           row.TaskID,
					CallerKind:       CallerKind(row.CallerKind),
					CallerID:         row.CallerID,
					ExpectedVersion:  row.Version,
				})
				if signErr != nil {
					return PendingVerificationListResult{}, fmt.Errorf("media: sign pending task resolution token failed: %w", signErr)
				}
				item.ResolutionToken = tok
			}
			paged = append(paged, item)

		case PendingSourceDedupFact:
			fact, ok := factByID[key.TaskID]
			if !ok {
				continue
			}
			reqCount := fact.OutboundCount
			if reqCount <= 0 {
				reqCount = 1
			}
			item := PendingVerificationItem{
				TaskID:             fact.TaskID,
				Source:             PendingSourceDedupFact,
				CallerKind:         fact.CallerKind,
				CallerLabel:        formatCallerLabel(fact.CallerKind, fact.CallerID, ""),
				Operation:          fact.Operation,
				ChannelID:          strings.ToLower(strings.TrimSpace(fact.ChannelID)),
				Model:              fact.Model,
				RequestedCount:     reqCount,
				OutboundCount:      fact.OutboundCount,
				SucceededCount:     0,
				Status:             string(ExecStatusPendingVerification),
				UsageRecorded:      false,
				ErrorHTTPStatus:    502,
				ErrorCode:          firstNonEmpty(fact.ErrorCode, ErrCodeVerificationPending),
				ErrorType:          ErrTypeServer,
				ErrorMessage:       sanitizePublicErrorMessage(firstNonEmpty(string(fact.ErrorMessage), "仅保留核验依据（原任务历史已回退），需人工确认")),
				CreatedAt:          fact.CreatedAtS,
				UpdatedAt:          fact.UpdatedAtS,
				ElapsedMS:          0,
				RecoveryState:      RecoveryStateManualRequired,
				RecoveryReasonCode: "orphan_dedup_fact",
			}
			if signer != nil {
				digest := ComputeDedupFactDigest(
					fact.SeqID,
					fact.TaskID,
					derefString(fact.ScopeHash),
					fact.Status,
					fact.UsageSettled,
					fact.OutboundCount,
					fact.UpdatedAtS,
					fact.ErrorCode,
				)
				tok, signErr := signer.Sign(ResolutionCondition{
					RequireCondition:   true,
					MaintenanceEpoch:   maintenanceEpoch,
					Source:             PendingSourceDedupFact,
					TaskID:             fact.TaskID,
					CallerKind:         CallerKind(fact.CallerKind),
					CallerID:           fact.CallerID,
					ExpectedFactDigest: digest,
				})
				if signErr != nil {
					return PendingVerificationListResult{}, fmt.Errorf("media: sign pending dedup resolution token failed: %w", signErr)
				}
				item.ResolutionToken = tok
			}
			paged = append(paged, item)
		}
	}

	return PendingVerificationListResult{
		Items:    paged,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
		AsOf:     asOf,
	}, nil
}

func (r *SQLImageTaskReader) batchLoadGallerySummary(ctx context.Context, taskIDs []string) (map[string][]gallerySummaryRow, error) {
	out := make(map[string][]gallerySummaryRow, len(taskIDs))
	if len(taskIDs) == 0 {
		return out, nil
	}
	db := r.store.DB().WithContext(ctx)
	for start := 0; start < len(taskIDs); start += sqlTaskBatchChunkSize {
		end := start + sqlTaskBatchChunkSize
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		var batch []gallerySummaryRow
		if err := db.Table(storage.TableGalleryItems).
			Select(gallerySummaryColumns).
			Where("task_id IN ?", taskIDs[start:end]).
			Find(&batch).Error; err != nil {
			return nil, fmt.Errorf("media: batch load gallery summary failed: %w", err)
		}
		for _, g := range batch {
			out[g.TaskID] = append(out[g.TaskID], g)
		}
	}
	return out, nil
}

func (r *SQLImageTaskReader) batchLoadDedupSettlement(ctx context.Context, taskIDs []string) (map[string]dedupSettlementRow, error) {
	out := make(map[string]dedupSettlementRow, len(taskIDs))
	if len(taskIDs) == 0 {
		return out, nil
	}
	db := r.store.DB().WithContext(ctx)
	for start := 0; start < len(taskIDs); start += sqlTaskBatchChunkSize {
		end := start + sqlTaskBatchChunkSize
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		var batch []dedupSettlementRow
		if err := db.Table(storage.TableDedupFacts).
			Select("task_id, caller_kind, caller_id, status, usage_settled").
			Where("task_id IN ?", taskIDs[start:end]).
			Find(&batch).Error; err != nil {
			return nil, fmt.Errorf("media: batch load dedup settlement failed: %w", err)
		}
		for _, d := range batch {
			out[d.TaskID] = d
		}
	}
	return out, nil
}

func (r *SQLImageTaskReader) batchLoadUsageSettlement(ctx context.Context, entryHashes []string) (map[string]usageSettlementRow, error) {
	out := make(map[string]usageSettlementRow, len(entryHashes))
	if len(entryHashes) == 0 {
		return out, nil
	}
	db := r.store.DB().WithContext(ctx)
	for start := 0; start < len(entryHashes); start += sqlTaskBatchChunkSize {
		end := start + sqlTaskBatchChunkSize
		if end > len(entryHashes) {
			end = len(entryHashes)
		}
		var batch []usageSettlementRow
		if err := db.Table(storage.TableChannelUsage).
			Select("entry_id, entry_id_hash, channel, api_key_id, result, is_aggregate").
			Where("entry_id_hash IN ? AND is_aggregate = ?", entryHashes[start:end], false).
			Find(&batch).Error; err != nil {
			return nil, fmt.Errorf("media: batch load usage settlement failed: %w", err)
		}
		for _, u := range batch {
			if !u.IsAggregate && u.EntryID != "" {
				out[u.EntryID] = u
			}
		}
	}
	return out, nil
}

func (r *SQLImageTaskReader) loadVerifiedRelatedLogs(ctx context.Context, row imageTaskDetailRow) (ImageTaskRelatedLogsView, error) {
	db := r.store.DB().WithContext(ctx)
	candidates := make([]relatedLogRow, 0, maxRelatedLogTraceCandidates+1)
	seenSeq := make(map[uint64]struct{}, maxRelatedLogTraceCandidates+1)
	seenID := make(map[string]struct{}, maxRelatedLogTraceCandidates+1)

	// 1. 按精确 call-<task_id> 的 log_id_hash O(1) 唯一索引查询。
	callLogID := truncateUTF8Bytes("call-"+row.TaskID, 128)
	var byIDRows []relatedLogRow
	if err := db.Table(storage.TableCallLogs).
		Select(relatedLogColumns).
		Where("log_id_hash = ?", storage.HashKeySHA256(callLogID)).
		Limit(4).
		Find(&byIDRows).Error; err != nil {
		return ImageTaskRelatedLogsView{}, fmt.Errorf("media: load related call log by id failed: %w", err)
	}
	for _, cand := range byIDRows {
		if cand.SeqID > 0 {
			seenSeq[cand.SeqID] = struct{}{}
		}
		if cand.LogID != "" {
			seenID[cand.LogID] = struct{}{}
		}
		candidates = append(candidates, cand)
	}

	// 2. 仅当任务含非空 trace_id 时按已索引 trace_id 取有限候选（上限 25 条，禁止 detail_json LIKE 全库扫描）。
	traceCandidateCapped := false
	traceID := strings.TrimSpace(row.TraceID)
	if traceID != "" {
		var byTraceRows []relatedLogRow
		if err := db.Table(storage.TableCallLogs).
			Select(relatedLogColumns).
			Where("trace_id = ?", traceID).
			Order("created_at_ms DESC, seq_id DESC").
			Limit(maxRelatedLogTraceCandidates).
			Find(&byTraceRows).Error; err != nil {
			return ImageTaskRelatedLogsView{}, fmt.Errorf("media: load related call logs by trace failed: %w", err)
		}
		if len(byTraceRows) >= maxRelatedLogTraceCandidates {
			traceCandidateCapped = true
		}
		for _, cand := range byTraceRows {
			if cand.SeqID > 0 {
				if _, dup := seenSeq[cand.SeqID]; dup {
					continue
				}
				seenSeq[cand.SeqID] = struct{}{}
			} else if cand.LogID != "" {
				if _, dup := seenID[cand.LogID]; dup {
					continue
				}
				seenID[cand.LogID] = struct{}{}
			}
			candidates = append(candidates, cand)
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].CreatedAtMs != candidates[j].CreatedAtMs {
			return candidates[i].CreatedAtMs > candidates[j].CreatedAtMs
		}
		return candidates[i].SeqID > candidates[j].SeqID
	})

	verified := make([]ImageTaskRelatedLogItem, 0, minInt(len(candidates), maxRelatedLogReturnedItems))
	truncated := false
	for _, cand := range candidates {
		item, ok := verifyAndProjectRelatedLog(cand, row.TaskID, row.ChannelID, row.CallerKind, row.CallerID)
		if !ok {
			continue
		}
		if len(verified) >= maxRelatedLogReturnedItems {
			truncated = true
			break
		}
		verified = append(verified, item)
	}
	if traceCandidateCapped {
		truncated = true
	}

	return ImageTaskRelatedLogsView{
		Items:     verified,
		Truncated: truncated,
	}, nil
}

// ============================================================================
// 非 SQL 内存只读查询夹具（MemoryImageTaskReader）与共享脱敏投影辅助
// ============================================================================

// MemoryImageTaskReader 是与 SQLImageTaskReader 共享相同 DTO 与校验语义的轻量内存查询夹具，
// 供非 SQL 单测使用（严禁用于生产持久化查询）。
type MemoryImageTaskReader struct {
	store   *ExecutionStore
	gallery Gallery
	opts    ImageTaskReaderOptions
}

// NewMemoryImageTaskReader 构造基于内存 ExecutionStore 与 Gallery 的只读图片任务查询夹具。
func NewMemoryImageTaskReader(store *ExecutionStore, gallery Gallery, opts ...ImageTaskReaderOptions) *MemoryImageTaskReader {
	var cfg ImageTaskReaderOptions
	if len(opts) > 0 {
		cfg = opts[0]
	}
	return &MemoryImageTaskReader{
		store:   store,
		gallery: gallery,
		opts:    cfg,
	}
}

func (m *MemoryImageTaskReader) nowUTC() time.Time {
	if m != nil && m.opts.Clock != nil {
		return m.opts.Clock().UTC()
	}
	return time.Now().UTC()
}

func (m *MemoryImageTaskReader) isNodeDisabled(nodeID string) bool {
	id := strings.TrimSpace(nodeID)
	if id == "" || m == nil || m.opts.NodeDisabledChecker == nil {
		return false
	}
	return m.opts.NodeDisabledChecker(id)
}

func (m *MemoryImageTaskReader) snapshotVisibleRecords() []ExecutionRecord {
	if m == nil || m.store == nil {
		return nil
	}
	m.store.mu.Lock()
	defer m.store.mu.Unlock()
	out := make([]ExecutionRecord, 0, len(m.store.byTaskID))
	for _, rec := range m.store.byTaskID {
		if rec.FromDedupFact {
			continue
		}
		out = append(out, rec.clone())
	}
	return out
}

func (m *MemoryImageTaskReader) ListImageTasks(ctx context.Context, q ImageTaskListQuery) (ImageTaskListResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return ImageTaskListResult{}, err
		}
	}
	now := m.nowUTC()
	nowUnix := now.Unix()
	asOf := now.Format(time.RFC3339)

	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = defaultImageTaskListPageSize
	}
	if pageSize > maxImageTaskListPageSize {
		pageSize = maxImageTaskListPageSize
	}
	channel := strings.ToLower(strings.TrimSpace(q.ChannelID))
	if channel == "all" {
		channel = ""
	}
	status := strings.ToLower(strings.TrimSpace(q.Status))
	if status == "all" {
		status = ""
	}
	taskID := strings.TrimSpace(q.TaskID)

	all := m.snapshotVisibleRecords()
	filtered := make([]ExecutionRecord, 0, len(all))
	for _, rec := range all {
		if channel != "" && !strings.EqualFold(strings.TrimSpace(rec.ChannelID), channel) {
			continue
		}
		if status != "" && !strings.EqualFold(string(rec.Status), status) {
			continue
		}
		if taskID != "" && rec.TaskID != taskID {
			continue
		}
		if q.StartAtS != nil && rec.CreatedAt < *q.StartAtS {
			continue
		}
		if q.EndExclusiveS != nil && rec.CreatedAt >= *q.EndExclusiveS {
			continue
		}
		filtered = append(filtered, rec)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].CreatedAt != filtered[j].CreatedAt {
			return filtered[i].CreatedAt > filtered[j].CreatedAt
		}
		return filtered[i].TaskID > filtered[j].TaskID
	})

	total := int64(len(filtered))
	offset := (page - 1) * pageSize
	var pageRecs []ExecutionRecord
	if offset < len(filtered) {
		end := offset + pageSize
		if end > len(filtered) {
			end = len(filtered)
		}
		pageRecs = filtered[offset:end]
	}

	galleryByTask := m.gallerySummaryMapForTasks(pageRecs)
	items := make([]ImageTaskListItem, 0, len(pageRecs))
	for _, rec := range pageRecs {
		settlement := buildSettlementView(
			rec.TaskID,
			string(rec.Status),
			rec.UsageRecorded,
			rec.SucceededCount,
			string(rec.CallerKind),
			rec.CallerID,
			dedupSettlementRow{},
			false,
			usageSettlementRow{},
			false,
		)
		storageSum := summarizeGalleryRows(
			rec.TaskID,
			string(rec.CallerKind),
			rec.CallerID,
			rec.ChannelID,
			rec.SucceededCount,
			galleryByTask[rec.TaskID],
			m.isNodeDisabled,
		)
		var recMeta *RecoveryMetadata
		if rec.Recovery != nil {
			recMeta = rec.Recovery.Clone()
		}
		recovery := buildRecoveryView(string(rec.Status), recMeta, rec.RecoveryNextAtS, nowUnix)
		items = append(items, ImageTaskListItem{
			TaskID:             rec.TaskID,
			CreatedAt:          rec.CreatedAt,
			UpdatedAt:          rec.UpdatedAt,
			Operation:          string(rec.Operation),
			ChannelID:          strings.ToLower(strings.TrimSpace(rec.ChannelID)),
			LineID:             strings.ToLower(strings.TrimSpace(rec.LineID)),
			Model:              rec.Model,
			CallerKind:         string(rec.CallerKind),
			CallerLabel:        formatCallerLabel(string(rec.CallerKind), rec.CallerID, rec.CallerName),
			Status:             string(rec.Status),
			RequestedCount:     rec.RequestedCount,
			SucceededCount:     rec.SucceededCount,
			ElapsedMS:          rec.ElapsedMS,
			GenerationState:    normalizeGenerationState(string(rec.Status)),
			SettlementState:    settlement.State,
			StorageSummary:     storageSum,
			RecoveryState:      recovery.State,
			RecoveryReasonCode: recovery.ReasonCode,
		})
	}

	return ImageTaskListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
		AsOf:     asOf,
	}, nil
}

func (m *MemoryImageTaskReader) GetImageTaskDetail(
	ctx context.Context,
	taskID string,
	signer *ResolutionTokenSigner,
	maintenanceEpoch uint64,
) (ImageTaskDetailResult, bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return ImageTaskDetailResult{}, false, err
		}
	}
	id := strings.TrimSpace(taskID)
	if id == "" || m == nil || m.store == nil {
		return ImageTaskDetailResult{}, false, nil
	}
	rec, ok := m.store.Get(id)
	if !ok || rec.TaskID != id || rec.FromDedupFact {
		return ImageTaskDetailResult{}, false, nil
	}

	now := m.nowUTC()
	nowUnix := now.Unix()
	asOf := now.Format(time.RFC3339)

	gRows := m.galleryArtifactRowsForTask(rec.TaskID)
	artifacts, storageSum := buildTaskArtifactsAndSummary(
		rec.TaskID,
		string(rec.CallerKind),
		rec.CallerID,
		rec.ChannelID,
		rec.SucceededCount,
		rec.SavedImages,
		gRows,
		m.isNodeDisabled,
	)

	settlement := buildSettlementView(
		rec.TaskID,
		string(rec.Status),
		rec.UsageRecorded,
		rec.SucceededCount,
		string(rec.CallerKind),
		rec.CallerID,
		dedupSettlementRow{},
		false,
		usageSettlementRow{},
		false,
	)
	var recMeta *RecoveryMetadata
	if rec.Recovery != nil {
		recMeta = rec.Recovery.Clone()
	}
	recovery := buildRecoveryView(string(rec.Status), recMeta, rec.RecoveryNextAtS, nowUnix)
	relatedLogs := m.memoryRelatedLogsForTask(rec)

	var token string
	if rec.Status == ExecStatusPendingVerification && signer != nil {
		tok, err := signer.Sign(ResolutionCondition{
			RequireCondition: true,
			MaintenanceEpoch: maintenanceEpoch,
			Source:           PendingSourceImageTask,
			TaskID:           rec.TaskID,
			CallerKind:       rec.CallerKind,
			CallerID:         rec.CallerID,
			ExpectedVersion:  rec.Version,
		})
		if err != nil {
			return ImageTaskDetailResult{}, false, err
		}
		token = tok
	}

	return ImageTaskDetailResult{
		Item: ImageTaskDetailItem{
			ImageTaskListItem: ImageTaskListItem{
				TaskID:             rec.TaskID,
				CreatedAt:          rec.CreatedAt,
				UpdatedAt:          rec.UpdatedAt,
				Operation:          string(rec.Operation),
				ChannelID:          strings.ToLower(strings.TrimSpace(rec.ChannelID)),
				LineID:             strings.ToLower(strings.TrimSpace(rec.LineID)),
				Model:              rec.Model,
				CallerKind:         string(rec.CallerKind),
				CallerLabel:        formatCallerLabel(string(rec.CallerKind), rec.CallerID, rec.CallerName),
				Status:             string(rec.Status),
				RequestedCount:     rec.RequestedCount,
				SucceededCount:     rec.SucceededCount,
				ElapsedMS:          rec.ElapsedMS,
				GenerationState:    normalizeGenerationState(string(rec.Status)),
				SettlementState:    settlement.State,
				StorageSummary:     storageSum,
				RecoveryState:      recovery.State,
				RecoveryReasonCode: recovery.ReasonCode,
			},
			AccountAlias:    safeAccountAlias(rec.AccountID),
			ErrorCode:       rec.ErrorCode,
			ErrorHTTPStatus: rec.ErrorHTTPStatus,
			ResolutionToken: token,
		},
		Artifacts:   artifacts,
		Settlement:  settlement,
		Recovery:    recovery,
		RelatedLogs: relatedLogs,
		AsOf:        asOf,
	}, true, nil
}

func (m *MemoryImageTaskReader) ListPendingVerifications(
	ctx context.Context,
	q PendingVerificationQuery,
	signer *ResolutionTokenSigner,
	maintenanceEpoch uint64,
) (PendingVerificationListResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return PendingVerificationListResult{}, err
		}
	}
	now := m.nowUTC()
	asOf := now.Format(time.RFC3339)

	page := q.Page
	if page < 1 {
		page = 1
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = defaultPendingListPageSize
	}
	if pageSize > maxPendingListPageSize {
		pageSize = maxPendingListPageSize
	}
	channel := strings.ToLower(strings.TrimSpace(q.ChannelID))
	if channel == "all" {
		channel = ""
	}
	taskID := strings.TrimSpace(q.TaskID)

	rawPending := make([]ExecutionRecord, 0)
	if m != nil && m.store != nil {
		rawPending = append(rawPending, m.store.ListByStatus(ExecStatusPendingVerification)...)
	}
	if m != nil && m.opts.MemoryOrphanDedupFacts != nil {
		for _, f := range m.opts.MemoryOrphanDedupFacts() {
			if f.Status == ExecStatusPendingVerification && !f.UsageRecorded {
				if m.store != nil {
					if _, exists := m.store.Get(f.TaskID); exists {
						continue
					}
				}
				f.FromDedupFact = true
				rawPending = append(rawPending, f)
			}
		}
	}

	seen := make(map[string]struct{}, len(rawPending))
	filtered := make([]ExecutionRecord, 0, len(rawPending))
	for _, rec := range rawPending {
		if taskID != "" && rec.TaskID != taskID {
			continue
		}
		if channel != "" && !strings.EqualFold(strings.TrimSpace(rec.ChannelID), channel) {
			continue
		}
		if _, dup := seen[rec.TaskID]; dup {
			continue
		}
		seen[rec.TaskID] = struct{}{}
		filtered = append(filtered, rec)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].UpdatedAt != filtered[j].UpdatedAt {
			return filtered[i].UpdatedAt > filtered[j].UpdatedAt
		}
		if filtered[i].CreatedAt != filtered[j].CreatedAt {
			return filtered[i].CreatedAt > filtered[j].CreatedAt
		}
		return filtered[i].TaskID < filtered[j].TaskID
	})
	total := int64(len(filtered))
	offset := (page - 1) * pageSize
	paged := []PendingVerificationItem{}
	if offset < len(filtered) {
		end := offset + pageSize
		if end > len(filtered) {
			end = len(filtered)
		}
		paged = make([]PendingVerificationItem, 0, end-offset)
		for _, rec := range filtered[offset:end] {
			item, err := BuildPendingVerificationItemFromRecord(rec, signer, maintenanceEpoch, now)
			if err != nil {
				return PendingVerificationListResult{}, err
			}
			paged = append(paged, item)
		}
	}
	return PendingVerificationListResult{
		Items:    paged,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
		AsOf:     asOf,
	}, nil
}

func (m *MemoryImageTaskReader) gallerySummaryMapForTasks(recs []ExecutionRecord) map[string][]gallerySummaryRow {
	out := make(map[string][]gallerySummaryRow, len(recs))
	if m == nil || m.gallery.Catalog == nil || len(recs) == 0 {
		return out
	}
	wanted := make(map[string]struct{}, len(recs))
	for _, rec := range recs {
		wanted[rec.TaskID] = struct{}{}
	}
	for _, item := range m.gallery.Catalog.All() {
		tid := strings.TrimSpace(firstNonEmpty(item.TaskID, item.Provenance.TaskID, asString(item.Extra["task_id"])))
		if _, ok := wanted[tid]; !ok {
			continue
		}
		out[tid] = append(out[tid], mediaMetadataToSummaryRow(tid, item))
	}
	return out
}

func (m *MemoryImageTaskReader) galleryArtifactRowsForTask(taskID string) []galleryArtifactRow {
	if m == nil || m.gallery.Catalog == nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	var out []galleryArtifactRow
	for _, item := range m.gallery.Catalog.All() {
		tid := strings.TrimSpace(firstNonEmpty(item.TaskID, item.Provenance.TaskID, asString(item.Extra["task_id"])))
		if tid != taskID {
			continue
		}
		out = append(out, mediaMetadataToArtifactRow(tid, item))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ImageIndex != out[j].ImageIndex {
			return out[i].ImageIndex < out[j].ImageIndex
		}
		return out[i].Rel < out[j].Rel
	})
	return out
}

func (m *MemoryImageTaskReader) memoryRelatedLogsForTask(rec ExecutionRecord) ImageTaskRelatedLogsView {
	if m == nil || m.opts.MemoryLogsProvider == nil {
		return ImageTaskRelatedLogsView{Items: []ImageTaskRelatedLogItem{}, Truncated: false}
	}
	rawLogs := m.opts.MemoryLogsProvider()
	verified := make([]ImageTaskRelatedLogItem, 0)
	truncated := false
	for _, entry := range rawLogs {
		detailMap, _ := entry["detail"].(map[string]any)
		detailBytes, _ := json.Marshal(detailMap)
		cand := relatedLogRow{
			LogID:        asString(entry["id"]),
			TimeStr:      asString(entry["time"]),
			Endpoint:     asString(detailMap["endpoint"]),
			Model:        asString(detailMap["model"]),
			ChannelID:    firstNonEmpty(asString(detailMap["channel_id"]), asString(detailMap["channel"])),
			TraceID:      asString(detailMap["trace_id"]),
			Summary:      asString(entry["summary"]),
			StatusCode:   parseAnyInt(detailMap["http_status"], parseAnyInt(detailMap["status_code"], 0)),
			StatusBucket: asString(detailMap["status"]),
			DetailJSON:   storage.JSONText(detailBytes),
		}
		item, ok := verifyAndProjectRelatedLog(cand, rec.TaskID, rec.ChannelID, string(rec.CallerKind), rec.CallerID)
		if !ok {
			continue
		}
		if len(verified) >= maxRelatedLogReturnedItems {
			truncated = true
			break
		}
		verified = append(verified, item)
	}
	return ImageTaskRelatedLogsView{Items: verified, Truncated: truncated}
}

// BuildPendingVerificationItemFromRecord 将单条 pending ExecutionRecord 投影为严格脱敏 DTO 并签发 resolution_token，
// 供非 SQL 内存夹具与 HTTP fallback 路径共用。
func BuildPendingVerificationItemFromRecord(
	rec ExecutionRecord,
	signer *ResolutionTokenSigner,
	maintenanceEpoch uint64,
	now time.Time,
) (PendingVerificationItem, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	source := PendingSourceImageTask
	cond := ResolutionCondition{
		RequireCondition: true,
		MaintenanceEpoch: maintenanceEpoch,
		Source:           PendingSourceImageTask,
		TaskID:           rec.TaskID,
		CallerKind:       rec.CallerKind,
		CallerID:         rec.CallerID,
		ExpectedVersion:  rec.Version,
	}
	var recoveryMeta *RecoveryMetadata
	if rec.Recovery != nil {
		recoveryMeta = rec.Recovery.Clone()
	}
	recovery := buildRecoveryView(string(rec.Status), recoveryMeta, rec.RecoveryNextAtS, now.Unix())

	if rec.FromDedupFact {
		source = PendingSourceDedupFact
		cond.Source = PendingSourceDedupFact
		cond.ExpectedVersion = 0
		digest := strings.TrimSpace(rec.DedupFactDigest)
		if digest == "" {
			digest = ComputeDedupFactDigest(
				rec.DedupSeqID,
				rec.TaskID,
				"",
				string(rec.Status),
				rec.UsageRecorded,
				rec.OutboundCount,
				rec.UpdatedAt,
				rec.ErrorCode,
			)
		}
		cond.ExpectedFactDigest = digest
		recovery.State = RecoveryStateManualRequired
		recovery.ReasonCode = "orphan_dedup_fact"
	}

	var token string
	if signer != nil {
		tok, err := signer.Sign(cond)
		if err != nil {
			return PendingVerificationItem{}, err
		}
		token = tok
	}

	reqCount := rec.RequestedCount
	if reqCount <= 0 {
		reqCount = rec.OutboundCount
	}
	if reqCount <= 0 {
		reqCount = 1
	}

	return PendingVerificationItem{
		TaskID:             rec.TaskID,
		Source:             source,
		CallerKind:         string(rec.CallerKind),
		CallerLabel:        formatCallerLabel(string(rec.CallerKind), rec.CallerID, rec.CallerName),
		Operation:          string(rec.Operation),
		ChannelID:          strings.ToLower(strings.TrimSpace(rec.ChannelID)),
		LineID:             strings.ToLower(strings.TrimSpace(rec.LineID)),
		Model:              rec.Model,
		AccountAlias:       safeAccountAlias(rec.AccountID),
		RequestedCount:     reqCount,
		OutboundCount:      rec.OutboundCount,
		SucceededCount:     rec.SucceededCount,
		Status:             string(rec.Status),
		UsageRecorded:      rec.UsageRecorded,
		ErrorHTTPStatus:    rec.ErrorHTTPStatus,
		ErrorCode:          rec.ErrorCode,
		ErrorType:          rec.ErrorType,
		ErrorMessage:       sanitizePublicErrorMessage(rec.ErrorMessage),
		CreatedAt:          rec.CreatedAt,
		UpdatedAt:          rec.UpdatedAt,
		ElapsedMS:          rec.ElapsedMS,
		RecoveryState:      recovery.State,
		RecoveryReasonCode: recovery.ReasonCode,
		ResolutionToken:    token,
	}, nil
}

// SanitizeResolvedPendingTask 将人工裁决成功后的 ExecutionRecord 投影为无敏感字段的摘要 DTO。
func SanitizeResolvedPendingTask(rec ExecutionRecord) ResolvedPendingTaskItem {
	source := PendingSourceImageTask
	if rec.FromDedupFact {
		source = PendingSourceDedupFact
	}
	return ResolvedPendingTaskItem{
		TaskID:          rec.TaskID,
		Source:          source,
		CallerKind:      string(rec.CallerKind),
		CallerLabel:     formatCallerLabel(string(rec.CallerKind), rec.CallerID, rec.CallerName),
		Operation:       string(rec.Operation),
		ChannelID:       strings.ToLower(strings.TrimSpace(rec.ChannelID)),
		LineID:          strings.ToLower(strings.TrimSpace(rec.LineID)),
		Model:           rec.Model,
		AccountAlias:    safeAccountAlias(rec.AccountID),
		RequestedCount:  rec.RequestedCount,
		OutboundCount:   rec.OutboundCount,
		SucceededCount:  rec.SucceededCount,
		Status:          string(rec.Status),
		UsageRecorded:   rec.UsageRecorded,
		ErrorHTTPStatus: rec.ErrorHTTPStatus,
		ErrorCode:       rec.ErrorCode,
		ErrorType:       rec.ErrorType,
		ErrorMessage:    sanitizePublicErrorMessage(rec.ErrorMessage),
		CreatedAt:       rec.CreatedAt,
		UpdatedAt:       rec.UpdatedAt,
		ElapsedMS:       rec.ElapsedMS,
	}
}

// ============================================================================
// 共享核验与脱敏投影纯函数（列表 / 详情 / 待核验一致口径）
// ============================================================================

func normalizeGenerationState(status string) string {
	switch ExecutionStatus(strings.ToLower(strings.TrimSpace(status))) {
	case ExecStatusSubmitting:
		return string(ExecStatusSubmitting)
	case ExecStatusPendingVerification:
		return string(ExecStatusPendingVerification)
	case ExecStatusResultSaved:
		return string(ExecStatusResultSaved)
	case ExecStatusSucceeded:
		return string(ExecStatusSucceeded)
	case ExecStatusFailed:
		return string(ExecStatusFailed)
	default:
		return "unknown"
	}
}

func buildSettlementView(
	taskID string,
	taskStatus string,
	taskUsageRecorded bool,
	taskSucceededCount int,
	taskCallerKind string,
	taskCallerID string,
	dedupRow dedupSettlementRow,
	hasDedup bool,
	usageRow usageSettlementRow,
	hasUsage bool,
) ImageTaskSettlementView {
	view := ImageTaskSettlementView{
		State:             "unknown",
		TaskUsageRecorded: taskUsageRecorded,
	}

	dedupConflict := false
	if hasDedup {
		if (dedupRow.CallerKind != "" && dedupRow.CallerKind != taskCallerKind) ||
			(dedupRow.CallerID != "" && dedupRow.CallerID != taskCallerID) {
			dedupConflict = true
		} else {
			view.DedupUsageSettled = dedupRow.UsageSettled
		}
	}

	usageConflict := false
	if hasUsage {
		if usageRow.EntryID != settleKeyForTask(taskID) || usageRow.IsAggregate {
			hasUsage = false
		} else if CallerKind(taskCallerKind) == CallerAPIKey &&
			strings.TrimSpace(usageRow.APIKeyID) != "" &&
			strings.TrimSpace(usageRow.APIKeyID) != strings.TrimSpace(taskCallerID) {
			usageConflict = true
		} else {
			view.UsageEntryPresent = true
		}
	}

	anySettled := view.TaskUsageRecorded || view.DedupUsageSettled || view.UsageEntryPresent
	if anySettled && taskSucceededCount > 0 {
		view.SettledCount = taskSucceededCount
	}

	if dedupConflict || usageConflict {
		view.State = "conflict"
		return view
	}

	switch ExecutionStatus(strings.ToLower(strings.TrimSpace(taskStatus))) {
	case ExecStatusFailed, ExecStatusSubmitting, ExecStatusPendingVerification:
		if anySettled {
			view.State = "conflict"
		} else {
			view.State = "not_succeeded"
		}
	case ExecStatusResultSaved:
		if view.DedupUsageSettled {
			view.State = "settled"
			view.UsageEntryAggregatedOrPruned = !view.UsageEntryPresent
		} else if view.TaskUsageRecorded || view.UsageEntryPresent {
			view.State = "conflict"
		} else {
			view.State = "pending_settlement"
		}
	case ExecStatusSucceeded:
		if !anySettled {
			view.State = "unknown"
			return view
		}
		// 若独立防重账本明确存在该任务且标为未结算，且明细也缺失，与任务 usage_recorded=true 矛盾 -> conflict。
		if hasDedup && !view.DedupUsageSettled && !view.UsageEntryPresent && view.TaskUsageRecorded {
			view.State = "conflict"
			return view
		}
		view.State = "settled"
		view.UsageEntryAggregatedOrPruned = !view.UsageEntryPresent
	default:
		view.State = "unknown"
	}
	return view
}

func buildRecoveryView(taskStatus string, meta *RecoveryMetadata, nextAttemptAt int64, nowUnix int64) ImageTaskRecoveryView {
	status := ExecutionStatus(strings.ToLower(strings.TrimSpace(taskStatus)))
	if meta == nil {
		switch status {
		case ExecStatusPendingVerification:
			return ImageTaskRecoveryView{
				State:         RecoveryStateManualRequired,
				ReasonCode:    "no_checkpoint",
				NextAttemptAt: nextAttemptAt,
			}
		case ExecStatusResultSaved:
			return ImageTaskRecoveryView{
				State:         RecoveryStateLocalRepair,
				NextAttemptAt: nextAttemptAt,
			}
		default:
			return ImageTaskRecoveryView{
				State:         RecoveryStateNone,
				NextAttemptAt: nextAttemptAt,
			}
		}
	}

	canAuto := status == ExecStatusPendingVerification &&
		meta.CanAutoPollUpstream() &&
		(meta.MaxExternalAttempts <= 0 || meta.ExternalAttempts < meta.MaxExternalAttempts) &&
		(meta.DeadlineAtS <= 0 || nowUnix < meta.DeadlineAtS)

	view := ImageTaskRecoveryView{
		State:               RecoveryStateNone,
		ReasonCode:          sanitizeReasonToken(meta.ReasonCode),
		CanAutoRecover:      canAuto,
		ExternalAttempts:    meta.ExternalAttempts,
		MaxExternalAttempts: meta.MaxExternalAttempts,
		LocalAttempts:       meta.LocalAttempts,
		NextAttemptAt:       nextAttemptAt,
		DeadlineAt:          meta.DeadlineAtS,
		Source:              sanitizeReasonToken(meta.Source),
	}

	if strings.TrimSpace(meta.RecoveredVia) != "" {
		if strings.EqualFold(strings.TrimSpace(meta.RecoveredVia), RecoverySourceUpstreamPoll) {
			view.State = RecoveryStateRecoveredUpstream
		} else {
			view.State = RecoveryStateRecoveredLocal
		}
		return view
	}

	switch status {
	case ExecStatusSucceeded, ExecStatusFailed:
		view.State = RecoveryStateNone
	case ExecStatusResultSaved:
		view.State = RecoveryStateLocalRepair
	case ExecStatusSubmitting:
		if meta.LocalRepairNeeded {
			view.State = RecoveryStateLocalRepair
		} else {
			view.State = RecoveryStateNone
		}
	case ExecStatusPendingVerification:
		switch {
		case meta.ExternalDisabled && (meta.Source == RecoverySourceImportedBackup || meta.ReasonCode == "imported_backup_disabled"):
			view.State = RecoveryStateImportedDisabled
		case canAuto:
			view.State = RecoveryStatePolling
		case meta.LocalRepairNeeded:
			view.State = RecoveryStateLocalRepair
		case (meta.MaxExternalAttempts > 0 && meta.ExternalAttempts >= meta.MaxExternalAttempts) ||
			(meta.DeadlineAtS > 0 && nowUnix >= meta.DeadlineAtS && (meta.Mode == RecoveryModeVivifyTask || meta.Mode == RecoveryModeIglyQueued)):
			view.State = RecoveryStateExhaustedManual
		default:
			view.State = RecoveryStateManualRequired
		}
	}
	return view
}

func matchesGalleryOwnership(callerKind, callerID, ownerKeyID string) bool {
	owner := strings.TrimSpace(ownerKeyID)
	cid := strings.TrimSpace(callerID)
	switch CallerKind(callerKind) {
	case CallerAPIKey:
		return owner != "" && cid != "" && owner == cid
	case CallerAdminDiagnostic:
		return owner == ""
	default:
		return owner == "" || owner == cid
	}
}

func matchesGalleryChannel(taskChannel, galleryChannel string) bool {
	tc := strings.ToLower(strings.TrimSpace(taskChannel))
	gc := strings.ToLower(strings.TrimSpace(galleryChannel))
	if tc == "" || gc == "" {
		return true
	}
	return tc == gc
}

func summarizeGalleryRows(
	taskID string,
	callerKind string,
	callerID string,
	taskChannel string,
	succeededCount int,
	rows []gallerySummaryRow,
	isNodeDisabled func(nodeID string) bool,
) ImageTaskStorageSummary {
	var sum ImageTaskStorageSummary
	validByIndex := make(map[int]gallerySummaryRow, len(rows))
	conflictSlots := make(map[int]bool)

	for _, g := range rows {
		if g.TaskID != taskID {
			continue
		}
		if !matchesGalleryOwnership(callerKind, callerID, g.OwnerKeyID) || !matchesGalleryChannel(taskChannel, g.ChannelID) {
			conflictSlots[g.ImageIndex] = true
			continue
		}
		if _, exists := validByIndex[g.ImageIndex]; exists {
			conflictSlots[g.ImageIndex] = true
			continue
		}
		validByIndex[g.ImageIndex] = g
	}

	validCount := 0
	for idx, g := range validByIndex {
		if conflictSlots[idx] {
			continue
		}
		validCount++
		nodeDisabled := g.WebDAVNodeID != "" && isNodeDisabled != nil && isNodeDisabled(g.WebDAVNodeID)
		localUsable := g.LocalAvailable && !g.LocalExpired
		stagingUsable := g.StagingAvailable
		remoteUsable := g.WebDAVAvailable && !nodeDisabled && !g.RemoteExpired

		if localUsable {
			sum.LocalAvailable++
		}
		if stagingUsable {
			sum.StagingAvailable++
		}
		if remoteUsable {
			sum.WebDAVAvailable++
		}
		switch g.ReplicaStatus {
		case ReplicaStatusPendingSync:
			sum.PendingSync++
		case ReplicaStatusSyncFailed:
			sum.SyncFailed++
		}
		if !localUsable && !stagingUsable && !remoteUsable {
			if g.LocalExpired || g.RemoteExpired || g.ReplicaStatus == ReplicaStatusExpired {
				sum.Expired++
			} else {
				sum.Unavailable++
			}
		}
	}

	conflictCount := len(conflictSlots)
	sum.Unavailable += conflictCount
	sum.Total = validCount + conflictCount
	if succeededCount > sum.Total {
		sum.Unavailable += succeededCount - sum.Total
		sum.Total = succeededCount
	}
	return sum
}

func buildTaskArtifactsAndSummary(
	taskID string,
	callerKind string,
	callerID string,
	taskChannel string,
	succeededCount int,
	savedRefs []SavedImageRef,
	rows []galleryArtifactRow,
	isNodeDisabled func(nodeID string) bool,
) ([]ImageTaskArtifactView, ImageTaskStorageSummary) {
	byIndex := make(map[int][]galleryArtifactRow, len(rows))
	slotSet := make(map[int]struct{}, len(rows)+len(savedRefs))
	for _, g := range rows {
		if g.TaskID != taskID {
			continue
		}
		byIndex[g.ImageIndex] = append(byIndex[g.ImageIndex], g)
		slotSet[g.ImageIndex] = struct{}{}
	}
	expectedSlots := len(savedRefs)
	if succeededCount > expectedSlots {
		expectedSlots = succeededCount
	}
	for i := 0; i < expectedSlots; i++ {
		slotSet[i] = struct{}{}
	}

	if len(slotSet) == 0 {
		return []ImageTaskArtifactView{}, ImageTaskStorageSummary{}
	}

	slots := make([]int, 0, len(slotSet))
	for idx := range slotSet {
		slots = append(slots, idx)
	}
	sort.Ints(slots)

	artifacts := make([]ImageTaskArtifactView, 0, len(slots))
	var sum ImageTaskStorageSummary
	sum.Total = len(slots)

	for _, idx := range slots {
		var savedRef *SavedImageRef
		if idx >= 0 && idx < len(savedRefs) {
			ref := savedRefs[idx]
			savedRef = &ref
		}
		cands := byIndex[idx]
		if len(cands) == 0 {
			art := ImageTaskArtifactView{
				ImageIndex: idx,
				Readable:   false,
				StatusCode: "missing",
			}
			if savedRef != nil {
				art.MIMEType = savedRef.MIMEType
				art.Size = savedRef.Size
				if savedRef.Width > 0 {
					w := savedRef.Width
					art.Width = &w
				}
				if savedRef.Height > 0 {
					h := savedRef.Height
					art.Height = &h
				}
			}
			artifacts = append(artifacts, art)
			sum.Unavailable++
			continue
		}

		// 同槽位多条图库行时仅当能凭 savedRef.Rel 唯一匹配才采用，否则按冲突拒绝。
		var (
			chosen   galleryArtifactRow
			ambigous bool
		)
		if len(cands) == 1 {
			chosen = cands[0]
		} else if savedRef != nil && strings.TrimSpace(savedRef.Rel) != "" {
			wantRel, err := NormalizeRelativePath(savedRef.Rel)
			matches := 0
			if err == nil {
				for _, c := range cands {
					if normC, cErr := NormalizeRelativePath(c.Rel); cErr == nil && normC == wantRel {
						chosen = c
						matches++
					}
				}
			}
			if matches != 1 {
				ambigous = true
			}
		} else {
			ambigous = true
		}

		if ambigous {
			artifacts = append(artifacts, ImageTaskArtifactView{
				ImageIndex: idx,
				Readable:   false,
				StatusCode: "conflict",
			})
			sum.Unavailable++
			continue
		}

		// 1. 归属校验：不一致绝不展示 rel 或 URL，防越权或错绑。
		if !matchesGalleryOwnership(callerKind, callerID, chosen.OwnerKeyID) {
			artifacts = append(artifacts, ImageTaskArtifactView{
				ImageIndex: idx,
				Readable:   false,
				StatusCode: "ownership_mismatch",
			})
			sum.Unavailable++
			continue
		}

		// 2. 渠道、相对路径、SavedImageRef 与 SHA-256 绑定核验。
		normRel, normErr := NormalizeRelativePath(chosen.Rel)
		bindingOK := normErr == nil && matchesGalleryChannel(taskChannel, chosen.ChannelID)
		if bindingOK && savedRef != nil {
			if strings.TrimSpace(savedRef.Rel) != "" {
				if wantRel, rErr := NormalizeRelativePath(savedRef.Rel); rErr != nil || wantRel != normRel {
					bindingOK = false
				}
			}
			if bindingOK && strings.TrimSpace(savedRef.SHA256) != "" && strings.TrimSpace(chosen.SHA256) != "" {
				if !strings.EqualFold(strings.TrimSpace(savedRef.SHA256), strings.TrimSpace(chosen.SHA256)) {
					bindingOK = false
				}
			}
		}
		if !bindingOK {
			artifacts = append(artifacts, ImageTaskArtifactView{
				ImageIndex: idx,
				Readable:   false,
				StatusCode: "conflict",
			})
			sum.Unavailable++
			continue
		}

		nodeDisabled := chosen.WebDAVNodeID != "" && isNodeDisabled != nil && isNodeDisabled(chosen.WebDAVNodeID)
		localUsable := chosen.LocalAvailable && !chosen.LocalExpired
		stagingUsable := chosen.StagingAvailable
		remoteUsable := chosen.WebDAVAvailable && !nodeDisabled && !chosen.RemoteExpired
		readable := localUsable || stagingUsable || remoteUsable

		if localUsable {
			sum.LocalAvailable++
		}
		if stagingUsable {
			sum.StagingAvailable++
		}
		if remoteUsable {
			sum.WebDAVAvailable++
		}
		switch chosen.ReplicaStatus {
		case ReplicaStatusPendingSync:
			sum.PendingSync++
		case ReplicaStatusSyncFailed:
			sum.SyncFailed++
		}

		var statusCode string
		if readable {
			switch {
			case chosen.ReplicaStatus == ReplicaStatusPendingSync:
				statusCode = ReplicaStatusPendingSync
			case chosen.ReplicaStatus == ReplicaStatusSyncFailed:
				statusCode = ReplicaStatusSyncFailed
			case localUsable && remoteUsable:
				statusCode = ReplicaStatusSynced
			case localUsable:
				statusCode = ReplicaStatusAvailable
			case stagingUsable:
				statusCode = "staging_available"
			default:
				statusCode = "remote_available"
			}
		} else {
			switch {
			case chosen.WebDAVAvailable && nodeDisabled && !chosen.RemoteExpired:
				statusCode = "node_disabled"
				sum.Unavailable++
			case chosen.LocalExpired || chosen.RemoteExpired || chosen.ReplicaStatus == ReplicaStatusExpired:
				statusCode = ReplicaStatusExpired
				sum.Expired++
			case chosen.ReplicaStatus == ReplicaStatusMissingLocal:
				statusCode = ReplicaStatusMissingLocal
				sum.Unavailable++
			default:
				statusCode = "unavailable"
				sum.Unavailable++
			}
		}

		mimeType := mimeTypeFromRel(normRel)
		sizeBytes := chosen.SizeBytes
		width := chosen.Width
		height := chosen.Height
		if savedRef != nil {
			if savedRef.MIMEType != "" {
				mimeType = savedRef.MIMEType
			}
			if sizeBytes <= 0 && savedRef.Size > 0 {
				sizeBytes = savedRef.Size
			}
			if width == nil && savedRef.Width > 0 {
				w := savedRef.Width
				width = &w
			}
			if height == nil && savedRef.Height > 0 {
				h := savedRef.Height
				height = &h
			}
		}

		art := ImageTaskArtifactView{
			ImageIndex:         idx,
			Rel:                normRel,
			MIMEType:           mimeType,
			Size:               sizeBytes,
			Width:              width,
			Height:             height,
			StorageMode:        chosen.StorageMode,
			ReplicaStatus:      chosen.ReplicaStatus,
			LocalAvailable:     chosen.LocalAvailable,
			StagingAvailable:   chosen.StagingAvailable,
			WebDAVAvailable:    chosen.WebDAVAvailable,
			WebDAVNodeID:       chosen.WebDAVNodeID,
			WebDAVNodeDisabled: nodeDisabled,
			LocalExpired:       chosen.LocalExpired,
			RemoteExpired:      chosen.RemoteExpired,
			Readable:           readable,
			StatusCode:         statusCode,
		}
		if readable {
			art.URL = buildProtectedMediaPath("/images/", normRel)
			art.ThumbnailURL = buildProtectedMediaPath("/image-thumbnails/", normRel)
		}
		artifacts = append(artifacts, art)
	}

	return artifacts, sum
}

func verifyAndProjectRelatedLog(
	cand relatedLogRow,
	taskID string,
	taskChannel string,
	taskCallerKind string,
	taskCallerID string,
) (ImageTaskRelatedLogItem, bool) {
	rawDetail := strings.TrimSpace(string(cand.DetailJSON))
	if rawDetail == "" {
		return ImageTaskRelatedLogItem{}, false
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(rawDetail), &detail); err != nil || detail == nil {
		return ImageTaskRelatedLogItem{}, false
	}

	// 强核验：仅接受结构化 detail.task_id 精确等于目标 taskID 的日志，绝不凭 trace_id 串任务。
	detailTaskID := strings.TrimSpace(asString(detail["task_id"]))
	if detailTaskID == "" || detailTaskID != taskID {
		return ImageTaskRelatedLogItem{}, false
	}

	logChannel := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		cand.ChannelID,
		asString(detail["channel_id"]),
		asString(detail["channel"]),
	)))
	if logChannel != "" && taskChannel != "" && !strings.EqualFold(logChannel, taskChannel) {
		return ImageTaskRelatedLogItem{}, false
	}

	logCallerKind := strings.ToLower(strings.TrimSpace(asString(detail["caller_kind"])))
	if logCallerKind != "" && taskCallerKind != "" && !strings.EqualFold(logCallerKind, taskCallerKind) {
		return ImageTaskRelatedLogItem{}, false
	}

	logKeyID := strings.TrimSpace(firstNonEmpty(asString(detail["api_key_id"]), asString(detail["key_id"])))
	switch CallerKind(taskCallerKind) {
	case CallerAPIKey:
		if logKeyID != "" && logKeyID != strings.TrimSpace(taskCallerID) {
			return ImageTaskRelatedLogItem{}, false
		}
	case CallerAdminDiagnostic:
		if logKeyID != "" {
			return ImageTaskRelatedLogItem{}, false
		}
	}

	statusCode := cand.StatusCode
	if statusCode <= 0 {
		statusCode = parseAnyInt(detail["http_status"], parseAnyInt(detail["status_code"], 0))
	}
	statusBucket := strings.TrimSpace(cand.StatusBucket)
	if statusBucket == "" {
		statusBucket = strings.TrimSpace(asString(detail["status"]))
	}
	endpoint := strings.TrimSpace(firstNonEmpty(cand.Endpoint, asString(detail["endpoint"])))
	model := strings.TrimSpace(firstNonEmpty(cand.Model, asString(detail["model"])))
	errorCode := sanitizeReasonToken(asString(detail["error_code"]))

	return ImageTaskRelatedLogItem{
		ID:           cand.LogID,
		Time:         cand.TimeStr,
		StatusCode:   statusCode,
		StatusBucket: statusBucket,
		Endpoint:     endpoint,
		ChannelID:    logChannel,
		Model:        model,
		ErrorCode:    errorCode,
		Summary:      sanitizePublicErrorMessage(cand.Summary),
	}, true
}

func buildProtectedMediaPath(prefix, rel string) string {
	norm, err := NormalizeRelativePath(rel)
	if err != nil {
		return ""
	}
	parts := strings.Split(norm, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.Join(parts, "/")
}

func mimeTypeFromRel(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	default:
		return ""
	}
}

func formatCallerLabel(callerKind, callerID, callerName string) string {
	switch CallerKind(strings.ToLower(strings.TrimSpace(callerKind))) {
	case CallerAdminDiagnostic:
		return "管理员单图检测"
	case CallerAPIKey:
		name := strings.TrimSpace(callerName)
		if name != "" && !looksLikeSecretString(name) {
			return truncateRunes(sanitizePublicErrorMessage(name), 64)
		}
		cid := strings.TrimSpace(callerID)
		if cid == "" {
			return "应用密钥"
		}
		if looksLikeSecretString(cid) || len(cid) > 32 {
			sum := sha256.Sum256([]byte("caller:" + cid))
			return "key:" + hex.EncodeToString(sum[:])[:8]
		}
		return cid
	default:
		return "未知来源"
	}
}

// safeAccountAlias 仅在 accountID 属于安全非秘密/非邮箱形态时原样输出，否则返回稳定不可逆短别名。
func safeAccountAlias(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return ""
	}
	if isStandardOpaqueTokenID(id) {
		return id
	}
	if strings.Contains(id, "@") ||
		strings.Contains(id, "://") ||
		strings.ContainsAny(id, " \t\r\n;=") ||
		looksLikeSecretString(id) ||
		len(id) > 64 {
		sum := sha256.Sum256([]byte("acct:" + id))
		return "acct:" + hex.EncodeToString(sum[:])[:10]
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] >= 0x7f {
			sum := sha256.Sum256([]byte("acct:" + id))
			return "acct:" + hex.EncodeToString(sum[:])[:10]
		}
	}
	return id
}

func looksLikeSecretString(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(trimmed, "eyJ") ||
		strings.HasPrefix(lower, "sk-") ||
		strings.HasPrefix(lower, "bearer ") ||
		strings.Contains(lower, "access_token") ||
		strings.Contains(lower, "refresh_token") ||
		strings.Contains(lower, "session_token") ||
		strings.Contains(lower, "cookie") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "client_secret") ||
		strings.Contains(lower, "://") ||
		(strings.Contains(trimmed, "=") && strings.Contains(trimmed, ";")) {
		return true
	}
	if len(trimmed) >= 64 && !strings.ContainsAny(trimmed, " \t") {
		return true
	}
	return false
}

func sanitizeReasonToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) > 64 {
		trimmed = trimmed[:64]
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.'
		if !ok {
			return ""
		}
	}
	return trimmed
}

func mediaMetadataToSummaryRow(taskID string, item MediaMetadata) gallerySummaryRow {
	owner := strings.TrimSpace(firstNonEmpty(asString(item.Extra["api_key_id"]), asString(item.Extra["owner_id"])))
	imgIdx := parseAnyInt(item.Extra["image_index"], 0)
	return gallerySummaryRow{
		TaskID:           taskID,
		ImageIndex:       imgIdx,
		OwnerKeyID:       owner,
		ChannelID:        mediaItemChannelID(item),
		LocalAvailable:   item.Local,
		StagingAvailable: item.StagingAvailable,
		WebDAVAvailable:  item.WebDAV,
		WebDAVNodeID:     item.WebDAVNodeID,
		LocalExpired:     item.LocalExpired,
		RemoteExpired:    item.RemoteExpired,
		ReplicaStatus:    item.ReplicaStatus,
	}
}

func mediaMetadataToArtifactRow(taskID string, item MediaMetadata) galleryArtifactRow {
	owner := strings.TrimSpace(firstNonEmpty(asString(item.Extra["api_key_id"]), asString(item.Extra["owner_id"])))
	imgIdx := parseAnyInt(item.Extra["image_index"], 0)
	sha := strings.TrimSpace(firstNonEmpty(item.SHA256, asString(item.Extra["sha256"])))
	return galleryArtifactRow{
		Rel:              item.Rel,
		SizeBytes:        item.Size,
		Width:            item.Width,
		Height:           item.Height,
		SHA256:           sha,
		OwnerKeyID:       owner,
		TaskID:           taskID,
		ImageIndex:       imgIdx,
		ChannelID:        mediaItemChannelID(item),
		StorageMode:      item.Storage,
		LocalAvailable:   item.Local,
		StagingAvailable: item.StagingAvailable,
		WebDAVAvailable:  item.WebDAV,
		WebDAVNodeID:     item.WebDAVNodeID,
		LocalExpired:     item.LocalExpired,
		RemoteExpired:    item.RemoteExpired,
		ReplicaStatus:    item.ReplicaStatus,
	}
}

func parseAnyInt(raw any, fallback int) int {
	switch v := raw.(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case uint64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var (
	_ ImageTaskReader = (*SQLImageTaskReader)(nil)
	_ ImageTaskReader = (*MemoryImageTaskReader)(nil)
)
