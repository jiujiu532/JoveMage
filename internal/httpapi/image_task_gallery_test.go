package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// newSharedImageTaskGalleryHandler 显式注入同一 JSONCatalog / LocalBlobStore 到
// ImageTaskDomain 与只读 Gallery，用于离线验证任务完成后 /api/images 与 /images/*
// 同源可见。不装配生产组合根，也不访问真实 provider。
func newSharedImageTaskGalleryHandler(t *testing.T, catalog media.Catalog, blobs *media.LocalBlobStore, provider media.ImageProvider) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	ctrl := control.NewManager([]string{control.DomainImageTasks}, controlFlags{control.DomainImageTasks: true})
	if err := control.NewController(ctrl, nil).Switch(control.DomainImageTasks, "image-task-gallery", "test"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, ctrl, control.DomainImageTasks)
	if provider == nil {
		provider = &media.FakeImageProvider{Size: 512}
	}
	mgr := tasks.NewManager()
	domain := media.NewImageTaskDomain(ctrl, mgr, provider, blobs, catalog)
	return NewWithOptions(Options{
		Config:     store,
		Logger:     observability.NewLogger(nil),
		Calls:      observability.NewCallRecorder(),
		Storage:    storage.Memory{},
		Control:    ctrl,
		Tasks:      mgr,
		ImageTasks: domain,
		Media:      &media.Gallery{Catalog: catalog, Blobs: blobs},
	})
}

type failingHTTPCatalog struct {
	inner media.Catalog
}

func (f failingHTTPCatalog) Get(rel string) (media.MediaMetadata, bool) { return f.inner.Get(rel) }
func (f failingHTTPCatalog) All() []media.MediaMetadata                 { return f.inner.All() }
func (f failingHTTPCatalog) Delete(rel string) error                    { return f.inner.Delete(rel) }
func (f failingHTTPCatalog) Upsert(media.MediaMetadata) error {
	return errors.New("catalog upsert boom")
}

func TestAPIImageTaskVisibleInGalleryAndStatic(t *testing.T) {
	dir := t.TempDir()
	blobs, err := media.NewLocalBlobStore(filepath.Join(dir, "images"))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := media.OpenJSONCatalog(filepath.Join(dir, "image_index.json"))
	if err != nil {
		t.Fatal(err)
	}
	handler := newSharedImageTaskGalleryHandler(t, catalog, blobs, &media.FakeImageProvider{Size: 512})

	rec := postImageTaskGeneration(t, handler, map[string]any{
		"client_task_id": "gallery-loop-1", "prompt": "a local cat", "model": "gpt-image-2", "n": 1,
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit status = %d %s", rec.Code, rec.Body.String())
	}
	item := pollImageTaskStatus(t, handler, "gallery-loop-1", "test-auth")
	if item["status"] != "success" {
		t.Fatalf("final status = %v", item["status"])
	}
	data, _ := item["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("data = %#v", data)
	}
	entry, _ := data[0].(map[string]any)
	rel, _ := entry["rel"].(string)
	url, _ := entry["url"].(string)
	if rel == "" || url != "/images/"+rel {
		t.Fatalf("result projection url=%q rel=%q", url, rel)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	galleryRec := httptest.NewRecorder()
	handler.ServeHTTP(galleryRec, req)
	if galleryRec.Code != http.StatusOK {
		t.Fatalf("gallery status = %d %s", galleryRec.Code, galleryRec.Body.String())
	}
	gallery := decodeGalleryResponse(t, galleryRec.Body.Bytes())
	if gallery.Total != 1 || len(gallery.Items) != 1 {
		t.Fatalf("gallery = %#v", gallery)
	}
	if gallery.Items[0].Rel != rel || gallery.Items[0].Size != 512 {
		t.Fatalf("gallery item = %+v want rel=%q size=512", gallery.Items[0], rel)
	}
	if !strings.HasSuffix(gallery.Items[0].URL, "/images/"+rel) {
		t.Fatalf("gallery url = %q", gallery.Items[0].URL)
	}

	payload, err := blobs.Get(rel)
	if err != nil {
		t.Fatal(err)
	}
	staticReq := httptest.NewRequest(http.MethodGet, "/images/"+rel, nil)
	staticRec := httptest.NewRecorder()
	handler.ServeHTTP(staticRec, staticReq)
	if staticRec.Code != http.StatusOK {
		t.Fatalf("static status = %d %s", staticRec.Code, staticRec.Body.String())
	}
	if staticRec.Body.String() != string(payload) {
		t.Fatalf("static body len=%d blob len=%d", staticRec.Body.Len(), len(payload))
	}
	if ctype := staticRec.Header().Get("Content-Type"); ctype != "image/png" {
		t.Fatalf("content-type = %q", ctype)
	}

	// ServeMux 会把字面 `../` 收成 301；同源静态入口仍须拒绝编码穿越，
	// 不得把任务 blob 暴露到前缀之外。
	escapeReq := httptest.NewRequest(http.MethodGet, "/images/%2e%2e/"+rel, nil)
	escapeRec := httptest.NewRecorder()
	handler.ServeHTTP(escapeRec, escapeReq)
	if escapeRec.Code != http.StatusNotFound {
		t.Fatalf("traversal status = %d %s", escapeRec.Code, escapeRec.Body.String())
	}
}

func TestAPIImageTaskNilKeepsGalleryEmptyAndStatic404(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	handler := NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{},
	})

	rec := postImageTaskGeneration(t, handler, map[string]any{
		"client_task_id": "nil-1", "prompt": "p", "n": 1,
	}, "test-auth")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil ImageTasks status = %d %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	galleryRec := httptest.NewRecorder()
	handler.ServeHTTP(galleryRec, req)
	if galleryRec.Code != http.StatusOK {
		t.Fatalf("empty gallery status = %d %s", galleryRec.Code, galleryRec.Body.String())
	}
	gallery := decodeGalleryResponse(t, galleryRec.Body.Bytes())
	if gallery.Total != 0 || len(gallery.Items) != 0 {
		t.Fatalf("default gallery must stay empty: %#v", gallery)
	}

	staticReq := httptest.NewRequest(http.MethodGet, "/images/2026/09/15/missing.png", nil)
	staticRec := httptest.NewRecorder()
	handler.ServeHTTP(staticRec, staticReq)
	if staticRec.Code != http.StatusNotFound {
		t.Fatalf("unwired static status = %d %s", staticRec.Code, staticRec.Body.String())
	}
}

func TestAPIImageTaskCatalogFailureCleansBlobAndGallery(t *testing.T) {
	dir := t.TempDir()
	blobs, err := media.NewLocalBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	inner := media.NewMemoryCatalog()
	handler := newSharedImageTaskGalleryHandler(t, failingHTTPCatalog{inner: inner}, blobs, &media.FakeImageProvider{Size: 256})

	rec := postImageTaskGeneration(t, handler, map[string]any{
		"client_task_id": "fail-catalog-1", "prompt": "x", "n": 1,
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit status = %d %s", rec.Code, rec.Body.String())
	}
	item := pollImageTaskStatus(t, handler, "fail-catalog-1", "test-auth")
	if item["status"] != "error" {
		t.Fatalf("final status = %v", item["status"])
	}

	req := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	galleryRec := httptest.NewRecorder()
	handler.ServeHTTP(galleryRec, req)
	if galleryRec.Code != http.StatusOK {
		t.Fatalf("gallery status = %d %s", galleryRec.Code, galleryRec.Body.String())
	}
	gallery := decodeGalleryResponse(t, galleryRec.Body.Bytes())
	if gallery.Total != 0 || len(gallery.Items) != 0 {
		t.Fatalf("failed catalog must not appear in gallery: %#v", gallery)
	}
	if len(inner.All()) != 0 {
		t.Fatalf("inner catalog entries = %d", len(inner.All()))
	}
	if files := countHTTPFilesRecursive(t, dir); files != 0 {
		t.Fatalf("blob root must be cleaned, found %d files", files)
	}
}

func countHTTPFilesRecursive(t *testing.T, root string) int {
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
