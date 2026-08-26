package media

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

func TestNormalizeRelativePathRejectsTraversal(t *testing.T) {
	t.Parallel()
	invalid := []string{
		"",
		"/abs.png",
		"C:/windows/x.png",
		"..",
		"../secret.png",
		"2026/../secret.png",
		"foo//bar.png",
		"foo/./bar.png",
		`foo\..\bar.png`,
		"//server/share.png",
	}
	for _, raw := range invalid {
		if _, err := NormalizeRelativePath(raw); err == nil {
			t.Fatalf("expected invalid path for %q", raw)
		}
	}
	got, err := NormalizeRelativePath("  2026/08/24/a.png  ")
	if err != nil {
		t.Fatal(err)
	}
	if got != "2026/08/24/a.png" {
		t.Fatalf("got %q", got)
	}
	slash, err := NormalizeRelativePath(`2026\08\24\a.png`)
	if err != nil {
		t.Fatal(err)
	}
	if slash != "2026/08/24/a.png" {
		t.Fatalf("backslash normalize = %q", slash)
	}
}

func TestResolveUnderRootRejectsSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink escape needs unix semantics")
	}
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.png")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink not permitted: %v", err)
	}
	if _, err := ResolveUnderRoot(root, "escape/secret.png"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected path escape, got %v", err)
	}
	store, err := NewLocalBlobStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if store.Exists("escape/secret.png") {
		t.Fatal("blob store must not follow escaped symlink")
	}
	if _, err := store.Get("escape/secret.png"); err == nil {
		t.Fatal("get through escaped symlink must fail")
	}
}

func TestLocalBlobStoreSaveGetDelete(t *testing.T) {
	t.Parallel()
	store, err := NewLocalBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel := StableRelativePath([]byte("payload"), time.Date(2026, 8, 24, 12, 0, 0, 0, beijing), ".png")
	if rel != "2026/08/24/1756008000_3c6d8c9c0c8f9c0f9e0c8d7e6f5a4b3c.png" && !strings.HasPrefix(rel, "2026/08/24/") {
		t.Fatalf("unexpected relative path %q", rel)
	}
	if !strings.HasPrefix(rel, "2026/08/24/") || !strings.HasSuffix(rel, ".png") {
		t.Fatalf("stable path = %q", rel)
	}
	if err := store.Save(rel, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(rel)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "payload" {
		t.Fatalf("got %q", got)
	}
	if !store.Exists(rel) {
		t.Fatal("expected exists")
	}
	if err := store.Delete(rel); err != nil {
		t.Fatal(err)
	}
	if store.Exists(rel) {
		t.Fatal("deleted file still exists")
	}
}

func TestJSONCatalogReadsLegacyIndexAndUnknownFields(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image_index.json")
	mustWrite(t, path, `{
		"items": {
			"2026/08/24/a.png": {
				"rel": "2026/08/24/a.png",
				"path": "2026/08/24/a.png",
				"name": "a.png",
				"size": 12,
				"created_at": "2026-08-24 01:00:00",
				"date": "2026-08-24",
				"storage": "local",
				"local": true,
				"webdav": false,
				"channel_id": "firefly",
				"model": "firefly-3",
				"operation": "image.generate",
				"call_id": "c1",
				"trace_id": "t1",
				"task_id": "task-1",
				"legacy_note": "keep-me"
			}
		}
	}`)
	catalog, err := OpenJSONCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	item, ok := catalog.Get("2026/08/24/a.png")
	if !ok {
		t.Fatal("missing item")
	}
	if item.ChannelID != "firefly" || item.CallID != "c1" || item.TaskID != "task-1" {
		t.Fatalf("provenance lost: %+v", item)
	}
	if item.Extra["legacy_note"] != "keep-me" {
		t.Fatalf("unknown field lost: %#v", item.Extra)
	}
	item.Extra["legacy_note"] = "updated"
	if err := catalog.Upsert(item); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("keep-me")) && !bytes.Contains(raw, []byte("updated")) {
		t.Fatalf("persisted json missing unknown field: %s", raw)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

func TestJSONCatalogRoundTripPreservesUnknownBigIntegers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image_index.json")
	big := "123456789012345678901234567890"
	mustWrite(t, path, `{"items":{"2026/08/24/a.png":{"rel":"2026/08/24/a.png","name":"a.png","size":1,"unknown_big":`+big+`}}}`)

	catalog, err := OpenJSONCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	item, ok := catalog.Get("2026/08/24/a.png")
	if !ok {
		t.Fatal("missing item")
	}
	number, ok := item.Extra["unknown_big"].(json.Number)
	if !ok || string(number) != big {
		t.Fatalf("unknown big integer lost on load: %#v (%T)", item.Extra["unknown_big"], item.Extra["unknown_big"])
	}

	// Upsert 触发 metadata clone + JSON 持久化，未知字段必须保持原始数字字面量。
	if err := catalog.Upsert(item); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(big)) {
		t.Fatalf("persisted catalog changed unknown big integer: %s", raw)
	}

	reloaded, err := OpenJSONCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	reloadedItem, ok := reloaded.Get("2026/08/24/a.png")
	if !ok {
		t.Fatal("reloaded item missing")
	}
	reloadedNumber, ok := reloadedItem.Extra["unknown_big"].(json.Number)
	if !ok || string(reloadedNumber) != big {
		t.Fatalf("unknown big integer lost on reload: %#v (%T)", reloadedItem.Extra["unknown_big"], reloadedItem.Extra["unknown_big"])
	}
}

func TestJSONCatalogRecoversFromBackup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image_index.json")
	mustWrite(t, path, `{not-json`)
	mustWrite(t, path+".bak", `{"items":{"2026/08/24/b.png":{"rel":"2026/08/24/b.png","size":1,"created_at":"2026-08-24 02:00:00"}}}`)
	catalog, err := OpenJSONCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := catalog.Get("2026/08/24/b.png"); !ok {
		t.Fatal("backup item missing")
	}
}

func TestGalleryListFilterPaginationAndSearch(t *testing.T) {
	t.Parallel()
	catalog := NewMemoryCatalog()
	tags := NewMemoryTagStore()
	mustUpsert(t, catalog, MediaMetadata{Rel: "2026/08/20/a.png", Size: 10, CreatedAt: "2026-08-20 10:00:00", Date: "2026-08-20"})
	mustUpsert(t, catalog, MediaMetadata{Rel: "2026/08/21/clip.mp4", Size: 20, CreatedAt: "2026-08-21 10:00:00", Date: "2026-08-21", Type: TypeVideo})
	mustUpsert(t, catalog, MediaMetadata{Rel: "2026/08/22/song.mp3", Size: 30, CreatedAt: "2026-08-22 10:00:00", Date: "2026-08-22"})
	mustUpsert(t, catalog, MediaMetadata{
		Rel:       "2026/08/23/b.png",
		Size:      40,
		CreatedAt: "2026-08-23 10:00:00",
		Date:      "2026-08-23",
		ChannelID: "chatgpt",
		Model:     "gpt-image-1",
		Operation: "image.generate",
		CallID:    "call-9",
		TraceID:   "trace-9",
		TaskID:    "task-9",
	})
	if _, err := tags.Set("2026/08/23/b.png", []string{"studio", "keep", "studio"}); err != nil {
		t.Fatal(err)
	}
	gallery := Gallery{Catalog: catalog, Tags: tags}
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, beijing)

	all := gallery.List(ListQuery{BaseURL: "http://127.0.0.1:8000", RetentionDays: 15, Now: now})
	if all.Total != 4 || all.Counts.Image != 2 || all.Counts.Video != 1 || all.Counts.Music != 1 {
		t.Fatalf("counts = %+v total=%d", all.Counts, all.Total)
	}
	if all.Items[0].URL != "http://127.0.0.1:8000/images/2026/08/23/b.png" {
		t.Fatalf("url = %q", all.Items[0].URL)
	}
	if all.Items[0].ThumbnailURL != "http://127.0.0.1:8000/image-thumbnails/2026/08/23/b.png" {
		t.Fatalf("thumbnail url = %q", all.Items[0].ThumbnailURL)
	}

	byType := gallery.List(ListQuery{MediaType: TypeVideo, Now: now})
	if byType.Total != 1 || byType.Items[0].Type != TypeVideo {
		t.Fatalf("video filter = %+v", byType)
	}
	byTag := gallery.List(ListQuery{Tag: "studio", Now: now})
	if byTag.Total != 1 || byTag.Items[0].CallID != "call-9" {
		t.Fatalf("tag/provenance = %+v", byTag.Items)
	}
	bySearch := gallery.List(ListQuery{Search: "song", Now: now})
	if bySearch.Total != 1 || bySearch.Items[0].Type != TypeMusic {
		t.Fatalf("search = %+v", bySearch)
	}
	byDate := gallery.List(ListQuery{StartDate: "2026-08-21", EndDate: "2026-08-22", Now: now})
	if byDate.Total != 2 {
		t.Fatalf("date filter total=%d", byDate.Total)
	}
	page := gallery.List(ListQuery{Limit: 2, Offset: 2, Now: now})
	if page.Page != 2 || page.PageCount != 2 || len(page.Items) != 2 || page.HasMore {
		t.Fatalf("pagination = %+v items=%d", page, len(page.Items))
	}
}

func TestJSONTagStoreNormalizeBackupAndDelete(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "image_tags.json")
	mustWrite(t, path, `{"2026/08/24/a.png":["keep"," keep ","dup","dup"]}`)
	store, err := OpenJSONTagStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got := store.Get("2026/08/24/a.png")
	if strings.Join(got, ",") != "keep,dup" {
		t.Fatalf("legacy tags = %#v", got)
	}
	out, err := store.Set("2026/08/24/a.png", []string{" keep ", "alpha", "keep"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(out, ",") != "keep,alpha" {
		t.Fatalf("set tags = %#v", out)
	}
	if _, err := store.Add("2026/08/24/b.png", "alpha", "beta"); err != nil {
		t.Fatal(err)
	}
	count, err := store.DeleteTag("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("removed from %d", count)
	}
	listed := store.List()
	if strings.Join(listed, ",") != "beta,keep" {
		t.Fatalf("list = %#v", listed)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected tags backup: %v", err)
	}
}

func TestThumbnailProviderIndependentRootAndFailure(t *testing.T) {
	t.Parallel()
	blobRoot := t.TempDir()
	thumbRoot := t.TempDir()
	store, err := NewLocalBlobStore(blobRoot)
	if err != nil {
		t.Fatal(err)
	}
	rel := "2026/08/24/a.png"
	if err := store.Save(rel, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileThumbnailProvider(store, blobRoot, nil); err == nil {
		t.Fatal("same root must be rejected")
	}
	failing := &FileThumbnailProvider{}
	_ = failing
	provider, err := NewFileThumbnailProvider(store, thumbRoot, failMaker{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Ensure(rel); !errors.Is(err, ErrThumbnailFailed) {
		t.Fatalf("expected thumbnail failure, got %v", err)
	}
	if store.Exists(rel) == false {
		t.Fatal("original blob deleted after thumbnail failure")
	}
	okProvider, err := NewFileThumbnailProvider(store, thumbRoot, passthroughMaker{})
	if err != nil {
		t.Fatal(err)
	}
	target, err := okProvider.Ensure(rel)
	if err != nil {
		t.Fatal(err)
	}
	if !isInside(okProvider.Root(), target) {
		t.Fatalf("thumbnail wrote outside cache root: root=%s target=%s", okProvider.Root(), target)
	}
	original, _ := store.Get(rel)
	if string(original) != "payload" {
		t.Fatalf("original mutated: %q", original)
	}
	if err := okProvider.Delete(rel); err != nil {
		t.Fatal(err)
	}
	if store.Exists(rel) == false {
		t.Fatal("deleting thumbnail must not delete original")
	}
}

func TestStdlibThumbnailMakerRejectsNonPNG(t *testing.T) {
	t.Parallel()
	if _, err := (StdlibThumbnailMaker{}).Make([]byte("not-png")); !errors.Is(err, ErrThumbnailFailed) {
		t.Fatalf("got %v", err)
	}
}

func TestArchiveRejectsTraversalAndDuplicate(t *testing.T) {
	t.Parallel()
	if _, err := ArchiveZIP([]ArchiveEntry{{Name: "../secret.png", Payload: []byte("x")}}); !errors.Is(err, ErrArchiveTraversal) {
		t.Fatalf("traversal = %v", err)
	}
	if _, err := ArchiveZIP([]ArchiveEntry{
		{Name: "a.png", Payload: []byte("1")},
		{Name: "a.png", Payload: []byte("2")},
	}); !errors.Is(err, ErrArchiveDuplicate) {
		t.Fatalf("duplicate = %v", err)
	}
	payload, err := ArchiveZIP([]ArchiveEntry{{Name: "ok.png", Payload: []byte("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateZIP(payload); err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	if len(reader.File) != 1 || reader.File[0].Name != "ok.png" {
		t.Fatalf("zip files = %#v", reader.File)
	}
}

func TestRetentionDryRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, beijing)
	items := []MediaMetadata{
		{Rel: "old.png", CreatedAt: "2026-08-01 00:00:00", Size: 100},
		{Rel: "new.png", CreatedAt: "2026-08-23 00:00:00", Size: 50},
	}
	plan := PlanRetention(items, now, 7)
	if len(plan.Expired) != 1 || plan.Expired[0].Rel != "old.png" {
		t.Fatalf("expired = %+v", plan.Expired)
	}
	if plan.Kept[0].ExpiresInSeconds == nil || *plan.Kept[0].ExpiresInSeconds <= 0 {
		t.Fatalf("kept expiry = %+v", plan.Kept[0])
	}
	cleanup := PlanCleanupToTarget(items, 10, 120, true)
	if !cleanup.DryRun || cleanup.Removed != 2 || !cleanup.Done {
		t.Fatalf("cleanup = %+v", cleanup)
	}
}

func TestJSONFileReadUsesNumberPreservesBigIntegersAndHTMLFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	big := "123456789012345678901234567890"
	payload := map[string]any{
		"big":  json.Number(big),
		"ts":   json.Number("1700000000"),
		"html": "<b>&amp;</b>",
	}
	if err := WriteJSONFile(path, payload); err != nil {
		t.Fatal(err)
	}
	// 格式兼容：两个空格缩进 + 默认 HTML 转义（与 json.MarshalIndent 一致）。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`<`)) {
		t.Fatalf("media JSON must HTML-escape, got literal <: %s", raw)
	}
	if !bytes.Contains(raw, []byte(`\u003c`)) {
		t.Fatalf("media JSON must use \\u003c escape: %s", raw)
	}
	var got map[string]any
	if err := ReadJSONFile(path, &got); err != nil {
		t.Fatal(err)
	}
	num, ok := got["big"].(json.Number)
	if !ok || string(num) != big {
		t.Fatalf("big integer lost precision: %#v (%T)", got["big"], got["big"])
	}
	if got["html"] != "<b>&amp;</b>" {
		t.Fatalf("html round trip = %#v", got["html"])
	}
}

func TestJSONFileSamePathConcurrentWritesSerialized(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "index.json")
	const goroutines = 8
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			errs <- WriteJSONFile(path, map[string]any{
				"writer": n,
				"data":   strings.Repeat("x", 10+n),
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent WriteJSONFile failed: %v", err)
		}
	}
	// 主文件与 .bak 必须是同一个完整版本，不允许两个 writer 交叉写一半。
	var primary, backup map[string]any
	if err := ReadJSONFile(path, &primary); err != nil {
		t.Fatal(err)
	}
	if err := ReadJSONFile(jsonio.BackupPath(path), &backup); err != nil {
		t.Fatal(err)
	}
	if primary["writer"] != backup["writer"] || primary["data"] != backup["data"] {
		t.Fatalf("primary and backup diverged: %#v vs %#v", primary, backup)
	}
	// 不遗留 tmp。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("leftover tmp file: %s", entry.Name())
		}
	}
}

func TestJSONFileCorruptBackupFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	mustWrite(t, path+".bak", `{corrupt`)
	var out map[string]any
	err := ReadJSONFile(path, &out)
	if err == nil {
		t.Fatal("corrupt backup with missing primary must fail")
	}
	if jsonio.IsReadNotExist(err) {
		t.Fatal("corrupt backup must not be treated as not-exist")
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustUpsert(t *testing.T, catalog Catalog, item MediaMetadata) {
	t.Helper()
	if err := catalog.Upsert(item); err != nil {
		t.Fatal(err)
	}
}

type failMaker struct{}

func (failMaker) Make([]byte) ([]byte, error) { return nil, errors.New("boom") }
