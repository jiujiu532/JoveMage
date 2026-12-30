//go:build dbintegration

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// TestP7StorageMatrix 每次只跑一格；外库由 CI 为该格独立提供，测试本身不清表、不删库。
func TestP7StorageMatrix(t *testing.T) {
	backend := os.Getenv("JOVEMAGE_TEST_BACKEND")
	mode := os.Getenv("JOVEMAGE_TEST_MODE")
	switch backend {
	case storage.BackendSQLite, storage.BackendMySQL, storage.BackendPostgres:
	default:
		t.Fatal("JOVEMAGE_TEST_BACKEND must be sqlite, mysql or postgres")
	}
	switch mode {
	case config.ImageStorageModeLocal, config.ImageStorageModeWebDAV, config.ImageStorageModeBoth:
	default:
		t.Fatal("JOVEMAGE_TEST_MODE must be local, webdav or both")
	}
	t.Run(backend+"/"+mode, func(t *testing.T) {
		runP7StorageCell(t, p7MatrixDatabase(t, backend), mode)
	})
}

// 网页首装只提交结构化参数，DSN 仅用于与 CI 分配的回环专库逐项交叉校验。
func p7MatrixDatabase(t *testing.T, backend string) storage.StructuredDBInput {
	t.Helper()
	if backend == storage.BackendSQLite {
		return storage.StructuredDBInput{Backend: backend}
	}
	p7db.Require(t, backend, true)
	prefix := "JOVEMAGE_TEST_MYSQL_"
	if backend == storage.BackendPostgres {
		prefix = "JOVEMAGE_TEST_PG_"
	}
	port, _ := strconv.Atoi(os.Getenv(prefix + "PORT")) // Require 已验证固定端口。
	db := storage.StructuredDBInput{
		Backend: backend, Host: os.Getenv(prefix + "HOST"), Port: port,
		Database: os.Getenv(prefix + "DB"), Username: os.Getenv(prefix + "USER"),
		Password: os.Getenv(prefix + "PASS"), TLSMode: os.Getenv(prefix + "TLS"),
	}
	return db
}

func runP7StorageCell(t *testing.T, database storage.StructuredDBInput, mode string) {
	root := t.TempDir()
	dav := testkit.NewMockWebDAV(t)
	dav.SetAuth("matrix", "dav-test-password")
	payload := makeP4TestPNG(t, 24, 140, 220, 64, 48)
	exec := &p4StaticExecutor{payload: payload}
	opts := Options{
		ConfigPath: filepath.Join(root, "config.json"), DataDir: filepath.Join(root, "data"),
		Env: testkit.CleanEnv(nil), Listen: "127.0.0.1:0",
		ImageExecutor: exec, WiredChannels: map[string]bool{"chatgpt:web": true},
		Transport: transport.RoundTripFunc(func(context.Context, transport.Request) (transport.Response, error) {
			t.Error("unexpected external transport request")
			return transport.Response{}, errors.New("external transport disabled")
		}),
	}
	open := func() *App {
		t.Helper()
		a, err := New(opts)
		if err != nil {
			t.Fatalf("open %s app: %v", database.Backend, err)
		}
		t.Cleanup(func() {
			if err := a.Close(); err != nil {
				t.Errorf("close app: %v", err)
			}
		})
		return a
	}
	a := open()
	if a.SQLStore != nil {
		t.Fatal("fresh directory should require setup")
	}
	const pass = "p7-storage-admin-password"
	body, err := json.Marshal(map[string]any{"admin_password": pass, "confirm_password": pass, "database": database})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://console.test/auth/setup", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://console.test")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || a.SQLStore == nil || a.SQLStore.InstanceID() == "" {
		t.Fatalf("web setup did not activate SQL: HTTP %d", rec.Code)
	}
	instance := a.SQLStore.InstanceID()
	admin := loginP6Admin(t, a.Handler(), pass)
	settings, err := json.Marshal(map[string]any{"image_storage": map[string]any{
		"enabled": mode != config.ImageStorageModeLocal, "mode": mode, "default_node_id": "matrix",
		"nodes": []map[string]any{{"id": "matrix", "name": "Matrix", "url": dav.URL(), "root_path": "p7",
			"username": "matrix", "password": "dav-test-password", "enabled": true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if rec := admin.do(a.Handler(), http.MethodPost, "/api/settings", string(settings)); rec.Code != http.StatusOK {
		t.Fatalf("configure %s: HTTP %d", mode, rec.Code)
	}
	if rec := admin.do(a.Handler(), http.MethodPost, "/api/accounts", `{"accounts":[{"access_token":"matrix-test-only","source_type":"chatgpt","status":"正常"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("add test account: HTTP %d", rec.Code)
	}
	ownerID, owner := createP6APIKey(t, a.Handler(), admin, "matrix-owner")
	_, other := createP6APIKey(t, a.Handler(), admin, "matrix-other")

	check := func(a *App, rel string) string {
		t.Helper()
		s := a.SQLStore
		if s == nil || s.BackendName() != database.Backend || s.InstanceID() != instance || s.SchemaVersion() != storage.CurrentSchemaVersion || !s.BusinessStorageReady() {
			t.Fatal("unexpected database, instance, schema or readiness")
		}
		if a.Config.ImageStorageMode() != mode || a.MediaSync == nil || a.ReplicaManager == nil {
			t.Fatal("configured media storage is not active")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if _, err := a.MediaSync.DrainAllDue(ctx); err != nil {
			t.Fatalf("drain media sync: %v", err)
		}
		item := p7MatrixOnlyRow[storage.GalleryItemRow](t, s)
		local, remote := mode != config.ImageStorageModeWebDAV, mode != config.ImageStorageModeLocal
		if item.Rel != rel || item.OwnerKeyID != ownerID || item.TaskID == "" || item.StorageMode != mode ||
			item.LocalAvailable != local || item.WebDAVAvailable != remote || item.StagingAvailable ||
			(item.FirstVerifiedAtS != nil) != remote || (remote && item.WebDAVNodeID != "matrix") {
			t.Fatal("unexpected gallery ownership or replica state")
		}
		if a.ReplicaManager.Staging().Exists(rel) || a.Media.Blobs.Exists(rel) != local {
			t.Fatal("unexpected staging or local file")
		}
		if local {
			if data, err := a.Media.Blobs.Get(rel); err != nil || !bytes.Equal(data, payload) {
				t.Fatal("local original missing or changed")
			}
		}
		if remote {
			data, ok := dav.ObjectBytes("p7/" + rel)
			if !ok || !bytes.Equal(data, payload) || dav.PutCount() != 1 {
				t.Fatalf("expected one intact WebDAV original, puts=%d", dav.PutCount())
			}
		} else if dav.RequestCount() != 0 {
			t.Fatal("local mode unexpectedly contacted WebDAV")
		}
		fetch := func(key string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "http://console.test/images/"+rel, nil)
			req.Header.Set("Authorization", "Bearer "+key)
			rec := httptest.NewRecorder()
			a.Handler().ServeHTTP(rec, req)
			return rec
		}
		before := dav.RequestCount()
		if rec := fetch(other); rec.Code != http.StatusNotFound || bytes.Contains(rec.Body.Bytes(), payload) || dav.RequestCount() != before {
			t.Fatalf("cross-key read: HTTP %d, WebDAV requests=%d", rec.Code, dav.RequestCount()-before)
		}
		gets := dav.GetCount()
		if rec := fetch(owner); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
			t.Fatalf("owner read: HTTP %d, bytes=%d", rec.Code, rec.Body.Len())
		}
		if (local && dav.RequestCount() != before) || (!local && dav.GetCount() == gets) {
			t.Fatal("owner read did not use the expected replica")
		}
		task := p7MatrixOnlyRow[storage.ImageTaskRow](t, s)
		fact := p7MatrixOnlyRow[storage.DedupFactRow](t, s)
		usage := p7MatrixOnlyRow[storage.ChannelUsageRow](t, s)
		if exec.calls.Load() != 1 || task.TaskID != item.TaskID || task.CallerID != ownerID || task.Status != "succeeded" ||
			task.SucceededCount != 1 || !task.UsageRecorded || task.IdempotencyKey != "matrix-request" {
			t.Fatalf("expected one successful owner task, executor calls=%d", exec.calls.Load())
		}
		if fact.TaskID != task.TaskID || fact.CallerID != ownerID || !fact.UsageSettled || fact.SettleKey != "img-"+task.TaskID ||
			fact.IdempotencyKey != task.IdempotencyKey || fact.ScopeHash == nil || task.ScopeHash == nil || *fact.ScopeHash != *task.ScopeHash {
			t.Fatal("settled deduplication fact does not match task")
		}
		if usage.EntryID != fact.SettleKey || usage.APIKeyID != ownerID || usage.Result != "success" || usage.IsAggregate || usage.QuotaCost != 1 {
			t.Fatal("expected one linked usage entry for one image")
		}
		return task.TaskID
	}

	rel := p7MatrixGenerate(t, a.Handler(), owner)
	taskID := check(a, rel)
	if err := a.Close(); err != nil {
		t.Fatalf("close before restart: %v", err)
	}
	a = open()
	// 先验证重启后直接可读，再重放，避免重放意外重建丢失的状态却让测试通过。
	if check(a, rel) != taskID {
		t.Fatal("restart changed task identity")
	}
	if p7MatrixGenerate(t, a.Handler(), owner) != rel {
		t.Fatal("replay returned a different original")
	}
	if check(a, rel) != taskID {
		t.Fatal("replay changed task identity")
	}
}

func p7MatrixGenerate(t *testing.T, h http.Handler, key string) string {
	t.Helper()
	const body = `{"model":"gpt-image-2.6","prompt":"matrix image","n":1,"response_format":"url"}`
	req := httptest.NewRequest(http.MethodPost, "http://console.test/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "matrix-request")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Data) != 1 {
		t.Fatalf("expected one generated image: HTTP %d", rec.Code)
	}
	_, rel, ok := strings.Cut(out.Data[0].URL, "/images/")
	if !ok || rel == "" {
		t.Fatal("missing original image URL")
	}
	return rel
}

func p7MatrixOnlyRow[T any](t *testing.T, s *storage.SQLStore) T {
	t.Helper()
	var rows []T
	if err := s.DB().Limit(2).Find(&rows).Error; err != nil || len(rows) != 1 {
		t.Fatalf("expected exactly one %T, got %d rows: %v", *new(T), len(rows), err)
	}
	return rows[0]
}
