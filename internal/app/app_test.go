package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// writeStopProofMarker 在 <dataDir>/go_migrate/python_stopped/<domain>.json 写入一个
// 对当前时刻有效（未过期）的停止证明 marker，模拟 Python 已为该域停机。C6.1 生产
// 组合根会安装 FileStopProof 并读取该目录；缺 marker 时 active+go+flag 也会拒写。
func writeStopProofMarker(t *testing.T, dataDir, domain string) {
	t.Helper()
	dir := filepath.Join(dataDir, "go_migrate", "python_stopped")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := control.StopProofMarker{
		SchemaVersion: control.StopProofSchemaVersion,
		Domain:        domain,
		StoppedAt:     time.Now().UTC().Format(time.RFC3339),
		TTLSeconds:    3600,
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, domain+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNewServesHealthWithoutPython(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
}

func TestNewReportsUnsupportedStorageBackend(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["status"] != "degraded" || payload["healthy"] != false {
		t.Fatalf("health = %#v", payload)
	}
	storagePayload := payload["storage"].(map[string]any)
	backend := storagePayload["backend"].(map[string]any)
	health := storagePayload["health"].(map[string]any)
	if backend["type"] != "postgres" || health["ok"] != false || health["status"] != "unsupported" {
		t.Fatalf("storage = %#v", storagePayload)
	}
}

func TestNewWiresMemoryAccountPoolAndTaskManager(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	mgr := tasks.NewManager()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Accounts:   pool,
		Tasks:      mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Accounts != pool {
		t.Fatal("account pool was not injected")
	}
	if application.Tasks != mgr {
		t.Fatal("task manager was not injected")
	}
}

func TestNewSharesTaskManagerWithTasksAPI(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	mgr := tasks.NewManager()
	if _, err := mgr.Submit(tasks.SubmitOptions{Type: "account.refresh", Tier: tasks.TierHeavy}, nil); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Tasks:      mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/tasks = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, ok := payload["tasks"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("/api/tasks must read the shared task manager: %#v", payload)
	}
}

// TestNewTaskCheckpointRecoversAcrossAppRestart 验证 Track B 的垂直闭环接线：
// 组合根在显式 TaskCheckpointPath 时创建可恢复 Manager，二次启动从同一 checkpoint
// 恢复已提交任务。
func TestNewTaskCheckpointRecoversAcrossAppRestart(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dir := t.TempDir()
	checkpoint := filepath.Join(dir, "tasks.json")

	first, err := New(Options{
		ConfigPath:         t.TempDir() + "/missing.json",
		Listen:             "127.0.0.1:0",
		TaskCheckpointPath: checkpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Tasks.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "app-task-1"}, func(ctx context.Context, task tasks.Handle) error {
		task.Bump(100, map[string]any{"produced": true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitAppStatus(t, first.Tasks, "app-task-1", tasks.StatusCompleted)
	if err := first.Tasks.Persist(); err != nil {
		t.Fatal(err)
	}

	second, err := New(Options{
		ConfigPath:         t.TempDir() + "/missing.json",
		Listen:             "127.0.0.1:0",
		TaskCheckpointPath: checkpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap, ok := second.Tasks.Get("app-task-1")
	if !ok || snap.Status != tasks.StatusCompleted {
		t.Fatalf("recovered task = %+v ok=%v", snap, ok)
	}
}

func TestNewWiresConfiguredCurlBridgeWithoutEnablingShadow(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "http://127.0.0.1:5073/v1/transport")
	t.Setenv(config.CurlBridgeTokenEnv, "bridge-secret")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.ChatProvider == nil {
		t.Fatal("configured bridge must inject a ChatProvider")
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("configured provider must not enable shadow: %d %s", rec.Code, rec.Body.String())
	}
}

func TestNewRejectsUnauthenticatedRemoteCurlBridge(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "https://bridge.example/v1/transport")
	_, err := New(Options{ConfigPath: t.TempDir() + "/missing.json"})
	if err == nil || !strings.Contains(err.Error(), "requires an authentication token") {
		t.Fatalf("remote bridge error = %v", err)
	}
}

func TestNewRejectsRemotePlainHTTPBridge(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "http://bridge.example/v1/transport")
	t.Setenv(config.CurlBridgeTokenEnv, "bridge-secret")
	_, err := New(Options{ConfigPath: t.TempDir() + "/missing.json"})
	if err == nil || !strings.Contains(err.Error(), "must use https") {
		t.Fatalf("plain HTTP bridge error = %v", err)
	}
}

func TestNewRejectsInvalidCurlBridgeEndpoint(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "://invalid")
	_, err := New(Options{ConfigPath: t.TempDir() + "/missing.json"})
	if err == nil || !strings.Contains(err.Error(), "must use http or https") {
		t.Fatalf("invalid bridge error = %v", err)
	}
}

func TestNewKeepsExplicitChatProviderPrecedence(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.CurlBridgeEndpointEnv, "://invalid")
	provider := appChatProviderStub{}
	application, err := New(Options{
		ConfigPath:   t.TempDir() + "/missing.json",
		ChatProvider: provider,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := application.ChatProvider.(appChatProviderStub); !ok {
		t.Fatalf("explicit provider was replaced: %T", application.ChatProvider)
	}
}

type appChatProviderStub struct{}

func (appChatProviderStub) Complete(context.Context, channels.ChatRequest) (channels.ChatResult, error) {
	return channels.ChatResult{}, nil
}

func (appChatProviderStub) Stream(context.Context, channels.ChatRequest, func(channels.ChatEvent) error) error {
	return nil
}

var _ channels.ChatProvider = appChatProviderStub{}
var _ transport.Transport = (*transport.HTTPBridge)(nil)

func TestNewWiresMediaGalleryFromDataDir(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "2026", "08", "a.png"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_index.json"), []byte(`{"items":{"2026/08/a.png":{"rel":"2026/08/a.png","size":5,"created_at":"2026-08-20 10:00:00","date":"2026-08-20"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_tags.json"), []byte(`{"2026/08/a.png":["studio","keep"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Media == nil {
		t.Fatal("media gallery was not wired")
	}

	do := func(method, path string, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	// /api/images 读到 data/image_index.json。
	rec := do(http.MethodGet, "/api/images", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images = %d %s", rec.Code, rec.Body.String())
	}
	var list map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list["total"].(float64) != 1 {
		t.Fatalf("/api/images total = %v body=%s", list["total"], rec.Body.String())
	}

	// /api/images/tags 读到 data/image_tags.json。
	rec = do(http.MethodGet, "/api/images/tags", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images/tags = %d %s", rec.Code, rec.Body.String())
	}
	var tags map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &tags); err != nil {
		t.Fatal(err)
	}
	items, ok := tags["tags"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("/api/images/tags = %#v", tags)
	}

	// /api/images/storage 统计 data/images 下的文件。
	rec = do(http.MethodGet, "/api/images/storage", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images/storage = %d %s", rec.Code, rec.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats["image_count"].(float64) != 1 {
		t.Fatalf("storage image_count = %v body=%s", stats["image_count"], rec.Body.String())
	}
	if stats["image_size_bytes"].(float64) != 5 {
		t.Fatalf("storage image_size_bytes = %v", stats["image_size_bytes"])
	}
	for _, key := range []string{"disk_total_mb", "disk_used_mb", "disk_free_mb"} {
		if value, ok := stats[key].(float64); !ok || value < 0 {
			t.Fatalf("%s = %v", key, stats[key])
		}
	}
}

// TestNewWiresGalleryTagsSharedWithHTTPServer 验证组合根只从 Gallery 自身暴露的
// JSONCatalog/JSONTagStore 同源 path 装配 C4 writer，并把同一 repository 注入 HTTP。
func TestNewWiresGalleryTagsSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainGallery), "true")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_index.json"), []byte(`{"items":{"2026/08/a.png":{"rel":"2026/08/a.png","local":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tagsPath := filepath.Join(dataDir, "image_tags.json")
	if err := os.WriteFile(tagsPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{ConfigPath: configPath, DataDir: dataDir, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if application.GalleryTags == nil {
		t.Fatal("JSON Gallery must assemble GalleryTags")
	}
	if application.apiServer.GalleryTags != application.GalleryTags {
		t.Fatal("HTTP server must receive the exact same GalleryTags repository")
	}
	// C6.1：生产组合根安装 FileStopProof；先写有效停止证明 marker 才允许 Go 写入。
	writeStopProofMarker(t, dataDir, control.DomainGallery)
	if err := application.OwnerController.Switch(control.DomainGallery, "snap-c4", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainGallery); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/images/tags", strings.NewReader(`{"path":"2026/08/a.png","tags":["studio"]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("set tags=%d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("generation=%#v", payload)
	}
	raw, err := os.ReadFile(tagsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"2026/08/a.png"`) || !strings.Contains(string(raw), `"studio"`) {
		t.Fatalf("wrong tags path written: %s", raw)
	}
}

func TestNewGalleryTagsInjectionAndNonJSONGalleryFailClosed(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := &galleryRepoStub{}
	application, err := New(Options{
		ConfigPath:  t.TempDir() + "/missing.json",
		Listen:      "127.0.0.1:0",
		Media:       &media.Gallery{Catalog: media.NewMemoryCatalog(), Tags: media.NewMemoryTagStore()},
		GalleryTags: injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.GalleryTags != injected || application.apiServer.GalleryTags != injected {
		t.Fatal("explicit GalleryTags repository must be preserved and shared")
	}

	dataDir := t.TempDir()
	application, err = New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Media:      &media.Gallery{Catalog: media.NewMemoryCatalog(), Tags: media.NewMemoryTagStore()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.GalleryTags != nil || application.apiServer.GalleryTags != nil {
		t.Fatal("non-JSON Gallery must not guess a writer path from DataDir")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "image_tags.json")); !os.IsNotExist(err) {
		t.Fatalf("composition root created guessed image_tags.json: %v", err)
	}
}

func TestNewGalleryTagsDefaultOwnerRejectsWithoutCreatingFile(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "image_index.json"), []byte(`{"items":{"2026/08/a.png":{"rel":"2026/08/a.png","local":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{ConfigPath: t.TempDir() + "/missing.json", DataDir: dataDir, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	tagsPath := filepath.Join(dataDir, "image_tags.json")
	if _, err := os.Stat(tagsPath); !os.IsNotExist(err) {
		t.Fatalf("startup created image_tags.json: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/images/tags", strings.NewReader(`{"path":"2026/08/a.png","tags":["x"]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("default owner=%d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(tagsPath); !os.IsNotExist(err) {
		t.Fatalf("rejected write created image_tags.json: %v", err)
	}
}

type galleryRepoStub struct{}

func (*galleryRepoStub) Generation() uint64 { return 0 }
func (*galleryRepoStub) SetTags(context.Context, string, []string, media.GalleryWriteMeta, media.GalleryActor) (media.GalleryTagResult, error) {
	return media.GalleryTagResult{}, nil
}
func (*galleryRepoStub) DeleteTag(context.Context, string, media.GalleryWriteMeta, media.GalleryActor) (media.GalleryTagResult, error) {
	return media.GalleryTagResult{}, nil
}

func TestOpenMediaGallerySkipsWebDAVOnlyMode(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-admin",
		"image_storage": map[string]any{
			"enabled": true,
			"mode":    "webdav",
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("webdav-only mode must not wire a local blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("webdav-only mode must not wire a thumbnail store")
	}
	if gallery.Catalog == nil || gallery.Tags == nil {
		t.Fatal("catalog/tags should still be wired in webdav mode")
	}
}

func TestOpenMediaGalleryDoesNotCreateImagesDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("missing images dir must not wire a blob store")
	}
	if _, err := os.Stat(dataDir); err == nil {
		t.Fatal("openMediaGallery must not create the data dir")
	}
	// catalog/tags 是空存储（缺文件时 OpenJSON* 返回空而非错误），blob 必须保持 nil。
	if gallery.Catalog == nil || gallery.Tags == nil {
		t.Fatal("catalog/tags should be wired as empty stores even when files are missing")
	}
}

func TestOpenMediaGalleryDoesNotCreateThumbnailsDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("missing thumbnails dir must not wire a thumbnail store")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "image_thumbnails")); err == nil {
		t.Fatal("openMediaGallery must not create the image_thumbnails dir")
	}
}

func TestOpenMediaGalleryWiresThumbnailsFromExistingDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(filepath.Join(thumbDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails == nil {
		t.Fatal("existing thumbnails dir should wire a thumbnail store")
	}
	if media.RootsOverlap(gallery.Blobs.Root(), gallery.Thumbnails.Root()) {
		t.Fatalf("blob root %q and thumbnail root %q must not overlap", gallery.Blobs.Root(), gallery.Thumbnails.Root())
	}
}

func TestOpenMediaGallerySkipsThumbnailsWithoutBlobRoot(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("missing images dir must not wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("thumbnail store must not be wired without a local blob root")
	}
}

func TestOpenMediaGallerySkipsThumbnailsWhenRootsOverlap(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	// image_thumbnails 是 images 的子目录 → 与 blob root 重叠，必须拒绝装配。
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(imagesDir, "image_thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("overlapping thumbnail root must not be wired")
	}
}

func TestOpenMediaGallerySkipsThumbnailsWhenSymlinkResolvesUnderImages(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "thumb-cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.Symlink(filepath.Join(imagesDir, "thumb-cache"), thumbDir); err != nil {
		// Windows 可能未启用创建 symlink/junction 所需的权限；不以宿主权限失败
		// 代替功能失败。支持时此用例覆盖符号链接与 junction 的规范 root 保护。
		t.Skipf("symlink unavailable on this host: %v", err)
	}

	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("thumbnail symlink resolving inside images must not be wired")
	}
}

func TestSamePathDirResolvesSymlinkAlias(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		// Windows 可能未启用创建 symlink/junction 所需的权限；不以宿主权限失败
		// 代替功能失败。支持时此用例覆盖 EvalSymlinks 对符号链接别名的规范化。
		t.Skipf("symlink unavailable on this host: %v", err)
	}

	// 互为别名的两个目录（一个经符号链接访问）应被识别为同一目录。
	if !samePathDir(filepath.Join(linkDir, "a.json"), filepath.Join(realDir, "b.json")) {
		t.Fatalf("samePathDir should recognize symlink alias: %q vs %q",
			filepath.Join(linkDir, "a.json"), filepath.Join(realDir, "b.json"))
	}
	// 两个同真实目录路径也成立（EvalSymlinks 幂等）。
	if !samePathDir(filepath.Join(realDir, "a.json"), filepath.Join(realDir, "b.json")) {
		t.Fatal("samePathDir should match identical real dirs")
	}
	// 真正不同的目录仍返回 false（fail-closed 不误判）。
	other := filepath.Join(base, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if samePathDir(filepath.Join(linkDir, "a.json"), filepath.Join(other, "c.json")) {
		t.Fatal("samePathDir incorrectly matched distinct directories")
	}
}

func TestSamePathDirFailClosedOnMissingDir(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "does-not-exist")
	// 目录不存在时 EvalSymlinks 失败，按 fail-closed 视为不同目录。
	if samePathDir(filepath.Join(missing, "a.json"), filepath.Join(missing, "b.json")) {
		t.Fatal("samePathDir should fail-closed when directory is missing")
	}
	if samePathDir(filepath.Join(missing, "a.json"), filepath.Join(t.TempDir(), "b.json")) {
		t.Fatal("samePathDir should fail-closed when one directory is missing")
	}
}

func TestNewWiresMediaStaticRoutes(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "2026", "08", "a.png"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(filepath.Join(thumbDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(thumbDir, "2026", "08", "a.png.png"), []byte("thumb"), 0o644); err != nil {
		t.Fatal(err)
	}

	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 公开原图 GET：无需鉴权，直接返回 data/images 下字节。
	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/a.png", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("public image = %d body=%q", rec.Code, rec.Body.String())
	}
	if ctype := rec.Header().Get("Content-Type"); ctype != "image/png" {
		t.Fatalf("public image content-type = %q", ctype)
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("public image cors origin = %q", origin)
	}

	// 公开缩略图 GET：只服务已存在 `<rel>.png`，映射 `<rel>` → `<rel>.png`。
	req = httptest.NewRequest(http.MethodGet, "/image-thumbnails/2026/08/a.png", nil)
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "thumb" {
		t.Fatalf("public thumbnail = %d body=%q", rec.Code, rec.Body.String())
	}

	// HEAD 无 body。
	req = httptest.NewRequest(http.MethodHead, "/images/2026/08/a.png", nil)
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("public image HEAD = %d body=%q", rec.Code, rec.Body.String())
	}

	// 缺失缩略图缓存 → 404，不生成、不修改任何文件。
	req = httptest.NewRequest(http.MethodGet, "/image-thumbnails/2026/08/missing.png", nil)
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing thumbnail = %d body=%q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(thumbDir, "2026", "08", "missing.png.png")); err == nil {
		t.Fatal("missing thumbnail GET must not create a cache file")
	}
}

func TestNewMediaStaticRoutesFailSafeWhenUnwired(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 未装配 media（无 images / image_thumbnails 目录）时公开静态路由 404 而非 500。
	for _, path := range []string{"/images/x.png", "/image-thumbnails/x.png"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d body=%q", path, rec.Code, rec.Body.String())
		}
		if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
			t.Fatalf("%s cors origin = %q", path, origin)
		}
	}
}

func TestNewLeavesChatShadowDisabledWithoutProviderOrCredentials(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.ChatProvider != nil {
		t.Fatal("production app must not inject a ChatProvider")
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("default shadow status = %d %s", rec.Code, rec.Body.String())
	}

	t.Setenv(config.GoChatCompletionsEnv, "true")
	enabled, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if enabled.ChatProvider != nil {
		t.Fatal("flag-enabled app must still omit ChatProvider")
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	enabled.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled shadow without provider status = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "shadow is unavailable") {
		t.Fatalf("enabled shadow envelope = %s", rec.Body.String())
	}
}

// staticControlFlags 是 C0 测试用的 flag provider。
type staticControlFlags map[string]bool

func (f staticControlFlags) DomainEnabled(domain string) bool {
	return f[domain]
}

func TestNewWiresDefaultControlPlaneReadOnly(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Control == nil || application.OwnerController == nil {
		t.Fatal("control plane must be wired by the composition root")
	}
	domains := application.Control.Domains()
	if len(domains) != len(control.DefaultDomains) {
		t.Fatalf("domains = %v, want %v", domains, control.DefaultDomains)
	}
	report := application.Control.Status()
	if len(report.Domains) != len(control.DefaultDomains) {
		t.Fatalf("status domains = %d, want %d", len(report.Domains), len(control.DefaultDomains))
	}
	for _, ds := range report.Domains {
		if ds.State != state.StateInactive || ds.Owner != state.OwnerPython {
			t.Fatalf("%s = state %s owner %q, want inactive/python", ds.Domain, ds.State, ds.Owner)
		}
		if ds.CanWrite {
			t.Fatalf("%s must be read-only by default", ds.Domain)
		}
	}
}

// TestNewServesControlStatusReadOnly 验证 admin-only 控制面状态端点通过生产组合根
// 可观测：默认启动返回全部 7 域且全部只读，GET 不创建 owner 状态目录/文件，读的是
// 同一 Control.Manager 实例。
func TestNewServesControlStatusReadOnly(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Control == nil {
		t.Fatal("control plane must be wired")
	}
	// 普通 user / 未认证：401 / 403。
	req := httptest.NewRequest(http.MethodGet, "/api/admin/control/status", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d %s", rec.Code, rec.Body.String())
	}
	// admin：200，返回全部默认域且全部只读。
	req = httptest.NewRequest(http.MethodGet, "/api/admin/control/status", nil)
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("control status = %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Domains []map[string]any `json:"domains"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Domains) != len(control.DefaultDomains) {
		t.Fatalf("domains = %d, want %d", len(payload.Domains), len(control.DefaultDomains))
	}
	for _, item := range payload.Domains {
		if item["can_write"] == true {
			t.Fatalf("default owner must be read-only: %#v", item)
		}
		if _, ok := item["domain"]; !ok {
			t.Fatalf("domain projection missing domain field: %#v", item)
		}
	}
	// GET 不创建 owner 状态目录/文件、不创建停止证明目录。
	for _, dir := range []string{
		filepath.Join(dataDir, "go_migrate", "owners"),
		filepath.Join(dataDir, "go_migrate", "python_stopped"),
	} {
		if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
			t.Fatalf("status GET created %s: %v", dir, statErr)
		}
	}
	// 响应不含磁盘路径或 credential 关键字。
	text := rec.Body.String()
	for _, forbidden := range []string{dataDir, "access_token", "key_hash", "refresh_token", "password", "cookie"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("control status leaked %q: %s", forbidden, text)
		}
	}
}

func TestNewLoadsOwnerStateFromDataDir(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainSettings), "true")
	dataDir := t.TempDir()
	ownerDir := filepath.Join(dataDir, "go_migrate", "owners")
	source := control.NewManager([]string{control.DomainSettings}, staticControlFlags{control.DomainSettings: true})
	if err := control.NewController(source, nil).Switch(control.DomainSettings, "snap-restart", "operator"); err != nil {
		t.Fatal(err)
	}
	source.SetDir(ownerDir)
	if err := source.Save(control.DomainSettings); err != nil {
		t.Fatal(err)
	}
	// C6.1：生产组合根安装 FileStopProof；需有有效停止证明 marker，active 恢复后
	// CanWrite 才为真。
	writeStopProofMarker(t, dataDir, control.DomainSettings)

	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	status := application.Control.DomainStatus(control.DomainSettings)
	if status.State != state.StateActive || status.Owner != state.OwnerGo || !status.CanWrite {
		t.Fatalf("owner state from default data dir = %s/%s canWrite=%v", status.State, status.Owner, status.CanWrite)
	}
	if application.Control.Dir() != ownerDir {
		t.Fatalf("owner dir = %q, want %q", application.Control.Dir(), ownerDir)
	}
}

func TestNewInjectsSameControlInstanceIntoHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	flags := staticControlFlags{control.DomainSettings: true}
	injected := control.NewManager(control.DefaultDomains, flags)
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Control:    injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Control != injected {
		t.Fatal("injected control manager was replaced")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.Control != injected {
		t.Fatal("httpapi server must receive the same control instance")
	}
}

func TestNewControlOwnerRejectsWriteUnlessActiveAndFlag(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	flags := staticControlFlags{control.DomainSettings: true}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Control:    control.NewManager(control.DefaultDomains, flags),
	})
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	write := func() error {
		return application.Control.WithWrite(control.DomainSettings, context.Background(), func(context.Context) error {
			ran = true
			return nil
		})
	}
	if err := write(); err == nil {
		t.Fatal("inactive owner must reject writes")
	}
	if ran {
		t.Fatal("callback must not run when denied")
	}
	var denied *state.WriteDeniedError
	if err := write(); !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}

	// active+go（flag 开）：可写。
	if err := application.OwnerController.Switch(control.DomainSettings, "snap-c0", "operator"); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：注入的 Control 无持久化目录，这里显式设置临时目录并 Save。
	application.Control.SetDir(t.TempDir())
	if err := application.OwnerController.Save(control.DomainSettings); err != nil {
		t.Fatal(err)
	}
	if !application.Control.CanWrite(control.DomainSettings) {
		t.Fatal("active+go with flag on must be writable")
	}
	if err := write(); err != nil {
		t.Fatalf("active write failed: %v", err)
	}
	if !ran {
		t.Fatal("callback must run when owner active+go with flag on")
	}

	// rollback：拒写。
	if err := application.OwnerController.Rollback(control.DomainSettings, "operator"); err != nil {
		t.Fatal(err)
	}
	if application.Control.CanWrite(control.DomainSettings) {
		t.Fatal("rolled-back owner must not be writable")
	}
	ran = false
	if err := write(); err == nil {
		t.Fatal("rollback owner must reject writes")
	}
	if ran {
		t.Fatal("callback must not run after rollback")
	}

	// active+go 但 flag 关：仍拒写（双门控）。
	if err := application.OwnerController.Reset(control.DomainSettings, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Switch(control.DomainSettings, "snap-c1", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainSettings); err != nil {
		t.Fatal(err)
	}
	flags[control.DomainSettings] = false
	if application.Control.CanWrite(control.DomainSettings) {
		t.Fatal("flag-off active owner must not be writable")
	}
	ran = false
	if err := write(); err == nil {
		t.Fatal("flag-off active owner must reject writes")
	}
	if ran {
		t.Fatal("callback must not run when flag off")
	}
}

func TestNewOwnerDirBadStateFailClosed(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, control.DomainSettings+".json"), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		OwnerDir:   dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	ds := application.Control.DomainStatus(control.DomainSettings)
	if ds.State != state.StateInactive || ds.Owner != state.OwnerPython || ds.CanWrite {
		t.Fatalf("corrupt owner must stay inactive/python read-only, got %s/%s canWrite=%v", ds.State, ds.Owner, ds.CanWrite)
	}
	if ds.Degraded == "" {
		t.Fatal("corrupt owner must be observable via degraded status")
	}
}

func TestNewDoesNotCreateOwnerStateFilesByDefault(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Control == nil {
		t.Fatal("control plane must be wired")
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "go_migrate", "owners")); !os.IsNotExist(statErr) {
		t.Fatal("default startup must not create the owner state directory")
	}
}

func TestNewWiresProxyRegistryLoadedFromConfig(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{
		"auth-key": "local-dev-key",
		"proxy_profiles": [{"id": "office", "proxy": "http://user:pass@office:8080"}],
		"proxy_groups": [{"id": "east", "nodes": [{"id": "n1", "url": "http://east:1080"}]}],
		"account_groups": [{"id": "sales", "proxy": "group:east"}],
		"proxy": "http://default:9090",
		"fallback_proxy": "group:east",
		"proxy_runtime": {"enabled": true, "egress_mode": "single_proxy", "proxy_url": "http://runtime:7000"}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		Listen:     "127.0.0.1:0",
		DataDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Proxy == nil {
		t.Fatal("proxy registry must be wired")
	}
	if got := application.Proxy.DefaultReference(); got != "http://default:9090" {
		t.Fatalf("default ref = %q", got)
	}
	if got := application.Proxy.FallbackReference(); got != "group:east" {
		t.Fatalf("fallback ref = %q", got)
	}
	profiles := application.Proxy.NamedProfiles()
	if len(profiles) != 1 || profiles[0].ID != "office" || !strings.Contains(profiles[0].Proxy, "user:pass") {
		t.Fatalf("profiles = %#v", profiles)
	}
	groups := application.Proxy.Groups()
	if len(groups) != 1 || groups[0].ID != "east" || len(groups[0].Nodes) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	runtime := application.Proxy.Runtime()
	if !runtime.Enabled || runtime.EgressMode != proxy.EgressModeSingleProxy {
		t.Fatalf("runtime = %+v", runtime)
	}

	// /api/proxy 读到同一 registry 的脱敏投影。
	req := httptest.NewRequest(http.MethodGet, "/api/proxy", nil)
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/proxy = %d %s", rec.Code, rec.Body.String())
	}
	text := rec.Body.String()
	if strings.Contains(text, "user:pass") {
		t.Fatalf("/api/proxy leaked raw secret: %s", text)
	}
	if !strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("/api/proxy expected masked urls: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["fallback_ref"] != "group:east" {
		t.Fatalf("fallback_ref projection = %#v", payload["fallback_ref"])
	}
	if payload["default_ref"] == "" {
		t.Fatalf("default_ref projection missing: %s", text)
	}
}

func TestNewInjectsSameProxyRegistryIntoHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := proxy.NewGroupRegistry()
	if _, err := injected.UpsertNamedProfile(proxy.NamedProfile{ID: "office", Proxy: "http://office:8080"}); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Proxy:      injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Proxy != injected {
		t.Fatal("injected proxy registry was replaced")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.Proxy != injected {
		t.Fatal("httpapi server must receive the same proxy registry instance")
	}
}

func TestNewProxyRegistryDefaultFlagOffAndNoSideEffects(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := filepath.Join(t.TempDir(), "data")
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{
		"auth-key": "local-dev-key",
		"proxy_profiles": [{"id": "office", "proxy": "http://office:8080"}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 默认 flag 关闭：proxy 域 owner 不允许 Go 写入。
	if application.Control.CanWrite(control.DomainProxy) {
		t.Fatal("proxy domain must be read-only by default")
	}
	ds := application.Control.DomainStatus(control.DomainProxy)
	if ds.FlagEnabled || ds.CanWrite {
		t.Fatalf("proxy domain status = %+v", ds)
	}

	// 装载不写盘：config.json 内容/目录不变化，data 目录不被创建。
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(string(before), string(after)) {
		t.Fatal("proxy config loading must not modify config.json")
	}
	if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
		t.Fatal("proxy config loading must not create the data directory")
	}

	// registry 已装载且可通过只读 API 观察。
	req := httptest.NewRequest(http.MethodGet, "/api/proxy/profiles", nil)
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/proxy/profiles = %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Profiles) != 1 || payload.Profiles[0]["id"] != "office" {
		t.Fatalf("profiles = %#v", payload.Profiles)
	}
}

func TestNewWiresAuthUsersRepositorySharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AuthUsers == nil {
		t.Fatal("JSON backend must assemble an auth users repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.AuthUsers != application.AuthUsers {
		t.Fatal("httpapi server must receive the same auth users repository")
	}
}

func TestNewInjectedJSONStorageUsesReaderAuthKeysPath(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	readerDir := t.TempDir()
	wrongDir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: readerDir})
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    wrongDir,
		Listen:     "127.0.0.1:0",
		Storage:    reader,
		Control:    control.NewManager([]string{control.DomainAuthUsers}, staticControlFlags{control.DomainAuthUsers: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AuthUsers == nil {
		t.Fatal("injected JSON reader with explicit path must assemble auth users repository")
	}
	mgr := application.Control
	ctrl := application.OwnerController
	if err := ctrl.Switch(control.DomainAuthUsers, "snap-c3a-path", "operator"); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：注入的 Control 无持久化目录，这里显式设置临时目录并 Save。
	mgr.SetDir(t.TempDir())
	if err := ctrl.Save(control.DomainAuthUsers); err != nil {
		t.Fatal(err)
	}
	if mgr == nil {
		t.Fatal("control manager missing")
	}
	req := httptest.NewRequest(http.MethodPost, "/api/auth/users", strings.NewReader(`{"name":"PathCheck"}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(readerDir, "auth_keys.json")); err != nil {
		t.Fatalf("reader auth_keys path was not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wrongDir, "auth_keys.json")); !os.IsNotExist(err) {
		t.Fatalf("writer must not use opts.DataDir when Storage was injected: %v", err)
	}
}

type jsonPathlessReader struct{}

func (jsonPathlessReader) LoadAccounts() []map[string]any     { return nil }
func (jsonPathlessReader) LoadAuthKeys() []map[string]any     { return nil }
func (jsonPathlessReader) LoadChannelUsage() []map[string]any { return nil }
func (jsonPathlessReader) QueryChannelUsage(storage.UsageQuery) []map[string]any {
	return nil
}
func (jsonPathlessReader) Backend() storage.BackendInfo {
	return storage.BackendInfo{Type: storage.BackendJSON, OK: true, Status: "healthy"}
}

func TestNewJSONBackendWithoutPathLeavesAuthUsersNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AuthUsers != nil {
		t.Fatal("JSON reader without auth_keys_path must fail closed")
	}
}

func TestNewWiresAccountGroupsSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainAccounts), "true")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{
		"auth-key": "local-dev-key",
		"account_groups": [],
		"proxy_groups": [{"id":"east","nodes":[{"id":"n1","url":"http://east:1080"}]}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(`[{"access_token":"tok-a","source_type":"web","group_id":""}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups == nil {
		t.Fatal("JSON backend must assemble an account groups repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.AccountGroups != application.AccountGroups {
		t.Fatal("httpapi server must receive the same account groups repository")
	}
	if application.apiServer.Proxy != application.Proxy {
		t.Fatal("httpapi server must receive the same proxy registry")
	}
	if application.apiServer.Accounts != application.Accounts {
		t.Fatal("httpapi server must receive the same account pool")
	}
	// C6.1：生产组合根安装 FileStopProof；先写有效停止证明 marker 才允许 Go 写入。
	writeStopProofMarker(t, dataDir, control.DomainAccounts)
	if err := application.OwnerController.Switch(control.DomainAccounts, "snap-c3b", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainAccounts); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}
	// Upsert 成功后仓库原地刷新共享 Proxy registry。
	rec := do(http.MethodPost, "/api/account-groups", `{"id":"sales","name":"Sales","enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := application.Proxy.AccountGroup("sales"); !ok {
		t.Fatal("upsert must refresh the shared proxy registry")
	}
	// Bind 成功后仓库按同 generation reconcile 共享 AccountPool。
	rec = do(http.MethodPost, "/api/accounts/group", `{"access_tokens":["tok-a"],"group_id":"sales"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind = %d body=%s", rec.Code, rec.Body.String())
	}
	// 两次写（upsert+bind）各推进一次 accounts 域 generation，bind 的 pool reconcile
	// 使用 bind 时的 generation（2）；应用层能看到共享 pool 已 reconcile 到该 generation。
	if got := application.Accounts.AppliedGeneration(); got != 2 {
		t.Fatalf("shared pool applied generation = %d, want 2", got)
	}
	// 只读 GET 通过同一 registry 读到新 group。
	rec = do(http.MethodGet, "/api/account-groups", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestNewInjectedJSONStorageUsesReaderAccountsPath(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainAccounts), "true")
	readerDir := t.TempDir()
	wrongDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(readerDir, "accounts.json"), []byte(`[{"access_token":"tok-a","source_type":"web","group_id":""}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: readerDir})
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    wrongDir,
		Listen:     "127.0.0.1:0",
		Storage:    reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups == nil {
		t.Fatal("injected JSON reader with explicit accounts path must assemble account groups repository")
	}
	// C6.1：组合根自建 Control 时按 opts.DataDir 派生停止证明目录（这里是 wrongDir）；
	// 写有效 marker 才允许 Go 写入。
	writeStopProofMarker(t, wrongDir, control.DomainAccounts)
	if err := application.OwnerController.Switch(control.DomainAccounts, "snap-c3b-path", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainAccounts); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/accounts/group", strings.NewReader(`{"access_tokens":["tok-a"],"group_id":""}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(readerDir, "accounts.json")); err != nil {
		t.Fatalf("reader accounts path was not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wrongDir, "accounts.json")); !os.IsNotExist(err) {
		t.Fatalf("writer must not use opts.DataDir when Storage was injected: %v", err)
	}
}

func TestNewJSONBackendWithoutPathLeavesAccountGroupsNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups != nil {
		t.Fatal("JSON reader without accounts_path must fail closed")
	}
}

func TestNewNonJSONBackendLeavesAccountGroupsNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups != nil {
		t.Fatal("non-JSON backend must not assemble an account groups repository")
	}
}

func TestNewAccountGroupsWriteFailClosedWhenNotWired(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	// pathless JSON：仓库 nil → 503 write_not_enabled（不 panic）。
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/account-groups", strings.NewReader(`{"id":"g","name":"G"}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("pathless JSON upsert status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("pathless JSON envelope = %s", rec.Body.String())
	}
	// non-JSON：仓库 nil → 503 storage_backend_unsupported（不 panic）。
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err = New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/account-groups", strings.NewReader(`{"id":"g","name":"G"}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("non-JSON upsert status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "storage_backend_unsupported") {
		t.Fatalf("non-JSON envelope = %s", rec.Body.String())
	}
}

func TestNewNonJSONBackendLeavesAuthUsersNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AuthUsers != nil {
		t.Fatal("non-JSON backend must not assemble a JSON auth users repository")
	}
}

func TestNewPartialAccountRepositoryInjectionFailsClosed(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dataDir})
	accountsPath, _, _ := writer.Paths()
	store, err := config.Load(config.LoadOptions{Path: configPath, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	injectedGroup := accounts.NewAccountGroupRepository(store, writer, accountsPath, proxy.NewGroupRegistry(), nil)

	application, err := New(Options{
		ConfigPath:    configPath,
		DataDir:       dataDir,
		Listen:        "127.0.0.1:0",
		AccountGroups: injectedGroup,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups != injectedGroup {
		t.Fatal("composition root must preserve the injected group repository")
	}
	if application.AccountRepository != nil || application.apiServer.AccountsRepo != nil {
		t.Fatalf("partial injection must fail closed instead of creating a split domain: %T", application.AccountRepository)
	}
}

// TestNewWiresAccountsRepositorySharedWithHTTPServer：JSON 后端自动装配 C3c Accounts
// 仓库，且与 C3b Account Groups 共享唯一 AccountsDomain（pointer 级断言），HTTP 写
// 共享同一 generation。
func TestNewWiresAccountsRepositorySharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainAccounts), "true")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountRepository == nil {
		t.Fatal("JSON backend must assemble an accounts repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.AccountsRepo != application.AccountRepository {
		t.Fatal("httpapi server must receive the same accounts repository")
	}
	// C3b/C3c 共享同一 AccountsDomain（pointer 级）。
	groupRepo, okG := application.apiServer.AccountGroups.(*accounts.AccountGroupsRepository)
	accountsRepo, okA := application.apiServer.AccountsRepo.(*accounts.AccountsRepository)
	if !okG || !okA {
		t.Fatalf("unexpected concrete repo types: %T / %T", application.apiServer.AccountGroups, application.apiServer.AccountsRepo)
	}
	if groupRepo.AccountsDomain != accountsRepo.AccountsDomain {
		t.Fatal("C3b and C3c must share the exact same AccountsDomain")
	}
	if groupRepo.AccountsDomain == nil || accountsRepo.AccountsDomain == nil {
		t.Fatal("shared AccountsDomain must be wired")
	}
	// C6.1：生产组合根安装 FileStopProof；先写有效停止证明 marker 才允许 Go 写入。
	writeStopProofMarker(t, dataDir, control.DomainAccounts)

	// HTTP 级共享 generation：C3b upsert → gen1，C3c create → gen2。
	if err := application.OwnerController.Switch(control.DomainAccounts, "snap-c3c", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainAccounts); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := do(http.MethodPost, "/api/account-groups", `{"id":"sales","name":"Sales","enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodPost, "/api/accounts", `{"tokens":["tok-b"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["generation"] != float64(2) {
		t.Fatalf("shared generation = %#v", payload)
	}
	if got := application.Accounts.AppliedGeneration(); got != 2 {
		t.Fatalf("shared pool applied generation = %d, want 2", got)
	}
}

func TestNewJSONBackendWithoutPathLeavesAccountsRepoNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountRepository != nil {
		t.Fatal("JSON reader without accounts_path must fail closed")
	}
}

func TestNewNonJSONBackendLeavesAccountsRepoNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountRepository != nil {
		t.Fatal("non-JSON backend must not assemble an accounts repository")
	}
}

func TestNewAccountsWriteFailClosedWhenNotWired(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	// pathless JSON：仓库 nil → 503 write_not_enabled（不 panic）。
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(`{"tokens":["tok-a"]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("pathless JSON create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("pathless JSON envelope = %s", rec.Body.String())
	}
	// non-JSON：仓库 nil → 503 storage_backend_unsupported（不 panic）。
	t.Setenv("STORAGE_BACKEND", "postgres")
	application, err = New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(`{"tokens":["tok-a"]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("non-JSON create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "storage_backend_unsupported") {
		t.Fatalf("non-JSON envelope = %s", rec.Body.String())
	}
}

// TestNewWiresLogsRepoSharedWithHTTPServer 验证组合根按 logs.jsonl 派生路径装配 C5b
// LogsDomain，并把同一 repository 注入 HTTP server。
func TestNewWiresLogsRepoSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainLogs), "true")
	dataDir := t.TempDir()
	logsPath := filepath.Join(dataDir, "logs.jsonl")
	if err := os.WriteFile(logsPath, []byte("{\"id\":\"a\",\"type\":\"call\"}\n{\"id\":\"b\",\"type\":\"call\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{ConfigPath: t.TempDir() + "/missing.json", DataDir: dataDir, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if application.LogsRepo == nil {
		t.Fatal("JSON backend must assemble a logs repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.LogsRepo != application.LogsRepo {
		t.Fatal("httpapi server must receive the same logs repository")
	}
	// 默认 owner inactive/python：未切换前删除被拒且不写文件。
	req := httptest.NewRequest(http.MethodPost, "/api/logs/delete", strings.NewReader(`{"ids":["a"]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("default owner status = %d body=%s", rec.Code, rec.Body.String())
	}
	// 切换 active+go（flag 已开）后删除真实命中 logs.jsonl。
	writeStopProofMarker(t, dataDir, control.DomainLogs)
	if err := application.OwnerController.Switch(control.DomainLogs, "snap-c5b-app", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainLogs); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/logs/delete", strings.NewReader(`{"ids":["a"]}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("active delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{\"id\":\"b\",\"type\":\"call\"}\n" {
		t.Fatalf("logs.jsonl after delete = %q", raw)
	}
	if _, err := os.Stat(logsPath + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// TestNewLogsRepoInjectionAndDefaultNoSideEffects 验证显式注入 LogsRepo 被保留并共享，
// 且默认启动不创建/修改 logs.jsonl。
func TestNewLogsRepoInjectionAndDefaultNoSideEffects(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := &logsRepoStub{}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		LogsRepo:   injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.LogsRepo != injected || application.apiServer.LogsRepo != injected {
		t.Fatal("explicit LogsRepo must be preserved and shared")
	}

	// 默认启动不创建 logs.jsonl 或 data 目录。
	dataDir := t.TempDir()
	application, err = New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "logs.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("startup created logs.jsonl: %v", err)
	}
}

type logsRepoStub struct{}

func (*logsRepoStub) Generation() uint64 { return 0 }
func (*logsRepoStub) Delete(context.Context, []string, logs.WriteMeta, logs.Actor) (logs.DeleteResult, error) {
	return logs.DeleteResult{}, nil
}

// usageRepoStub 是 C5c usage 写域的显式注入桩。
type usageRepoStub struct{}

func (*usageRepoStub) Generation() uint64 { return 0 }
func (*usageRepoStub) Append(context.Context, usage.Entry, usage.WriteMeta, usage.Actor) (usage.AppendResult, error) {
	return usage.AppendResult{}, nil
}
func (*usageRepoStub) RunRetention(context.Context, int, usage.WriteMeta, usage.Actor) (usage.RetentionResult, error) {
	return usage.RetentionResult{}, nil
}
func (*usageRepoStub) Query(context.Context, storage.UsageQuery) ([]map[string]any, error) {
	return []map[string]any{}, nil
}

// TestNewWiresUsageRepoSharedWithHTTPServer 验证组合根按 JSON reader 暴露的
// channel_usage_path 装配 C5c UsageDomain，并把同一 repository 注入 HTTP server；
// 默认 owner inactive/python 时 append 被拒且不写文件，切换 active+go（flag 开）后
// append 真实命中 channel_usage.json。
func TestNewWiresUsageRepoSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainUsage), "true")
	dataDir := t.TempDir()
	usagePath := filepath.Join(dataDir, "channel_usage.json")
	application, err := New(Options{ConfigPath: t.TempDir() + "/missing.json", DataDir: dataDir, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if application.UsageRepo == nil {
		t.Fatal("JSON backend must assemble a usage repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.UsageRepo != application.UsageRepo {
		t.Fatal("httpapi server must receive the same usage repository")
	}
	// 默认 owner inactive/python：append 被拒且不创建文件。
	req := httptest.NewRequest(http.MethodPost, "/api/usage/append",
		strings.NewReader(`{"trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("default owner status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, statErr := os.Stat(usagePath); !os.IsNotExist(statErr) {
		t.Fatal("rejected append created channel_usage.json")
	}
	// 切换 active+go（flag 已开）后 append 真实命中 channel_usage.json。
	writeStopProofMarker(t, dataDir, control.DomainUsage)
	if err := application.OwnerController.Switch(control.DomainUsage, "snap-c5c-app", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainUsage); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/usage/append",
		strings.NewReader(`{"id":"app-1","trace_id":"t","channel":"c","account_id":"a","action":"chat","result":"success"}`))
	req.Header.Set("Authorization", "Bearer local-dev-key")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("active append status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"id": "app-1"`) {
		t.Fatalf("channel_usage.json after append = %q", raw)
	}
	if _, err := os.Stat(usagePath + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// TestNewUsageRepoInjectionAndDefaultNoSideEffects 验证显式注入 UsageRepo 被保留并共享，
// 且默认启动不创建/修改 channel_usage.json。
func TestNewUsageRepoInjectionAndDefaultNoSideEffects(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := &usageRepoStub{}
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		UsageRepo:  injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.UsageRepo != injected || application.apiServer.UsageRepo != injected {
		t.Fatal("explicit UsageRepo must be preserved and shared")
	}

	// 默认启动不创建 channel_usage.json 或 data 目录。
	dataDir := t.TempDir()
	application, err = New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "channel_usage.json")); !os.IsNotExist(err) {
		t.Fatalf("startup created channel_usage.json: %v", err)
	}
}

// TestNewJSONBackendWithoutPathLeavesUsageRepoNil 验证 JSON reader 未暴露
// channel_usage_path 时组合根不装配 UsageRepo（写路由 fail-closed 503），避免读写
// 静默分叉。
func TestNewJSONBackendWithoutPathLeavesUsageRepoNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Storage:    &jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.UsageRepo != nil {
		t.Fatal("reader without channel_usage_path must leave UsageRepo nil")
	}
	if application.apiServer.UsageRepo != nil {
		t.Fatal("http server must receive nil UsageRepo when not assembled")
	}
}

// appLeaseClock 是 app 级租约测试的固定时钟（相对真实 now 足够久远，保证加载即过期）。
type appLeaseClock struct{ now time.Time }

func (c *appLeaseClock) Now() time.Time { return c.now }

// TestNewExpiredLeaseOnRestartFailClosedAndRenewalRestores 端到端验证 C6.1 租约 gate：
// 重启加载过期租约的 active+go owner 时 CanWrite 为假、HTTP 写仍映射 503 write_not_enabled；
// 显式 RenewLease 恢复写权且数据域 generation 不变，HTTP 写恢复 200。
func TestNewExpiredLeaseOnRestartFailClosedAndRenewalRestores(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainSettings), "true")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key","base_url":"http://old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 用久远时钟 + TTL 构造 active+go 快照，保存到默认 owner 目录；真实 now 加载时
	// lease_expires_at 早已过期，属合法 fail-closed 重启状态。
	ownerDir := filepath.Join(dataDir, "go_migrate", "owners")
	clock := &appLeaseClock{now: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
	owner := state.NewWriterOwner(control.DomainSettings)
	owner.SetLeaseTTL(time.Hour)
	owner.SetNow(clock.Now)
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-lease-app"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Save(filepath.Join(ownerDir, control.DomainSettings+".json")); err != nil {
		t.Fatal(err)
	}
	// C6.1：生产组合根安装 FileStopProof；需有有效停止证明 marker，租约才是唯一否决项。
	writeStopProofMarker(t, dataDir, control.DomainSettings)

	application, err := New(Options{ConfigPath: configPath, DataDir: dataDir, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	ds := application.Control.DomainStatus(control.DomainSettings)
	if ds.State != state.StateActive || ds.Owner != state.OwnerGo {
		t.Fatalf("restored owner = %s/%s", ds.State, ds.Owner)
	}
	if ds.CanWrite || !ds.LeaseExpired {
		t.Fatalf("expired lease on restart must fail-closed deny write: canWrite=%v expired=%v", ds.CanWrite, ds.LeaseExpired)
	}
	if application.Control.CanWrite(control.DomainSettings) {
		t.Fatal("manager CanWrite must deny on expired restart lease")
	}

	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := do(http.MethodPost, "/api/settings", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("expired lease write status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "http://new") {
		t.Fatal("expired lease write must not modify config.json")
	}

	// 显式续期：恢复写权但数据域 generation 不变，HTTP 写恢复 200。
	gen := ds.Generation
	if err := application.OwnerController.RenewLease(control.DomainSettings, "operator"); err != nil {
		t.Fatalf("renew lease on restarted app failed: %v", err)
	}
	ds = application.Control.DomainStatus(control.DomainSettings)
	if !ds.CanWrite || ds.LeaseExpired {
		t.Fatalf("renewal must restore write right: canWrite=%v expired=%v", ds.CanWrite, ds.LeaseExpired)
	}
	if ds.Generation != gen {
		t.Fatalf("renewal must not advance generation: %d -> %d", gen, ds.Generation)
	}
	rec = do(http.MethodPost, "/api/settings", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("post-renewal write status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "http://new") {
		t.Fatalf("post-renewal write must modify config.json: %s", raw)
	}
}

// TestNewProductionInstallsFileStopProof 验证生产组合根（opts.Control 为 nil）必须
// 安装 *control.FileStopProof，默认目录为 <DataDir>/go_migrate/python_stopped，且
// 安装不创建目录/文件；注入 opts.Control 时组合根不改动其停止证明。
func TestNewProductionInstallsFileStopProof(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.StopProof == nil || application.Control.StopProof() == nil {
		t.Fatal("production composition root must install a FileStopProof")
	}
	proof, ok := application.Control.StopProof().(*control.FileStopProof)
	if !ok {
		t.Fatalf("production StopProof = %T, want *control.FileStopProof", application.Control.StopProof())
	}
	wantDir := filepath.Join(dataDir, "go_migrate", "python_stopped")
	if proof.Dir() != wantDir {
		t.Fatalf("stop proof dir = %q, want %q", proof.Dir(), wantDir)
	}
	// 安装不创建目录/文件（marker 只读校验）。
	if _, statErr := os.Stat(wantDir); !os.IsNotExist(statErr) {
		t.Fatal("installing FileStopProof must not create the marker directory")
	}
	// 注入 opts.Control 时组合根不改动其停止证明（permissive）。
	injected := control.NewManager(control.DefaultDomains, nil)
	application2, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Control:    injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application2.Control.StopProof() != nil {
		t.Fatal("injected Control must keep its own (nil) StopProof")
	}
	if application2.StopProof != nil {
		t.Fatal("injected Control app must not synthesize a StopProof")
	}
}

// TestNewStopProofGateDeniesAndAllowsSettingsWrite 端到端验证 C6.1 部署 gate：
// 无 marker 时 active+go + flag 仍拒写且无副作用；写入有效 marker 后才允许写。
func TestNewStopProofGateDeniesAndAllowsSettingsWrite(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainSettings), "true")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key","base_url":"http://old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{ConfigPath: configPath, DataDir: dataDir, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 无 marker：active+go + flag 仍拒写，config.json 不变化、不创建 marker 目录。
	if err := application.OwnerController.Switch(control.DomainSettings, "snap-c61-no", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainSettings); err != nil {
		t.Fatal(err)
	}
	if application.Control.CanWrite(control.DomainSettings) {
		t.Fatal("active+go+flag without stop proof must not be writable")
	}
	if got := application.Control.DomainStatus(control.DomainSettings).StopProof; got != control.StopProofMissing {
		t.Fatalf("stop_proof status = %q, want missing", got)
	}
	rec := do(http.MethodPost, "/api/settings", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("no-marker status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "http://new") {
		t.Fatal("denied write must not modify config.json")
	}
	proofDir := filepath.Join(dataDir, "go_migrate", "python_stopped")
	if _, statErr := os.Stat(proofDir); !os.IsNotExist(statErr) {
		t.Fatal("denied write must not create the stop proof directory")
	}

	// 有效 marker：允许写（临时路径）。
	writeStopProofMarker(t, dataDir, control.DomainSettings)
	if !application.Control.CanWrite(control.DomainSettings) {
		t.Fatal("valid marker must allow CanWrite")
	}
	rec = do(http.MethodPost, "/api/settings", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid-marker status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "http://new") {
		t.Fatalf("valid-marker write must modify config.json: %s", raw)
	}
}

// TestNewProductionInstallsFileProcessLock 验证生产组合根（opts.Control 为 nil）必须
// 安装 *control.FileProcessLock，默认目录为 <DataDir>/go_migrate/process_locks，且
// 安装不创建目录；注入 opts.Control 时组合根不改动其跨进程锁。
func TestNewProductionInstallsFileProcessLock(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.ProcessLock == nil || application.Control.ProcessLock() == nil {
		t.Fatal("production composition root must install a FileProcessLock")
	}
	pl, ok := application.Control.ProcessLock().(*control.FileProcessLock)
	if !ok {
		t.Fatalf("production ProcessLock = %T, want *control.FileProcessLock", application.Control.ProcessLock())
	}
	wantDir := filepath.Join(dataDir, "go_migrate", "process_locks")
	if pl.Dir() != wantDir {
		t.Fatalf("process lock dir = %q, want %q", pl.Dir(), wantDir)
	}
	// 安装不创建目录（锁只在写 gate 通过后按域创建/清理）。
	if _, statErr := os.Stat(wantDir); !os.IsNotExist(statErr) {
		t.Fatal("installing FileProcessLock must not create the lock root directory")
	}
	// 注入 opts.Control 时组合根不改动其跨进程锁（nil → permissive）。
	injected := control.NewManager(control.DefaultDomains, nil)
	application2, err := New(Options{
		ConfigPath: t.TempDir() + "/missing.json",
		Listen:     "127.0.0.1:0",
		Control:    injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application2.Control.ProcessLock() != nil {
		t.Fatal("injected Control must keep its own (nil) ProcessLock")
	}
	if application2.ProcessLock != nil {
		t.Fatal("injected Control app must not synthesize a ProcessLock")
	}
}

// TestNewProcessLockSecondWriterRejectsSettingsWrite 端到端验证 C6 跨进程排他锁：
// 第二个 writer（同一锁根目录的另一个 FileProcessLock 实例）持有 settings 锁时，
// HTTP 写被拒 503 write_not_enabled 且 config.json 不变；释放锁后重试成功。
func TestNewProcessLockSecondWriterRejectsSettingsWrite(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	t.Setenv(config.GoWriteEnvPrefix+strings.ToUpper(control.DomainSettings), "true")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key","base_url":"http://old"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(dataDir, "go_migrate", "process_locks")
	appLock := control.NewFileProcessLock(lockDir)
	appLock.SetTimeout(80 * time.Millisecond)
	appLock.SetPoll(5 * time.Millisecond)
	application, err := New(Options{
		ConfigPath:  configPath,
		DataDir:     dataDir,
		Listen:      "127.0.0.1:0",
		ProcessLock: appLock,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeStopProofMarker(t, dataDir, control.DomainSettings)
	if err := application.OwnerController.Switch(control.DomainSettings, "snap-lock", "operator"); err != nil {
		t.Fatal(err)
	}
	if err := application.OwnerController.Save(control.DomainSettings); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-dev-key")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 第二 writer 持有 settings 锁 → 写被拒 503，config.json 不变化。
	external := control.NewFileProcessLock(lockDir)
	external.SetTimeout(200 * time.Millisecond)
	external.SetPoll(5 * time.Millisecond)
	release, err := external.Acquire(context.Background(), control.DomainSettings)
	if err != nil {
		t.Fatalf("external lock acquire failed: %v", err)
	}
	rec := do(http.MethodPost, "/api/settings", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("second-writer status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "http://new") {
		t.Fatal("denied write must not modify config.json")
	}
	release()

	// 进程锁释放后可重试成功。
	rec = do(http.MethodPost, "/api/settings", `{"base_url":"http://new"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "http://new") {
		t.Fatalf("retry write must modify config.json: %s", raw)
	}
}

// waitAppStatus 轮询 Manager 直到任务进入终态。
func waitAppStatus(t *testing.T, mgr *tasks.Manager, id string, want tasks.Status) {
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
