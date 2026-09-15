package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// newImageTaskTestServer 装配一个激活 DomainImageTasks owner 的测试服务器，返回
// handler 与可断言状态的引用。默认 admin 仅用 auth-key；storageReader 为 nil 时
// 使用空 Memory。
func newImageTaskTestServer(t *testing.T, storageReader storage.Reader) (http.Handler, *media.ImageTaskDomain, *tasks.Manager, *media.MemoryCatalog, *media.LocalBlobStore) {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	ctrl := control.NewManager([]string{control.DomainImageTasks}, controlFlags{control.DomainImageTasks: true})
	if err := control.NewController(ctrl, nil).Switch(control.DomainImageTasks, "image-task-http", "test"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, ctrl, control.DomainImageTasks)
	mgr := tasks.NewManager()
	blobs, err := media.NewLocalBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	catalog := media.NewMemoryCatalog()
	domain := media.NewImageTaskDomain(ctrl, mgr, &media.FakeImageProvider{Size: 512}, blobs, catalog)
	if storageReader == nil {
		storageReader = storage.Memory{}
	}
	handler := NewWithOptions(Options{
		Config:     store,
		Logger:     observability.NewLogger(nil),
		Calls:      observability.NewCallRecorder(),
		Storage:    storageReader,
		Control:    ctrl,
		Tasks:      mgr,
		ImageTasks: domain,
	})
	return handler, domain, mgr, catalog, blobs
}

func postImageTaskGeneration(t *testing.T, handler http.Handler, body map[string]any, authKey string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/image-tasks/generations", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if authKey != "" {
		req.Header.Set("Authorization", "Bearer "+authKey)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestAPIImageTaskSubmitRegularUserAllowed(t *testing.T) {
	userStore := storage.Memory{AuthKeys: []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true},
	}}
	handler, _, _, _, _ := newImageTaskTestServer(t, userStore)

	rec := postImageTaskGeneration(t, handler, map[string]any{
		"client_task_id": "gen-user-1", "prompt": "a red cat", "model": "gpt-image-2", "n": 1,
	}, "sk-user-live")
	if rec.Code != http.StatusOK {
		t.Fatalf("user submit status = %d %s", rec.Code, rec.Body.String())
	}
	item := decodeBody(t, rec)
	if item["id"] != "gen-user-1" {
		t.Fatalf("item = %#v", item)
	}
	if item["status"] != "queued" && item["status"] != "running" {
		t.Fatalf("status = %v", item["status"])
	}
}

func TestAPIImageTaskSubmitRequiresIdentity(t *testing.T) {
	handler, _, _, _, _ := newImageTaskTestServer(t, nil)

	rec := postImageTaskGeneration(t, handler, map[string]any{"client_task_id": "x", "prompt": "p"}, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIImageTaskNilDomainReturns503(t *testing.T) {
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

	rec := postImageTaskGeneration(t, handler, map[string]any{"client_task_id": "x", "prompt": "p"}, "test-auth")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil domain submit status = %d %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/image-tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil domain list status = %d %s", rec2.Code, rec2.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/image-tasks/quota", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req)
	if rec3.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil domain quota status = %d %s", rec3.Code, rec3.Body.String())
	}
}

func TestAPIImageTaskClosedLoopWritesBlobAndCatalog(t *testing.T) {
	handler, _, _, catalog, blobs := newImageTaskTestServer(t, nil)

	rec := postImageTaskGeneration(t, handler, map[string]any{
		"client_task_id": "loop-1", "prompt": "a dog", "model": "gpt-image-2", "n": 2,
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit status = %d %s", rec.Code, rec.Body.String())
	}

	item := pollImageTaskStatus(t, handler, "loop-1", "test-auth")
	if item["status"] != "success" {
		t.Fatalf("final status = %v", item["status"])
	}
	data, _ := item["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("data = %#v", data)
	}
	entries := catalog.All()
	if len(entries) != 2 {
		t.Fatalf("catalog entries = %d", len(entries))
	}
	for _, entry := range entries {
		if !blobs.Exists(entry.Rel) {
			t.Fatalf("blob missing at %q", entry.Rel)
		}
	}
}

func TestAPIImageTaskIdempotentAndConflict(t *testing.T) {
	handler, _, _, _, _ := newImageTaskTestServer(t, nil)

	body := map[string]any{"client_task_id": "idem-http", "prompt": "cat", "n": 1}
	first := postImageTaskGeneration(t, handler, body, "test-auth")
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d %s", first.Code, first.Body.String())
	}
	firstID := decodeBody(t, first)["id"]
	pollImageTaskStatus(t, handler, "idem-http", "test-auth")

	second := postImageTaskGeneration(t, handler, body, "test-auth")
	if second.Code != http.StatusOK {
		t.Fatalf("retry = %d %s", second.Code, second.Body.String())
	}
	if got := decodeBody(t, second)["id"]; got != firstID {
		t.Fatalf("idempotent retry got %v want %v", got, firstID)
	}

	conflict := postImageTaskGeneration(t, handler, map[string]any{"client_task_id": "idem-http", "prompt": "dog", "n": 1}, "test-auth")
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d %s", conflict.Code, conflict.Body.String())
	}
	detail := decodeBody(t, conflict)
	if _, ok := detail["detail"]; !ok {
		t.Fatalf("conflict envelope = %#v", detail)
	}
}

func TestAPIImageTaskOwnerIsolationHTTP(t *testing.T) {
	userStore := storage.Memory{AuthKeys: []map[string]any{
		{"id": "user-a", "name": "A", "role": "user", "key_hash": auth.HashKey("sk-user-a"), "enabled": true},
		{"id": "user-b", "name": "B", "role": "user", "key_hash": auth.HashKey("sk-user-b"), "enabled": true},
	}}
	handler, _, _, _, _ := newImageTaskTestServer(t, userStore)

	body := map[string]any{"client_task_id": "shared-key", "prompt": "shared", "n": 1}
	if rec := postImageTaskGeneration(t, handler, body, "sk-user-a"); rec.Code != http.StatusOK {
		t.Fatalf("A submit = %d %s", rec.Code, rec.Body.String())
	}
	pollImageTaskStatus(t, handler, "shared-key", "sk-user-a")
	if rec := postImageTaskGeneration(t, handler, body, "sk-user-b"); rec.Code != http.StatusOK {
		t.Fatalf("B submit = %d %s", rec.Code, rec.Body.String())
	}
	pollImageTaskStatus(t, handler, "shared-key", "sk-user-b")

	// A 与 B 各自查询同一 client_task_id，均应命中自己的任务。
	for _, key := range []string{"sk-user-a", "sk-user-b"} {
		req := httptest.NewRequest(http.MethodGet, "/api/image-tasks?ids=shared-key", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("list status = %d %s", rec.Code, rec.Body.String())
		}
		payload := decodeBody(t, rec)
		items, _ := payload["items"].([]any)
		missing, _ := payload["missing_ids"].([]any)
		if len(items) != 1 || len(missing) != 0 {
			t.Fatalf("owner %s items=%d missing=%d", key, len(items), len(missing))
		}
	}
}

func TestAPIImageTaskListAndQuota(t *testing.T) {
	handler, _, _, _, _ := newImageTaskTestServer(t, nil)

	rec := postImageTaskGeneration(t, handler, map[string]any{"client_task_id": "list-1", "prompt": "p", "n": 1}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	pollImageTaskStatus(t, handler, "list-1", "test-auth")

	// 列表包含 quota_summary 与 missing_ids。
	req := httptest.NewRequest(http.MethodGet, "/api/image-tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	recList := httptest.NewRecorder()
	handler.ServeHTTP(recList, req)
	if recList.Code != http.StatusOK {
		t.Fatalf("list = %d %s", recList.Code, recList.Body.String())
	}
	payload := decodeBody(t, recList)
	if _, ok := payload["quota_summary"]; !ok {
		t.Fatalf("list missing quota_summary = %#v", payload)
	}
	items, _ := payload["items"].([]any)
	if len(items) < 1 {
		t.Fatalf("list items = %#v", payload)
	}

	// 指定 ids 时返回 missing_ids。
	req = httptest.NewRequest(http.MethodGet, "/api/image-tasks?ids=list-1,nope", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req)
	payload2 := decodeBody(t, rec2)
	missing, _ := payload2["missing_ids"].([]any)
	if len(missing) != 1 || missing[0] != "nope" {
		t.Fatalf("missing_ids = %#v", payload2)
	}

	// quota stub。
	req = httptest.NewRequest(http.MethodGet, "/api/image-tasks/quota", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req)
	if rec3.Code != http.StatusOK {
		t.Fatalf("quota = %d %s", rec3.Code, rec3.Body.String())
	}
	quota := decodeBody(t, rec3)
	if quota["available"] != false || quota["total_quota"] != float64(0) {
		t.Fatalf("quota = %#v", quota)
	}
}

func TestAPIImageTaskValidation(t *testing.T) {
	handler, _, _, _, _ := newImageTaskTestServer(t, nil)

	cases := []map[string]any{
		{"prompt": "p", "n": 1},
		{"client_task_id": "x", "n": 1},
		{"client_task_id": "x", "prompt": "p", "n": 0},
		{"client_task_id": "x", "prompt": "p", "n": 5},
	}
	for i, body := range cases {
		rec := postImageTaskGeneration(t, handler, body, "test-auth")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("case %d status = %d %s", i, rec.Code, rec.Body.String())
		}
	}

	// malformed body。
	req := httptest.NewRequest(http.MethodPost, "/api/image-tasks/generations", bytes.NewReader([]byte("{bad")))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIImageTaskResumePollStub(t *testing.T) {
	handler, _, _, _, _ := newImageTaskTestServer(t, nil)

	rec := postImageTaskGeneration(t, handler, map[string]any{"client_task_id": "poll-http", "prompt": "p", "n": 1}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	pollImageTaskStatus(t, handler, "poll-http", "test-auth")

	// 已有任务 → 400 stub。
	req := httptest.NewRequest(http.MethodPost, "/api/image-tasks/poll-http/resume-poll", bytes.NewReader([]byte(`{"extra_timeout_secs": 30}`)))
	req.Header.Set("Authorization", "Bearer test-auth")
	recResume := httptest.NewRecorder()
	handler.ServeHTTP(recResume, req)
	if recResume.Code != http.StatusBadRequest {
		t.Fatalf("resume poll status = %d %s", recResume.Code, recResume.Body.String())
	}
	detail := decodeBody(t, recResume)
	if !strings.Contains(detail["detail"].(map[string]any)["error"].(string), "not supported") {
		t.Fatalf("resume poll body = %#v", detail)
	}

	// 未知任务 → 404。
	req = httptest.NewRequest(http.MethodPost, "/api/image-tasks/missing/resume-poll", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("unknown resume poll status = %d %s", rec2.Code, rec2.Body.String())
	}
}

func TestAPIImageTaskMethodNotAllowed(t *testing.T) {
	handler, _, _, _, _ := newImageTaskTestServer(t, nil)

	req := httptest.NewRequest(http.MethodDelete, "/api/image-tasks/generations", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE generations = %d %s", rec.Code, rec.Body.String())
	}
}

// newImageTaskDurableTestServer 装配启用 data/image_tasks.json 持久化的测试服务器，
// 返回 handler 供跨重启 HTTP 闭环断言。
func newImageTaskDurableTestServer(t *testing.T, path string, provider media.ImageProvider) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	ctrl := control.NewManager([]string{control.DomainImageTasks}, controlFlags{control.DomainImageTasks: true})
	if err := control.NewController(ctrl, nil).Switch(control.DomainImageTasks, "image-task-http", "test"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, ctrl, control.DomainImageTasks)
	mgr := tasks.NewManager()
	blobs, err := media.NewLocalBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	catalog := media.NewMemoryCatalog()
	domain := media.NewImageTaskDomain(ctrl, mgr, provider, blobs, catalog)
	if _, err := domain.EnableDurable(path); err != nil {
		t.Fatal(err)
	}
	return NewWithOptions(Options{
		Config:     store,
		Logger:     observability.NewLogger(nil),
		Calls:      observability.NewCallRecorder(),
		Storage:    storage.Memory{},
		Control:    ctrl,
		Tasks:      mgr,
		ImageTasks: domain,
	})
}

// TestAPIImageTaskDurableLoopAcrossRestart 验证 HTTP 闭环 + 跨重启持久化：第一次
// 生命周期提交并完成，第二次生命周期（同一 data/image_tasks.json 路径）恢复出
// success 任务，数据投影仍完整。
func TestAPIImageTaskDurableLoopAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "image_tasks.json")
	handler1 := newImageTaskDurableTestServer(t, path, &media.FakeImageProvider{Size: 512})

	rec := postImageTaskGeneration(t, handler1, map[string]any{
		"client_task_id": "dur-1", "prompt": "durable cat", "model": "gpt-image-2", "n": 1,
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}
	item := pollImageTaskStatus(t, handler1, "dur-1", "test-auth")
	if item["status"] != "success" || len(item["data"].([]any)) != 1 {
		t.Fatalf("first lifecycle item = %#v", item)
	}

	// 模拟重启：新 handler 使用同一路径恢复。
	handler2 := newImageTaskDurableTestServer(t, path, &media.FakeImageProvider{Size: 512})
	req := httptest.NewRequest(http.MethodGet, "/api/image-tasks?ids=dur-1", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec2 := httptest.NewRecorder()
	handler2.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("restart list = %d %s", rec2.Code, rec2.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, _ := payload["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("restart items = %#v", payload)
	}
	restarted, _ := items[0].(map[string]any)
	if restarted["id"] != "dur-1" || restarted["status"] != "success" {
		t.Fatalf("restarted = %#v", restarted)
	}
	if restartedData, ok := restarted["data"].([]any); !ok || len(restartedData) != 1 {
		t.Fatalf("restarted data missing: %#v", restarted)
	}
}

// pollImageTaskStatus 轮询 GET /api/image-tasks?ids=... 直到任务进入 success/error。
func pollImageTaskStatus(t *testing.T, handler http.Handler, clientTaskID, authKey string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/image-tasks?ids="+clientTaskID, nil)
		req.Header.Set("Authorization", "Bearer "+authKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			var payload map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			items, _ := payload["items"].([]any)
			if len(items) == 1 {
				item, _ := items[0].(map[string]any)
				status, _ := item["status"].(string)
				if status == "success" || status == "error" {
					return item
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out polling image task %q", clientTaskID)
	return nil
}
