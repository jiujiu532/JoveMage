package jsonio

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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

func TestReplaceFileWindowsFallbackPreservesOldOnDoubleFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data.json")
	tmp := filepath.Join(dir, ".data.json.tmp")
	if err := os.WriteFile(target, []byte("old-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldFallback := windowsReplaceFallback
	windowsReplaceFallback = true
	defer func() { windowsReplaceFallback = oldFallback }()
	oldRename := renameFile
	defer func() { renameFile = oldRename }()
	renameFile = func(src, dst string) error {
		if src == tmp && dst == target {
			return errors.New("simulated rename failure")
		}
		return os.Rename(src, dst)
	}
	err := replaceFile(tmp, target)
	if err == nil {
		t.Fatal("expected replaceFile error")
	}
	// 二次 rename 都失败时，旧主文件必须从 aside 恢复，不能被删除。
	raw, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatalf("target must still exist after double failure: %v", readErr)
	}
	if string(raw) != "old-content" {
		t.Fatalf("target content = %q, want old-content", raw)
	}
	// tmp 保留新数据，aside 已被移回 target，不留残余。
	if _, statErr := os.Stat(tmp); statErr != nil {
		t.Fatalf("tmp must be preserved: %v", statErr)
	}
	aside := filepath.Join(dir, ".data.json.old")
	if _, statErr := os.Stat(aside); !os.IsNotExist(statErr) {
		t.Fatalf("aside must be restored away, stat err = %v", statErr)
	}
}

func TestReplaceFileWindowsFallbackKeepsAsideOnRestoreFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data.json")
	tmp := filepath.Join(dir, ".data.json.tmp")
	if err := os.WriteFile(target, []byte("old-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldFallback := windowsReplaceFallback
	windowsReplaceFallback = true
	defer func() { windowsReplaceFallback = oldFallback }()
	aside := filepath.Join(dir, ".data.json.old")
	oldRename := renameFile
	defer func() { renameFile = oldRename }()
	renameFile = func(src, dst string) error {
		switch {
		case src == tmp && dst == target:
			return errors.New("simulated rename failure")
		case src == aside && dst == target:
			return errors.New("simulated restore failure")
		default:
			return os.Rename(src, dst)
		}
	}
	err := replaceFile(tmp, target)
	if err == nil {
		t.Fatal("expected replaceFile error")
	}
	// 恢复失败时旧文件保留在 aside（可人工恢复），错误信息给出 aside 路径。
	raw, readErr := os.ReadFile(aside)
	if readErr != nil {
		t.Fatalf("aside must preserve old file: %v", readErr)
	}
	if string(raw) != "old-content" {
		t.Fatalf("aside content = %q, want old-content", raw)
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("target should be absent after failed restore, stat err = %v", statErr)
	}
	if !strings.Contains(err.Error(), aside) {
		t.Fatalf("error must mention aside path for recovery: %v", err)
	}
}

func TestReplaceFileWindowsFallbackSucceedsViaAside(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data.json")
	tmp := filepath.Join(dir, ".data.json.tmp")
	if err := os.WriteFile(target, []byte("old-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldFallback := windowsReplaceFallback
	windowsReplaceFallback = true
	defer func() { windowsReplaceFallback = oldFallback }()
	calls := 0
	oldRename := renameFile
	defer func() { renameFile = oldRename }()
	renameFile = func(src, dst string) error {
		calls++
		if calls == 1 && src == tmp && dst == target {
			return errors.New("simulated initial rename failure")
		}
		return os.Rename(src, dst)
	}
	if err := replaceFile(tmp, target); err != nil {
		t.Fatalf("replaceFile should succeed after move-aside: %v", err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "new-content" {
		t.Fatalf("target content = %q, want new-content", raw)
	}
	if _, statErr := os.Stat(tmp); !os.IsNotExist(statErr) {
		t.Fatalf("tmp should be consumed by rename, stat err = %v", statErr)
	}
	aside := filepath.Join(dir, ".data.json.old")
	if _, statErr := os.Stat(aside); !os.IsNotExist(statErr) {
		t.Fatalf("aside must be removed after success, stat err = %v", statErr)
	}
}

func TestReplaceFileWindowsFallbackLeavesDirectoryTargetUntouched(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data.json")
	tmp := filepath.Join(dir, ".data.json.tmp")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldFallback := windowsReplaceFallback
	windowsReplaceFallback = true
	defer func() { windowsReplaceFallback = oldFallback }()
	err := replaceFile(tmp, target)
	if err == nil {
		t.Fatal("replacing a directory target must fail")
	}
	info, statErr := os.Stat(target)
	if statErr != nil || !info.IsDir() {
		t.Fatalf("directory target must be left untouched: %v", statErr)
	}
}

func TestReadRejectsTrailingData(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")
	body := `{"a":1} garbage`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if _, err := ReadJSON(path, &got); err == nil {
		t.Fatal("trailing data after JSON value must be rejected")
	}
	// 主文件 trailing 损坏时回退 .bak。
	if err := os.WriteFile(BackupPath(path), []byte(`{"from":"bak"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	status, err := ReadJSON(path, &got)
	if err != nil {
		t.Fatalf("valid .bak should be used when primary has trailing data: %v", err)
	}
	if !status.Recovered || got["from"] != "bak" {
		t.Fatalf("status=%#v got=%#v", status, got)
	}
}

func TestUnmarshalRejectsTrailingData(t *testing.T) {
	t.Parallel()
	var out map[string]any
	if err := Unmarshal([]byte(`{"a":1} {}`), &out); err == nil {
		t.Fatal("Unmarshal must reject trailing data")
	}
	if err := Unmarshal([]byte(`{"a":1}`), &out); err != nil {
		t.Fatalf("valid JSON should decode: %v", err)
	}
}

func TestIsReadNotExistDistinguishesMissingFromCorrupt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 两者都缺失：视为不存在。
	missing := filepath.Join(dir, "missing.json")
	var out map[string]any
	_, err := ReadJSON(missing, &out)
	if !IsReadNotExist(err) {
		t.Fatalf("both missing must be IsReadNotExist, got %v", err)
	}
	// 主文件存在但损坏、无 .bak：必须视为损坏而非不存在。
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(corrupt, &out); IsReadNotExist(err) {
		t.Fatal("corrupt primary must not be treated as not-exist")
	}
	// 主文件缺失、.bak 损坏：主+备份都不可用，必须视为损坏而非不存在。
	partial := filepath.Join(dir, "partial.json")
	if err := os.WriteFile(BackupPath(partial), []byte("[also bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSON(partial, &out); IsReadNotExist(err) {
		t.Fatal("corrupt backup with missing primary must not be treated as not-exist")
	}
}

func TestReplaceFileBindMountBusyOrExdevFallback(t *testing.T) {
	for _, simErr := range []error{
		&os.LinkError{Op: "rename", Err: syscall.EBUSY},
		&os.LinkError{Op: "rename", Err: syscall.EXDEV},
	} {
		dir := t.TempDir()
		target := filepath.Join(dir, "config.json")
		if err := os.WriteFile(target, []byte(`{"auth-key":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		oldFallback := windowsReplaceFallback
		windowsReplaceFallback = false
		oldRename := renameFile
		renameFile = func(src, dst string) error {
			if dst == target {
				return simErr
			}
			return os.Rename(src, dst)
		}
		err := WriteJSON(context.Background(), target, map[string]any{"admin_password_hash": "pbkdf2_sha256$100000$aa$bb"}, WithBackup(), WithSync())
		renameFile = oldRename
		windowsReplaceFallback = oldFallback
		if err != nil {
			t.Fatalf("WriteJSON on single-file bind mount (%v) failed: %v", simErr, err)
		}
		var got map[string]any
		if _, readErr := ReadJSON(target, &got); readErr != nil {
			t.Fatalf("read back after bind-mount write: %v", readErr)
		}
		if got["admin_password_hash"] != "pbkdf2_sha256$100000$aa$bb" {
			t.Fatalf("unexpected content after bind-mount fallback: %#v", got)
		}
		assertNoTmp(t, dir)
	}
}

func TestOverwriteMountedRegularFilePropagatesSyncError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	tmp := filepath.Join(dir, ".config.json.tmp")
	if err := os.WriteFile(target, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}

	injectedSyncErr := errors.New("injected fsync io error")
	oldSync := syncFile
	syncFile = func(*os.File) error { return injectedSyncErr }
	defer func() { syncFile = oldSync }()

	err := overwriteMountedRegularFile(tmp, target, 0o600)
	if !errors.Is(err, injectedSyncErr) {
		t.Fatalf("expected sync error to be propagated, got %v", err)
	}
}

func TestReplaceFileBindMountFallbackReturnsSyncError(t *testing.T) {
	for _, simErr := range []error{
		&os.LinkError{Op: "rename", Err: syscall.EBUSY},
		&os.LinkError{Op: "rename", Err: syscall.EXDEV},
	} {
		dir := t.TempDir()
		target := filepath.Join(dir, "config.json")
		if err := os.WriteFile(target, []byte(`{"auth-key":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		injectedSyncErr := errors.New("injected bind-mount fsync failure")

		oldFallback := windowsReplaceFallback
		windowsReplaceFallback = false
		oldRename := renameFile
		oldSync := syncFile
		renameFile = func(src, dst string) error {
			if dst == target {
				return simErr
			}
			return os.Rename(src, dst)
		}
		syncFile = func(*os.File) error { return injectedSyncErr }

		err := WriteJSON(context.Background(), target, map[string]any{"auth-key": "new"}, WithSync())

		syncFile = oldSync
		renameFile = oldRename
		windowsReplaceFallback = oldFallback

		if err == nil {
			t.Fatalf("expected WriteJSON to fail when bind-mount fallback Sync fails (%v)", simErr)
		}
		var replaceErr *ReplaceError
		if !errors.As(err, &replaceErr) {
			t.Fatalf("expected *ReplaceError, got %T: %v", err, err)
		}
		if !errors.Is(err, injectedSyncErr) {
			t.Fatalf("expected wrapped sync error (%v), got %v", injectedSyncErr, err)
		}
		assertNoTmp(t, dir)
	}
}
