package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func taskWriteHandler(t *testing.T, mgr *tasks.Manager, storageReader storage.Reader, runners map[string]tasks.RunnerFunc) http.Handler {
	t.Helper()
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	ctrl := control.NewManager([]string{control.DomainImageTasks}, controlFlags{control.DomainImageTasks: true})
	if err := control.NewController(ctrl, nil).Switch(control.DomainImageTasks, "task-test", "test"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, ctrl, control.DomainImageTasks)
	if runners == nil {
		runners = map[string]tasks.RunnerFunc{
			"media_generate": func(ctx context.Context, task tasks.Handle) error {
				task.Bump(100, map[string]any{"processed": true})
				return nil
			},
		}
	}
	return NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storageReader,
		Tasks:   mgr,
		Runners: runners,
		Control: ctrl,
	})
}

func postTaskJSON(t *testing.T, handler http.Handler, path string, body map[string]any, authKey string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if authKey != "" {
		req.Header.Set("Authorization", "Bearer "+authKey)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	return payload
}

func TestAPITaskSubmitOwnerGate(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.SetVersion("0.9.1")
	runner := map[string]tasks.RunnerFunc{"media_generate": func(context.Context, tasks.Handle) error { return nil }}

	// Control 未装配必须拒绝，不创建任务。
	mgr := tasks.NewManager()
	h := NewWithOptions(Options{Config: store, Logger: observability.NewLogger(nil), Calls: observability.NewCallRecorder(), Tasks: mgr, Runners: runner})
	rec := postTaskJSON(t, h, "/api/tasks", map[string]any{"type": "media_generate"}, "test-auth")
	if rec.Code != http.StatusServiceUnavailable || len(mgr.Export()) != 0 {
		t.Fatalf("nil control status=%d body=%s tasks=%d", rec.Code, rec.Body.String(), len(mgr.Export()))
	}

	// owner inactive / flag off 同样拒绝，不触发 runner。
	ctrl := control.NewManager([]string{control.DomainImageTasks}, controlFlags{})
	mgr = tasks.NewManager()
	h = NewWithOptions(Options{Config: store, Logger: observability.NewLogger(nil), Calls: observability.NewCallRecorder(), Tasks: mgr, Runners: runner, Control: ctrl})
	rec = postTaskJSON(t, h, "/api/tasks", map[string]any{"type": "media_generate"}, "test-auth")
	if rec.Code != http.StatusServiceUnavailable || len(mgr.Export()) != 0 {
		t.Fatalf("inactive owner status=%d body=%s tasks=%d", rec.Code, rec.Body.String(), len(mgr.Export()))
	}
}

func TestAPITaskSubmitAndPoll(t *testing.T) {
	mgr := tasks.NewManager()
	handler := taskWriteHandler(t, mgr, nil, nil)

	rec := postTaskJSON(t, handler, "/api/tasks", map[string]any{
		"type": "media_generate", "tier": "heavy", "total": 1,
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit status = %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeBody(t, rec)
	if payload["ok"] != true {
		t.Fatalf("submit payload = %#v", payload)
	}
	task, _ := payload["task"].(map[string]any)
	taskID, _ := task["task_id"].(string)
	if taskID == "" || task["type"] != "media_generate" || task["tier"] != "heavy" {
		t.Fatalf("task = %#v", task)
	}

	// GET status 轮询：no-op runner 立即完成 → completed。
	status := pollTaskStatus(t, handler, taskID, "test-auth")
	if status != "completed" {
		t.Fatalf("final status = %q", status)
	}
}

func TestAPITaskSubmitRequiresAdminBearerOnly(t *testing.T) {
	handler := taskWriteHandler(t, tasks.NewManager(), nil, nil)

	// 未带凭据 → 401。
	req := httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader([]byte(`{"type":"x"}`)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d %s", rec.Code, rec.Body.String())
	}

	// 普通 user → 403。
	userStore := storage.Memory{AuthKeys: []map[string]any{
		{"id": "user-1", "name": "Studio", "role": "user", "key_hash": auth.HashKey("sk-user-live"), "enabled": true},
	}}
	handler = taskWriteHandler(t, tasks.NewManager(), userStore, nil)
	rec = postTaskJSON(t, handler, "/api/tasks", map[string]any{"type": "x"}, "sk-user-live")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPITaskSubmitValidation(t *testing.T) {
	handler := taskWriteHandler(t, tasks.NewManager(), nil, nil)

	// 空 type → 400。
	rec := postTaskJSON(t, handler, "/api/tasks", map[string]any{"type": "  "}, "test-auth")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty type status = %d %s", rec.Code, rec.Body.String())
	}

	// 负数 total → 400。
	rec = postTaskJSON(t, handler, "/api/tasks", map[string]any{"type": "x", "total": -1}, "test-auth")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("negative total status = %d %s", rec.Code, rec.Body.String())
	}

	// malformed body → 400。
	req := httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader([]byte("{not-json")))
	req.Header.Set("Authorization", "Bearer test-auth")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("malformed status = %d %s", rec2.Code, rec2.Body.String())
	}

	// 非法 tier → 400（Submit 归一化失败）。
	rec = postTaskJSON(t, handler, "/api/tasks", map[string]any{"type": "media_generate", "tier": "nope"}, "test-auth")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid tier status = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPITaskSubmitClientTaskIDIdempotentAndConflict(t *testing.T) {
	mgr := tasks.NewManager()
	handler := taskWriteHandler(t, mgr, nil, nil)

	body := map[string]any{"type": "media_generate", "tier": "heavy", "total": 1, "client_task_id": "client-http-1", "payload": map[string]any{"prompt": "cat"}}
	first := postTaskJSON(t, handler, "/api/tasks", body, "test-auth")
	if first.Code != http.StatusOK {
		t.Fatalf("first submit = %d %s", first.Code, first.Body.String())
	}
	firstID := decodeBody(t, first)["task"].(map[string]any)["task_id"].(string)

	// 幂等重试：相同 client_task_id + 相同 payload → 同一 task_id。
	second := postTaskJSON(t, handler, "/api/tasks", body, "test-auth")
	if second.Code != http.StatusOK {
		t.Fatalf("retry submit = %d %s", second.Code, second.Body.String())
	}
	secondID := decodeBody(t, second)["task"].(map[string]any)["task_id"].(string)
	if secondID != firstID {
		t.Fatalf("idempotent retry got different task: %s vs %s", secondID, firstID)
	}

	// 同 key 不同 payload → 409。
	conflict := postTaskJSON(t, handler, "/api/tasks", map[string]any{
		"type": "media_generate", "tier": "heavy", "total": 1, "client_task_id": "client-http-1", "payload": map[string]any{"prompt": "dog"},
	}, "test-auth")
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d %s", conflict.Code, conflict.Body.String())
	}
	detail := decodeBody(t, conflict)
	if _, ok := detail["detail"]; !ok {
		t.Fatalf("conflict envelope = %#v", detail)
	}
}

func TestAPITaskTierConflict(t *testing.T) {
	mgr := tasks.NewManager()
	started := make(chan struct{})
	release := make(chan struct{})
	handler := taskWriteHandler(t, mgr, nil, map[string]tasks.RunnerFunc{
		"slow": func(ctx context.Context, task tasks.Handle) error {
			close(started)
			<-release
			return nil
		},
	})

	first := postTaskJSON(t, handler, "/api/tasks", map[string]any{"type": "slow", "tier": "heavy"}, "test-auth")
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d %s", first.Code, first.Body.String())
	}
	waitTestChannel(t, started)

	second := postTaskJSON(t, handler, "/api/tasks", map[string]any{"type": "slow", "tier": "heavy"}, "test-auth")
	if second.Code != http.StatusConflict {
		t.Fatalf("tier conflict = %d %s", second.Code, second.Body.String())
	}
	close(release)
	waitStatusPoll(t, mgr)
}

func TestAPITaskCancelContract(t *testing.T) {
	mgr := tasks.NewManager()
	if _, err := mgr.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "cancel-me"}, func(ctx context.Context, task tasks.Handle) error {
		<-ctx.Done()
		task.Stop(map[string]any{"stopped": true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	handler := taskWriteHandler(t, mgr, nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/tasks/cancel-me/cancel", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d %s", rec.Code, rec.Body.String())
	}
	payload := decodeBody(t, rec)
	if payload["ok"] != true || payload["task_id"] != "cancel-me" || payload["cancel_requested"] != true {
		t.Fatalf("cancel payload = %#v", payload)
	}
	if payload["tier"] != "heavy" {
		t.Fatalf("cancel tier = %#v", payload["tier"])
	}

	// 等待终态后再次 cancel → 404。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := mgr.Get("cancel-me")
		if snap.Status == tasks.StatusCancelled {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/tasks/cancel-me/cancel", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("cancel after terminal status = %d %s", rec2.Code, rec2.Body.String())
	}

	// 404 未知任务。
	req = httptest.NewRequest(http.MethodPost, "/api/tasks/missing/cancel", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req)
	if rec3.Code != http.StatusNotFound {
		t.Fatalf("cancel missing status = %d %s", rec3.Code, rec3.Body.String())
	}
}

func TestAPITaskCancelMethodNotAllowedAndAuth(t *testing.T) {
	handler := taskWriteHandler(t, tasks.NewManager(), nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/x/cancel", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET cancel status = %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/tasks/x/cancel", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth cancel status = %d %s", rec.Code, rec.Body.String())
	}
}

// TestAPITaskSubmitFakeMediaLoop 验证 Track B 最小垂直闭环：POST /api/tasks 提交
// media_generate → 本地 fake media provider 执行 → 状态转为 completed → catalog
// 出现产出条目。全部使用 MemoryCatalog，不访问真实外网。
func TestAPITaskSubmitFakeMediaLoop(t *testing.T) {
	catalog := media.NewMemoryCatalog()
	mgr := tasks.NewManager()
	handler := taskWriteHandler(t, mgr, nil, map[string]tasks.RunnerFunc{
		"media_generate": media.NewFakeMediaRunner(media.FakeMediaOptions{Catalog: catalog}),
	})

	rec := postTaskJSON(t, handler, "/api/tasks", map[string]any{
		"type": "media_generate", "tier": "heavy", "total": 1, "client_task_id": "media-loop-1",
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit status = %d %s", rec.Code, rec.Body.String())
	}
	taskRow, _ := decodeBody(t, rec)["task"].(map[string]any)
	if taskRow["client_task_id"] != "media-loop-1" {
		t.Fatalf("client_task_id not projected = %#v", taskRow)
	}
	taskID, _ := taskRow["task_id"].(string)
	if taskID == "" {
		t.Fatal("empty task_id")
	}

	// 轮询直到 completed，并检查 result 与 catalog。
	deadline := time.Now().Add(2 * time.Second)
	var result map[string]any
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+taskID, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req)
		if rec2.Code == http.StatusOK {
			row := decodeBody(t, rec2)
			if row["status"] == "completed" {
				result, _ = row["result"].(map[string]any)
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if result == nil {
		t.Fatal("task did not complete")
	}
	if result["produced"] != true {
		t.Fatalf("task result = %#v", result)
	}
	items := catalog.All()
	if len(items) != 1 {
		t.Fatalf("catalog entries = %d", len(items))
	}
	if items[0].TaskID != taskID {
		t.Fatalf("catalog task id = %q want %q", items[0].TaskID, taskID)
	}
}

// TestAPITaskSubmitFakeMediaLoopWritesBlob 验证带真实 blob 的 Track B 垂直闭环：
// POST /api/tasks 提交 media_generate → fake provider 在 TempDir blob store 产出
// 真实字节 → catalog 元数据与实际 blob 大小/内容一致。不访问真实外网。
func TestAPITaskSubmitFakeMediaLoopWritesBlob(t *testing.T) {
	dir := t.TempDir()
	store, err := media.NewLocalBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	catalog := media.NewMemoryCatalog()
	mgr := tasks.NewManager()
	handler := taskWriteHandler(t, mgr, nil, map[string]tasks.RunnerFunc{
		"media_generate": media.NewFakeMediaRunner(media.FakeMediaOptions{Catalog: catalog, BlobStore: store, Size: 2048}),
	})

	rec := postTaskJSON(t, handler, "/api/tasks", map[string]any{
		"type": "media_generate", "tier": "heavy", "total": 1, "client_task_id": "media-loop-blob-1",
	}, "test-auth")
	if rec.Code != http.StatusOK {
		t.Fatalf("submit status = %d %s", rec.Code, rec.Body.String())
	}
	taskRow, _ := decodeBody(t, rec)["task"].(map[string]any)
	taskID, _ := taskRow["task_id"].(string)
	if taskID == "" {
		t.Fatal("empty task_id")
	}

	deadline := time.Now().Add(2 * time.Second)
	var result map[string]any
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+taskID, nil)
		req.Header.Set("Authorization", "Bearer test-auth")
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req)
		if rec2.Code == http.StatusOK {
			row := decodeBody(t, rec2)
			if row["status"] == "completed" {
				result, _ = row["result"].(map[string]any)
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if result == nil {
		t.Fatal("task did not complete")
	}
	items := catalog.All()
	if len(items) != 1 {
		t.Fatalf("catalog entries = %d", len(items))
	}
	rel, _ := result["rel"].(string)
	if rel == "" || rel != items[0].Rel {
		t.Fatalf("result rel = %q catalog rel = %q", rel, items[0].Rel)
	}
	if !store.Exists(rel) {
		t.Fatalf("blob missing at %q", rel)
	}
	payload, err := store.Get(rel)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(payload)) != items[0].Size || int64(len(payload)) != 2048 {
		t.Fatalf("blob len %d catalog size %d", len(payload), items[0].Size)
	}
}

// pollTaskStatus 轮询 GET /api/tasks/{id} 直到终态，返回 status。
func pollTaskStatus(t *testing.T, handler http.Handler, id, authKey string) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+authKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			row := decodeBody(t, rec)
			status, _ := row["status"].(string)
			if status == "completed" || status == "failed" || status == "cancelled" {
				return status
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out polling task %s", id)
	return ""
}

func waitTestChannel(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for channel")
	}
}

// waitStatusPoll 等待 manager 中的全部任务进入终态（清理 goroutine）。
func waitStatusPoll(t *testing.T, mgr *tasks.Manager) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		allTerminal := true
		for _, snap := range mgr.Export() {
			if !snap.Terminal() {
				allTerminal = false
				break
			}
		}
		if allTerminal {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}
