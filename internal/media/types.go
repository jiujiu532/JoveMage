package media

import (
	"path"
	"strings"
	"time"
)

type MediaType string

const (
	TypeImage MediaType = "image"
	TypeVideo MediaType = "video"
	TypeMusic MediaType = "music"
	TypeAll   MediaType = "all"
)

var (
	imageExts = map[string]struct{}{".png": {}, ".jpg": {}, ".jpeg": {}, ".webp": {}, ".gif": {}, ".bmp": {}}
	videoExts = map[string]struct{}{".mp4": {}, ".webm": {}, ".mov": {}, ".m4v": {}}
	musicExts = map[string]struct{}{".mp3": {}, ".wav": {}, ".ogg": {}, ".m4a": {}, ".flac": {}, ".vtt": {}, ".lrc": {}, ".txt": {}}
)

var beijing = time.FixedZone("CST", 8*3600)

type Provenance struct {
	ChannelID string `json:"channel_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Operation string `json:"operation,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	TraceID   string `json:"trace_id,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
}

type MediaMetadata struct {
	Rel              string         `json:"rel"`
	Path             string         `json:"path"`
	Name             string         `json:"name"`
	Filename         string         `json:"filename"`
	URL              string         `json:"url,omitempty"`
	ThumbnailURL     string         `json:"thumbnail_url,omitempty"`
	Size             int64          `json:"size"`
	CreatedAt        string         `json:"created_at"`
	MTime            int64          `json:"mtime"`
	Date             string         `json:"date"`
	Type             MediaType      `json:"type"`
	Expired          bool           `json:"expired"`
	ExpiresInSeconds *int64         `json:"expires_in_seconds"`
	Tags             []string       `json:"tags"`
	Storage          string         `json:"storage"`
	Local            bool           `json:"local"`
	WebDAV           bool           `json:"webdav"`
	RemoteURL        string         `json:"remote_url,omitempty"`
	Width            *int           `json:"width,omitempty"`
	Height           *int           `json:"height,omitempty"`
	ChannelID        string         `json:"channel_id,omitempty"`
	Model            string         `json:"model,omitempty"`
	Operation        string         `json:"operation,omitempty"`
	CallID           string         `json:"call_id,omitempty"`
	TraceID          string         `json:"trace_id,omitempty"`
	TaskID           string         `json:"task_id,omitempty"`
	Provenance       Provenance     `json:"-"`
	Extra            map[string]any `json:"-"`
}

func DetectMediaType(explicit, rel string) MediaType {
	switch MediaType(strings.ToLower(strings.TrimSpace(explicit))) {
	case TypeImage, TypeVideo, TypeMusic:
		return MediaType(strings.ToLower(strings.TrimSpace(explicit)))
	}
	ext := strings.ToLower(path.Ext(rel))
	if _, ok := videoExts[ext]; ok {
		return TypeVideo
	}
	if _, ok := musicExts[ext]; ok {
		return TypeMusic
	}
	if _, ok := imageExts[ext]; ok {
		return TypeImage
	}
	return TypeImage
}

func DateFromRel(rel, fallback string) string {
	parts := strings.Split(rel, "/")
	if len(parts) >= 4 && looksYear(parts[0]) && looksMonthOrDay(parts[1]) && looksMonthOrDay(parts[2]) {
		return parts[0] + "-" + parts[1] + "-" + parts[2]
	}
	return fallback
}

func looksYear(value string) bool {
	if len(value) != 4 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func looksMonthOrDay(value string) bool {
	if len(value) != 2 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func FormatCreatedAt(now time.Time) string {
	return now.In(beijing).Format("2006-01-02 15:04:05")
}

func FormatDate(now time.Time) string {
	return now.In(beijing).Format("2006-01-02")
}
