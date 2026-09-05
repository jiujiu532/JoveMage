package media

// gallery_fencing.go 为 image_tags.json 提供跨重启 durable fencing。
//
// data 文件与 sidecar 不能在一次 rename 中共同提交，写路径固定为：
//
// 	prepared journal -> image_tags.json atomic commit -> committed marker -> remove journal
//
// 重启仅在 data checksum 精确匹配 journal 的 baseline 或候选提交时恢复；其它
// 状态均不可证明，必须 fail-closed，绝不重置 generation 或猜测提交结果。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	galleryFenceSchema        = 1
	galleryFenceResource      = "image_tags"
	galleryFenceSuffix        = ".generation.json"
	galleryFenceJournalSuffix = ".generation.journal.json"
)

// StaleGalleryTagsError 表示 image_tags.json 已在上次 Go 提交后被外部改写。错误
// 不含文件路径、checksum、tag 或 relative path，HTTP 层可安全映射为冲突。
type StaleGalleryTagsError struct{}

func (*StaleGalleryTagsError) Error() string {
	return "gallery: write rejected: image_tags.json was externally modified"
}

type galleryFenceMarker struct {
	SchemaVersion int                      `json:"schema_version"`
	Resource      string                   `json:"resource"`
	Generation    uint64                   `json:"generation"`
	Checksum      string                   `json:"checksum"`
	Idempotency   []galleryFenceIdemRecord `json:"idempotency,omitempty"`
}

// galleryFenceIdemRecord 只保存重放判定与非敏感标量结果。Tags、rel、tag、原始请求体
// 和绝对路径均不进入 sidecar：set replay 使用已 fingerprint 绑定的当前规范请求 tags
// 重建公开结果。marker 在 data 写盘之前就已固定，因此不记录只有写盘后才知道的
// degraded 状态；跨重启重放一律以「primary 已可证明提交」报告 degraded=false。
type galleryFenceIdemRecord struct {
	Key                string `json:"key"`
	Actor              string `json:"actor"`
	Fingerprint        string `json:"fingerprint"`
	Op                 string `json:"op"`
	RemovedFrom        int    `json:"removed_from,omitempty"`
	Generation         uint64 `json:"generation"`
	PreviousGeneration uint64 `json:"previous_generation"`
	SnapshotID         string `json:"snapshot_id"`
}

type galleryFenceJournal struct {
	SchemaVersion    int                `json:"schema_version"`
	Resource         string             `json:"resource"`
	BaselineChecksum string             `json:"baseline_checksum"`
	Next             galleryFenceMarker `json:"next"`
}

func galleryFencePath(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return path + galleryFenceSuffix
}

func galleryFenceJournalPath(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return path + galleryFenceJournalSuffix
}

func loadGalleryFence(path string) (*galleryFenceMarker, error) {
	markerPath := galleryFencePath(path)
	if markerPath == "" {
		return nil, nil
	}
	var marker galleryFenceMarker
	if _, err := jsonio.ReadJSON(markerPath, &marker); err != nil {
		if jsonio.IsReadNotExist(err) {
			return nil, nil
		}
		return nil, errors.New("gallery: generation marker unreadable")
	}
	if err := validateGalleryFenceMarker(marker); err != nil {
		return nil, err
	}
	return &marker, nil
}

func validateGalleryFenceMarker(marker galleryFenceMarker) error {
	if marker.SchemaVersion != galleryFenceSchema || marker.Resource != galleryFenceResource || !isGalleryFenceFingerprint(marker.Checksum) {
		return errors.New("gallery: generation marker invalid")
	}
	if len(marker.Idempotency) > galleryIdemMaxRecords {
		return errors.New("gallery: generation marker invalid")
	}
	seen := make(map[string]struct{}, len(marker.Idempotency))
	for _, rec := range marker.Idempotency {
		if !isGalleryFenceOpaque(rec.Key) || !isGalleryFenceOpaque(rec.Actor) ||
			!isGalleryFenceFingerprint(rec.Fingerprint) || !isGalleryFenceFingerprint(rec.SnapshotID) ||
			(rec.Op != "set_tags" && rec.Op != "delete_tag") || rec.RemovedFrom < 0 {
			return errors.New("gallery: generation marker invalid")
		}
		if _, ok := seen[rec.Key]; ok {
			return errors.New("gallery: generation marker invalid")
		}
		seen[rec.Key] = struct{}{}
	}
	return nil
}

func isGalleryFenceOpaque(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 {
		return false
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "bearer") || strings.HasPrefix(lower, "eyj") {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func isGalleryFenceFingerprint(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// recoverGalleryFence 收敛 data/sidecar 的崩溃窗口。只接受 data checksum 等于
// baseline（data 未提交）或 next（data 已提交）的状态；任何其它组合都 fail-closed。
func recoverGalleryFence(path string, marker *galleryFenceMarker) (*galleryFenceMarker, error) {
	journalPath := galleryFenceJournalPath(path)
	if journalPath == "" {
		return marker, nil
	}
	var journal galleryFenceJournal
	if _, err := jsonio.ReadJSON(journalPath, &journal); err != nil {
		if jsonio.IsReadNotExist(err) {
			return marker, nil
		}
		return nil, errors.New("gallery: generation journal unreadable")
	}
	if journal.SchemaVersion != galleryFenceSchema || journal.Resource != galleryFenceResource ||
		validateGalleryFenceMarker(journal.Next) != nil {
		return nil, errors.New("gallery: generation journal invalid")
	}
	if marker != nil && marker.Checksum != journal.BaselineChecksum && marker.Checksum != journal.Next.Checksum {
		return nil, errors.New("gallery: generation journal baseline mismatch")
	}
	checksum, exists, err := galleryFenceChecksum(path)
	if err != nil {
		return nil, errors.New("gallery: generation journal data unavailable")
	}
	if !exists {
		if journal.BaselineChecksum == "" {
			if err := removeGalleryFenceJournal(journalPath); err != nil {
				return nil, errors.New("gallery: generation journal cleanup failed")
			}
			return marker, nil
		}
		return nil, errors.New("gallery: generation journal data unavailable")
	}
	switch checksum {
	case journal.BaselineChecksum:
		if err := removeGalleryFenceJournal(journalPath); err != nil {
			return nil, errors.New("gallery: generation journal cleanup failed")
		}
		return marker, nil
	case journal.Next.Checksum:
		if marker == nil || marker.Generation <= journal.Next.Generation || marker.Checksum != journal.Next.Checksum {
			if err := persistGalleryFenceMarker(context.Background(), path, journal.Next); err != nil {
				return nil, errors.New("gallery: generation marker recovery failed")
			}
			marker = &journal.Next
		}
		if err := removeGalleryFenceJournal(journalPath); err != nil {
			return nil, errors.New("gallery: generation journal cleanup failed")
		}
		return marker, nil
	default:
		return nil, errors.New("gallery: generation journal checksum mismatch")
	}
}

func persistGalleryFenceJournal(ctx context.Context, path, baseline string, next galleryFenceMarker) error {
	if baseline == "" && next.Generation != 1 {
		return errors.New("gallery: generation journal baseline missing")
	}
	journal := galleryFenceJournal{
		SchemaVersion:    galleryFenceSchema,
		Resource:         galleryFenceResource,
		BaselineChecksum: baseline,
		Next:             next,
	}
	if err := jsonio.WriteJSON(ctx, galleryFenceJournalPath(path), journal, jsonio.WithBackup(), jsonio.WithSync()); err != nil {
		return fmt.Errorf("gallery: generation journal write failed: %w", err)
	}
	return nil
}

func persistGalleryFenceMarker(ctx context.Context, path string, marker galleryFenceMarker) error {
	if err := validateGalleryFenceMarker(marker); err != nil {
		return err
	}
	if err := jsonio.WriteJSON(ctx, galleryFencePath(path), marker, jsonio.WithBackup(), jsonio.WithSync()); err != nil {
		return fmt.Errorf("gallery: generation marker write failed: %w", err)
	}
	return nil
}

func removeGalleryFenceJournal(path string) error {
	for _, candidate := range []string{path, jsonio.BackupPath(path)} {
		if err := os.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// galleryFenceChecksum 只接受主文件的严格可解码投影，绝不以 `.bak` 隐藏外部改写或
// primary 损坏；它是 marker/journal 的唯一证明依据。
func galleryFenceChecksum(path string) (string, bool, error) {
	items, err := readTagsPrimary(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	checksum, err := jsonio.Checksum(items)
	if err != nil {
		return "", false, err
	}
	return checksum, true, nil
}
