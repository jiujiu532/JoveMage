package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJSONReaderLoadsLegacyShapesAndUnknownFields(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "accounts.json"), `[
		{"access_token":"tok-secret","status":"正常","source_type":"web","custom_flag":"keep-me","quota":3},
		"skip-me",
		{"access_token":"tok-2","status":"限流"}
	]`)
	mustWrite(t, filepath.Join(dir, "auth_keys.json"), `{
		"items": [
			{"id":"k1","key":"sk-live-secret","name":"studio","extra":{"region":"cn"}},
			123
		]
	}`)
	mustWrite(t, filepath.Join(dir, "channel_usage.json"), `[
		{"id":"u1","ts":100,"trace_id":"t-old","channel":"chatgpt","account_id":"a1","action":"chat","result":"success","note":"daily_aggregate","cost":{"credits":2,"aggregated":true},"legacy_tag":"agg"},
		{"id":"u2","ts":200,"trace_id":"t-new","channel":"firefly","account_id":"a2","action":"image","result":"success","cost":{"credits":1},"mystery":true}
	]`)

	reader := NewJSONReader(JSONOptions{DataDir: dir})
	accounts := reader.LoadAccounts()
	if len(accounts) != 2 {
		t.Fatalf("accounts = %#v", accounts)
	}
	if accounts[0]["custom_flag"] != "keep-me" || accounts[0]["access_token"] != "tok-secret" {
		t.Fatalf("unknown field / raw secret lost: %#v", accounts[0])
	}

	keys := reader.LoadAuthKeys()
	if len(keys) != 1 {
		t.Fatalf("auth keys = %#v", keys)
	}
	extra, _ := keys[0]["extra"].(map[string]any)
	if extra["region"] != "cn" || keys[0]["key"] != "sk-live-secret" {
		t.Fatalf("auth key unknown field lost: %#v", keys[0])
	}

	projected := ProjectRecord(accounts[0])
	if projected["access_token"] != "[REDACTED]" {
		t.Fatalf("projection must redact token: %#v", projected)
	}
	if projected["custom_flag"] != "keep-me" || projected["status"] != "正常" {
		t.Fatalf("projection must keep unknown/public fields: %#v", projected)
	}
	if accounts[0]["access_token"] != "tok-secret" {
		t.Fatal("projection must not mutate raw records")
	}
	projectedKey := ProjectRecord(keys[0])
	if projectedKey["key"] != "[REDACTED]" {
		t.Fatalf("auth key projection = %#v", projectedKey)
	}
	extraOut, _ := projectedKey["extra"].(map[string]any)
	if extraOut["region"] != "cn" {
		t.Fatalf("projected extra = %#v", extraOut)
	}

	usage := reader.LoadChannelUsage()
	if len(usage) != 2 || usage[1]["mystery"] != true {
		t.Fatalf("usage unknown field lost: %#v", usage)
	}
	if !IsAggregateRow(usage[0]) || IsAggregateRow(usage[1]) {
		t.Fatalf("aggregate detection failed: %#v", usage)
	}
	from := 150.0
	filtered := reader.QueryChannelUsage(UsageQuery{From: &from, Limit: 10})
	if len(filtered) != 1 || filtered[0]["id"] != "u2" {
		t.Fatalf("filtered usage = %#v", filtered)
	}
}

func TestJSONReaderAuthKeysListShape(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "auth_keys.json"), `[{"id":"plain","name":"legacy"}]`)
	reader := NewJSONReader(JSONOptions{DataDir: dir})
	keys := reader.LoadAuthKeys()
	if len(keys) != 1 || keys[0]["id"] != "plain" {
		t.Fatalf("list-shaped auth keys = %#v", keys)
	}
}

func TestJSONReaderMissingAndCorruptAreSafe(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "accounts.json"), `{not json`)
	mustWrite(t, filepath.Join(dir, "accounts.json.bak"), `[{"id":"from-bak","note":"recovered"}]`)
	mustWrite(t, filepath.Join(dir, "auth_keys.json"), `"string-not-list"`)
	mustWrite(t, filepath.Join(dir, "channel_usage.json"), `{"oops":true}`)

	reader := NewJSONReader(JSONOptions{DataDir: dir})
	accounts := reader.LoadAccounts()
	if len(accounts) != 1 || accounts[0]["id"] != "from-bak" {
		t.Fatalf("expected bak recovery, got %#v", accounts)
	}
	if keys := reader.LoadAuthKeys(); len(keys) != 0 {
		t.Fatalf("corrupt auth keys should be empty, got %#v", keys)
	}
	if usage := reader.LoadChannelUsage(); len(usage) != 0 {
		t.Fatalf("object usage should be empty, got %#v", usage)
	}

	missing := NewJSONReader(JSONOptions{DataDir: filepath.Join(dir, "absent")})
	if len(missing.LoadAccounts()) != 0 || len(missing.LoadAuthKeys()) != 0 || len(missing.LoadChannelUsage()) != 0 {
		t.Fatal("missing files must return empty slices")
	}
}

func TestJSONReaderHasNoWriteSurface(t *testing.T) {
	t.Parallel()
	var reader Reader = NewJSONReader(JSONOptions{DataDir: t.TempDir()})
	_ = reader
}

func TestUsageQueryNewestFirstAndCap(t *testing.T) {
	t.Parallel()
	items := []map[string]any{
		{"id": "a", "ts": 1.0, "account_id": "x", "channel": "chatgpt", "trace_id": "t1"},
		{"id": "b", "ts": 3.0, "account_id": "x", "channel": "chatgpt", "trace_id": "t2"},
		{"id": "c", "ts": 2.0, "account_id": "y", "channel": "firefly", "trace_id": "t3"},
	}
	got := FilterUsage(items, UsageQuery{AccountID: "x", Limit: 10})
	if len(got) != 2 || got[0]["id"] != "b" || got[1]["id"] != "a" {
		t.Fatalf("newest-first = %#v", got)
	}
	got = FilterUsage(items, UsageQuery{Limit: 1})
	if len(got) != 1 || got[0]["id"] != "b" {
		t.Fatalf("limit cap = %#v", got)
	}
	got = FilterUsage(items, UsageQuery{Limit: 5000})
	if len(got) != 3 {
		t.Fatalf("max cap should still return all three, got %#v", got)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsNonJSONBackend(t *testing.T) {
	t.Parallel()
	reader, info := Open(OpenOptions{
		Kind: "sqlite",
		Env:  func(string) (string, bool) { return "", false },
	})
	if info.OK || info.Type != "sqlite" || info.Status != "unsupported" {
		t.Fatalf("info = %#v", info)
	}
	if len(reader.LoadAccounts()) != 0 {
		t.Fatal("unsupported backend must not invent an empty JSON pool as healthy data")
	}
	payload := info.Payload()
	backend := payload["backend"].(map[string]any)
	health := payload["health"].(map[string]any)
	if backend["type"] != "sqlite" || health["ok"] != false || health["degraded"] != true {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestOpenUsesJSONWhenUnset(t *testing.T) {
	t.Parallel()
	_, info := Open(OpenOptions{
		DataDir: t.TempDir(),
		Env:     func(string) (string, bool) { return "", false },
	})
	if !info.OK || info.Type != "json" {
		t.Fatalf("json default = %#v", info)
	}
}
