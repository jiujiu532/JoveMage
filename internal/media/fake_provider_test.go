package media

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/tasks"
)

func TestFakeMediaRunnerProducesCatalogEntry(t *testing.T) {
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	runner := NewFakeMediaRunner(FakeMediaOptions{Catalog: catalog, Size: 2048})
	snap, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "fake-1"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, snap.TaskID, tasks.StatusCompleted)

	items := catalog.All()
	if len(items) != 1 {
		t.Fatalf("catalog entries = %d", len(items))
	}
	if items[0].TaskID != "fake-1" || items[0].Type != TypeImage || items[0].Local != true {
		t.Fatalf("catalog item = %+v", items[0])
	}
	final, _ := mgr.Get(snap.TaskID)
	if final.Result["produced"] != true || final.Result["rel"] != items[0].Rel {
		t.Fatalf("task result = %#v", final.Result)
	}
}

func TestFakeMediaRunnerCancelLeavesNoCatalogEntry(t *testing.T) {
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	runner := NewFakeMediaRunner(FakeMediaOptions{Catalog: catalog, Delay: 50 * time.Millisecond})
	snap, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierLight, ID: "fake-cancel"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	// 请求取消 → context 取消 → runner 在写入 catalog 前退出。
	if _, err := mgr.RequestCancel(snap.TaskID); err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, snap.TaskID, tasks.StatusCancelled)

	if items := catalog.All(); len(items) != 0 {
		t.Fatalf("cancel must not write catalog, got %d items", len(items))
	}
}

func TestFakeMediaRunnerFailure(t *testing.T) {
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	boom := errors.New("simulated provider failure")
	runner := NewFakeMediaRunner(FakeMediaOptions{Catalog: catalog, FailErr: boom})
	snap, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "fake-fail"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, snap.TaskID, tasks.StatusFailed)
	if items := catalog.All(); len(items) != 0 {
		t.Fatalf("failed task must not write catalog, got %d items", len(items))
	}
	final, _ := mgr.Get(snap.TaskID)
	if final.Error != boom.Error() {
		t.Fatalf("error = %q", final.Error)
	}
}

func TestFakeMediaRunnerJSONCatalogPersists(t *testing.T) {
	dir := t.TempDir()
	catalog, err := OpenJSONCatalog(filepath.Join(dir, "image_index.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := tasks.NewManager()
	runner := NewFakeMediaRunner(FakeMediaOptions{Catalog: catalog})
	if _, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "fake-json"}, runner); err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, "fake-json", tasks.StatusCompleted)

	reloaded, err := OpenJSONCatalog(filepath.Join(dir, "image_index.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := reloaded.All()
	if len(all) != 1 {
		t.Fatalf("json catalog entries = %d", len(all))
	}
	if all[0].Rel == "" || all[0].TaskID != "fake-json" {
		t.Fatalf("json catalog item = %+v", all[0])
	}
}

func TestFakeMediaRunnerWritesBlobAndCatalogConsistent(t *testing.T) {
	dir := t.TempDir()
	store, err := NewLocalBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	runner := NewFakeMediaRunner(FakeMediaOptions{Catalog: catalog, BlobStore: store, Size: 2048})
	snap, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "fake-blob"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, snap.TaskID, tasks.StatusCompleted)

	items := catalog.All()
	if len(items) != 1 {
		t.Fatalf("catalog entries = %d", len(items))
	}
	item := items[0]
	if item.Size != 2048 {
		t.Fatalf("catalog size = %d want 2048", item.Size)
	}
	// blob 必须真实存在且字节数、内容与 catalog 元数据一致。
	if !store.Exists(item.Rel) {
		t.Fatalf("blob missing at %q", item.Rel)
	}
	payload, err := store.Get(item.Rel)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(payload)) != item.Size {
		t.Fatalf("blob len %d != catalog size %d", len(payload), item.Size)
	}
	if !bytes.Equal(payload, fakeMediaPayload(2048)) {
		t.Fatal("blob content does not match deterministic payload")
	}
	info, err := store.Stat(item.Rel)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != item.Size {
		t.Fatalf("disk size %d != catalog size %d", info.Size(), item.Size)
	}
	final, _ := mgr.Get(snap.TaskID)
	if final.Result["size"] != item.Size || final.Result["rel"] != item.Rel {
		t.Fatalf("task result = %#v", final.Result)
	}
}

func TestFakeMediaRunnerCleansBlobOnCatalogFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := NewLocalBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	runner := NewFakeMediaRunner(FakeMediaOptions{
		Catalog:   failingCatalog{inner: catalog},
		BlobStore: store,
		Size:      512,
	})
	snap, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "fake-cleanup"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, snap.TaskID, tasks.StatusFailed)

	if items := catalog.All(); len(items) != 0 {
		t.Fatalf("catalog must stay empty, got %d items", len(items))
	}
	if files := countFilesRecursive(t, dir); files != 0 {
		t.Fatalf("blob root must be cleaned after catalog failure, found %d files", files)
	}
}

func TestFakeMediaRunnerCancelLeavesNoBlobOrCatalog(t *testing.T) {
	dir := t.TempDir()
	store, err := NewLocalBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewMemoryCatalog()
	mgr := tasks.NewManager()
	runner := NewFakeMediaRunner(FakeMediaOptions{Catalog: catalog, BlobStore: store, Delay: 50 * time.Millisecond})
	snap, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierLight, ID: "fake-blob-cancel"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RequestCancel(snap.TaskID); err != nil {
		t.Fatal(err)
	}
	waitMediaStatus(t, mgr, snap.TaskID, tasks.StatusCancelled)

	if items := catalog.All(); len(items) != 0 {
		t.Fatalf("cancel must not write catalog, got %d items", len(items))
	}
	if files := countFilesRecursive(t, dir); files != 0 {
		t.Fatalf("cancel must not write blob, found %d files", files)
	}
}

func TestFakeMediaPayloadDeterministic(t *testing.T) {
	first := fakeMediaPayload(1000)
	second := fakeMediaPayload(1000)
	if len(first) != 1000 || !bytes.Equal(first, second) {
		t.Fatalf("payload not deterministic: len=%d", len(first))
	}
	if len(fakeMediaPayload(0)) != 1024 {
		t.Fatal("default payload size must be 1024")
	}
	if !bytes.HasPrefix(fakeMediaPayload(64), pngMagic) {
		t.Fatal("payload must start with png magic")
	}
}

// failingCatalog 包装一个 Catalog，使 Upsert 永远失败，用于验证 blob 清理。
type failingCatalog struct {
	inner Catalog
}

func (f failingCatalog) Get(rel string) (MediaMetadata, bool) { return f.inner.Get(rel) }
func (f failingCatalog) All() []MediaMetadata                 { return f.inner.All() }
func (f failingCatalog) Delete(rel string) error              { return f.inner.Delete(rel) }
func (f failingCatalog) Upsert(MediaMetadata) error {
	return errors.New("catalog upsert boom")
}

func countFilesRecursive(t *testing.T, root string) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(root, func(_ string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			count++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func waitMediaStatus(t *testing.T, mgr *tasks.Manager, id string, want tasks.Status) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := mgr.Get(id)
		if ok && snap.Status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := mgr.Get(id)
	t.Fatalf("task %s status = %s want %s", id, snap.Status, want)
}
