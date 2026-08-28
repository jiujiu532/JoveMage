package media

import (
	"path"
	"strings"
	"time"
)

type ListQuery struct {
	StartDate     string
	EndDate       string
	MediaType     MediaType
	Tag           string
	Search        string
	Limit         int
	Offset        int
	BaseURL       string
	RetentionDays int
	Now           time.Time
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
}

func (g Gallery) List(query ListQuery) GalleryResponse {
	now := query.Now
	if now.IsZero() {
		now = time.Now()
	}
	items := []MediaMetadata{}
	if g.Catalog != nil {
		items = g.Catalog.All()
	}
	filtered := make([]MediaMetadata, 0, len(items))
	for _, item := range items {
		if g.Tags != nil {
			item.Tags = g.Tags.Get(item.Rel)
		}
		item.Type = DetectMediaType(string(item.Type), item.Rel)
		item = ApplyExpiry(item, now, query.RetentionDays)
		item = withPublicURLs(item, query.BaseURL)
		if query.StartDate != "" && item.Date < query.StartDate {
			continue
		}
		if query.EndDate != "" && item.Date > query.EndDate {
			continue
		}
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
		if offset >= total && total > 0 {
			offset = (pageCount - 1) * pageSize
			page = pageCount
		}
		end := offset + pageSize
		if end > total {
			end = total
		}
		if offset > total {
			offset = total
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
	page = offset/limit + 1
	pageCount = 1
	if total > 0 {
		pageCount = (total + limit - 1) / limit
	}
	return page, pageSize, pageCount, offset
}
