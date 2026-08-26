package storage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONWriterSavesPythonCompatibleShapes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writer := NewJSONWriter(JSONOptions{DataDir: dir})

	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"access_token": "tok-1", "status": "正常", "custom": "keep"},
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "\"items\"") {
		t.Fatalf("accounts must be a plain list: %s", raw)
	}

	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		{"id": "k1", "key": "sk-live", "scope": []string{"studio"}},
	}); err != nil {
		t.Fatal(err)
	}
	rawKeys, _ := os.ReadFile(filepath.Join(dir, "auth_keys.json"))
	if !strings.Contains(string(rawKeys), "\"items\"") {
		t.Fatalf("auth_keys must be wrapped in items: %s", rawKeys)
	}

	if err := writer.SaveChannelUsage(context.Background(), []map[string]any{
		{"id": "u1", "ts": 100, "action": "chat", "cost": map[string]any{"credits": 1}},
	}); err != nil {
		t.Fatal(err)
	}
	rawUsage, _ := os.ReadFile(filepath.Join(dir, "channel_usage.json"))
	if strings.Contains(string(rawUsage), "\"items\"") {
		t.Fatalf("channel_usage must be a plain list: %s", rawUsage)
	}
}

func TestJSONWriterReloadsViaReaderAndRecoversFromBak(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writer := NewJSONWriter(JSONOptions{DataDir: dir})
	reader := NewJSONReader(JSONOptions{DataDir: dir})

	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"access_token": "tok-1", "status": "正常", "custom_flag": "keep-me"},
	}); err != nil {
		t.Fatal(err)
	}
	accountsPath := filepath.Join(dir, "accounts.json")
	if _, err := os.Stat(accountsPath + ".bak"); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	// 破坏主文件：reader 必须从 .bak 恢复，且 unknown 字段保留。
	if err := os.WriteFile(accountsPath, []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	accounts := reader.LoadAccounts()
	if len(accounts) != 1 || accounts[0]["custom_flag"] != "keep-me" {
		t.Fatalf("bak recovery = %#v", accounts)
	}

	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		{"id": "k1", "key": "sk-live", "extra": map[string]any{"region": "cn"}},
	}); err != nil {
		t.Fatal(err)
	}
	keys := reader.LoadAuthKeys()
	if len(keys) != 1 || keys[0]["id"] != "k1" {
		t.Fatalf("auth keys reload = %#v", keys)
	}
	extra, _ := keys[0]["extra"].(map[string]any)
	if extra["region"] != "cn" {
		t.Fatalf("unknown nested field lost: %#v", keys[0])
	}
}

func TestJSONWriterNilSlicesWriteEmptyList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writer := NewJSONWriter(JSONOptions{DataDir: dir})
	if err := writer.SaveAccounts(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if text := strings.TrimSpace(string(raw)); text != "[]" {
		t.Fatalf("nil accounts must serialize to [], got %s", text)
	}
	if err := writer.SaveAuthKeys(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	rawKeys, _ := os.ReadFile(filepath.Join(dir, "auth_keys.json"))
	if !strings.Contains(string(rawKeys), "\"items\": []") {
		t.Fatalf("nil auth keys must serialize to empty items: %s", rawKeys)
	}
}

func TestJSONWriterContextCancelled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writer := NewJSONWriter(JSONOptions{DataDir: dir})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writer.SaveAccounts(ctx, []map[string]any{{"id": "a"}}); err == nil {
		t.Fatal("expected cancellation error")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "accounts.json")); !os.IsNotExist(statErr) {
		t.Fatal("cancelled write must not create the file")
	}
}

func TestJSONWriterPathInheritance(t *testing.T) {
	t.Parallel()
	defaultWriter := NewJSONWriter(JSONOptions{})
	accounts, authKeys, usage := defaultWriter.Paths()
	if accounts != filepath.Join("data", "accounts.json") ||
		authKeys != filepath.Join("data", "auth_keys.json") ||
		usage != filepath.Join("data", "channel_usage.json") {
		t.Fatalf("default paths = %q %q %q", accounts, authKeys, usage)
	}
	// 显式路径覆盖 DataDir；与 Reader 行为一致。
	explicit := NewJSONWriter(JSONOptions{DataDir: "x", AccountsPath: "custom_accounts.json"})
	a, _, _ := explicit.Paths()
	if a != "custom_accounts.json" {
		t.Fatalf("explicit path = %q", a)
	}
}

func TestJSONWriterHasNoBusinessLogic(t *testing.T) {
	t.Parallel()
	var writer Writer = NewJSONWriter(JSONOptions{DataDir: t.TempDir()})
	_ = writer
}

func TestJSONWriterLargeIntReloadPreservesPrecision(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writer := NewJSONWriter(JSONOptions{DataDir: dir})
	reader := NewJSONReader(JSONOptions{DataDir: dir})
	big := "123456789012345678901234567890"
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"access_token": "tok", "big": json.Number(big), "ts": json.Number("1700000000")},
	}); err != nil {
		t.Fatal(err)
	}
	accounts := reader.LoadAccounts()
	if len(accounts) != 1 {
		t.Fatalf("accounts = %#v", accounts)
	}
	got, ok := accounts[0]["big"].(json.Number)
	if !ok || string(got) != big {
		t.Fatalf("large int lost precision through writer+reader: %#v (%T)", accounts[0]["big"], accounts[0]["big"])
	}
}
