package jsonio

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWriteReadRoundTripUTF8AndBackup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	payload := map[string]any{
		"name":   "中文 名字",
		"emoji":  "🎉🚀",
		"html":   "<b>&amp;</b>",
		"nested": map[string]any{"keep": 3, "list": []any{"a", true, nil}},
	}
	if err := WriteJSON(context.Background(), path, payload, WithBackup()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	// SetEscapeHTML(false) + UTF-8 原样落盘。
	if !strings.Contains(text, "<b>&amp;</b>") {
		t.Fatalf("HTML must not be escaped: %s", text)
	}
	if !strings.Contains(text, "中文 名字") || !strings.Contains(text, "🎉🚀") {
		t.Fatalf("UTF-8 must be literal: %s", text)
	}
	if _, err := os.Stat(BackupPath(path)); err != nil {
		t.Fatalf("backup missing: %v", err)
	}

	var got map[string]any
	status, err := ReadJSON(path, &got)
	if err != nil {
		t.Fatal(err)
	}
	if status.Recovered || status.UsedBak || status.Path != path {
		t.Fatalf("status = %#v", status)
	}
	if got["name"] != "中文 名字" || got["emoji"] != "🎉🚀" || got["html"] != "<b>&amp;</b>" {
		t.Fatalf("round trip lost: %#v", got)
	}
	nested, _ := got["nested"].(map[string]any)
	if nested == nil || nested["keep"] != json.Number("3") {
		t.Fatalf("nested = %#v", got["nested"])
	}
}

func TestReadRecoversFromBackup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	if err := WriteJSON(context.Background(), path, map[string]any{"version": 1, "note": "good"}, WithBackup()); err != nil {
		t.Fatal(err)
	}
	// 破坏主文件：ReadJSON 必须回退 .bak 并标记 Recovered。
	if err := os.WriteFile(path, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	status, err := ReadJSON(path, &got)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Recovered || !status.UsedBak || status.Path != BackupPath(path) {
		t.Fatalf("status = %#v", status)
	}
	if got["version"] != json.Number("1") || got["note"] != "good" {
		t.Fatalf("payload = %#v", got)
	}
}

func TestReadDoubleCorruptionErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	if err := os.WriteFile(path, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BackupPath(path), []byte("[also bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if _, err := ReadJSON(path, &got); err == nil {
		t.Fatal("expected double-corruption error")
	}
}

func TestReadMissingBothErrorsAndWrapsNotExist(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "absent.json")
	var got map[string]any
	_, err := ReadJSON(path, &got)
	if err == nil {
		t.Fatal("expected error for missing files")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}
}

func TestWriteLeavesNoTmp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	if err := WriteJSON(context.Background(), path, map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	assertNoTmp(t, dir)
}

func TestWriteReplacesExisting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	if err := WriteJSON(context.Background(), path, map[string]any{"v": "old"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(context.Background(), path, map[string]any{"v": "new", "extra": true}); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	status, err := ReadJSON(path, &got)
	if err != nil {
		t.Fatal(err)
	}
	if status.Recovered {
		t.Fatal("primary should be valid")
	}
	if got["v"] != "new" || got["extra"] != true {
		t.Fatalf("content = %#v", got)
	}
}

func TestWriteContextCancelled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WriteJSON(ctx, path, map[string]any{"a": 1}); err == nil {
		t.Fatal("expected context cancellation error")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("cancelled write must not create the file")
	}
	assertNoTmp(t, dir)
}

func TestChecksumStableAcrossIterationOrder(t *testing.T) {
	t.Parallel()
	payload := map[string]any{
		"a": 1,
		"b": []any{"x", "中文"},
		"c": map[string]any{"z": true},
	}
	sum1, err := Checksum(payload)
	if err != nil {
		t.Fatal(err)
	}
	sum2, err := Checksum(map[string]any{
		"c": map[string]any{"z": true},
		"b": []any{"x", "中文"},
		"a": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum1 != sum2 {
		t.Fatalf("checksum unstable: %s != %s", sum1, sum2)
	}
	if len(sum1) != 64 {
		t.Fatalf("checksum length = %d", len(sum1))
	}
}

func TestChecksumFileStable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "f.json")
	if err := os.WriteFile(path, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sum1, err := ChecksumFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum2, err := ChecksumFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if sum1 != sum2 {
		t.Fatal("file checksum unstable")
	}
}

func TestReadJSONObjectAndList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	objPath := filepath.Join(dir, "obj.json")
	listPath := filepath.Join(dir, "list.json")
	if err := WriteJSON(context.Background(), objPath, map[string]any{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(context.Background(), listPath, []any{1, "two"}); err != nil {
		t.Fatal(err)
	}
	obj, _, err := ReadJSONObject(objPath)
	if err != nil || obj["k"] != "v" {
		t.Fatalf("object = %#v err=%v", obj, err)
	}
	list, _, err := ReadJSONList(listPath)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %#v err=%v", list, err)
	}
	// 形状不符且无 .bak 时必须报错，而不是返回空。
	if _, _, err := ReadJSONObject(listPath); err == nil {
		t.Fatal("list-as-object should error when no backup")
	}
	if _, _, err := ReadJSONList(objPath); err == nil {
		t.Fatal("object-as-list should error when no backup")
	}
}

func assertNoTmp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("leftover tmp file: %s", entry.Name())
		}
	}
}

func TestReadPreservesBigIntegersWithUseNumber(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	big := "123456789012345678901234567890"
	body := `{"big":` + big + `,"ts":1700000000,"nested":{"v":` + big + `}}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if _, err := ReadJSON(path, &got); err != nil {
		t.Fatal(err)
	}
	num, ok := got["big"].(json.Number)
	if !ok || string(num) != big {
		t.Fatalf("big integer lost precision: %#v (%T)", got["big"], got["big"])
	}
	// 同一值经 WriteJSON 写回再 ReadJSON 仍保持字面量。
	if err := WriteJSON(context.Background(), path, got); err != nil {
		t.Fatal(err)
	}
	var again map[string]any
	if _, err := ReadJSON(path, &again); err != nil {
		t.Fatal(err)
	}
	num2, ok := again["big"].(json.Number)
	if !ok || string(num2) != big {
		t.Fatalf("round-trip big integer lost precision: %#v (%T)", again["big"], again["big"])
	}
}

func TestWriteSamePathIsSerialized(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	const goroutines = 8
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			errs <- WriteJSON(context.Background(), path, map[string]any{
				"writer": n,
				"data":   strings.Repeat("x", 100+n),
			}, WithBackup())
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent write failed: %v", err)
		}
	}
	// 最终主文件与 .bak 都是同一个完整版本（可解析，且内容一致）。
	var primary map[string]any
	if _, err := ReadJSON(path, &primary); err != nil {
		t.Fatal(err)
	}
	var backup map[string]any
	status, err := ReadJSON(BackupPath(path), &backup)
	if err != nil {
		t.Fatal(err)
	}
	if status.Recovered {
		t.Fatal("backup itself should be a valid primary")
	}
	if primary["writer"] != backup["writer"] || primary["data"] != backup["data"] {
		t.Fatalf("primary and backup diverged: %#v vs %#v", primary, backup)
	}
	// 损坏主文件时，.bak 仍是同一完整版本。
	if err := os.WriteFile(path, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	var recovered map[string]any
	if _, err := ReadJSON(path, &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered["data"] != backup["data"] {
		t.Fatalf("bak recovery mismatch: %#v", recovered)
	}
}

func TestReadPrimaryDirectoryFallsBackToBak(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BackupPath(path), []byte(`{"from":"bak"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	status, err := ReadJSON(path, &got)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Recovered || got["from"] != "bak" {
		t.Fatalf("directory primary should fall back to bak: status=%#v got=%#v", status, got)
	}
}

func TestWriteBackupFailureReturnsTypedBackupError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	// 让 .bak 的写入路径不可用：把 .bak 位置建为"非空目录"，Windows remove-retry
	// 无法删除非空目录，rename 必然失败，且不遗留 tmp。
	if err := os.WriteFile(path, []byte(`{"old":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(BackupPath(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(BackupPath(path), "occupied"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := WriteJSON(context.Background(), path, map[string]any{"new": true}, WithBackup())
	if err == nil {
		t.Fatal("expected backup write failure")
	}
	var backupErr *BackupError
	if !errors.As(err, &backupErr) {
		t.Fatalf("expected *BackupError, got %T: %v", err, err)
	}
	if backupErr.Path != path || backupErr.Backup != BackupPath(path) {
		t.Fatalf("BackupError fields = %#v", backupErr)
	}
	// 主文件已成功替换为最新内容。
	var primary map[string]any
	if _, readErr := ReadJSON(path, &primary); readErr != nil {
		t.Fatal(readErr)
	}
	if primary["new"] != true {
		t.Fatalf("primary should hold the new payload: %#v", primary)
	}
	assertNoTmp(t, dir)
}
