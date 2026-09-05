package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/state"
)

// controlFlags 是 gallery 域测试的 control flag provider。
type controlFlags map[string]bool

func (f controlFlags) DomainEnabled(domain string) bool { return f[domain] }

// activeGalleryManager 返回已切换 active+go 且 flag 开启的 gallery owner 管理器。
// owner/data 原子切换：Switch 只推进内存 active+go，这里再显式 Save 持久化，
// CanWrite 才允许数据写入。
func activeGalleryManager(t *testing.T) *control.Manager {
	t.Helper()
	mgr := control.NewManager([]string{control.DomainGallery}, controlFlags{control.DomainGallery: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainGallery, "snap-c4", "operator"); err != nil {
		t.Fatal(err)
	}
	mgr.SetDir(t.TempDir())
	if err := mgr.Save(control.DomainGallery); err != nil {
		t.Fatal(err)
	}
	return mgr
}

// localCatalog 构造只含本地 items 的授权 catalog。
func localCatalog(t *testing.T, rels ...string) *MemoryCatalog {
	t.Helper()
	catalog := NewMemoryCatalog()
	for _, rel := range rels {
		if err := catalog.Upsert(MediaMetadata{Rel: rel}); err != nil {
			t.Fatal(err)
		}
	}
	return catalog
}

// webdavCatalog 构造只含 webdav-only item 的授权 catalog。
func webdavCatalog(t *testing.T, rel string) *MemoryCatalog {
	t.Helper()
	catalog := NewMemoryCatalog()
	if err := catalog.Upsert(MediaMetadata{Rel: rel, Local: false, WebDAV: true}); err != nil {
		t.Fatal(err)
	}
	return catalog
}

// newGalleryDomain 构造写向 TempDir 的 GalleryDomain；initial 非空时先写入
// image_tags.json（原样写入，不做规范化），并生成 `.bak` 恢复副本。
func newGalleryDomain(t *testing.T, mgr *control.Manager, catalog Catalog, initial string) (*GalleryDomain, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "image_tags.json")
	if initial != "" {
		mustWrite(t, path, initial)
		if err := os.WriteFile(path+".bak", []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return NewGalleryDomain(mgr, path, catalog), path
}

// seedTags 用 jsonio 以与 commit 相同的选项写入 tags，保证恢复后字节一致。
func seedTags(t *testing.T, path string, tags map[string][]string) {
	t.Helper()
	if err := jsonio.WriteJSON(context.Background(), path, tags, jsonio.WithBackup(), jsonio.WithEscapeHTML(true)); err != nil {
		t.Fatal(err)
	}
}

// mustReadTags 读取 image_tags.json 为 rel → tags 的投影。
func mustReadTags(t *testing.T, path string) map[string][]string {
	t.Helper()
	var payload map[string]any
	if err := ReadJSONFile(path, &payload); err != nil {
		t.Fatal(err)
	}
	out := make(map[string][]string, len(payload))
	for rel, value := range payload {
		out[rel] = asStringSlice(value)
	}
	return out
}

func tagsKey(set map[string][]string) string {
	rels := make([]string, 0, len(set))
	for rel := range set {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	parts := make([]string, 0, len(rels))
	for _, rel := range rels {
		parts = append(parts, rel+"="+strings.Join(set[rel], ","))
	}
	return strings.Join(parts, "|")
}

func u64p(v uint64) *uint64 { return &v }

func TestSetTagsSuccessNormalizesAndAdvancesGeneration(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")

	result, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{" keep ", "alpha", "keep", ""}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(result.Tags, ",") != "keep,alpha" {
		t.Fatalf("tags = %#v", result.Tags)
	}
	if result.Generation != 1 || result.CurrentGeneration != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %+v", result)
	}
	if result.Idempotent || result.Degraded {
		t.Fatalf("result flags = %+v", result)
	}
	if got := domain.Generation(); got != 1 {
		t.Fatalf("domain generation = %d", got)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=keep,alpha" {
		t.Fatalf("persisted tags = %#v", got)
	}
	// `.bak` 恢复副本存在。
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

func TestSetTagsEmptyRemovesKey(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")

	if _, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(context.Background(), "2026/08/24/b.png", []string{"y"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	// 把 a 的 tags 清空：删除 key，推进 generation。
	result, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"  ", ""}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tags) != 0 {
		t.Fatalf("empty tags result = %#v", result.Tags)
	}
	if result.Generation != 3 {
		t.Fatalf("generation = %d", result.Generation)
	}
	got := mustReadTags(t, path)
	if _, ok := got["2026/08/24/a.png"]; ok {
		t.Fatalf("a key must be removed, got %#v", got)
	}
	if tagsKey(got) != "2026/08/24/b.png=y" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

func TestSetTagsNoOpDoesNotWriteOrAdvanceOrOccupyKey(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	beforeGen := domain.Generation()

	// 完全一致的 set → no-op：不写盘、不推进 generation、不占用 key。
	result, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{IdempotencyKey: "idem-noop-1"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != beforeGen || result.CurrentGeneration != beforeGen || result.Idempotent {
		t.Fatalf("no-op result = %+v", result)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatalf("no-op must not rewrite file:\nbefore=%s\nafter=%s", before, after)
	}
	if domain.Generation() != beforeGen {
		t.Fatalf("no-op advanced generation: %d", domain.Generation())
	}

	// key 未被占用：同 key 不同 payload 应成功。
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"other"}, GalleryWriteMeta{IdempotencyKey: "idem-noop-1"}, actor); err != nil {
		t.Fatalf("no-op must not occupy idempotency key: %v", err)
	}
	if domain.Generation() != beforeGen+1 {
		t.Fatalf("generation after second write = %d", domain.Generation())
	}
}

func TestSetTagsInvalidRelRejected(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	invalid := []string{"", "/abs.png", "C:/x.png", "..", "../secret.png", `foo\..\bar.png`}
	for _, rel := range invalid {
		_, err := domain.SetTags(context.Background(), rel, []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
		var validation *GalleryValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("rel %q: expected GalleryValidationError, got %T: %v", rel, err, err)
		}
	}
}

func TestSetTagsNotInCatalogRejected(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/missing.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var notFound *GalleryNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("expected GalleryNotFoundError, got %T: %v", err, err)
	}
}

func TestSetTagsWebDAVOnlyRejectedAsNotFound(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), webdavCatalog(t, "2026/08/24/remote.png"), "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/remote.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var notFound *GalleryNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("webdav-only must be 404, got %T: %v", err, err)
	}
}

func TestSetTagsNilCatalogUnavailable(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), nil, "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
}

func TestSetTagsEmptyPathUnavailable(t *testing.T) {
	t.Parallel()
	catalog := localCatalog(t, "2026/08/24/a.png")
	domain := NewGalleryDomain(activeGalleryManager(t), "", catalog)
	_, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
}

func TestSetTagsExpectedGeneration(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	// 错误 expected → 409。
	stale := u64p(5)
	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{ExpectedGeneration: stale}, actor)
	var conflict *GalleryGenerationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected GalleryGenerationConflictError, got %T: %v", err, err)
	}
	if conflict.Expected != 5 || conflict.Current != 0 {
		t.Fatalf("conflict = %+v", conflict)
	}

	// 正确 expected（当前 gen 0）→ 成功。
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{ExpectedGeneration: u64p(0)}, actor); err != nil {
		t.Fatal(err)
	}
	if domain.Generation() != 1 {
		t.Fatalf("generation = %d", domain.Generation())
	}

	// 再次用旧 expected → 409。
	_, err = domain.SetTags(ctx, "2026/08/24/b.png", []string{"y"}, GalleryWriteMeta{ExpectedGeneration: u64p(0)}, actor)
	if !errors.As(err, &conflict) {
		t.Fatalf("expected generation conflict, got %T: %v", err, err)
	}
}

func TestSetTagsIdempotentReplay(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	meta := GalleryWriteMeta{IdempotencyKey: "idem-set-1"}

	r1, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Idempotent {
		t.Fatal("first commit must not be idempotent replay")
	}
	if r1.Generation != 1 {
		t.Fatalf("commit generation = %d", r1.Generation)
	}

	// 另一笔提交推进 generation 到 2。
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"y"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}

	r2, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Idempotent {
		t.Fatal("replay must be marked idempotent")
	}
	if r2.Generation != 1 {
		t.Fatalf("replay generation should be original commit gen, got %d", r2.Generation)
	}
	if r2.CurrentGeneration != 2 {
		t.Fatalf("replay current_generation should be live gen, got %d", r2.CurrentGeneration)
	}
	if strings.Join(r2.Tags, ",") != "x" {
		t.Fatalf("replay tags = %#v", r2.Tags)
	}
	// 文件保持首次提交内容，未被 replay 重写。
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=x|2026/08/24/b.png=y" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

func TestSetTagsIdempotencyConflict(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	meta := GalleryWriteMeta{IdempotencyKey: "idem-conflict-1"}

	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor); err != nil {
		t.Fatal(err)
	}
	_, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"y"}, meta, actor)
	var idemConflict *GalleryIdempotencyConflictError
	if !errors.As(err, &idemConflict) {
		t.Fatalf("expected GalleryIdempotencyConflictError, got %T: %v", err, err)
	}
	if idemConflict.Key != "idem-conflict-1" {
		t.Fatalf("conflict key = %q", idemConflict.Key)
	}
}

func TestDeleteTagSuccess(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png", "2026/08/24/c.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	// a: [keep, drop], b: [drop], c: [other]
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep", "drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/c.png", []string{"other"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}

	result, err := domain.DeleteTag(ctx, "drop", GalleryWriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedFrom != 2 {
		t.Fatalf("removed_from = %d", result.RemovedFrom)
	}
	if result.Generation != 4 {
		t.Fatalf("generation = %d", result.Generation)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=keep|2026/08/24/c.png=other" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

func TestDeleteTagNoOp(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	beforeGen := domain.Generation()

	result, err := domain.DeleteTag(ctx, "never-existed", GalleryWriteMeta{IdempotencyKey: "idem-noop-del"}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedFrom != 0 || result.Generation != beforeGen || result.Idempotent {
		t.Fatalf("no-op delete result = %+v", result)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("no-op delete must not rewrite file")
	}
	// key 未被占用。
	if _, err := domain.DeleteTag(ctx, "keep", GalleryWriteMeta{IdempotencyKey: "idem-noop-del"}, actor); err != nil {
		t.Fatalf("no-op delete must not occupy idempotency key: %v", err)
	}
	if domain.Generation() != beforeGen+1 {
		t.Fatalf("generation = %d", domain.Generation())
	}
}

func TestDeleteTagEmptyTagRejected(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	_, err := domain.DeleteTag(context.Background(), "  ", GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var validation *GalleryValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected GalleryValidationError, got %T: %v", err, err)
	}
}

func TestDeleteTagIdempotentReplay(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	meta := GalleryWriteMeta{IdempotencyKey: "idem-del-1"}

	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}

	d1, err := domain.DeleteTag(ctx, "drop", meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if d1.RemovedFrom != 2 || d1.Generation != 3 {
		t.Fatalf("delete = %+v", d1)
	}

	d2, err := domain.DeleteTag(ctx, "drop", meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !d2.Idempotent || d2.RemovedFrom != 2 {
		t.Fatalf("delete replay = %+v", d2)
	}
	if d2.Generation != 3 || d2.CurrentGeneration != 3 {
		t.Fatalf("delete replay generation = %+v", d2)
	}
}

func TestOwnerGateFlagOffDenies(t *testing.T) {
	t.Parallel()
	mgr := control.NewManager([]string{control.DomainGallery}, controlFlags{})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainGallery, "snap-c4", "operator"); err != nil {
		t.Fatal(err)
	}
	domain, _ := newGalleryDomain(t, mgr, localCatalog(t, "2026/08/24/a.png"), "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected WriteDeniedError, got %T: %v", err, err)
	}
	if _, err := domain.DeleteTag(context.Background(), "x", GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err == nil {
		t.Fatal("delete must also be denied when flag off")
	}
}

func TestOwnerGateInactiveDenies(t *testing.T) {
	t.Parallel()
	mgr := control.NewManager([]string{control.DomainGallery}, controlFlags{control.DomainGallery: true})
	domain, _ := newGalleryDomain(t, mgr, localCatalog(t, "2026/08/24/a.png"), "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var denied *state.WriteDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected WriteDeniedError, got %T: %v", err, err)
	}
}

func TestNilControlDisablesWrites(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, nil, localCatalog(t, "2026/08/24/a.png"), "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	var notEnabled *GalleryWriteNotEnabledError
	if !errors.As(err, &notEnabled) {
		t.Fatalf("expected GalleryWriteNotEnabledError, got %T: %v", err, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("nil control must not create tags file: %v", err)
	}
}

// TestReloadCorruptPrimaryAfterProvenCommitIsStale 固化 C6 fence 契约：本域的写是
// 原子 rename，崩溃不可能留下"可解码但不同"或损坏的主文件。因此在已有可证明提交
// （durable marker）之后主文件损坏只能来自外部 writer，必须判为 stale 而不是用
// `.bak` 覆盖回去——否则会静默丢弃外部改动。
func TestReloadCorruptPrimaryAfterProvenCommitIsStale(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	// 建立有效主文件 + 备份 + durable marker。
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	valid, _ := os.ReadFile(path)
	if err := os.WriteFile(path+".bak", valid, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"new"}, GalleryWriteMeta{}, actor)
	var stale *StaleGalleryTagsError
	if !errors.As(err, &stale) {
		t.Fatalf("expected StaleGalleryTagsError, got %T: %v", err, err)
	}
	// 拒绝写：主文件保持外部状态，不被 `.bak` 覆盖。
	after, _ := os.ReadFile(path)
	if string(after) != "{broken" {
		t.Fatalf("primary must be left untouched, got %q", after)
	}
	if domain.Generation() != 1 {
		t.Fatalf("generation advanced on rejected write: %d", domain.Generation())
	}
}

// TestReloadCorruptPrimaryWithoutFenceUsesValidBackup 保留迁移前遗留数据的兼容路径：
// 尚无 durable marker（例如 Python owner 期写下的文件）时，主文件损坏仍按既有恢复
// 契约回退有效 `.bak`。
func TestReloadCorruptPrimaryWithoutFenceUsesValidBackup(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"new"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=keep|2026/08/24/b.png=new" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

// TestReloadShapeInvalidPrimaryWithoutFenceUsesValidBackup 同上，覆盖「JSON 可解码
// 但域形状非法」的遗留主文件。
func TestReloadShapeInvalidPrimaryWithoutFenceUsesValidBackup(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}

	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	// 主文件 JSON 可解码但域形状非法（值不是数组），`.bak` 有效：按恢复契约回退 `.bak`。
	if err := os.WriteFile(path, []byte(`{"2026/08/24/a.png":"not-an-array"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"new"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=keep|2026/08/24/b.png=new" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

func TestReloadBothCorruptFailsClosed(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
	if _, err := domain.DeleteTag(ctx, "keep", GalleryWriteMeta{}, actor); err == nil {
		t.Fatal("corrupt primary+backup must reject delete too")
	}
}

// corruptOnceWriteFn 先按正常选项写盘，再在首次写后损坏主文件；后续（恢复）写不再损坏。
func corruptOnceWriteFn(t *testing.T) func(context.Context, string, any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value any) error {
		if err := jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup(), jsonio.WithEscapeHTML(true)); err != nil {
			return err
		}
		once.Do(func() {
			if err := os.WriteFile(path, []byte("{not-valid-json"), 0o644); err != nil {
				t.Errorf("corrupt primary: %v", err)
			}
		})
		return nil
	}
}

func TestReadBackFailureRestoresSnapshot(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	before, _ := os.ReadFile(path)
	domain.writeFn = corruptOnceWriteFn(t)

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err == nil {
		t.Fatal("expected read-back failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	// 写前快照被恢复：主文件回到初始内容，generation 不推进，idempotency 不占用。
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatalf("restored file differs:\nbefore=%s\nafter=%s", before, after)
	}
	if domain.Generation() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", domain.Generation())
	}
	// 恢复后仓库仍可写（restore 成功，未 fail-closed）。
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatalf("repository must be writable after successful restore: %v", err)
	}
	if domain.Generation() != 1 {
		t.Fatalf("generation after recovery write = %d", domain.Generation())
	}
}

func TestReadBackFailureRemovesNewFile(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	domain.writeFn = corruptOnceWriteFn(t)

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err == nil {
		t.Fatal("expected read-back failure")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("new file must be removed on restore (prevExists=false): %v", statErr)
	}
	if domain.Generation() != 0 {
		t.Fatalf("generation advanced: %d", domain.Generation())
	}
}

// tamperOnceWriteFn 首次写时在候选数据里插入 TAMPERED 条目，使 read-back checksum 不匹配。
func tamperOnceWriteFn(t *testing.T) func(context.Context, string, any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value any) error {
		payload := value
		once.Do(func() {
			if next, ok := value.(map[string][]string); ok {
				tampered := cloneTags(next)
				tampered["2026/08/24/tampered.png"] = []string{"TAMPERED"}
				payload = tampered
			}
		})
		return jsonio.WriteJSON(ctx, path, payload, jsonio.WithBackup(), jsonio.WithEscapeHTML(true))
	}
}

func TestChecksumMismatchRestoresSnapshot(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	before, _ := os.ReadFile(path)
	domain.writeFn = tamperOnceWriteFn(t)

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("error = %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatalf("restored file differs:\nbefore=%s\nafter=%s", before, after)
	}
	if domain.Generation() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", domain.Generation())
	}
}

func TestBackupErrorDegraded(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})

	// 把 `.bak` 占成目录，令新恢复副本写入失败（主文件替换仍成功）。
	if err := os.Remove(path + ".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path+".bak", 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Degraded {
		t.Fatal("expected degraded flag on backup failure")
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d", result.Generation)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("primary missing after degraded commit: %v", err)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=new" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

// backupErrThenCorruptWriteFn 先按正常选项写盘（primary 已替换），再返回 BackupError
// 表示 `.bak` 写入失败，并在首次调用后损坏主文件使随后的 read-back 失败。后续（本切片
// 不应发生的恢复）调用不再损坏。
func backupErrThenCorruptWriteFn(t *testing.T) func(context.Context, string, any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value any) error {
		if err := jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup(), jsonio.WithEscapeHTML(true)); err != nil {
			return err
		}
		once.Do(func() {
			if err := os.WriteFile(path, []byte("{not-valid-json"), 0o644); err != nil {
				t.Errorf("corrupt primary: %v", err)
			}
		})
		return &jsonio.BackupError{Path: path, Backup: jsonio.BackupPath(path), Err: errors.New("injected backup failure")}
	}
}

// backupErrThenTamperWriteFn 首次写时在候选数据里插入 TAMPERED 条目并正常写盘（primary
// 已替换），再返回 BackupError 表示 `.bak` 写入失败；随后 read-back 内容与 candidate
// checksum 不匹配。
func backupErrThenTamperWriteFn(t *testing.T) func(context.Context, string, any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value any) error {
		payload := value
		once.Do(func() {
			if next, ok := value.(map[string][]string); ok {
				tampered := cloneTags(next)
				tampered["2026/08/24/tampered.png"] = []string{"TAMPERED"}
				payload = tampered
			}
		})
		if err := jsonio.WriteJSON(ctx, path, payload, jsonio.WithBackup(), jsonio.WithEscapeHTML(true)); err != nil {
			return err
		}
		return &jsonio.BackupError{Path: path, Backup: jsonio.BackupPath(path), Err: errors.New("injected backup failure")}
	}
}

// TestBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed 是回归测试：BackupError
// （primary 已替换、`.bak` 失败）之后 read-back 也失败时，不得用写前 snapshot 覆盖已提交
// primary，且域必须持久 fail-closed。这是 PRD/design 明确禁止「错误恢复旧 snapshot 覆盖
// 已提交 primary」的关键路径。
func TestBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	before, _ := os.ReadFile(path)
	domain.writeFn = backupErrThenCorruptWriteFn(t)

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err == nil {
		t.Fatal("expected read-back failure after degraded commit")
	}
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
	// 关键断言：BackupError 表示 primary 已替换，read-back 失败时不得回滚旧 snapshot。
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + read-back failure")
	}
	// primary 保留被替换后的提交态（此处损坏），等待人工/运维恢复，而非伪装回滚成功。
	if string(after) != "{not-valid-json" {
		t.Fatalf("primary must preserve committed-but-unverifiable state, got %q", after)
	}
	if domain.Generation() != 0 {
		t.Fatalf("generation must not advance after failed commit: %d", domain.Generation())
	}
	// 域持久 fail-closed：后续 set/delete 全部拒绝。
	_, err = domain.SetTags(ctx, "2026/08/24/a.png", []string{"other"}, GalleryWriteMeta{}, actor)
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent set must fail-closed, got %T: %v", err, err)
	}
	if _, err := domain.DeleteTag(ctx, "keep", GalleryWriteMeta{}, actor); err == nil {
		t.Fatal("subsequent delete must fail-closed")
	}
}

// TestBackupErrorChecksumMismatchDoesNotRestoreSnapshotAndFailClosed 是回归测试：BackupError
// 后 primary read-back 解析成功但 checksum 不匹配时，同样不得恢复旧 snapshot，且域必须
// fail-closed，避免把「已提交但无法证明」的状态伪装成一次成功回滚。
func TestBackupErrorChecksumMismatchDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})
	before, _ := os.ReadFile(path)
	domain.writeFn = backupErrThenTamperWriteFn(t)

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err == nil {
		t.Fatal("expected checksum mismatch after degraded commit")
	}
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + checksum mismatch")
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=new|2026/08/24/tampered.png=TAMPERED" {
		t.Fatalf("primary must preserve committed-but-unverifiable tampered state, got %#v", got)
	}
	if domain.Generation() != 0 {
		t.Fatalf("generation must not advance after failed commit: %d", domain.Generation())
	}
	_, err = domain.SetTags(ctx, "2026/08/24/a.png", []string{"other"}, GalleryWriteMeta{}, actor)
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent set must fail-closed, got %T: %v", err, err)
	}
	if _, err := domain.DeleteTag(ctx, "keep", GalleryWriteMeta{}, actor); err == nil {
		t.Fatal("subsequent delete must fail-closed")
	}
}

func TestRestoreFailurePersistsUnavailable(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	seedTags(t, path, map[string][]string{"2026/08/24/a.png": {"keep"}})

	calls := 0
	domain.writeFn = func(ctx context.Context, path string, value any) error {
		calls++
		if err := jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup(), jsonio.WithEscapeHTML(true)); err != nil {
			return err
		}
		if calls == 1 {
			// 首次写后损坏主文件，使 read-back 失败。
			return os.WriteFile(path, []byte("{broken"), 0o644)
		}
		// 恢复写本身失败 → 本域持久 fail-closed。
		return errors.New("injected restore failure")
	}

	_, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"new"}, GalleryWriteMeta{}, actor)
	if err == nil {
		t.Fatal("expected commit failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	// 恢复失败 → 后续写全部 fail-closed。
	_, err = domain.SetTags(ctx, "2026/08/24/a.png", []string{"other"}, GalleryWriteMeta{}, actor)
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError, got %T: %v", err, err)
	}
	if _, err := domain.DeleteTag(ctx, "keep", GalleryWriteMeta{}, actor); err == nil {
		t.Fatal("delete must be fail-closed after restore failure")
	}
}

func TestContextCancelled(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err == nil {
		t.Fatal("expected cancellation error")
	}
	if _, err := domain.DeleteTag(ctx, "x", GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err == nil {
		t.Fatal("expected cancellation error")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("cancelled write must not create the file")
	}
}

func TestLegacyStableTagNormalizationOnReload(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	// legacy 文件含未规范化的 tag（空白、重复）；写入 b 时 a 的 legacy tag 被规范化持久化。
	mustWrite(t, path, `{"2026/08/24/a.png":[" keep ","dup","dup"]}`)
	if err := os.WriteFile(path+".bak", []byte(`{"2026/08/24/a.png":[" keep ","dup","dup"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"new"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	got := mustReadTags(t, path)
	if tagsKey(got) != "2026/08/24/a.png=keep,dup|2026/08/24/b.png=new" {
		t.Fatalf("persisted tags = %#v", got)
	}
}

func TestGalleryDomainGenerationProjection(t *testing.T) {
	t.Parallel()
	var nilDomain *GalleryDomain
	if nilDomain.Generation() != 0 {
		t.Fatal("nil domain generation must be 0")
	}
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	if domain.Generation() != 0 {
		t.Fatalf("initial generation = %d", domain.Generation())
	}
}

func TestConcurrentWritesSerializedGeneration(t *testing.T) {
	t.Parallel()
	domain, path := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png", "2026/08/24/c.png", "2026/08/24/d.png", "2026/08/24/e.png", "2026/08/24/f.png", "2026/08/24/g.png", "2026/08/24/h.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	rels := []string{
		"2026/08/24/a.png", "2026/08/24/b.png", "2026/08/24/c.png", "2026/08/24/d.png",
		"2026/08/24/e.png", "2026/08/24/f.png", "2026/08/24/g.png", "2026/08/24/h.png",
	}
	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := domain.SetTags(ctx, rels[i], []string{fmt.Sprintf("tag-%d", i)}, GalleryWriteMeta{}, actor)
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("set %d: %v", i, err)
		}
	}
	if domain.Generation() != writers {
		t.Fatalf("generation = %d, want %d", domain.Generation(), writers)
	}
	got := mustReadTags(t, path)
	if len(got) != writers {
		t.Fatalf("persisted rels = %d, want %d: %#v", len(got), writers, got)
	}
}

func TestSetTagsUnknownDomainsNotRegistered(t *testing.T) {
	t.Parallel()
	// 未注册 gallery 域的 manager → WithWrite 报 unknown domain，不会执行写。
	mgr := control.NewManager(nil, controlFlags{})
	domain, path := newGalleryDomain(t, mgr, localCatalog(t, "2026/08/24/a.png"), "")
	_, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	if err == nil {
		t.Fatal("expected error for unregistered domain")
	}
	if !strings.Contains(err.Error(), "unknown domain") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("unregistered domain must not create file")
	}
}

// auditCollector 收集 GalleryAuditEvent 用于审计契约断言。
type auditCollector struct {
	mu     sync.Mutex
	events []GalleryAuditEvent
}

func (c *auditCollector) add(ev GalleryAuditEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *auditCollector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

func (c *auditCollector) last() GalleryAuditEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.events) == 0 {
		return GalleryAuditEvent{}
	}
	return c.events[len(c.events)-1]
}

// isHex64 报告 s 是否为 64 位小写十六进制（SHA-256 hex 摘要）。
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func TestSetTagsCommittedSnapshotIDMatchesCommittedStateChecksum(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	result, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"keep", "绘画"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.SnapshotID == "" {
		t.Fatal("committed set must include snapshot_id")
	}
	if !isHex64(result.SnapshotID) {
		t.Fatalf("snapshot_id must be SHA-256 hex, got %q", result.SnapshotID)
	}
	want, err := jsonio.Checksum(map[string][]string{"2026/08/24/a.png": {"keep", "绘画"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.SnapshotID != want {
		t.Fatalf("snapshot_id = %q, want committed-state checksum %q", result.SnapshotID, want)
	}
}

func TestDeleteTagCommittedHasSnapshotID(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"drop", "keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	result, err := domain.DeleteTag(ctx, "drop", GalleryWriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if result.SnapshotID == "" || !isHex64(result.SnapshotID) {
		t.Fatalf("delete commit snapshot_id = %q", result.SnapshotID)
	}
	want, err := jsonio.Checksum(map[string][]string{"2026/08/24/a.png": {"keep"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.SnapshotID != want {
		t.Fatalf("delete snapshot_id = %q, want %q", result.SnapshotID, want)
	}
}

func TestSetTagsReplayHasStableSnapshotID(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	meta := GalleryWriteMeta{IdempotencyKey: "idem-snap-set"}
	r1, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if r1.SnapshotID == "" {
		t.Fatal("first commit must carry snapshot_id")
	}
	r2, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Idempotent {
		t.Fatal("replay must be idempotent")
	}
	if r2.SnapshotID != r1.SnapshotID {
		t.Fatalf("replay snapshot_id = %q, want stable %q", r2.SnapshotID, r1.SnapshotID)
	}
}

func TestDeleteTagReplayHasStableSnapshotID(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	meta := GalleryWriteMeta{IdempotencyKey: "idem-snap-del"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	d1, err := domain.DeleteTag(ctx, "drop", meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if d1.SnapshotID == "" {
		t.Fatal("first delete commit must carry snapshot_id")
	}
	d2, err := domain.DeleteTag(ctx, "drop", meta, actor)
	if err != nil {
		t.Fatal(err)
	}
	if !d2.Idempotent || d2.SnapshotID != d1.SnapshotID {
		t.Fatalf("replay = %+v, want idempotent with stable snapshot_id %q", d2, d1.SnapshotID)
	}
}

// TestDeleteTagReloadsCatalogHealthGate 验证 delete 与 set 一样在每次新 mutation 前
// 严格 reload catalog（PRD：tags 事务每次 reload 最新 tags/catalog）；catalog 损坏时
// delete fail-closed，不沿用启动时过期 cache。
func TestDeleteTagReloadsCatalogHealthGate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	catalogPath := filepath.Join(dir, "image_index.json")
	tagsPath := filepath.Join(dir, "image_tags.json")
	if err := os.WriteFile(catalogPath, []byte(`{"items":{"2026/08/24/a.png":{"path":"2026/08/24/a.png","local":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tagsPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog, err := OpenJSONCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	domain := NewGalleryDomain(activeGalleryManager(t), tagsPath, catalog)
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep", "drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	// 损坏 catalog 主文件（无 .bak），使 delete 的严格 reload fail-closed。
	if err := os.WriteFile(catalogPath, []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = domain.DeleteTag(ctx, "drop", GalleryWriteMeta{}, actor)
	var unavailable *GalleryUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected GalleryUnavailableError on corrupt catalog reload, got %T: %v", err, err)
	}
}

func TestSetTagsAuditEventEmittedOnceWithOpaqueFields(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	collector := &auditCollector{}
	domain.SetAuditFunc(collector.add)
	ctx := context.Background()
	actor := GalleryActor{ID: "admin", RequestID: "req-123", TraceID: "trace-456"}
	result, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep", "secret-tag"}, GalleryWriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if collector.count() != 1 {
		t.Fatalf("audit events = %d, want 1", collector.count())
	}
	ev := collector.last()
	if ev.Domain != "gallery" || ev.Action != "set_tags" {
		t.Fatalf("audit domain/action = %q/%q", ev.Domain, ev.Action)
	}
	if ev.Actor != "admin" || ev.RequestID != "req-123" || ev.TraceID != "trace-456" {
		t.Fatalf("audit identity = %+v", ev)
	}
	if ev.Generation != result.Generation || ev.CurrentGeneration != result.CurrentGeneration || ev.PreviousGeneration != result.PreviousGeneration {
		t.Fatalf("audit generation = %+v, result = %+v", ev, result)
	}
	if ev.Count != 2 {
		t.Fatalf("audit count = %d, want 2", ev.Count)
	}
	if ev.SnapshotID == "" || ev.SnapshotID != result.SnapshotID {
		t.Fatalf("audit snapshot_id = %q, result = %q", ev.SnapshotID, result.SnapshotID)
	}
	if ev.Result != "ok" || ev.Degraded {
		t.Fatalf("audit result/degraded = %q/%v", ev.Result, ev.Degraded)
	}
	// 审计必须不透出 raw rel/tag/body/path/credential。
	if !isHex64(ev.Fingerprint) || !isHex64(ev.SnapshotID) {
		t.Fatalf("fingerprint/snapshot_id must be opaque hex, got %q/%q", ev.Fingerprint, ev.SnapshotID)
	}
	for _, leak := range []string{"2026/08/24/a.png", "secret-tag", "req-123", "trace-456"} {
		if strings.Contains(ev.Fingerprint, leak) || strings.Contains(ev.SnapshotID, leak) {
			t.Fatalf("audit leaked %q via fingerprint/snapshot", leak)
		}
	}
}

func TestDeleteTagAuditEventEmittedOnce(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png", "2026/08/24/b.png"), "")
	collector := &auditCollector{}
	domain.SetAuditFunc(collector.add)
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"drop", "keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/b.png", []string{"drop"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if collector.count() != 2 {
		t.Fatalf("seed audit events = %d, want 2", collector.count())
	}
	result, err := domain.DeleteTag(ctx, "drop", GalleryWriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if collector.count() != 3 {
		t.Fatalf("delete audit events = %d, want exactly one more", collector.count())
	}
	ev := collector.last()
	if ev.Action != "delete_tag" || ev.Count != 2 {
		t.Fatalf("delete audit = %+v", ev)
	}
	if ev.SnapshotID == "" || ev.SnapshotID != result.SnapshotID {
		t.Fatalf("delete audit snapshot_id = %q, result = %q", ev.SnapshotID, result.SnapshotID)
	}
}

func TestNoAuditEventOnNoOp(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	collector := &auditCollector{}
	domain.SetAuditFunc(collector.add)
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	// 完全相同 set → no-op；未出现的 tag delete → no-op。均不得发审计。
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"keep"}, GalleryWriteMeta{IdempotencyKey: "noop-key"}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.DeleteTag(ctx, "never-existed", GalleryWriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	if collector.count() != 1 {
		t.Fatalf("audit events = %d, want only the committed seed", collector.count())
	}
}

func TestNoAuditEventOnReplay(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	collector := &auditCollector{}
	domain.SetAuditFunc(collector.add)
	ctx := context.Background()
	actor := GalleryActor{ID: "admin"}
	meta := GalleryWriteMeta{IdempotencyKey: "idem-audit-replay"}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.SetTags(ctx, "2026/08/24/a.png", []string{"x"}, meta, actor); err != nil {
		t.Fatal(err)
	}
	if collector.count() != 1 {
		t.Fatalf("replay emitted %d audit events, want 1", collector.count())
	}
}

func TestSetAuditFuncNilDisablesAudit(t *testing.T) {
	t.Parallel()
	domain, _ := newGalleryDomain(t, activeGalleryManager(t), localCatalog(t, "2026/08/24/a.png"), "")
	collector := &auditCollector{}
	domain.SetAuditFunc(collector.add)
	domain.SetAuditFunc(nil)
	if _, err := domain.SetTags(context.Background(), "2026/08/24/a.png", []string{"x"}, GalleryWriteMeta{}, GalleryActor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	if collector.count() != 0 {
		t.Fatalf("nil audit func must disable events, got %d", collector.count())
	}
}
