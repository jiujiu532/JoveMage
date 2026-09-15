package media

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/tasks"
)

// writeRawImageTaskFile 直接写一个 image_tasks.json 根对象（模拟 Python/崩溃前状态）。
func writeRawImageTaskFile(t *testing.T, path string, records []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(map[string]any{"tasks": records}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImageTaskStoreRecoverEmptyAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "image_tasks.json")
	store, err := NewImageTaskStore(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if result.Loaded != 0 || result.Interrupted != 0 || result.Degraded {
		t.Fatalf("empty recover result = %#v", result)
	}
	if len(store.All()) != 0 {
		t.Fatalf("empty store has records: %d", len(store.All()))
	}

	now := time.Now().UTC()
	rec := map[string]any{
		"id":          "client-1",
		"owner_id":    "user-a",
		"status":      "success",
		"mode":        "generate",
		"model":       "gpt-image-2",
		"n":           2,
		"size":        "1024x1024",
		"quality":     "hd",
		"resolution":  "",
		"created_at":  FormatCreatedAt(now),
		"updated_at":  FormatCreatedAt(now),
		"created_ts":  unixFloat(now),
		"updated_ts":  unixFloat(now),
		"duration_ms": int64(1234),
		"data":        []any{map[string]any{"url": "/images/x.png", "rel": "x.png", "size": int64(1024)}},
		"error":       "",
	}
	if err := store.Upsert(rec); err != nil {
		t.Fatal(err)
	}

	all := store.All()
	if len(all) != 1 {
		t.Fatalf("All() = %d records", len(all))
	}
	if all[0]["id"] != "client-1" || all[0]["status"] != "success" {
		t.Fatalf("record = %#v", all[0])
	}
	if _, ok := all[0]["created_ts"]; !ok {
		t.Fatalf("created_ts missing: %#v", all[0])
	}

	// 文件根必须是 {"tasks": [...]}（Python 兼容）。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"tasks"`) {
		t.Fatalf("file does not contain tasks key: %s", string(raw))
	}
	// .bak 必须存在。
	if _, err := os.Stat(jsonio.BackupPath(path)); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestImageTaskStoreUpsertPreservesUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	store, _ := NewImageTaskStore(path)
	if _, err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := map[string]any{
		"id":              "t1",
		"owner_id":        "user-a",
		"status":          "running",
		"mode":            "generate",
		"model":           "gpt-image-2",
		"n":               1,
		"size":            "",
		"quality":         "auto",
		"resolution":      "",
		"created_at":      FormatCreatedAt(now),
		"updated_at":      FormatCreatedAt(now),
		"created_ts":      unixFloat(now),
		"updated_ts":      unixFloat(now),
		"conversation_id": "conv-123", // Python 未知字段必须保留
	}
	if err := store.Upsert(base); err != nil {
		t.Fatal(err)
	}
	// 更新到终态：unknown 字段 conversation_id 必须仍在。
	terminal := map[string]any{
		"id":          "t1",
		"owner_id":    "user-a",
		"status":      "success",
		"mode":        "generate",
		"model":       "gpt-image-2",
		"n":           1,
		"size":        "",
		"quality":     "auto",
		"resolution":  "",
		"created_at":  FormatCreatedAt(now),
		"updated_at":  FormatCreatedAt(now.Add(time.Second)),
		"created_ts":  unixFloat(now),
		"updated_ts":  unixFloat(now.Add(time.Second)),
		"duration_ms": int64(1000),
	}
	if err := store.Upsert(terminal); err != nil {
		t.Fatal(err)
	}
	rec, ok := store.Get("user-a", "t1")
	if !ok {
		t.Fatal("record missing after update")
	}
	if rec["status"] != "success" {
		t.Fatalf("status = %v", rec["status"])
	}
	if rec["conversation_id"] != "conv-123" {
		t.Fatalf("unknown field lost: %#v", rec)
	}
}

func TestImageTaskStoreSortByUpdatedAtDesc(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	store, _ := NewImageTaskStore(path)
	if _, err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	for i, id := range []string{"a", "b", "c"} {
		now := base.Add(time.Duration(i) * time.Hour)
		if err := store.Upsert(map[string]any{
			"id":          id,
			"owner_id":    "user-a",
			"status":      "success",
			"mode":        "generate",
			"model":       "gpt-image-2",
			"n":           1,
			"size":        "",
			"quality":     "auto",
			"resolution":  "",
			"created_at":  FormatCreatedAt(now),
			"updated_at":  FormatCreatedAt(now),
			"created_ts":  unixFloat(now),
			"updated_ts":  unixFloat(now),
			"duration_ms": int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	all := store.All()
	if len(all) != 3 {
		t.Fatalf("All() = %d", len(all))
	}
	if all[0]["id"] != "c" || all[1]["id"] != "b" || all[2]["id"] != "a" {
		t.Fatalf("sort order wrong: %v %v %v", all[0]["id"], all[1]["id"], all[2]["id"])
	}
}

func TestImageTaskStoreRecoverMarksUnfinishedAsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	now := time.Now().UTC()
	writeRawImageTaskFile(t, path, []map[string]any{
		{"id": "ok-1", "owner_id": "user-a", "status": "success", "created_at": FormatCreatedAt(now), "updated_at": FormatCreatedAt(now)},
		{"id": "running-1", "owner_id": "user-a", "status": "running", "created_at": FormatCreatedAt(now), "updated_at": FormatCreatedAt(now)},
		{"id": "queued-1", "owner_id": "user-b", "status": "queued", "created_at": FormatCreatedAt(now), "updated_at": FormatCreatedAt(now)},
	})

	store, _ := NewImageTaskStore(path)
	result, err := store.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if result.Loaded != 3 || result.Interrupted != 2 {
		t.Fatalf("recover result = %#v", result)
	}
	okRec, ok := store.Get("user-a", "ok-1")
	if !ok || okRec["status"] != "success" {
		t.Fatalf("terminal record corrupted: %#v", okRec)
	}
	runningRec, ok := store.Get("user-a", "running-1")
	if !ok || runningRec["status"] != "error" {
		t.Fatalf("running record not interrupted: %#v", runningRec)
	}
	if runningRec["error"] != imageTaskInterruptedMessage {
		t.Fatalf("running error message = %q", runningRec["error"])
	}
	queuedRec, ok := store.Get("user-b", "queued-1")
	if !ok || queuedRec["status"] != "error" || queuedRec["error"] != imageTaskInterruptedMessage {
		t.Fatalf("queued record not interrupted: %#v", queuedRec)
	}
	// 纠正结果必须写回文件（避免每次重启重复解释）。
	reloaded, _, _, err := readImageTaskSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range reloaded {
		if rec["id"] == "running-1" && rec["status"] != "error" {
			t.Fatalf("interrupted status not persisted: %#v", rec)
		}
	}
}

func TestImageTaskStoreBackupRecoveryDegraded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	now := time.Now().UTC()
	writeRawImageTaskFile(t, path, []map[string]any{
		{"id": "ok-1", "owner_id": "user-a", "status": "success", "created_at": FormatCreatedAt(now), "updated_at": FormatCreatedAt(now)},
	})
	// 制造主文件损坏但 .bak 有效。
	if err := os.WriteFile(jsonio.BackupPath(path), []byte(`{"tasks":[{"id":"bak-1","owner_id":"user-a","status":"success"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{corrupt`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, _ := NewImageTaskStore(path)
	result, err := store.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if !result.Degraded {
		t.Fatalf("expected degraded, got %#v", result)
	}
	if _, ok := store.Get("user-a", "bak-1"); !ok {
		t.Fatalf("backup record not loaded: %#v", store.All())
	}
}

func TestImageTaskStoreBothCorruptFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{corrupt`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonio.BackupPath(path), []byte(`{also-corrupt`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, _ := NewImageTaskStore(path)
	_, err := store.Recover()
	var unavail *ImageTaskUnavailableError
	if !errors.As(err, &unavail) {
		t.Fatalf("both corrupt recover err = %v", err)
	}
	// fail-closed：后续写也拒绝，不得用空列表覆盖损坏数据。
	if err := store.Upsert(map[string]any{"id": "x", "owner_id": "user-a", "status": "success"}); err == nil {
		t.Fatal("upsert succeeded after fail-closed store")
	}
	// 原文件不能被破坏。
	raw, _ := os.ReadFile(path)
	if string(raw) != `{corrupt` {
		t.Fatalf("corrupt primary was overwritten: %s", string(raw))
	}
}

func TestImageTaskStoreUpsertWriteFailureRestoresSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	store, _ := NewImageTaskStore(path)
	if _, err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	// 注入写失败（非 BackupError）→ 必须恢复写前快照。
	inject := errors.New("disk full")
	store.writeFn = func(ctx context.Context, p string, records []map[string]any) error {
		return inject
	}
	err := store.Upsert(map[string]any{"id": "x", "owner_id": "user-a", "status": "success"})
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("upsert err = %v", err)
	}
	// 写前文件不存在，恢复为不存在：primary 不应留下。
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("primary exists after restore: %v", statErr)
	}
}

func TestImageTaskStoreBackupErrorDegradedCommitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	store, _ := NewImageTaskStore(path)
	if _, err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	// BackupError：primary 已替换成功但 .bak 失败 → committed-degraded，不恢复旧快照。
	store.writeFn = func(ctx context.Context, p string, records []map[string]any) error {
		// 模拟 jsonio 语义：primary 已原子替换，.bak 写入失败。
		if err := jsonio.WriteJSON(ctx, p, map[string]any{"tasks": records}); err != nil {
			return err
		}
		return &jsonio.BackupError{Path: p, Backup: jsonio.BackupPath(p), Err: errors.New("backup failed")}
	}
	err := store.Upsert(map[string]any{"id": "x", "owner_id": "user-a", "status": "success"})
	if err != nil {
		t.Fatal(err)
	}
	// primary 应已提交新内容（degraded 也推进），仓库不持久 fail-closed。
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(raw), `"x"`) {
		t.Fatalf("primary not committed despite BackupError: %s", string(raw))
	}
}

func TestImageTaskStoreRecoverWriteFailureRestoresOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image_tasks.json")
	now := time.Now().UTC()
	writeRawImageTaskFile(t, path, []map[string]any{
		{"id": "running-1", "owner_id": "user-a", "status": "running", "created_at": FormatCreatedAt(now), "updated_at": FormatCreatedAt(now)},
	})
	store, _ := NewImageTaskStore(path)
	store.writeFn = func(ctx context.Context, p string, records []map[string]any) error {
		return errors.New("recovery write failed")
	}
	_, err := store.Recover()
	if err == nil || !strings.Contains(err.Error(), "recovery write failed") {
		t.Fatalf("recover err = %v", err)
	}
	// 恢复写失败必须回滚到写前状态：文件仍保留 running（而非把半纠正当成功落盘）。
	reloaded, _, _, readErr := readImageTaskSnapshot(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(reloaded) != 1 || reloaded[0]["status"] != "running" {
		t.Fatalf("recovery did not restore original: %#v", reloaded)
	}
}

func TestSnapshotImageTaskRecordRoundTrip(t *testing.T) {
	// durable 时间以北京秒级字符串落盘；用秒级精度原时间做 round-trip 断言。
	now := time.Now().UTC().Truncate(time.Second)
	snap := tasks.Snapshot{
		TaskID:            "user-a:t1",
		ProgressID:        "user-a:t1",
		Type:              imageTaskType,
		TaskType:          imageTaskType,
		Tier:              tasks.TierLight,
		Status:            tasks.StatusCompleted,
		Progress:          100,
		Total:             1,
		CreatedAt:         now,
		UpdatedAt:         now.Add(3 * time.Second),
		ClientTaskID:      "user-a:t1",
		ClientFingerprint: "fp-123",
		Result: map[string]any{
			"data":  []map[string]any{{"url": "/images/a.png", "rel": "a.png", "size": int64(10)}},
			"usage": map[string]any{"credits": 1.0},
		},
		Payload: map[string]any{
			"prompt": "cat", "model": "gpt-image-2", "n": 1, "size": "1024x1024", "quality": "hd", "resolution": "",
		},
	}
	rec := recordFromSnapshot("user-a", snap)
	if rec["id"] != "t1" || rec["owner_id"] != "user-a" || rec["status"] != "success" {
		t.Fatalf("record = %#v", rec)
	}
	if rec["client_fingerprint"] != "fp-123" {
		t.Fatalf("fingerprint not stored: %#v", rec)
	}
	if rec["prompt"] != "cat" {
		t.Fatalf("prompt not stored: %#v", rec)
	}
	if _, ok := rec["duration_ms"]; !ok {
		t.Fatalf("duration_ms missing: %#v", rec)
	}
	back := snapshotFromImageTaskRecord(rec)
	if back.Status != tasks.StatusCompleted || back.ClientTaskID != "user-a:t1" {
		t.Fatalf("restored = %#v", back)
	}
	if back.ClientFingerprint != "fp-123" {
		t.Fatalf("restored fingerprint = %q", back.ClientFingerprint)
	}
	if got := taskResultData(back.Result); len(got) != 1 || got[0]["rel"] != "a.png" {
		t.Fatalf("restored data = %#v", taskResultData(back.Result))
	}
	if !back.CreatedAt.Equal(now) || !back.UpdatedAt.Equal(now.Add(3*time.Second)) {
		t.Fatalf("restored times created=%v updated=%v", back.CreatedAt, back.UpdatedAt)
	}
}
