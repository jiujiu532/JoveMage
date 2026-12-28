package media

import (
	"context"
	"path"
	"strings"
	"time"
)

// PagedCatalog 是支持数据库索引分页与聚合统计的可选 Catalog 扩展接口，
// 避免在十万级以上图库条目下通过 All() 将整表加载进内存。
type PagedCatalog interface {
	ListPage(ctx context.Context, query ListQuery) (GalleryResponse, error)
}

type strictCatalogAll interface {
	AllStrict(ctx context.Context) ([]MediaMetadata, error)
}

type strictTagStoreAll interface {
	AllStrict(ctx context.Context) (map[string][]string, error)
}

type ListQuery struct {
	Channel             string
	StartDate           string
	EndDate             string
	MediaType           MediaType
	Tag                 string
	Search              string
	Limit               int
	Offset              int
	BaseURL             string
	RetentionDays       int
	WebDAVRetentionDays int
	WebDAVAutoCleanup   bool
	Now                 time.Time
}

type Counts struct {
	All   int `json:"all"`
	Image int `json:"image"`
	Video int `json:"video"`
	Music int `json:"music"`
}

type GalleryGroup struct {
	Date  string          `json:"date"`
	Items []MediaMetadata `json:"items"`
}

type GalleryResponse struct {
	Items         []MediaMetadata `json:"items"`
	Groups        []GalleryGroup  `json:"groups"`
	Total         int             `json:"total"`
	TotalSize     int64           `json:"total_size"`
	Counts        Counts          `json:"counts"`
	RetentionDays int             `json:"retention_days"`
	Limit         int             `json:"limit"`
	Offset        int             `json:"offset"`
	Page          int             `json:"page"`
	PageSize      int             `json:"page_size"`
	PageCount     int             `json:"page_count"`
	HasMore       bool            `json:"has_more"`
	MediaType     MediaType       `json:"media_type"`
}

type Gallery struct {
	Catalog Catalog
	Tags    TagStore
	Blobs   BlobStore
	// Thumbnails 是独立缩略图缓存根上的 BlobStore（磁盘名 `<rel>.png`）。
	// 只读静态装配只服务已存在文件，不生成/删除/修改；与 Blobs root 重叠时不得装配。
	Thumbnails BlobStore
	// Replicas 为可选的 P4 统一副本管理器（支持本地/私有暂存/WebDAV 按需读取与缩略图缓存）。
	Replicas *ReplicaManager
}

func (g Gallery) List(query ListQuery) GalleryResponse {
	if paged, ok := g.Catalog.(PagedCatalog); ok && canDelegatePagedTags(g.Catalog, g.Tags) {
		if resp, err := paged.ListPage(context.Background(), query); err == nil {
			return resp
		}
	}
	items := []MediaMetadata{}
	if g.Catalog != nil {
		items = g.Catalog.All()
	}
	return g.buildListResponse(items, nil, query)
}

// ListStrict 查询图库分页列表，并在底层 PagedCatalog / SQLCatalog / SQLTagStore
// 发生数据库故障时显式向上传播错误，绝不回落为空结果遮蔽存储异常。
func (g Gallery) ListStrict(ctx context.Context, query ListQuery) (GalleryResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GalleryResponse{}, err
	}
	if paged, ok := g.Catalog.(PagedCatalog); ok && canDelegatePagedTags(g.Catalog, g.Tags) {
		return paged.ListPage(ctx, query)
	}

	items := []MediaMetadata{}
	if g.Catalog != nil {
		if sc, ok := g.Catalog.(strictCatalogAll); ok {
			loaded, err := sc.AllStrict(ctx)
			if err != nil {
				return GalleryResponse{}, err
			}
			items = loaded
		} else {
			items = g.Catalog.All()
		}
	}

	var preloadedTags map[string][]string
	if g.Tags != nil {
		if st, ok := g.Tags.(strictTagStoreAll); ok {
			loadedTags, err := st.AllStrict(ctx)
			if err != nil {
				return GalleryResponse{}, err
			}
			preloadedTags = loadedTags
		}
	}
	return g.buildListResponse(items, preloadedTags, query), nil
}

func (g Gallery) buildListResponse(items []MediaMetadata, preloadedTags map[string][]string, query ListQuery) GalleryResponse {
	now := query.Now
	if now.IsZero() {
		now = time.Now()
	}
	channelFilter := normalizeGalleryChannelFilter(query.Channel)
	startDate := strings.TrimSpace(query.StartDate)
	endDate := strings.TrimSpace(query.EndDate)
	filtered := make([]MediaMetadata, 0, len(items))
	for _, item := range items {
		if channelFilter != "" && mediaItemChannelID(item) != channelFilter {
			continue
		}
		if startDate != "" && item.Date < startDate {
			continue
		}
		if endDate != "" && item.Date > endDate {
			continue
		}
		if preloadedTags != nil {
			if t := preloadedTags[item.Rel]; len(t) > 0 {
				item.Tags = append([]string{}, t...)
			} else {
				item.Tags = []string{}
			}
		} else if g.Tags != nil {
			item.Tags = g.Tags.Get(item.Rel)
		}
		item.Type = DetectMediaType(string(item.Type), item.Rel)
		item = ApplyReplicaExpiry(item, now, query.RetentionDays, query.WebDAVRetentionDays, query.WebDAVAutoCleanup)
		item = withPublicURLs(item, query.BaseURL)
		filtered = append(filtered, item)
	}

	tagFilter := strings.TrimSpace(query.Tag)
	search := strings.TrimSpace(query.Search)
	base := make([]MediaMetadata, 0, len(filtered))
	for _, item := range filtered {
		if tagFilter != "" && tagFilter != "all" && !containsTag(item.Tags, tagFilter) {
			continue
		}
		if !matchesSearch(item, search) {
			continue
		}
		base = append(base, item)
	}

	counts := Counts{All: len(base)}
	for _, item := range base {
		switch item.Type {
		case TypeVideo:
			counts.Video++
		case TypeMusic:
			counts.Music++
		default:
			counts.Image++
		}
	}

	wanted := MediaType(strings.ToLower(strings.TrimSpace(string(query.MediaType))))
	if wanted == "" {
		wanted = TypeAll
	}
	selected := base
	if wanted != TypeAll {
		selected = make([]MediaMetadata, 0, len(base))
		for _, item := range base {
			if item.Type == wanted {
				selected = append(selected, item)
			}
		}
	}

	total := len(selected)
	var totalSize int64
	for _, item := range selected {
		totalSize += item.Size
	}
	page, pageSize, pageCount, offset := pageMeta(total, query.Limit, query.Offset)
	pageItems := selected
	if query.Limit > 0 {
		end := offset + pageSize
		if end > total {
			end = total
		}
		pageItems = selected[offset:end]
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
	}
}

func normalizeGalleryChannelFilter(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" || v == "all" {
		return ""
	}
	return v
}

// mediaItemChannelID 读取图库条目的结构化渠道归属，不依据文件名、标签或模型名猜测历史渠道。
func mediaItemChannelID(item MediaMetadata) string {
	return strings.ToLower(strings.TrimSpace(firstNonEmpty(
		item.ChannelID,
		item.Provenance.ChannelID,
		asString(item.Extra["channel_id"]),
		asString(item.Extra["channel"]),
	)))
}

func withPublicURLs(item MediaMetadata, baseURL string) MediaMetadata {
	rel := item.Rel
	if item.URL == "" {
		item.URL = joinURL(baseURL, "/images/"+rel)
	}
	if item.ThumbnailURL == "" {
		item.ThumbnailURL = joinURL(baseURL, "/image-thumbnails/"+rel)
	}
	if item.Filename == "" {
		item.Filename = path.Base(rel)
	}
	return item
}

func joinURL(base, suffix string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return suffix
	}
	return base + suffix
}

func containsTag(tags []string, wanted string) bool {
	for _, tag := range tags {
		if tag == wanted {
			return true
		}
	}
	return false
}

func matchesSearch(item MediaMetadata, search string) bool {
	keyword := strings.ToLower(strings.TrimSpace(search))
	if keyword == "" {
		return true
	}
	values := []string{item.Name, item.Filename, item.Path, item.Rel, item.CreatedAt, item.Storage}
	values = append(values, item.Tags...)
	for _, value := range values {
		if strings.Contains(strings.ToLower(value), keyword) {
			return true
		}
	}
	return false
}

func pageMeta(total, limit, offset int) (page, pageSize, pageCount, safeOffset int) {
	if limit <= 0 {
		return 1, total, 1, 0
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	pageSize = limit
	if total <= 0 {
		return 1, pageSize, 1, 0
	}
	pageCount = (total + limit - 1) / limit
	if offset >= total {
		offset = (pageCount - 1) * pageSize
		page = pageCount
	} else {
		page = offset/limit + 1
	}
	return page, pageSize, pageCount, offset
}
