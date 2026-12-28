package storage

import (
	"errors"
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
		{"id":"u2","ts":200,"trace_id":"t-new","channel":"vivify","account_id":"a2","action":"image","result":"success","cost":{"credits":1},"mystery":true}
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

func TestProjectRecordIsRecursive(t *testing.T) {
	t.Parallel()
	raw := map[string]any{
		"access_token": "sk-top",
		"status":       "正常",
		"cookie": map[string]any{
			"name":  "cf_clearance",
			"value": "structured-secret",
		},
		"proxy": "http://user:pass@127.0.0.1:8080",
		"nested": map[string]any{
			"inner_token": "sk-inner",
			"keep":        "keep-me",
			"list":        []any{"a", map[string]any{"refresh_token": "rt"}, "b"},
		},
	}
	projected := ProjectRecord(raw)
	if projected["access_token"] != "[REDACTED]" {
		t.Fatalf("top-level token not redacted: %#v", projected)
	}
	if projected["proxy"] != "http://[REDACTED]@127.0.0.1:8080" {
		t.Fatalf("proxy credentials not masked: %#v", projected)
	}
	// 结构化凭据整体屏蔽，不把内部细节带出。
	if projected["cookie"] != "[REDACTED]" {
		t.Fatalf("structured cookie must be fully redacted: %#v", projected["cookie"])
	}
	nested, _ := projected["nested"].(map[string]any)
	if nested == nil || nested["keep"] != "keep-me" {
		t.Fatalf("non-secret nested field lost: %#v", projected["nested"])
	}
	if nested["inner_token"] != "[REDACTED]" {
		t.Fatalf("nested token not redacted: %#v", nested)
	}
	list, _ := nested["list"].([]any)
	if len(list) != 3 {
		t.Fatalf("list changed: %#v", list)
	}
	listItem, _ := list[1].(map[string]any)
	if listItem["refresh_token"] != "[REDACTED]" {
		t.Fatalf("list nested token not redacted: %#v", list)
	}
	if raw["access_token"] != "sk-top" || raw["proxy"] != "http://user:pass@127.0.0.1:8080" {
		t.Fatal("projection must not mutate raw record")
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
		{"id": "c", "ts": 2.0, "account_id": "y", "channel": "vivify", "trace_id": "t3"},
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

func TestOpenDefaultsToSQLiteAndMarksLegacyReaderUnsupported(t *testing.T) {
	t.Parallel()
	reader, info := Open(OpenOptions{
		Env: func(string) (string, bool) { return "", false },
	})
	if info.OK || info.Type != BackendSQLite || info.Status != "unsupported" {
		t.Fatalf("default Open info = %#v", info)
	}
	if len(reader.LoadAccounts()) != 0 {
		t.Fatal("unsupported legacy reader must not invent an empty JSON pool as healthy data")
	}
	payload := info.Payload()
	backend := payload["backend"].(map[string]any)
	health := payload["health"].(map[string]any)
	if backend["type"] != BackendSQLite || health["ok"] != false || health["degraded"] != true {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestOpenAllowsExplicitJSONFixtureForLegacyReaderUnitTests(t *testing.T) {
	t.Parallel()
	_, info := Open(OpenOptions{
		Kind:    BackendJSON,
		DataDir: t.TempDir(),
		Env:     func(string) (string, bool) { return "", false },
	})
	if !info.OK || info.Type != BackendJSON {
		t.Fatalf("explicit json fixture = %#v", info)
	}
}

func TestJSONReaderBackendEmptyAndAbsentDirHealthy(t *testing.T) {
	t.Parallel()
	emptyDir := t.TempDir()
	info := NewJSONReader(JSONOptions{DataDir: emptyDir}).Backend()
	if !info.OK || info.Status != "healthy" || info.Reason != "" {
		t.Fatalf("empty dir backend = %#v", info)
	}
	if err := CheckFreshDataDir(emptyDir); err != nil {
		t.Fatalf("CheckFreshDataDir(emptyDir) = %v", err)
	}

	absentDir := filepath.Join(t.TempDir(), "fresh-not-created-yet")
	absentInfo := NewJSONReader(JSONOptions{DataDir: absentDir}).Backend()
	if !absentInfo.OK || absentInfo.Status != "healthy" || absentInfo.Reason != "" {
		t.Fatalf("absent dir backend = %#v", absentInfo)
	}
	if err := CheckFreshDataDir(absentDir); err != nil {
		t.Fatalf("CheckFreshDataDir(absentDir) = %v", err)
	}
}

func TestJSONReaderBackendInvalidDataDirFile(t *testing.T) {
	t.Parallel()
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	mustWrite(t, filePath, "plain file")

	if err := CheckFreshDataDir(filePath); !errors.Is(err, ErrInvalidDataDir) {
		t.Fatalf("expected ErrInvalidDataDir, got %v", err)
	}
	info := NewJSONReader(JSONOptions{DataDir: filePath}).Backend()
	if info.OK || info.Status != "unhealthy" || info.Reason != "invalid_data_dir" {
		t.Fatalf("file data_dir backend = %#v", info)
	}
}

func TestJSONReaderBackendRejectsLegacyDataDir(t *testing.T) {
	t.Parallel()
	t.Run("register.json", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "register.json"), `{"enabled":true}`)
		if err := CheckFreshDataDir(dir); !errors.Is(err, ErrLegacyDataDir) {
			t.Fatalf("expected ErrLegacyDataDir, got %v", err)
		}
		info := NewJSONReader(JSONOptions{DataDir: dir}).Backend()
		if info.OK || info.Status != "legacy_incompatible" || info.Reason != "legacy_data_dir_detected" {
			t.Fatalf("legacy register.json backend = %#v", info)
		}
	})

	t.Run("go_migrate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "go_migrate", "owners"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := CheckFreshDataDir(dir); !errors.Is(err, ErrLegacyDataDir) {
			t.Fatalf("expected ErrLegacyDataDir, got %v", err)
		}
		info := NewJSONReader(JSONOptions{DataDir: dir}).Backend()
		if info.OK || info.Status != "legacy_incompatible" || info.Reason != "legacy_data_dir_detected" {
			t.Fatalf("legacy go_migrate backend = %#v", info)
		}
	})
}

func TestJSONReaderBackendBakRecoveryHealthyAndBothCorruptUnhealthy(t *testing.T) {
	t.Parallel()
	t.Run("primary corrupt but bak valid is healthy", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "accounts.json"), `{corrupt`)
		mustWrite(t, filepath.Join(dir, "accounts.json.bak"), `[{"access_token":"tok-1"}]`)
		mustWrite(t, filepath.Join(dir, "auth_keys.json"), `"wrong-shape"`)
		mustWrite(t, filepath.Join(dir, "auth_keys.json.bak"), `{"items":[{"id":"k1"}]}`)
		mustWrite(t, filepath.Join(dir, "channel_usage.json"), `{"not":"array"}`)
		mustWrite(t, filepath.Join(dir, "channel_usage.json.bak"), `[]`)

		info := NewJSONReader(JSONOptions{DataDir: dir}).Backend()
		if !info.OK || info.Status != "healthy" {
			t.Fatalf("recoverable bak should be healthy, got %#v", info)
		}
	})

	for _, tc := range []struct {
		name     string
		fileName string
		primary  string
		backup   string
	}{
		{
			name:     "accounts primary corrupt without bak",
			fileName: "accounts.json",
			primary:  `{corrupt`,
		},
		{
			name:     "accounts primary and bak both corrupt",
			fileName: "accounts.json",
			primary:  `{"not":"list"}`,
			backup:   `[corrupt`,
		},
		{
			name:     "auth_keys primary and bak wrong shape",
			fileName: "auth_keys.json",
			primary:  `{"items":"not-a-list"}`,
			backup:   `"also-bad"`,
		},
		{
			name:     "channel_usage primary and bak both corrupt",
			fileName: "channel_usage.json",
			primary:  `not-json`,
			backup:   `{"oops":1}`,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, tc.fileName), tc.primary)
			if tc.backup != "" {
				mustWrite(t, filepath.Join(dir, tc.fileName+".bak"), tc.backup)
			}
			_, info := Open(OpenOptions{
				Kind:    BackendJSON,
				DataDir: dir,
				Env:     func(string) (string, bool) { return "", false },
			})
			if info.OK || info.Status != "corrupt" || info.Reason != "corrupt_storage_file" {
				t.Fatalf("expected corrupt backend info, got %#v", info)
			}
		})
	}
}

func TestAdminProjectAccountsExposesFourCredentialsAndKeepsGenericProjectionRedacted(t *testing.T) {
	t.Parallel()
	raw := []map[string]any{
		{
			"access_token":  "at-secret-111",
			"refresh_token": "rt-secret-222",
			"cookie":        "sid=cookie-secret-333",
			"session_token": "st-secret-444",
			"id_token":      "idtok-secret-555",
			"proxy":         "http://alice:proxy-pass-666@127.0.0.1:8080",
			"source_type":   "web",
			"status":        "正常",
			"nested": map[string]any{
				"refresh_token": "nested-rt-secret-777",
				"note":          "ok",
			},
		},
		{
			"source_type":   "vivify",
			"session_token": "viv-sess-only-888",
			"cookie":        map[string]any{"name": "cf_clearance", "value": "cf-val-999"},
		},
	}

	// 1. 管理员投影：返回稳定不透明 id 与顶层四类凭据原文，同时保持代理密码、id_token 与嵌套敏感字段严格脱敏。
	adminItems := AdminProjectAccounts(raw)
	if len(adminItems) != 2 {
		t.Fatalf("adminItems len = %d, want 2", len(adminItems))
	}
	first := adminItems[0]
	if first["access_token"] != "at-secret-111" ||
		first["refresh_token"] != "rt-secret-222" ||
		first["cookie"] != "sid=cookie-secret-333" ||
		first["session_token"] != "st-secret-444" {
		t.Fatalf("admin projection must expose all four top-level credentials: %#v", first)
	}
	if id, _ := first["id"].(string); len(id) == 0 || id[:6] != "token:" {
		t.Fatalf("admin projection must provide stable opaque id: %#v", first["id"])
	}
	if first["id_token"] != "[REDACTED]" {
		t.Fatalf("non-whitelisted secret id_token must stay redacted: %#v", first["id_token"])
	}
	if first["proxy"] != "http://[REDACTED]@127.0.0.1:8080" {
		t.Fatalf("proxy password must stay redacted: %#v", first["proxy"])
	}
	nested, _ := first["nested"].(map[string]any)
	if nested["refresh_token"] != "[REDACTED]" {
		t.Fatalf("nested credential must stay redacted: %#v", nested)
	}

	second := adminItems[1]
	if second["session_token"] != "viv-sess-only-888" {
		t.Fatalf("vivify session_token must be visible to admin: %#v", second)
	}
	if cookieMap, ok := second["cookie"].(map[string]any); !ok || cookieMap["value"] != "cf-val-999" {
		t.Fatalf("structured cookie must be visible to admin: %#v", second["cookie"])
	}
	if id, _ := second["id"].(string); len(id) == 0 || id[:6] != "token:" {
		t.Fatalf("vivify opaque id missing: %#v", second["id"])
	}

	// 2. 通用投影 ProjectRecords 必须保持严格脱敏，四类凭据全部为 [REDACTED]。
	genericItems := ProjectRecords(raw)
	if len(genericItems) != 2 {
		t.Fatalf("genericItems len = %d, want 2", len(genericItems))
	}
	g0 := genericItems[0]
	for _, key := range []string{"access_token", "refresh_token", "cookie", "session_token", "id_token"} {
		if g0[key] != "[REDACTED]" {
			t.Fatalf("ProjectRecords must redact %s, got %#v", key, g0[key])
		}
	}
	if g0["proxy"] != "http://[REDACTED]@127.0.0.1:8080" {
		t.Fatalf("ProjectRecords must redact proxy userinfo, got %#v", g0["proxy"])
	}
	g1 := genericItems[1]
	if g1["session_token"] != "[REDACTED]" || g1["cookie"] != "[REDACTED]" {
		t.Fatalf("ProjectRecords must redact vivify session_token/cookie: %#v", g1)
	}
}

// TestAdminProjectAccountsIDParityWithSnapshotFromRaw 验证 Blocker B1：
// AdminProjectAccounts 与 accounts.SnapshotFromRaw 保持 100% 相同的 ID 派生口径：
//   - 无顶层 id 但带非凭据 account_id（如 CPA/Session JSON 导入）时直接采用 account_id；
//   - 若 id/account_id 为空、等于 access_token/session_token、或疑似 JWT/Bearer/Cookie 凭据串，
//     强制派生 token:<sha256前10位>，绝不在 projected["id"] 中泄露明文凭据。
func TestAdminProjectAccountsIDParityWithSnapshotFromRaw(t *testing.T) {
	t.Parallel()
	jwtToken := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyLTEifQ.sig123456"
	raw := []map[string]any{
		{
			"account_id":   "acct-cpa-session-uuid-001",
			"access_token": jwtToken,
			"source_type":  "web",
			"status":       "正常",
		},
		{
			"id":           jwtToken,
			"access_token": jwtToken,
			"source_type":  "web",
		},
		{
			"account_id":   "Bearer secret-raw-token",
			"access_token": "tok-bearer-case",
			"source_type":  "web",
		},
		{
			"account_id":   "a=1; b=2",
			"access_token": "tok-cookie-like-id",
			"source_type":  "web",
		},
		{
			"account_id":    "same-as-session-tok",
			"session_token": "same-as-session-tok",
			"source_type":   "vivify",
		},
	}

	projected := AdminProjectAccounts(raw)
	if len(projected) != len(raw) {
		t.Fatalf("projected len = %d, want %d", len(projected), len(raw))
	}
	if projected[0]["id"] != "acct-cpa-session-uuid-001" {
		t.Fatalf("CPA/Session JSON account_id must be preserved as projected id, got %#v", projected[0]["id"])
	}
	if got := asString(projected[1]["id"]); got != hashOpaqueTokenID(jwtToken) {
		t.Fatalf("JWT id must be replaced by opaque hash %q, got %q", hashOpaqueTokenID(jwtToken), got)
	}
	if got := asString(projected[2]["id"]); got != hashOpaqueTokenID("tok-bearer-case") {
		t.Fatalf("Bearer-like account_id must fall back to opaque hash, got %q", got)
	}
	if got := asString(projected[3]["id"]); got != hashOpaqueTokenID("tok-cookie-like-id") {
		t.Fatalf("cookie-like account_id must fall back to opaque hash, got %q", got)
	}
	if got := asString(projected[4]["id"]); got != hashOpaqueTokenID("same-as-session-tok") {
		t.Fatalf("account_id equal to session_token must fall back to opaque hash, got %q", got)
	}
}
