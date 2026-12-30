package config

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jiujiu532/jovemage/internal/proxy"
)

// 本文件覆盖 Phase C3b Account Groups 域 config.json 写核心
// （internal/config/account_groups.go）：upsert/delete 的 writeMu + 原子写 +
// read-back/checksum/BackupError degraded + proxy 引用校验 + masked 代理保护 +
// 保留 unknown 字段。generation/idempotency 由 accounts 域仓库持有，本层不管理。

func TestUpsertAccountGroupWritesToConfig(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	result, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{
		ID: "sales", Name: "Sales", Proxy: "http://alice:s3cret@10.0.0.9:8080", Enabled: true, Notes: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Group == nil || cleanString(result.Group["id"]) != "sales" {
		t.Fatalf("group = %#v", result.Group)
	}
	if len(result.Groups) != 1 {
		t.Fatalf("groups = %#v", result.Groups)
	}
	raw, err := readSettingsPrimary(path)
	if err != nil {
		t.Fatal(err)
	}
	groups := rawProxyList(raw["account_groups"])
	if len(groups) != 1 || cleanString(groups[0]["proxy"]) != "http://alice:s3cret@10.0.0.9:8080" {
		t.Fatalf("on-disk groups = %#v", groups)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup missing after upsert: %v", err)
	}
	if _, err := os.Stat(path + ".generation.json"); !os.IsNotExist(err) {
		t.Fatalf("account groups write must not create .generation.json sidecar: %v", err)
	}
}

func TestUpsertAccountGroupSlugIDAndLegacyProxyGroupID(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","proxy_groups":[{"id":"east","name":"East","strategy":"request_random","enabled":true,"nodes":[]}]}`)
	result, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{
		Name: "Sales Team", ProxyGroupID: "east", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleanString(result.Group["id"]) != "sales-team" {
		t.Fatalf("slug id = %#v", result.Group["id"])
	}
	if cleanString(result.Group["proxy"]) != "group:east" {
		t.Fatalf("legacy proxy_group_id must become group reference: %#v", result.Group["proxy"])
	}
	if cleanString(result.Group["proxy_group_id"]) != "east" {
		t.Fatalf("proxy_group_id = %#v", result.Group["proxy_group_id"])
	}
	raw, _ := readSettingsPrimary(path)
	groups := rawProxyList(raw["account_groups"])
	if len(groups) != 1 || cleanString(groups[0]["id"]) != "sales-team" {
		t.Fatalf("on-disk groups = %#v", groups)
	}
}

func TestUpsertAccountGroupCreateOnlyConflict(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`)
	_, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", CreateOnly: true})
	var validation *AccountGroupValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected AccountGroupValidationError, got %v", err)
	}
}

func TestUpsertAccountGroupProxyReferenceValidation(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k","proxy_profiles":[{"id":"office","name":"Office","proxy":"http://x:8080","enabled":true,"notes":""}],"proxy_groups":[{"id":"east","name":"East","strategy":"request_random","enabled":true,"nodes":[]}]}`)
	// 已存在的命名 profile / proxy group 引用通过。
	result, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "g1", Proxy: "profile:office", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleanString(result.Group["proxy"]) != "profile:office" {
		t.Fatalf("profile ref = %#v", result.Group["proxy"])
	}
	result, err = store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "g2", Proxy: "group:east", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleanString(result.Group["proxy"]) != "group:east" {
		t.Fatalf("group ref = %#v", result.Group["proxy"])
	}
	// 悬空引用 → 400。
	var validation *AccountGroupValidationError
	_, err = store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "g3", Proxy: "profile:missing", Enabled: true})
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation for missing profile, got %v", err)
	}
	_, err = store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "g4", Proxy: "group:missing", Enabled: true})
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation for missing group, got %v", err)
	}
	// direct proxy URL 归一化（host:port → http URL）。
	result, err = store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "g5", Proxy: "10.0.0.9:8080", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleanString(result.Group["proxy"]) != "http://10.0.0.9:8080" {
		t.Fatalf("direct proxy normalization = %#v", result.Group["proxy"])
	}
}

func TestUpsertAccountGroupMaskedProxyRoundTripAndProtection(t *testing.T) {
	full := "http://alice:s3cret@10.0.0.9:8080"
	store, path := newFileStore(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"`+full+`","enabled":true,"notes":""}]}`)
	// 与既有值掩码一致 → 保留原 raw 值，不写回掩码。
	result, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Proxy: proxy.MaskProxyCredentials(full), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleanString(result.Group["proxy"]) != full {
		t.Fatalf("masked round-trip must preserve raw value: %#v", result.Group["proxy"])
	}
	// 掩码值不匹配既有值 → 400 要求完整新代理。
	_, err = store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Proxy: "http://bob:[REDACTED]@10.0.0.99:8080", Enabled: true})
	var validation *AccountGroupValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation for mismatched masked proxy, got %v", err)
	}
	raw, _ := readSettingsPrimary(path)
	if cleanString(rawProxyList(raw["account_groups"])[0]["proxy"]) != full {
		t.Fatalf("file must not change on validation error: %#v", raw["account_groups"])
	}
}

func TestUpsertAccountGroupPreservesUnknownFields(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"http://old:8080","enabled":true,"notes":"","custom_label":"legacy","python_extension":{"keep":true}}]}`)
	result, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Name: "Sales", Proxy: "http://new:8080", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleanString(result.Group["proxy"]) != "http://new:8080" {
		t.Fatalf("proxy = %#v", result.Group["proxy"])
	}
	raw, _ := readSettingsPrimary(path)
	groups := rawProxyList(raw["account_groups"])
	if len(groups) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	if groups[0]["custom_label"] != "legacy" {
		t.Fatalf("unknown scalar field lost: %#v", groups[0])
	}
	extension, ok := groups[0]["python_extension"].(map[string]any)
	if !ok || extension["keep"] != true {
		t.Fatalf("unknown object field lost: %#v", groups[0])
	}
}

func TestDeleteAccountGroupRemovesOnlyGroup(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""},{"id":"other","name":"Other","proxy":"","enabled":true,"notes":""}]}`)
	result, err := store.DeleteAccountGroup(context.Background(), "sales")
	if err != nil {
		t.Fatal(err)
	}
	if result.Group != nil {
		t.Fatalf("delete must not return group: %#v", result.Group)
	}
	if len(result.Groups) != 1 || cleanString(result.Groups[0]["id"]) != "other" {
		t.Fatalf("groups = %#v", result.Groups)
	}
	raw, _ := readSettingsPrimary(path)
	if len(rawProxyList(raw["account_groups"])) != 1 {
		t.Fatalf("on-disk groups = %#v", raw["account_groups"])
	}
}

func TestDeleteAccountGroupNotFound(t *testing.T) {
	store, _ := newFileStore(t, `{"auth-key":"k"}`)
	_, err := store.DeleteAccountGroup(context.Background(), "ghost")
	var notFound *AccountGroupNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("expected AccountGroupNotFoundError, got %v", err)
	}
	if notFound.ID != "ghost" {
		t.Fatalf("notFound = %#v", notFound)
	}
}

func TestAccountGroupsReadsFreshAndPathless(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`)
	// 外部直接改文件后强制按 mtime reload：AccountGroups() 必须返回最新。
	if err := os.WriteFile(path, []byte(`{"auth-key":"k","account_groups":[{"id":"external","name":"External","proxy":"","enabled":true,"notes":""}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store.loadedMtimeNs = 0
	groups := store.AccountGroups()
	if len(groups) != 1 || cleanString(groups[0]["id"]) != "external" {
		t.Fatalf("AccountGroups = %#v", groups)
	}
	// nil 路径 Store 的 AccountGroups 不 panic。
	pathless, err := LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if groups := pathless.AccountGroups(); len(groups) != 0 {
		t.Fatalf("pathless AccountGroups = %#v", groups)
	}
}


// ---- C6-P1：Account Groups BackupError + read-back 失败 → 保留已提交 primary + fail-closed ----

// TestAccountGroupsBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed 是回归
// 测试：account groups 写经 BackupError（primary 已替换、`.bak` 失败）后 read-back 也
// 失败时，不得用写前 snapshot 覆盖已提交 primary（C6.1），且必须返回
// AccountGroupRestoreError 使 accounts 域仓库 fail-closed、config Store 持久
// fail-closed。
func TestAccountGroupsBackupErrorReadBackFailureDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	before, _ := os.ReadFile(path)
	store.writeFn = backupErrThenCorruptWriteFn(t)

	_, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Name: "Sales", Enabled: true})
	if err == nil {
		t.Fatal("expected read-back failure after degraded commit")
	}
	var restoreErr *AccountGroupRestoreError
	if !errors.As(err, &restoreErr) {
		t.Fatalf("expected AccountGroupRestoreError, got %T: %v", err, err)
	}
	// 关键断言：BackupError 表示 primary 已替换，read-back 失败时不得回滚旧 snapshot。
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + read-back failure")
	}
	if string(after) != "{not-valid-json" {
		t.Fatalf("primary must preserve committed-but-unverifiable state, got %q", after)
	}
	// 持久 fail-closed：后续 Settings/Account Groups 写全部拒绝。
	var unavailable *ConfigUnavailableError
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin")
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent settings write must fail-closed, got %T: %v", err, err)
	}
	if _, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "other", Enabled: true}); err == nil {
		t.Fatal("subsequent account groups write must fail-closed")
	}
}

// TestAccountGroupsBackupErrorChecksumMismatchDoesNotRestoreSnapshotAndFailClosed 是
// BackupError 后 primary read-back 解析成功但 checksum 不匹配时的对应回归：同样不得
// 恢复旧 snapshot，且必须 fail-closed。
func TestAccountGroupsBackupErrorChecksumMismatchDoesNotRestoreSnapshotAndFailClosed(t *testing.T) {
	store, path := newFileStore(t, `{"auth-key":"k"}`)
	before, _ := os.ReadFile(path)
	store.writeFn = backupErrThenTamperWriteFn(t)

	_, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "sales", Name: "Sales", Enabled: true})
	if err == nil {
		t.Fatal("expected checksum mismatch after degraded commit")
	}
	var restoreErr *AccountGroupRestoreError
	if !errors.As(err, &restoreErr) {
		t.Fatalf("expected AccountGroupRestoreError, got %T: %v", err, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) == string(before) {
		t.Fatal("must NOT restore old snapshot after degraded commit + checksum mismatch")
	}
	var unavailable *ConfigUnavailableError
	if _, err := store.UpsertAccountGroup(context.Background(), AccountGroupInput{ID: "other", Enabled: true}); err == nil {
		t.Fatal("subsequent account groups write must fail-closed")
	}
	_, err = store.Update(context.Background(), SettingsUpdateRequest{Patch: map[string]any{
		"base_url": "http://other",
	}}, "admin")
	if !errors.As(err, &unavailable) {
		t.Fatalf("subsequent settings write must fail-closed, got %T: %v", err, err)
	}
}

func TestNormalizeAccountGroupProxy_DirectCaseInsensitive(t *testing.T) {
	got, err := normalizeAccountGroupProxy("DIRECT", "", nil, map[string]any{})
	if err != nil || got != "direct" {
		t.Fatalf("normalizeAccountGroupProxy(DIRECT, nil) = (%q, %v), want (\"direct\", nil)", got, err)
	}
	existing := map[string]any{"id": "g1", "proxy": "DIRECT"}
	got, err = normalizeAccountGroupProxy("DiReCt", "", existing, map[string]any{})
	if err != nil || got != "direct" {
		t.Fatalf("normalizeAccountGroupProxy(DiReCt, existing=DIRECT) = (%q, %v), want (\"direct\", nil)", got, err)
	}
}
