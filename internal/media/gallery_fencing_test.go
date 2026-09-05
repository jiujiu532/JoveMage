package media

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// restartGalleryDomain 用同一 tags 路径重建 domain，模拟进程重启后的 durable 恢复。
func restartGalleryDomain(t *testing.T, path string, catalog Catalog) *GalleryDomain {
	t.Helper()
	return NewGalleryDomain(activeGalleryManager(t), path, catalog)
}

func TestGalleryFenceDefaultOffCreatesNoSidecar(t *testing.T) {
	t.Parallel()
	_, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	for _, candidate := range []string{path, galleryFencePath(path), galleryFenceJournalPath(path)} {
		if _, err := os.Stat(candidate); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("construction created %s: %v", candidate, err)
		}
	}
}

func TestGalleryFenceRestartRestoresGenerationAndIdempotency(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	first, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{IdempotencyKey: "idem-1"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if first.Generation != 1 {
		t.Fatalf("generation = %d", first.Generation)
	}
	markerRaw, err := os.ReadFile(galleryFencePath(path))
	if err != nil {
		t.Fatal(err)
	}
	// sidecar 不得泄漏 rel、tag 或绝对路径。
	for _, leak := range []string{"2026/08/24/a.png", "keep", path} {
		if strings.Contains(string(markerRaw), leak) {
			t.Fatalf("marker leaked %q: %s", leak, markerRaw)
		}
	}
	if _, err := os.Stat(galleryFenceJournalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal not cleaned: %v", err)
	}

	restarted := restartGalleryDomain(t, path, catalog)
	if got := restarted.Generation(); got != 1 {
		t.Fatalf("restarted generation = %d, want 1", got)
	}
	replay, err := restarted.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{IdempotencyKey: "idem-1"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Idempotent || replay.Generation != 1 || replay.SnapshotID != first.SnapshotID {
		t.Fatalf("restart replay = %+v, want idempotent replay of %+v", replay, first)
	}
	if strings.Join(replay.Tags, ",") != "keep" {
		t.Fatalf("replay tags = %#v", replay.Tags)
	}
	// 同 key 不同请求在重启后仍必须冲突。
	if _, err := restarted.SetTags(ctx, "2026/08/24/a.png", []string{"other"}, GalleryWriteMeta{IdempotencyKey: "idem-1"}, actor); err == nil {
		t.Fatal("restarted idempotency conflict not detected")
	} else {
		var conflict *GalleryIdempotencyConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("error = %T: %v", err, err)
		}
	}
}

func TestGalleryFenceRestartRestoresDeleteIdempotency(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	for _, rel := range []string{"2026/08/24/a.png", "2026/08/24/b.png"} {
		if _, err := domain.SetTags(ctx, rel, []string{"drop", "keep"}, GalleryWriteMeta{}, actor); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := domain.DeleteTag(ctx, "drop", GalleryWriteMeta{IdempotencyKey: "del-1"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if deleted.RemovedFrom != 2 || deleted.Generation != 3 {
		t.Fatalf("delete = %+v", deleted)
	}

	restarted := restartGalleryDomain(t, path, catalog)
	replay, err := restarted.DeleteTag(ctx, "drop", GalleryWriteMeta{IdempotencyKey: "del-1"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Idempotent || replay.RemovedFrom != 2 || replay.Generation != 3 || replay.CurrentGeneration != 3 {
		t.Fatalf("restart delete replay = %+v", replay)
	}
}

func TestGalleryFenceRejectsExternalRewrite(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	// 外部 writer 改写主文件（同时更新 `.bak`，模拟合法的另一 writer）。
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"external"}})

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"go-wins"}, GalleryWriteMeta{}, actor)
	var stale *StaleGalleryTagsError
	if !errors.As(err, &stale) {
		t.Fatalf("expected StaleGalleryTagsError, got %T: %v", err, err)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=external" {
		t.Fatalf("external write was overwritten: %#v", got)
	}
	if domain.Generation() != 1 {
		t.Fatalf("generation advanced on rejected write: %d", domain.Generation())
	}
}

func TestGalleryFenceJournalRecoveryCompletesCommittedData(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	marker, err := loadGalleryFence(path)
	if err != nil || marker == nil {
		t.Fatalf("marker = %#v, %v", marker, err)
	}
	// 手工构造「data 已提交、marker 尚未提交」的崩溃窗口。
	next := map[string][]string{"2026/08/24/a.png": {"committed"}}
	nextChecksum, err := jsonio.Checksum(next)
	if err != nil {
		t.Fatal(err)
	}
	nextMarker := galleryFenceMarker{
		SchemaVersion: galleryFenceSchema,
		Resource:      galleryFenceResource,
		Generation:    marker.Generation + 1,
		Checksum:      nextChecksum,
	}
	if err := persistGalleryFenceJournal(ctx, path, marker.Checksum, nextMarker); err != nil {
		t.Fatal(err)
	}
	seedTags(t, path, next)

	restarted := restartGalleryDomain(t, path, catalog)
	if got := restarted.Generation(); got != nextMarker.Generation {
		t.Fatalf("recovered generation = %d, want %d", got, nextMarker.Generation)
	}
	if _, err := os.Stat(galleryFenceJournalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal still exists: %v", err)
	}
	// 恢复后仍可继续正常写。
	result, err := restarted.SetTags(ctx, "2026/08/24/a.png", []string{"after-recovery"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != nextMarker.Generation+1 {
		t.Fatalf("post-recovery generation = %d", result.Generation)
	}
}

func TestGalleryFenceJournalRollbackKeepsBaseline(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	marker, err := loadGalleryFence(path)
	if err != nil || marker == nil {
		t.Fatalf("marker = %#v, %v", marker, err)
	}
	// 崩溃在 data 写入之前：journal 存在但 data 仍是 baseline。
	nextChecksum, err := jsonio.Checksum(map[string][]string{"2026/08/24/a.png": {"never-committed"}})
	if err != nil {
		t.Fatal(err)
	}
	nextMarker := *marker
	nextMarker.Generation++
	nextMarker.Checksum = nextChecksum
	if err := persistGalleryFenceJournal(ctx, path, marker.Checksum, nextMarker); err != nil {
		t.Fatal(err)
	}

	restarted := restartGalleryDomain(t, path, catalog)
	if got := restarted.Generation(); got != marker.Generation {
		t.Fatalf("rollback generation = %d, want %d", got, marker.Generation)
	}
	if _, err := os.Stat(galleryFenceJournalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal still exists: %v", err)
	}
	if got := mustReadTags(t, path); tagsKey(got) != "2026/08/24/a.png=keep" {
		t.Fatalf("baseline data changed: %#v", got)
	}
}

func TestGalleryFenceJournalChecksumMismatchFailsClosed(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	marker, err := loadGalleryFence(path)
	if err != nil || marker == nil {
		t.Fatalf("marker = %#v, %v", marker, err)
	}
	next := *marker
	next.Generation++
	next.Checksum = strings.Repeat("a", 64)
	if err := persistGalleryFenceJournal(ctx, path, marker.Checksum, next); err != nil {
		t.Fatal(err)
	}
	// data 既不是 baseline 也不是候选：不可证明。
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"unprovable"}})

	restarted := restartGalleryDomain(t, path, catalog)
	_, err = restarted.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
	if _, err := restarted.DeleteTag(ctx, "unprovable", GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err == nil {
		t.Fatal("delete must fail closed too")
	}
}

func TestGalleryFenceMarkerCorruptionFailsClosed(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	// primary 与 `.bak` marker 均损坏 → 无法证明 generation。
	if err := os.WriteFile(galleryFencePath(path), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonio.BackupPath(galleryFencePath(path)), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	restarted := restartGalleryDomain(t, path, catalog)
	_, err := restarted.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
}

func TestGalleryFenceRejectsUnsafeIdempotencyMetadata(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	marker, err := loadGalleryFence(path)
	if err != nil || marker == nil {
		t.Fatalf("marker = %#v, %v", marker, err)
	}
	marker.Idempotency = []galleryFenceIdemRecord{{
		Key:         "Bearer secret",
		Actor:       "admin",
		Fingerprint: strings.Repeat("a", 64),
		Op:          "set_tags",
		Generation:  1,
		SnapshotID:  marker.Checksum,
	}}
	if err := jsonio.WriteJSON(ctx, galleryFencePath(path), marker, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}

	restarted := restartGalleryDomain(t, path, catalog)
	_, err = restarted.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("unsafe marker metadata must fail closed, got %T: %v", err, err)
	}
}

// TestGalleryFenceFailedCommitLeavesNoJournal 固化：写失败并成功恢复快照后不得留下
// prepared journal，否则下次启动会被无效状态卡住。
func TestGalleryFenceFailedCommitLeavesNoJournal(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain, path := newGalleryDomain(t, activeGalleryManager(t), catalog, "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	domain.writeFn = tamperOnceWriteFn(t)

	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor); err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if _, err := os.Stat(galleryFenceJournalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal leaked after failed commit: %v", err)
	}
	if _, err := os.Stat(galleryFencePath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker must not be committed on failed write: %v", err)
	}
	// 恢复到写前状态后仍可正常写。
	domain.writeFn = nil
	result, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
}
