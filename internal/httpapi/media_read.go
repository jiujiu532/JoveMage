package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/protocol"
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
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	values := r.URL.Query()
	payload := s.media().List(media.ListQuery{
		StartDate:     strings.TrimSpace(values.Get("start_date")),
		EndDate:       strings.TrimSpace(values.Get("end_date")),
		MediaType:     media.MediaType(strings.TrimSpace(values.Get("media_type"))),
		Tag:           strings.TrimSpace(values.Get("tag")),
		Search:        strings.TrimSpace(values.Get("search")),
		Limit:         galleryQueryInt(values.Get("limit"), 0, mediaGalleryLimitMax),
		Offset:        galleryQueryInt(values.Get("offset"), 0, 0),
		BaseURL:       s.mediaBaseURL(r),
		RetentionDays: s.mediaRetentionDays(),
		Now:           time.Now(),
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// media 返回当前媒体 Gallery；未配置时返回空 Gallery（items/counts 均为零值），
// 保持 `/api/images` 始终可用、不会因为未接线媒体核心而 500。
func (s *Server) media() media.Gallery {
	if s != nil && s.Media != nil {
		return *s.Media
	}
	return media.Gallery{}
}

// mediaBaseURL 与 Python `resolve_image_base_url` 对齐：优先取配置的 base_url，
// 否则用请求的 scheme://host（透传 X-Forwarded-Proto）。
func (s *Server) mediaBaseURL(r *http.Request) string {
	if s != nil && s.Config != nil {
		if base := s.Config.BaseURL(); base != "" {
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
		scheme = forwarded
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	return scheme + "://" + host
}

// mediaRetentionDays 读取 image_retention_days；未配置返回 0（不做过期投影）。
func (s *Server) mediaRetentionDays() int {
	if s == nil || s.Config == nil {
		return 0
	}
	days := s.Config.Int("image_retention_days", 0)
	if days < 0 {
		return 0
	}
	return days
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
		if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
			protocol.WriteError(w, r, err.Status, err.Detail)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"tags": s.mediaTags()})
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
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, s.mediaStorageStats())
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
// 尽力而为，图片统计从本地 blob 根目录（无 Blobs 时为空）读取。
func (s *Server) mediaStorageStats() map[string]any {
	root := s.mediaBlobRoot()
	count, sizeBytes := media.CountFiles(root)
	disk := media.MeasureDiskUsage(root)
	return map[string]any{
		"disk_total_mb":    bytesToMB(disk.Total),
		"disk_used_mb":     bytesToMB(disk.Used),
		"disk_free_mb":     bytesToMB(disk.Free),
		"image_count":      count,
		"image_size_mb":    sizeBytes / (1024 * 1024),
		"image_size_bytes": sizeBytes,
	}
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
