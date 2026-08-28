package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

// 本文件覆盖 C6 修复的 C1/C2 可靠性离群路径（internal/config）：
//   - read-back/checksum 失败用写前快照恢复，恢复成功后续写可用；
//   - 恢复使用独立 context.Background()+5s timeout，请求取消不打断恢复；
//   - 恢复失败后 Store 永久 fail-closed（Settings/Proxy 写全部拒绝）；
//   - BackupError（primary 已提交）后 read-back/checksum 失败不得用旧 snapshot
//     覆盖 primary：保留已提交 primary 并 fail-closed。
//
// 故障通过 Store.writeFn 注入（与 Gallery/Logs 域的 writeFn 模式一致），全部使用
// t.TempDir，不触碰 Docker/数据库/真实外网。

// corruptOnceConfigWriteFn 先按正常选项写盘，再在首次写后损坏主文件；后续（恢复）
// 写不再损坏。
func corruptOnceConfigWriteFn(t *testing.T) func(context.Context, string, map[string]any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value map[string]any) error {
		if err := jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup()); err != nil {
			return err
		}
		once.Do(func() {
			if err := os.WriteFile(path, []byte("{not-valid-json"), 0o644); err != nil {
				t.Errorf("corrupt primary: %v", err)
			}
		})
		return nil
	}
}

// tamperOnceConfigWriteFn 首次写时在候选数据里插入 TAMPERED 条目，使 read-back
// checksum 不匹配。
func tamperOnceConfigWriteFn(t *testing.T) func(context.Context, string, map[string]any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value map[string]any) error {
		payload := value
		once.Do(func() {
			tampered := cloneMap(value)
			tampered["tampered_marker"] = "TAMPERED"
			payload = tampered
		})
		return jsonio.WriteJSON(ctx, path, payload, jsonio.WithBackup())
	}
}

// backupErrThenCorruptWriteFn 先按正常选项写盘（primary 已替换），再返回 BackupError
// 表示 `.bak` 写入失败，并在首次调用后损坏主文件使随后的 read-back 失败。后续（本
// 切片不应发生的恢复）调用不再损坏。
func backupErrThenCorruptWriteFn(t *testing.T) func(context.Context, string, map[string]any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value map[string]any) error {
		if err := jsonio.WriteJSON(ctx, path, value, jsonio.WithBackup()); err != nil {
			return err
		}
		once.Do(func() {
			if err := os.WriteFile(path, []byte("{not-valid-json"), 0o644); err != nil {
				t.Errorf("corrupt primary: %v", err)
			}
		})
		return &jsonio.BackupError{Path: path, Backup: jsonio.BackupPath(path), Err: errors.New("injected backup failure")}
	}
}

// backupErrThenTamperWriteFn 首次写时在候选数据里插入 TAMPERED 条目并正常写盘
// （primary 已替换），再返回 BackupError 表示 `.bak` 写入失败；随后 read-back 内容
// 与 candidate checksum 不匹配。
func backupErrThenTamperWriteFn(t *testing.T) func(context.Context, string, map[string]any) error {
	t.Helper()
	var once sync.Once
	return func(ctx context.Context, path string, value map[string]any) error {
		payload := value
		once.Do(func() {
			tampered := cloneMap(value)
			tampered["tampered_marker"] = "TAMPERED"
			payload = tampered
		})
		if err := jsonio.WriteJSON(ctx, path, payload, jsonio.WithBackup()); err != nil {
			return err
		}
		return &jsonio.BackupError{Path: path, Backup: jsonio.BackupPath(path), Err: errors.New("injected backup failure")}
	}
}

// ---- Settings：普通 read-back/checksum 失败 → snapshot restore，后续写可用 ----

func TestSettingsReadBackFailureRestoresSnapshotAndStaysWritable(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	prevRaw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	store.writeFn = corruptOnceConfigWriteFn(t)

	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err == nil {
		t.Fatal("expected read-back failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	// 写前快照被恢复：主文件回到初始内容，generation 不推进。
	restored, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, prevRaw) {
		t.Fatalf("restored file differs:\nbefore=%#v\nafter=%#v", prevRaw, restored)
	}
	if store.SettingsGeneration() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", store.SettingsGeneration())
	}
	// 恢复成功未 fail-closed：后续写可用。
	result, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err != nil {
		t.Fatalf("store must be writable after successful restore: %v", err)
	}
	if result.Generation != 1 {
		t.Fatalf("generation after recovery write = %d", result.Generation)
	}
}

func TestSettingsChecksumMismatchRestoresSnapshot(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	prevRaw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	store.writeFn = tamperOnceConfigWriteFn(t)

	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("error = %v", err)
	}
	restored, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, prevRaw) {
		t.Fatalf("restored file differs:\nbefore=%#v\nafter=%#v", prevRaw, restored)
	}
	if store.SettingsGeneration() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", store.SettingsGeneration())
	}
}

// ---- Settings：BackupError + read-back/checksum 失败 → 保留已提交 primary + fail-closed ----

// TestSettingsBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed 是回归
// 测试：BackupError（primary 已替换、`.bak` 失败）之后 read-back 也失败时，不得用
// 写前 snapshot 覆盖已提交 primary，且 Store 必须持久 fail-closed。这是 PRD/design
// 明确禁止「错误恢复旧 snapshot 覆盖已提交 primary」的关键路径。
func TestSettingsBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	before, _ := os.ReadFile(path)
	store.writeFn = backupErrThenCorruptWriteFn(t)

	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err == nil {
		t.Fatal("expected read-back failure after degraded commit")
	}
	var unavailable *ConfigUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected ConfigUnavailableError, got %T: %v", err, err)
	}
	// 关键断言：BackupError 表示 primary 已替换，read-back 失败时不得回滚旧 snapshot。
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + read-back failure")
	}
	// primary 保留被替换后的提交态（此处损坏），等待人工/运维恢复，而非伪装回滚成功。
	if string(after) != "{not-valid-json" {
		t.Fatalf("primary must preserve committed-but-unverifiable state, got %q", after)
	}
	if store.SettingsGeneration() != 0 {
		t.Fatalf("generation must not advance after failed commit: %d", store.SettingsGeneration())
	}
	// 持久 fail-closed：后续 Settings/Proxy 写全部拒绝。
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin")
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent settings write must fail-closed, got %T: %v", err, err)
	}
	if _, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "p", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin"); err == nil {
		t.Fatal("subsequent proxy write must fail-closed")
	}
	if err := store.SaveContext(context.Background()); err == nil {
		t.Fatal("Save must fail-closed when store is unavailable")
	}
}

// TestSettingsBackupErrorChecksumMismatchDoesNotRestoreSnapshotAndFailClosed 是回归
// 测试：BackupError 后 primary read-back 解析成功但 checksum 不匹配时，同样不得恢复
// 旧 snapshot，且 Store 必须 fail-closed，避免把「已提交但无法证明」的状态伪装成一次
// 成功回滚。
func TestSettingsBackupErrorChecksumMismatchDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	before, _ := os.ReadFile(path)
	store.writeFn = backupErrThenTamperWriteFn(t)

	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err == nil {
		t.Fatal("expected checksum mismatch after degraded commit")
	}
	var unavailable *ConfigUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected ConfigUnavailableError, got %T: %v", err, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + checksum mismatch")
	}
	raw, _ := readSettingsPrimary(path)
	if asString(raw["base_url"]) != "http://new" || asString(raw["tampered_marker"]) != "TAMPERED" {
		t.Fatalf("primary must preserve committed-but-unverifiable tampered state, got %#v", raw)
	}
	if store.SettingsGeneration() != 0 {
		t.Fatalf("generation must not advance after failed commit: %d", store.SettingsGeneration())
	}
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin")
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent settings write must fail-closed, got %T: %v", err, err)
	}
	if _, err := store.DeleteProxyProfile(context.Background(), "p", nil, ProxyWriteMeta{}, "admin"); err == nil {
		t.Fatal("subsequent proxy delete must fail-closed")
	}
}

// ---- Settings：恢复失败 → 永久 fail-closed ----

func TestSettingsRestoreFailurePersistsUnavailable(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	calls := 0
	store.writeFn = func(ctx context.Context, p string, value map[string]any) error {
		calls++
		if err := jsonio.WriteJSON(ctx, p, value, jsonio.WithBackup()); err != nil {
			return err
		}
		if calls == 1 {
			// 首次写后损坏主文件，使 read-back 失败。
			return os.WriteFile(p, []byte("{broken"), 0o644)
		}
		// 恢复写本身失败 → Store 持久 fail-closed。
		return errors.New("injected restore failure")
	}

	_, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err == nil {
		t.Fatal("expected commit failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	// 恢复失败 → 后续 Settings/Proxy 写全部 fail-closed。
	var unavailable *ConfigUnavailableError
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin")
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected ConfigUnavailableError, got %T: %v", err, err)
	}
	if _, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "p", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin"); err == nil {
		t.Fatal("proxy write must be fail-closed after restore failure")
	}
}

// ---- Settings：请求取消不打断 restore ----

// TestSettingsRestoreSurvivesRequestCancellation 是回归测试：主写后请求 context 被
// 取消时，read-back 失败触发的恢复仍必须用独立 context.Background()+timeout 完成，
// 不能透传已取消的请求 context（否则恢复被中断并错误 fail-closed）。
func TestSettingsRestoreSurvivesRequestCancellation(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","base_url":"http://old"}`)
	prevRaw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	store.writeFn = func(wctx context.Context, p string, value map[string]any) error {
		calls++
		if calls == 1 {
			// 主写：正常写盘后立即取消请求 context，并损坏主文件使 read-back 失败。
			if err := jsonio.WriteJSON(wctx, p, value, jsonio.WithBackup()); err != nil {
				return err
			}
			cancel()
			return os.WriteFile(p, []byte("{broken"), 0o644)
		}
		// 恢复写必须使用独立 context；若错误透传请求 context，此处会命中已取消。
		if err := wctx.Err(); err != nil {
			return fmt.Errorf("restore must not use cancelled request context: %w", err)
		}
		return jsonio.WriteJSON(wctx, p, value, jsonio.WithBackup())
	}

	_, err = store.Update(ctx, SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin")
	if err == nil {
		t.Fatal("expected read-back failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(err.Error(), "restore: <nil>") {
		t.Fatalf("restore must succeed despite cancellation: %v", err)
	}
	restored, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, prevRaw) {
		t.Fatalf("restored file differs:\nbefore=%#v\nafter=%#v", prevRaw, restored)
	}
	// 取消只打断主写；恢复完成且 Store 未 fail-closed，后续写可用。
	if store.SettingsGeneration() != 0 {
		t.Fatalf("generation must not advance after failed commit: %d", store.SettingsGeneration())
	}
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://new",
	}}, "admin"); err != nil {
		t.Fatalf("store must remain writable after cancelled write + successful restore: %v", err)
	}
}

// ---- Proxy：普通 read-back 失败 → snapshot restore；BackupError+read-back 不回滚 ----

func TestProxyReadBackFailureRestoresSnapshotAndStaysWritable(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	prevRaw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	store.writeFn = corruptOnceConfigWriteFn(t)

	_, err = store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err == nil {
		t.Fatal("expected read-back failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	restored, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, prevRaw) {
		t.Fatalf("restored file differs:\nbefore=%#v\nafter=%#v", prevRaw, restored)
	}
	if store.ProxyGeneration() != 0 {
		t.Fatalf("generation advanced after failed commit: %d", store.ProxyGeneration())
	}
	// 恢复成功未 fail-closed：后续写可用。
	result, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err != nil {
		t.Fatalf("store must be writable after successful restore: %v", err)
	}
	if result.Generation != 1 {
		t.Fatalf("generation after recovery write = %d", result.Generation)
	}
}

func TestProxyBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	before, _ := os.ReadFile(path)
	store.writeFn = backupErrThenCorruptWriteFn(t)

	_, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err == nil {
		t.Fatal("expected read-back failure after degraded commit")
	}
	var unavailable *ConfigUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected ConfigUnavailableError, got %T: %v", err, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + read-back failure")
	}
	if string(after) != "{not-valid-json" {
		t.Fatalf("primary must preserve committed-but-unverifiable state, got %q", after)
	}
	if store.ProxyGeneration() != 0 {
		t.Fatalf("generation must not advance after failed commit: %d", store.ProxyGeneration())
	}
	// 持久 fail-closed：后续 Settings/Proxy 写全部拒绝。
	_, err = store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://y:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent proxy write must fail-closed, got %T: %v", err, err)
	}
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin"); err == nil {
		t.Fatal("subsequent settings write must fail-closed")
	}
}

func TestProxyRestoreFailurePersistsUnavailable(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k"}`)
	calls := 0
	store.writeFn = func(ctx context.Context, p string, value map[string]any) error {
		calls++
		if err := jsonio.WriteJSON(ctx, p, value, jsonio.WithBackup()); err != nil {
			return err
		}
		if calls == 1 {
			return os.WriteFile(p, []byte("{broken"), 0o644)
		}
		return errors.New("injected restore failure")
	}

	_, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://x:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin")
	if err == nil {
		t.Fatal("expected commit failure")
	}
	if !strings.Contains(err.Error(), "read-back failed") {
		t.Fatalf("error = %v", err)
	}
	var unavailable *ConfigUnavailableError
	if _, err := store.UpsertProxyProfile(context.Background(), proxy.ProfileInput{
		ID: "office", Proxy: "http://y:8080", Enabled: true,
	}, ProxyWriteMeta{}, "admin"); !errors.As(err, &unavailable) {
		t.Fatalf("subsequent proxy write must fail-closed, got %T: %v", err, err)
	}
	if _, err := store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin"); err == nil {
		t.Fatal("subsequent settings write must fail-closed")
	}
}
