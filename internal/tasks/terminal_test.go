package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/usage"
)

func waitTerminalStatus(t *testing.T, mgr *Manager, id string, want Status) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := mgr.Get(id)
		if ok && snap.Terminal() {
			if want != "" && snap.Status != want {
				t.Fatalf("task %s status = %s want %s", id, snap.Status, want)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := mgr.Get(id)
	t.Fatalf("task %s did not reach terminal; status = %s", id, snap.Status)
}

// waitForFile 轮询等待本地投影文件被 sink 创建。终态状态先于 sink 落盘可见
// （finish 在锁外同步写投影），断言文件内容前必须等文件出现。
func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("file not created: %s", path)
}

func TestManagerTerminalSinkEmitsOnCompletion(t *testing.T) {
	mgr := NewManager()
	events := make(chan TerminalEvent, 4)
	mgr.SetTerminalSink(func(ev TerminalEvent) { events <- ev })
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ID: "sink-ok"}, func(ctx context.Context, task Handle) error {
		task.Bump(100, map[string]any{"rel": "2026/01/01/fake.png", "produced": true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-ok", StatusCompleted)
	select {
	case ev := <-events:
		if ev.TaskID != "sink-ok" || ev.Status != StatusCompleted || ev.TaskType != "media_generate" {
			t.Fatalf("event = %+v", ev)
		}
		if ev.Result["produced"] != true {
			t.Fatalf("event result = %#v", ev.Result)
		}
	default:
		t.Fatal("terminal sink not called")
	}
}

func TestManagerTerminalSinkEmitsOnFailure(t *testing.T) {
	mgr := NewManager()
	events := make(chan TerminalEvent, 4)
	mgr.SetTerminalSink(func(ev TerminalEvent) { events <- ev })
	boom := errors.New("simulated failure")
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ID: "sink-fail"}, func(ctx context.Context, task Handle) error {
		return boom
	}); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-fail", StatusFailed)
	select {
	case ev := <-events:
		if ev.Status != StatusFailed || ev.Error != boom.Error() {
			t.Fatalf("event = %+v", ev)
		}
	default:
		t.Fatal("terminal sink not called")
	}
}

func TestManagerTerminalSinkEmitsOnCancel(t *testing.T) {
	mgr := NewManager()
	events := make(chan TerminalEvent, 4)
	mgr.SetTerminalSink(func(ev TerminalEvent) { events <- ev })
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierLight, ID: "sink-cancel"}, func(ctx context.Context, task Handle) error {
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RequestCancel("sink-cancel"); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-cancel", StatusCancelled)
	select {
	case ev := <-events:
		if ev.Status != StatusCancelled {
			t.Fatalf("event = %+v", ev)
		}
	default:
		t.Fatal("terminal sink not called")
	}
}

func TestManagerTerminalSinkNoDoubleEmit(t *testing.T) {
	mgr := NewManager()
	var count int32
	mgr.SetTerminalSink(func(ev TerminalEvent) { atomic.AddInt32(&count, 1) })
	if _, err := mgr.Submit(SubmitOptions{Type: "x", Total: 1, Tier: TierHeavy, ID: "sink-once"}, func(ctx context.Context, task Handle) error {
		task.Stop(map[string]any{"stopped": true})
		task.Succeed(nil) // 已终态：不得再次 emit
		task.Fail("boom")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-once", StatusCancelled)
	time.Sleep(50 * time.Millisecond)
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Fatalf("sink calls = %d want 1", got)
	}
}

func TestProjectUsageEntry(t *testing.T) {
	now := time.Now().UTC()
	ev := TerminalEvent{TaskID: "t-1", TaskType: "media_generate", Tier: TierHeavy, Status: StatusCompleted, Progress: 100, Total: 1, CreatedAt: now, UpdatedAt: now}

	entry, ok := ProjectUsageEntry(ev, UsageProjectionOptions{Channel: "media", AccountID: "local-projection", Model: "fake-image"})
	if !ok {
		t.Fatal("completed must project usage entry")
	}
	if entry.Result != usage.ResultSuccess || entry.Channel != "media" || entry.AccountID != "local-projection" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.Action != usage.ActionImage {
		t.Fatalf("action = %q want image", entry.Action)
	}
	if entry.TraceID != "task:t-1" {
		t.Fatalf("trace_id = %q", entry.TraceID)
	}

	// failed → result=failed
	ev.Status = StatusFailed
	ev.Error = "boom"
	entry, ok = ProjectUsageEntry(ev, UsageProjectionOptions{Channel: "media", AccountID: "local-projection"})
	if !ok || entry.Result != usage.ResultFailed {
		t.Fatalf("failed entry = %+v ok=%v", entry, ok)
	}

	// cancelled → ok=false（不写成功 usage 记录）
	ev.Status = StatusCancelled
	if _, ok := ProjectUsageEntry(ev, UsageProjectionOptions{Channel: "media", AccountID: "local-projection"}); ok {
		t.Fatal("cancelled must not produce a usage entry")
	}

	// 未知任务类型且未显式指定 action → 跳过
	ev.Status = StatusCompleted
	ev.TaskType = "mystery"
	if _, ok := ProjectUsageEntry(ev, UsageProjectionOptions{Channel: "media", AccountID: "local-projection"}); ok {
		t.Fatal("unknown task type must skip usage projection")
	}
	// 显式指定 action 时可投影
	entry, ok = ProjectUsageEntry(ev, UsageProjectionOptions{Channel: "media", AccountID: "local-projection", Action: usage.ActionChat})
	if !ok || entry.Action != usage.ActionChat {
		t.Fatalf("explicit action entry = %+v ok=%v", entry, ok)
	}
}

func TestProjectLogRecord(t *testing.T) {
	now := time.Now().UTC()
	ev := TerminalEvent{TaskID: "t-1", TaskType: "media_generate", Tier: TierHeavy, Status: StatusCompleted, Progress: 100, Total: 1, Result: map[string]any{"rel": "x.png"}, CreatedAt: now, UpdatedAt: now}

	record := ProjectLogRecord(ev, LogProjectionOptions{Endpoint: "/api/tasks", KeyID: "admin", Role: "admin"})
	if record["type"] != "task" || record["summary"] != "任务完成" {
		t.Fatalf("record = %#v", record)
	}
	if _, ok := record["id"].(string); !ok {
		t.Fatalf("record id missing: %#v", record)
	}
	detail, _ := record["detail"].(map[string]any)
	if detail["status"] != "completed" || detail["task_id"] != "t-1" || detail["key_id"] != "admin" {
		t.Fatalf("detail = %#v", detail)
	}

	// cancelled 记录 status=cancelled，绝不是 success/completed。
	ev.Status = StatusCancelled
	record = ProjectLogRecord(ev, LogProjectionOptions{})
	detail, _ = record["detail"].(map[string]any)
	if detail["status"] != "cancelled" {
		t.Fatalf("cancelled detail = %#v", detail)
	}
}

func TestLocalProjectionSinkWritesUsageAndLogs(t *testing.T) {
	dir := t.TempDir()
	usagePath := filepath.Join(dir, "channel_usage.json")
	logsPath := filepath.Join(dir, "logs.jsonl")
	mgr := NewManager()
	mgr.SetTerminalSink(NewLocalProjectionSink(LocalProjectionOptions{
		UsagePath: usagePath,
		LogsPath:  logsPath,
		UsageOpts: UsageProjectionOptions{Channel: "media", AccountID: "local-projection", Model: "fake-image"},
		LogOpts:   LogProjectionOptions{Endpoint: "/api/tasks", KeyID: "admin", Role: "admin"},
	}))
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ID: "sink-files"}, func(ctx context.Context, task Handle) error {
		task.Bump(100, map[string]any{"rel": "2026/01/01/fake.png", "produced": true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-files", StatusCompleted)

	// 终态状态先于 sink 落盘可见，等待两个本地文件都出现后再断言内容（sink 先写
	// usage 再写 logs，仅等 usage 会读到尚不存在的 logs）。
	waitForFile(t, usagePath)
	waitForFile(t, logsPath)
	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode usage %q: %v", raw, err)
	}
	if len(items) != 1 {
		t.Fatalf("usage entries = %d", len(items))
	}
	if items[0]["result"] != "success" || items[0]["trace_id"] != "task:sink-files" || items[0]["channel"] != "media" || items[0]["account_id"] != "local-projection" {
		t.Fatalf("usage entry = %#v", items[0])
	}

	logRaw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logRaw), `"status":"completed"`) {
		t.Fatalf("logs = %q", logRaw)
	}
}

func TestLocalProjectionSinkCancelledNoSuccessUsage(t *testing.T) {
	dir := t.TempDir()
	usagePath := filepath.Join(dir, "channel_usage.json")
	logsPath := filepath.Join(dir, "logs.jsonl")
	mgr := NewManager()
	mgr.SetTerminalSink(NewLocalProjectionSink(LocalProjectionOptions{
		UsagePath: usagePath,
		LogsPath:  logsPath,
		UsageOpts: UsageProjectionOptions{Channel: "media", AccountID: "local-projection"},
		LogOpts:   LogProjectionOptions{},
	}))
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierLight, ID: "sink-cancel-files"}, func(ctx context.Context, task Handle) error {
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RequestCancel("sink-cancel-files"); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-cancel-files", StatusCancelled)

	// sink 在锁外同步写投影：等 log 记录落盘后再断言 usage 文件未被创建。
	waitForFile(t, logsPath)
	// 取消不写成功 usage 记录：usage 文件不应被创建（没有任何条目可写）。
	if _, err := os.Stat(usagePath); !os.IsNotExist(err) {
		t.Fatalf("cancel must not write usage file: %v", err)
	}
	logRaw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logRaw), `"status":"cancelled"`) {
		t.Fatalf("logs = %q", logRaw)
	}
	if strings.Contains(string(logRaw), `"status":"success"`) || strings.Contains(string(logRaw), `"status":"completed"`) {
		t.Fatalf("cancel must not write success log: %q", logRaw)
	}
}

func TestLocalProjectionSinkAppendsMultipleLogs(t *testing.T) {
	dir := t.TempDir()
	logsPath := filepath.Join(dir, "logs.jsonl")
	sink := NewLocalProjectionSink(LocalProjectionOptions{LogsPath: logsPath})
	now := time.Now().UTC()
	for _, id := range []string{"one", "two"} {
		sink(TerminalEvent{TaskID: id, TaskType: "media_generate", Status: StatusCompleted, CreatedAt: now, UpdatedAt: now})
	}
	raw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "\n"); got != 2 {
		t.Fatalf("log lines = %d, want 2: %q", got, raw)
	}
}

func TestLocalProjectionSinkSanitizesSensitiveData(t *testing.T) {
	dir := t.TempDir()
	usagePath := filepath.Join(dir, "channel_usage.json")
	logsPath := filepath.Join(dir, "logs.jsonl")
	mgr := NewManager()
	mgr.SetTerminalSink(NewLocalProjectionSink(LocalProjectionOptions{
		UsagePath: usagePath,
		LogsPath:  logsPath,
		UsageOpts: UsageProjectionOptions{Channel: "media", AccountID: "local-projection"},
		LogOpts:   LogProjectionOptions{},
	}))
	secret := "sk-super-secret-token-1234567890"
	if _, err := mgr.Submit(SubmitOptions{Type: "media_generate", Total: 1, Tier: TierHeavy, ID: "sink-secret"}, func(ctx context.Context, task Handle) error {
		task.Succeed(map[string]any{"access_token": secret, "rel": "x.png"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitTerminalStatus(t, mgr, "sink-secret", StatusCompleted)

	waitForFile(t, logsPath)
	waitForFile(t, usagePath)
	logRaw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logRaw), secret) {
		t.Fatalf("log leaked secret: %q", logRaw)
	}
	usageRaw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(usageRaw), secret) {
		t.Fatalf("usage leaked secret: %q", usageRaw)
	}
}
