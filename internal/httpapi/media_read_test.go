package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func galleryTestHandler(t *testing.T, authKeys []map[string]any, gallery *media.Gallery) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{
		"auth-key":             "test-admin",
		"image_retention_days": 15,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	if gallery == nil {
		gallery = galleryFixture()
	}
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{AuthKeys: authKeys},
		Media:   gallery,
	})
}

func galleryFixture() *media.Gallery {
	catalog := media.NewMemoryCatalog()
	tags := media.NewMemoryTagStore()
	_ = catalog.Upsert(media.MediaMetadata{Rel: "2026/08/20/a.png", Size: 10, CreatedAt: "2026-08-20 10:00:00", Date: "2026-08-20"})
	_ = catalog.Upsert(media.MediaMetadata{Rel: "2026/08/21/clip.mp4", Size: 20, CreatedAt: "2026-08-21 10:00:00", Date: "2026-08-21", Type: media.TypeVideo})
	_ = catalog.Upsert(media.MediaMetadata{Rel: "2026/08/22/song.mp3", Size: 30, CreatedAt: "2026-08-22 10:00:00", Date: "2026-08-22"})
	_, _ = tags.Set("2026/08/22/song.mp3", []string{"studio", "keep"})
	return &media.Gallery{Catalog: catalog, Tags: tags}
}

func decodeGalleryResponse(t *testing.T, body []byte) media.GalleryResponse {
	t.Helper()
	var response media.GalleryResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode gallery response: %v body=%s", err, body)
	}
	return response
}

func TestMediaGalleryRequiresAdmin(t *testing.T) {
	handler := galleryTestHandler(t, []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user"), "enabled": true},
	}, nil)

	// 未登录 → 401 FastAPI detail envelope。
	req := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["detail"]; !ok {
		t.Fatalf("non-v1 envelope missing detail: %#v", payload)
	}

	// 普通 user 密钥 → 403。
	req = httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer sk-user")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d %s", rec.Code, rec.Body.String())
	}

	// 管理员密钥 → 200。
	req = httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMediaGalleryReturnsGalleryResponse(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	response := decodeGalleryResponse(t, rec.Body.Bytes())
	if response.Total != 3 {
		t.Fatalf("total = %d body=%s", response.Total, rec.Body.String())
	}
	if response.Counts.All != 3 || response.Counts.Image != 1 || response.Counts.Video != 1 || response.Counts.Music != 1 {
		t.Fatalf("counts = %+v", response.Counts)
	}
	if response.MediaType != media.TypeAll {
		t.Fatalf("media_type = %q", response.MediaType)
	}
	if response.RetentionDays != 15 {
		t.Fatalf("retention_days = %d", response.RetentionDays)
	}
	if len(response.Groups) != 3 {
		t.Fatalf("groups = %+v", response.Groups)
	}
	if len(response.Items) != 3 {
		t.Fatalf("items = %+v", response.Items)
	}
	byRel := map[string]media.MediaMetadata{}
	for _, item := range response.Items {
		byRel[item.Rel] = item
	}
	png, ok := byRel["2026/08/20/a.png"]
	if !ok {
		t.Fatalf("missing png item: %+v", response.Items)
	}
	if !strings.Contains(png.URL, "/images/2026/08/20/a.png") {
		t.Fatalf("url = %q", png.URL)
	}
	if !strings.Contains(png.ThumbnailURL, "/image-thumbnails/2026/08/20/a.png") {
		t.Fatalf("thumbnail_url = %q", png.ThumbnailURL)
	}
	if png.Type != media.TypeImage {
		t.Fatalf("png type = %q", png.Type)
	}
	// 只读路径：响应不应包含任何写字段或敏感字段。
	raw := rec.Body.String()
	if strings.Contains(raw, "access_token") || strings.Contains(raw, "refresh_token") || strings.Contains(raw, "cookie") {
		t.Fatalf("gallery response leaked credential fields: %s", raw)
	}
}

func TestMediaGalleryQueryFilters(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	doGet := func(query string) media.GalleryResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/images?"+query, nil)
		req.Header.Set("Authorization", "Bearer test-admin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
		}
		return decodeGalleryResponse(t, rec.Body.Bytes())
	}

	if response := doGet("media_type=video"); response.Total != 1 || len(response.Items) != 1 || response.Items[0].Type != media.TypeVideo {
		t.Fatalf("media_type=video => %+v", response)
	}
	if response := doGet("tag=studio"); response.Total != 1 || response.Items[0].Rel != "2026/08/22/song.mp3" {
		t.Fatalf("tag=studio => %+v", response)
	}
	if response := doGet("search=song"); response.Total != 1 || response.Items[0].Type != media.TypeMusic {
		t.Fatalf("search=song => %+v", response)
	}
	if response := doGet("start_date=2026-08-21&end_date=2026-08-22"); response.Total != 2 {
		t.Fatalf("date filter => %+v", response)
	}
	if response := doGet("limit=1&offset=1"); response.Total != 3 || len(response.Items) != 1 || response.Page != 2 || !response.HasMore {
		t.Fatalf("pagination => %+v items=%d", response, len(response.Items))
	}
}

func TestMediaGalleryLimitsAndInvalidQueryParams(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/images?limit=1000&offset=-5&media_type=video", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	response := decodeGalleryResponse(t, rec.Body.Bytes())
	if response.Limit != 500 {
		t.Fatalf("limit not capped: %d", response.Limit)
	}
	if response.Offset != 0 {
		t.Fatalf("negative offset not clamped: %d", response.Offset)
	}
	if response.Total != 1 || response.MediaType != media.TypeVideo {
		t.Fatalf("filtered = %+v", response)
	}
}

func TestMediaGalleryLimitZeroReturnsAll(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/images?limit=0", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	response := decodeGalleryResponse(t, rec.Body.Bytes())
	if response.Total != 3 || len(response.Items) != 3 {
		t.Fatalf("limit=0 must return all items: %+v", response)
	}
	if response.Page != 1 || response.PageSize != 3 || response.PageCount != 1 || response.HasMore {
		t.Fatalf("limit=0 pagination = %+v", response)
	}
}

func TestMediaGalleryHeadHasNoBody(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	req := httptest.NewRequest(http.MethodHead, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("head status = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("head content-type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestMediaGalleryMethodNotAllowed(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/images", nil)
		req.Header.Set("Authorization", "Bearer test-admin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d %s", method, rec.Code, rec.Body.String())
		}
	}
}

func TestMediaGalleryEmptyWhenUnconfigured(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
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

	req := httptest.NewRequest(http.MethodGet, "/api/images", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unconfigured status = %d %s", rec.Code, rec.Body.String())
	}
	response := decodeGalleryResponse(t, rec.Body.Bytes())
	if response.Total != 0 || len(response.Items) != 0 || response.Counts.All != 0 {
		t.Fatalf("unconfigured gallery = %+v", response)
	}
}

func TestMediaGalleryRejectsJSONCatalogTraversal(t *testing.T) {
	dir := t.TempDir()
	indexPath := dir + "/image_index.json"
	raw := `{"items":{"../escape.png":{"rel":"../escape.png","size":1,"created_at":"2026-08-20 10:00:00","date":"2026-08-20"}}}`
	if err := writeTestFile(indexPath, raw); err != nil {
		t.Fatal(err)
	}
	catalog, err := media.OpenJSONCatalog(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.All()) != 0 {
		t.Fatalf("traversal fixture must be skipped: %#v", catalog.All())
	}
}

func writeTestFile(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o644)
}

// storageGalleryFixture 构造带本地 blob 的 Gallery：temp/images 下有两个常规文件，
// catalog/tags 用内存实现。返回 gallery 与 blob 根目录。
func storageGalleryFixture(t *testing.T) (*media.Gallery, string) {
	t.Helper()
	imagesDir := filepath.Join(t.TempDir(), "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "a.png"), bytes.Repeat([]byte{1}, 10), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "2026", "08", "clip.mp4"), bytes.Repeat([]byte{1}, 20), 0o644); err != nil {
		t.Fatal(err)
	}
	blobs, err := media.NewLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	gallery := &media.Gallery{
		Catalog: media.NewMemoryCatalog(),
		Tags:    media.NewMemoryTagStore(),
		Blobs:   blobs,
	}
	return gallery, imagesDir
}

func TestMediaImageTagsRequiresAdmin(t *testing.T) {
	handler := galleryTestHandler(t, []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user"), "enabled": true},
	}, nil)

	// 未登录 → 401 FastAPI detail envelope。
	req := httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["detail"]; !ok {
		t.Fatalf("non-v1 envelope missing detail: %#v", payload)
	}

	// 普通 user 密钥 → 403。
	req = httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	req.Header.Set("Authorization", "Bearer sk-user")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d %s", rec.Code, rec.Body.String())
	}

	// 管理员密钥 → 200。
	req = httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMediaImageTagsReturnsSortedUniqueTags(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil) // galleryFixture 有 tags: studio/keep
	req := httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	tags, ok := payload["tags"].([]any)
	if !ok {
		t.Fatalf("tags not a list: %#v", payload)
	}
	got := make([]string, 0, len(tags))
	for _, tag := range tags {
		got = append(got, tag.(string))
	}
	want := []string{"keep", "studio"}
	if len(got) != len(want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tags = %v, want %v", got, want)
		}
	}
	if body := rec.Body.String(); strings.Contains(body, "access_token") || strings.Contains(body, "cookie") {
		t.Fatalf("tags response leaked credential fields: %s", body)
	}
}

func TestMediaImageTagsEmptyWhenUnconfigured(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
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
	req := httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	// 空 tags 必须是 [] 而不是 null，匹配前端 `(response.tags || [])`。
	if body := rec.Body.String(); !strings.Contains(body, `"tags":[]`) {
		t.Fatalf("unconfigured tags body = %s", body)
	}
}

func TestMediaImageTagsHeadAndMethodNotAllowed(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	req := httptest.NewRequest(http.MethodHead, "/api/images/tags", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("head status = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
	}

	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/images/tags", nil)
		req.Header.Set("Authorization", "Bearer test-admin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d %s", method, rec.Code, rec.Body.String())
		}
	}
}

func TestMediaImageStorageRequiresAdmin(t *testing.T) {
	handler := galleryTestHandler(t, []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user"), "enabled": true},
	}, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/images/storage", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/images/storage", nil)
	req.Header.Set("Authorization", "Bearer sk-user")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/images/storage", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMediaImageStorageReportsCountAndSize(t *testing.T) {
	gallery, imagesDir := storageGalleryFixture(t)
	handler := galleryTestHandler(t, nil, gallery)

	req := httptest.NewRequest(http.MethodGet, "/api/images/storage", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["image_count"].(float64) != 2 {
		t.Fatalf("image_count = %v body=%s", payload["image_count"], rec.Body.String())
	}
	if payload["image_size_bytes"].(float64) != 30 {
		t.Fatalf("image_size_bytes = %v", payload["image_size_bytes"])
	}
	if payload["image_size_mb"].(float64) != 0 {
		t.Fatalf("image_size_mb = %v", payload["image_size_mb"])
	}
	// 磁盘字段总是存在且为数字（尽力而为，路径存在时应 > 0）。
	for _, key := range []string{"disk_total_mb", "disk_used_mb", "disk_free_mb"} {
		value, ok := payload[key]
		if !ok {
			t.Fatalf("missing %s: %#v", key, payload)
		}
		if _, ok := value.(float64); !ok {
			t.Fatalf("%s is not a number: %v", key, value)
		}
	}
	if payload["disk_total_mb"].(float64) <= 0 {
		t.Fatalf("disk_total_mb should be > 0 for an existing dir: %v", payload["disk_total_mb"])
	}
	// 响应不得泄漏 blob 根目录绝对路径。
	body := rec.Body.String()
	if strings.Contains(body, imagesDir) || strings.Contains(body, "TempDir") {
		t.Fatalf("storage response leaked filesystem path: %s", body)
	}
	if strings.Contains(body, "access_token") || strings.Contains(body, "cookie") {
		t.Fatalf("storage response leaked credential fields: %s", body)
	}
}

func TestMediaImageStorageEmptyWhenUnconfigured(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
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
	req := httptest.NewRequest(http.MethodGet, "/api/images/storage", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"disk_total_mb", "disk_used_mb", "disk_free_mb", "image_count", "image_size_mb", "image_size_bytes"} {
		if value, ok := payload[key].(float64); !ok || value != 0 {
			t.Fatalf("%s = %v, want 0", key, payload[key])
		}
	}
}

func TestMediaImageStorageHeadAndMethodNotAllowed(t *testing.T) {
	handler := galleryTestHandler(t, nil, nil)
	req := httptest.NewRequest(http.MethodHead, "/api/images/storage", nil)
	req.Header.Set("Authorization", "Bearer test-admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("head status = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("head content-type = %q", rec.Header().Get("Content-Type"))
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/images/storage", nil)
		req.Header.Set("Authorization", "Bearer test-admin")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d %s", method, rec.Code, rec.Body.String())
		}
	}
}
