package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

func taskReadHandler(t *testing.T, mgr *tasks.Manager, storageReader storage.Reader) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storageReader,
		Tasks:   mgr,
	})
}

func restoreTask(t *testing.T, mgr *tasks.Manager, snapshot tasks.Snapshot) {
	t.Helper()
	if _, err := mgr.Restore(snapshot); err != nil {
		t.Fatalf("restore task %s: %v", snapshot.TaskID, err)
	}
}

func TestAPITasksRequiresAdminBearerOnly(t *testing.T) {
	handler := taskReadHandler(t, tasks.NewManager(), nil)

	// 未带凭据 -> 401 + FastAPI detail envelope。
	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}
	var fastapi map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &fastapi); err != nil {
		t.Fatal(err)
	}
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 envelope = %#v", fastapi)
	}

	// x-api-key 不能鉴权（仅 Bearer）。
	req = httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("x-api-key", "test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("x-api-key must not authenticate /api/tasks, status=%d %s", rec.Code, rec.Body.String())
	}

	// 错误 Bearer -> 401。
	req = httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer sk-wrong")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key status = %d %s", rec.Code, rec.Body.String())
	}

	// 普通 user 密钥 -> 403。
	userStore := storage.Memory{AuthKeys: []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true},
	}}
	handler = taskReadHandler(t, tasks.NewManager(), userStore)
	req = httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer sk-user-live")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user key status = %d %s", rec.Code, rec.Body.String())
	}

	// admin Bearer -> 200。
	req = httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPITasksListsOnlyNonTerminalTasks(t *testing.T) {
	mgr := tasks.NewManager()
	restoreTask(t, mgr, tasks.Snapshot{TaskID: "run-heavy", Type: "account_inspect", Tier: tasks.TierHeavy, Status: tasks.StatusRunning, Progress: 1, Total: 5})
	restoreTask(t, mgr, tasks.Snapshot{TaskID: "run-light", Type: "account_refresh", Tier: tasks.TierLight, Status: tasks.StatusRunning, Progress: 2, Total: 4})
	restoreTask(t, mgr, tasks.Snapshot{TaskID: "done-heavy", Type: "account_delete", Tier: tasks.TierHeavy, Status: tasks.StatusCompleted, Progress: 5, Total: 5})

	handler := taskReadHandler(t, mgr, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, _ := payload["tasks"].([]any)
	if len(items) != 2 {
		t.Fatalf("tasks = %#v", payload)
	}
	byID := map[string]map[string]any{}
	for _, item := range items {
		row, _ := item.(map[string]any)
		id, _ := row["task_id"].(string)
		byID[id] = row
	}
	heavy, ok := byID["run-heavy"]
	if !ok || heavy["status"] != "running" || heavy["tier"] != "heavy" || heavy["progress"] != float64(1) || heavy["total"] != float64(5) {
		t.Fatalf("run-heavy = %#v", byID["run-heavy"])
	}
	if heavy["progress_id"] != "run-heavy" {
		t.Fatalf("progress_id = %#v", heavy["progress_id"])
	}
	if heavy["cancel_requested"] != false {
		t.Fatalf("cancel_requested = %#v", heavy["cancel_requested"])
	}
	light, ok := byID["run-light"]
	if !ok || light["status"] != "running" || light["tier"] != "light" {
		t.Fatalf("run-light = %#v", byID["run-light"])
	}
	if _, done := byID["done-heavy"]; done {
		t.Fatalf("terminal task leaked into list: %#v", payload)
	}
}

func TestAPITaskByIDReturnsSnapshotOr404(t *testing.T) {
	mgr := tasks.NewManager()
	restoreTask(t, mgr, tasks.Snapshot{TaskID: "inspect-1", Type: "account_inspect", Tier: tasks.TierHeavy, Status: tasks.StatusRunning, Progress: 3, Total: 10, CancelRequested: true})

	handler := taskReadHandler(t, mgr, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/inspect-1", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("by id status = %d %s", rec.Code, rec.Body.String())
	}
	var task map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task["task_id"] != "inspect-1" || task["progress_id"] != "inspect-1" || task["status"] != "running" || task["tier"] != "heavy" {
		t.Fatalf("task = %#v", task)
	}
	if task["cancel_requested"] != true || task["progress"] != float64(3) || task["total"] != float64(10) {
		t.Fatalf("task fields = %#v", task)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/tasks/missing", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d %s", rec.Code, rec.Body.String())
	}
	var notFound map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &notFound); err != nil {
		t.Fatal(err)
	}
	detail, _ := notFound["detail"].(map[string]any)
	if detail == nil || detail["error"] != "task not found" {
		t.Fatalf("404 detail = %#v", notFound)
	}
}

func TestAPITaskSnapshotSanitizesSensitiveFields(t *testing.T) {
	mgr := tasks.NewManager()
	restoreTask(t, mgr, tasks.Snapshot{
		TaskID: "sensitive",
		Type:   "account_refresh",
		Tier:   tasks.TierHeavy,
		Status: tasks.StatusFailed,
		Error:  "Bearer sk-abcdefghijklmnopqrstuvwxyz123456",
		Result: map[string]any{
			"access_token": "tok-abcdefghijklmnopqrstuvwxyz",
			"processed":    5,
		},
	})

	handler := taskReadHandler(t, mgr, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/tasks/sensitive", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var task map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task["error"] != "Bearer [REDACTED]" {
		t.Fatalf("error not redacted = %#v", task["error"])
	}
	result, _ := task["result"].(map[string]any)
	if result["processed"] != float64(5) {
		t.Fatalf("result processed = %#v", result["processed"])
	}
	masked, _ := result["access_token"].(string)
	if masked == "tok-abcdefghijklmnopqrstuvwxyz" || !strings.Contains(masked, "...") {
		t.Fatalf("access_token not masked = %q", masked)
	}
}

func TestAPITasksHEADAndMethodNotAllowed(t *testing.T) {
	mgr := tasks.NewManager()
	restoreTask(t, mgr, tasks.Snapshot{TaskID: "head-1", Type: "account_inspect", Tier: tasks.TierLight, Status: tasks.StatusRunning})

	handler := taskReadHandler(t, mgr, nil)

	req := httptest.NewRequest(http.MethodHead, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not write body, got %q", rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("HEAD content-type = %q", rec.Header().Get("Content-Type"))
	}

	req = httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPITasksNilManagerDefaultsEmpty(t *testing.T) {
	handler := taskReadHandler(t, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("nil manager list status = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, _ := payload["tasks"].([]any)
	if len(items) != 0 {
		t.Fatalf("nil manager tasks = %#v", payload)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/tasks/nope", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nil manager by id status = %d %s", rec.Code, rec.Body.String())
	}
}
