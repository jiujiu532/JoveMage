package httpapi

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// mediaGalleryLimitMax 与 Python `/api/images` 的 `le=500` 保持一致。
const mediaGalleryLimitMax = 500

// handleMediaGallery 是只读 Gallery 列表：GET/HEAD `/api/images`，需要管理员权限。
// 查询参数与 Python `api/system.py::get_images` 保持一致：
// start_date / end_date / media_type / tag / search / limit / offset。
// 本切片只做读取，不提供删除/上传/写 tags 等写路径。
func (s *Server) handleMediaGallery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var mediaPtr *media.Gallery
	if s != nil {
		s.runtimeMu.RLock()
		mediaPtr = s.Media
		s.runtimeMu.RUnlock()
	}
	if mediaPtr == nil && s.domainNotReady(storage.DomainGallery) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
		return
	}
	channelFilter, chErr := parseOptionalAdminChannelFilter(r.URL)
	if chErr != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
			"detail": map[string]any{
				"error": channelFilterErrorMessage(chErr),
				"code":  "invalid_channel",
			},
		})
		return
	}
	values := r.URL.Query()
	webdavRetentionDays, webdavAutoCleanup := s.mediaRemoteRetentionPolicy()
	listQuery := media.ListQuery{
		Channel:             channelFilter,
		StartDate:           strings.TrimSpace(values.Get("start_date")),
		EndDate:             strings.TrimSpace(values.Get("end_date")),
		MediaType:           media.MediaType(strings.TrimSpace(values.Get("media_type"))),
		Tag:                 strings.TrimSpace(values.Get("tag")),
		Search:              strings.TrimSpace(values.Get("search")),
		Limit:               galleryQueryInt(values.Get("limit"), 0, mediaGalleryLimitMax),
		Offset:              galleryQueryInt(values.Get("offset"), 0, 0),
		BaseURL:             s.mediaBaseURL(r),
		RetentionDays:       s.mediaRetentionDays(),
		WebDAVRetentionDays: webdavRetentionDays,
		WebDAVAutoCleanup:   webdavAutoCleanup,
		Now:                 time.Now(),
	}
	var (
		payload media.GalleryResponse
		err     error
	)
	if mediaPtr != nil {
		payload, err = mediaPtr.ListStrict(r.Context(), listQuery)
	} else {
		payload, err = (media.Gallery{}).ListStrict(r.Context(), listQuery)
	}
	if err != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "图库查询失败，请检查数据库连接后重试",
				"code":  "gallery_read_failed",
			},
		})
		return
	}
	// 零远端 I/O：依据当前内存图片存储配置标注每条已绑定远端节点的启用/禁用状态，便于图库界面提示。
	s.annotateMediaWebDAVNodeState(&payload)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) annotateMediaWebDAVNodeState(payload *media.GalleryResponse) {
	if payload == nil {
		return
	}
	var imgCfg config.ImageStorageConfig
	if cfg := s.config(); cfg != nil {
		imgCfg = cfg.ImageStorageConfig()
	} else {
		imgCfg = config.ParseImageStorageConfig(nil)
	}
	isNodeDisabled := func(nodeID string) bool {
		id := strings.TrimSpace(nodeID)
		if id == "" {
			return false
		}
		node, ok := imgCfg.NodeByID(id)
		return !ok || !node.Enabled
	}
	for i := range payload.Items {
		payload.Items[i].WebDAVNodeDisabled = isNodeDisabled(payload.Items[i].WebDAVNodeID)
	}
	for gi := range payload.Groups {
		for ii := range payload.Groups[gi].Items {
			payload.Groups[gi].Items[ii].WebDAVNodeDisabled = isNodeDisabled(payload.Groups[gi].Items[ii].WebDAVNodeID)
		}
	}
}

// media 返回当前媒体 Gallery；未配置时返回空 Gallery（items/counts 均为零值），
// 保持 `/api/images` 始终可用、不会因为未接线媒体核心而 500。
func (s *Server) media() media.Gallery {
	if s == nil {
		return media.Gallery{}
	}
	s.runtimeMu.RLock()
	m := s.Media
	s.runtimeMu.RUnlock()
	if m != nil {
		return *m
	}
	return media.Gallery{}
}

type localBlobReconciler interface {
	ReconcileLocalBlobs(ctx context.Context, blobs media.BlobStore) (available, missing int, err error)
}

type stagingBlobReconciler interface {
	ReconcileStagingBlobs(ctx context.Context, staging media.BlobStore) (available, missing int, err error)
}

// handleMediaReconcile 处理 POST /api/images/reconcile：
// 在 Q2 仅业务数据恢复或远端节点恢复后由管理员触发本地正式原图、私有暂存原图与可选 WebDAV 远端副本
// 完整性核验（SHA-256），核验通过后按原归属权限恢复读取（不重生、不计费、不重置 first_verified_at_s）。
func (s *Server) handleMediaReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		VerifyRemote bool   `json:"verify_remote"`
		NodeID       string `json:"node_id"`
	}
	if r.Body != nil {
		rawBytes, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			s.recordRejectedSyncAudit(r, identity, "storage", "storage_reconcile", "storage", "", "原图副本核验", "invalid_request", "存储核验请求读取失败")
			protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
				"detail": map[string]any{"error": "读取请求体失败", "code": "invalid_request"},
			})
			return
		}
		if len(strings.TrimSpace(string(rawBytes))) > 0 {
			if err := jsonio.Unmarshal(rawBytes, &req); err != nil {
				s.recordRejectedSyncAudit(r, identity, "storage", "storage_reconcile", "storage", "", "原图副本核验", "invalid_request", "存储核验请求 JSON 非法")
				protocol.WriteJSONFor(w, r.Method, http.StatusBadRequest, map[string]any{
					"detail": map[string]any{"error": "请求体必须是合法 JSON 对象", "code": "invalid_request"},
				})
				return
			}
		}
	}

	gallery := s.media()
	if isNilInterface(gallery.Catalog) {
		if s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "图库目录尚未装配",
				"code":  "gallery_not_ready",
			},
		})
		return
	}

	targetNodeID := strings.TrimSpace(req.NodeID)
	auditSess, auditOK := s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
		Module:      "storage",
		Action:      "storage_reconcile",
		TargetType:  "storage",
		TargetID:    firstNonEmptyAuditStr(targetNodeID, "local"),
		TargetLabel: "图片存储副本核验",
		ScopeKind:   ops.ScopeKindGlobal,
		Scope: map[string]any{
			"verify_remote": req.VerifyRemote,
			"node_id":       targetNodeID,
		},
		Summary: "执行图片存储本地/暂存/远端完整性核验",
	})
	if !auditOK {
		return
	}

	var available, missing int
	if reconciler, ok := gallery.Catalog.(localBlobReconciler); ok {
		var err error
		available, missing, err = reconciler.ReconcileLocalBlobs(r.Context(), gallery.Blobs)
		if err != nil {
			auditSess.Finalize(nil, r, ops.FinalizeSyncInput{
				Status:     ops.OpStatusFailed,
				ReasonCode: "reconcile_failed",
				Summary:    "本地原图核验失败",
			})
			protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
				"detail": map[string]any{
					"error": "本地原图核验失败，请稍后重试",
					"code":  "reconcile_failed",
				},
			})
			return
		}
	}

	resp := map[string]any{
		"ok":        true,
		"available": available,
		"missing":   missing,
	}

	if gallery.Replicas != nil && !isNilInterface(gallery.Replicas.Staging()) {
		if stgRec, ok := gallery.Catalog.(stagingBlobReconciler); ok {
			stgAvail, stgMiss, err := stgRec.ReconcileStagingBlobs(r.Context(), gallery.Replicas.Staging())
			if err != nil {
				auditSess.Finalize(w, r, ops.FinalizeSyncInput{
					Status:     ops.OpStatusPartial,
					ReasonCode: "reconcile_staging_failed",
					Diff:       map[string]any{"available": available, "missing": missing},
					Summary:    "本地原图核验完成，但私有暂存原图核验失败",
				})
				protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
					"detail": map[string]any{
						"error": "私有暂存原图核验失败，请稍后重试",
						"code":  "reconcile_staging_failed",
					},
				})
				return
			}
			resp["staging_available"] = stgAvail
			resp["staging_missing"] = stgMiss
		}
	}

	finStatus := ops.OpStatusSucceeded
	finReason := ""
	if req.VerifyRemote {
		if syncCtrl := s.mediaSync(); syncCtrl != nil {
			remRes, err := syncCtrl.ReconcileRemoteReplicas(r.Context(), targetNodeID)
			if err != nil {
				auditSess.Finalize(w, r, ops.FinalizeSyncInput{
					Status:     ops.OpStatusPartial,
					ReasonCode: "reconcile_remote_failed",
					Diff:       map[string]any{"available": available, "missing": missing},
					Summary:    "本地原图核验完成，但远端 WebDAV 核验失败",
				})
				protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
					"detail": map[string]any{
						"error": "远端 WebDAV 副本核验失败，请稍后重试",
						"code":  "reconcile_remote_failed",
					},
				})
				return
			}
			resp["remote_scanned"] = remRes.Scanned
			resp["remote_verified"] = remRes.Verified
			resp["remote_missing"] = remRes.Missing
			resp["remote_mismatch"] = remRes.Mismatch
			resp["remote_skipped_disabled"] = remRes.SkippedDisabled
			resp["remote_errors"] = remRes.Errors
			if remRes.Errors > 0 || remRes.Mismatch > 0 {
				finStatus = ops.OpStatusPartial
				finReason = "remote_anomalies"
			}
		}
	}

	auditDiff := map[string]any{
		"available":     available,
		"missing":       missing,
		"verify_remote": req.VerifyRemote,
	}
	for _, k := range []string{"staging_available", "staging_missing", "remote_scanned", "remote_verified", "remote_missing", "remote_mismatch", "remote_skipped_disabled", "remote_errors"} {
		if v, exists := resp[k]; exists {
			auditDiff[k] = v
		}
	}
	auditSess.Finalize(w, r, ops.FinalizeSyncInput{
		Status:     finStatus,
		ReasonCode: finReason,
		Diff:       auditDiff,
		Summary:    "完成图片存储完整性核验",
	})

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, resp)
}

// mediaBaseURL 优先使用 image_storage.public_base_url（仅公开访问前缀，绝不读取 WebDAV 节点地址），
// 其次回落顶层 base_url，最后按请求的 scheme://host（透传 X-Forwarded-Proto）拼接。
func (s *Server) mediaBaseURL(r *http.Request) string {
	if cfg := s.config(); cfg != nil {
		if pubBase := strings.TrimRight(strings.TrimSpace(cfg.ImageStorageConfig().PublicBaseURL), "/"); pubBase != "" {
			return pubBase
		}
		if base := cfg.BaseURL(); base != "" {
			return base
		}
	}
	if r == nil {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwarded != "" {
		firstProto, _, _ := strings.Cut(forwarded, ",")
		firstProto = strings.ToLower(strings.TrimSpace(firstProto))
		if firstProto == "http" || firstProto == "https" {
			scheme = firstProto
		}
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	return scheme + "://" + host
}

// mediaRetentionDays 读取本地原图保留天数，直接复用 Store.ImageStorageConfig().LocalRetentionDays，
// 保证 /api/images 列表展示与 RetentionRunner 默认保留期（15 天，兼容顶层 image_retention_days）完全一致。
func (s *Server) mediaRetentionDays() int {
	cfg := s.config()
	if cfg == nil {
		return 0
	}
	days := cfg.ImageStorageConfig().LocalRetentionDays
	if days < 0 {
		return 0
	}
	return days
}

func (s *Server) mediaRemoteRetentionPolicy() (retentionDays int, autoCleanup bool) {
	cfg := s.config()
	if cfg == nil {
		return 0, false
	}
	imgCfg := cfg.ImageStorageConfig()
	if imgCfg.WebDAVRetentionDays < 0 {
		return 0, imgCfg.WebDAVAutoCleanup
	}
	return imgCfg.WebDAVRetentionDays, imgCfg.WebDAVAutoCleanup
}

// galleryQueryInt 解析查询参数整数；非法值返回 fallback，负值归 0，max>0 时封顶。
func galleryQueryInt(raw string, fallback, max int) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	if value < 0 {
		return 0
	}
	if max > 0 && value > max {
		return max
	}
	return value
}

// handleMediaImageTags 兼容 Python `/api/images/tags`：GET/HEAD 返回标签列表，POST
// 以 set 语义更新单张本地 catalog 图片的标签。POST 写入委托 GalleryDomain；handler
// 绝不自行获取 owner permit 或直接写 image_tags.json。
func (s *Server) handleMediaImageTags(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		if s.Media == nil && s.domainNotReady(storage.DomainGallery) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
			return
		}
		tags, err := s.mediaTagsStrict(r.Context())
		if err != nil {
			protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
				"detail": map[string]any{
					"error": "图库标签查询失败，请检查数据库连接后重试",
					"code":  "gallery_tags_read_failed",
				},
			})
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"tags": tags})
	case http.MethodPost:
		s.handleMediaImageTagsSet(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// handleMediaImageStorage 是只读存储统计：GET/HEAD `/api/images/storage`，需要管理员权限。
// 响应字段与 Python `api/system.py::get_image_storage`（`image_service.storage_stats`）对齐：
// disk_total_mb/disk_used_mb/disk_free_mb 来自所在卷容量，image_count/image_size_* 来自
// 图片目录文件统计；磁盘字段为尽力而为，平台不支持或路径缺失时返回 0。
func (s *Server) handleMediaImageStorage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.Media == nil && s.domainNotReady(storage.DomainGallery) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, s.mediaStorageStats(r.Context()))
}

type strictTagLister interface {
	ListStrict(ctx context.Context) ([]string, error)
}

// mediaTagsStrict 返回当前媒体 TagStore 的唯一标签列表；SQL 实现发生读错时显式向上报错（避免以 200 空列表掩盖数据库故障）。
func (s *Server) mediaTagsStrict(ctx context.Context) ([]string, error) {
	gallery := s.media()
	if isNilInterface(gallery.Tags) {
		return []string{}, nil
	}
	if strict, ok := gallery.Tags.(strictTagLister); ok {
		tags, err := strict.ListStrict(ctx)
		if err != nil {
			return nil, err
		}
		if tags == nil {
			return []string{}, nil
		}
		return tags, nil
	}
	if tags := gallery.Tags.List(); tags != nil {
		return tags, nil
	}
	return []string{}, nil
}

// mediaTags 返回当前媒体 TagStore 的唯一标签列表；未接线时为空列表（JSON 为 [] 而非 null）。
func (s *Server) mediaTags() []string {
	gallery := s.media()
	if isNilInterface(gallery.Tags) {
		return []string{}
	}
	if tags := gallery.Tags.List(); tags != nil {
		return tags
	}
	return []string{}
}

// mediaStorageStats 投影 `/api/images/storage` 的响应；全部字段总是返回，磁盘字段
// 尽力而为，图片统计从本地 blob 根目录（无 Blobs 时为空）读取；若装配了 SQLCatalog，
// 额外附加 catalog_count（含仅远端 WebDAV 图库总记录数，查询失败时安全降级不报错）。
func (s *Server) mediaStorageStats(ctx context.Context) map[string]any {
	root := s.mediaBlobRoot()
	count, sizeBytes := media.CountFiles(root)
	disk := media.MeasureDiskUsage(root)
	res := map[string]any{
		"disk_total_mb":    bytesToMB(disk.Total),
		"disk_used_mb":     bytesToMB(disk.Used),
		"disk_free_mb":     bytesToMB(disk.Free),
		"image_count":      count,
		"image_size_mb":    sizeBytes / (1024 * 1024),
		"image_size_bytes": sizeBytes,
	}
	if sqlCat, ok := s.media().Catalog.(*media.SQLCatalog); ok && sqlCat != nil {
		if catalogCount, err := sqlCat.CountItems(ctx); err == nil {
			res["catalog_count"] = catalogCount
		}
	}
	return res
}

// mediaBlobRoot 返回本地媒体 blob 根目录；未接线或 Blobs 为 nil/typed-nil 时返回空串。
func (s *Server) mediaBlobRoot() string {
	gallery := s.media()
	if isNilMediaStore(gallery.Blobs) {
		return ""
	}
	return gallery.Blobs.Root()
}

// bytesToMB 把字节数转为向下取整的 MB，与 Python 的 `// (1024*1024)` 一致。
func bytesToMB(value uint64) int64 {
	return int64(value / (1024 * 1024))
}
