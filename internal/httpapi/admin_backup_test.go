package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type backupTestEnv struct {
	sandbox     *testkit.Sandbox
	handler     http.Handler
	adminKey    string
	userKey     string
	secrets     []string
	expectedRaw map[string][]byte
}

func newBackupTestEnv(t *testing.T, withBackupDir bool) *backupTestEnv {
	t.Helper()
	sbx := testkit.NewSandbox(t)
	adminKey := "admin-backup-secret-key-9900"
	userKey := "sk-app-user-backup-secret-1100"
	accountToken := "eyJhbGciOi-Account-Token-Secret-776655"
	refreshToken := "rt-refresh-secret-token-443322"
	proxySecret := "http://proxyuser:proxypass888@127.0.0.1:7890"

	expectedRaw := map[string][]byte{}
	writeSeed := func(diskPath, archiveName, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
			t.Fatal(err)
		}
		b := []byte(content)
		if err := os.WriteFile(diskPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		expectedRaw[archiveName] = b
	}

	cfgBytes, err := json.MarshalIndent(map[string]any{
		"auth-key":             adminKey,
		"proxy":                proxySecret,
		"image_retention_days": 15,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeSeed(sbx.ConfigPath, "config.json", string(cfgBytes)+"\n")

	accountsBytes, err := json.MarshalIndent([]map[string]any{
		{
			"id":            "acc-1",
			"source_type":   "web",
			"status":        "正常",
			"access_token":  accountToken,
			"refresh_token": refreshToken,
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeSeed(filepath.Join(sbx.DataDir, "accounts.json"), "data/accounts.json", string(accountsBytes)+"\n")

	keyRecord := testkit.SyntheticAPIKeyRecord("key-1", "BackupApp", userKey, []string{"chatgpt"}, true)
	keyHash, _ := keyRecord["key_hash"].(string)
	authKeysBytes, err := json.MarshalIndent(map[string]any{
		"items": []map[string]any{keyRecord},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeSeed(filepath.Join(sbx.DataDir, "auth_keys.json"), "data/auth_keys.json", string(authKeysBytes)+"\n")

	writeSeed(filepath.Join(sbx.DataDir, "channel_usage.json"), "data/channel_usage.json",
		`[{"id":"u-1","ts":1734825600,"trace_id":"tr-1","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","cost":{"credits":1}}]`+"\n")
	writeSeed(filepath.Join(sbx.DataDir, "image_index.json"), "data/image_index.json",
		`{"items":{"2026/12/22/test.png":{"rel":"2026/12/22/test.png","path":"2026/12/22/test.png","local":true,"size":12}}}`+"\n")
	writeSeed(filepath.Join(sbx.DataDir, "image_tags.json"), "data/image_tags.json",
		`{"2026/12/22/test.png":["featured"]}`+"\n")
	writeSeed(filepath.Join(sbx.DataDir, "image_tasks.json"), "data/image_tasks.json",
		`{"tasks":[{"id":"task-1","owner_id":"key-1","status":"success","model":"gpt-image-2"}]}`+"\n")
	writeSeed(filepath.Join(sbx.DataDir, "logs.jsonl"), "data/logs.jsonl",
		`{"id":"log-1","time":"2026-12-22 09:00:00","type":"call","summary":"POST /v1/images/generations"}`+"\n")
	writeSeed(filepath.Join(sbx.DataDir, "images", "2026", "12", "22", "test.png"),
		"data/images/2026/12/22/test.png", "\x89PNG\r\n\x1a\nTEST")

	// 写入不应被打包的噪声文件（.bak/.tmp/会话等）。
	for _, noise := range []string{
		sbx.ConfigPath + ".bak",
		filepath.Join(sbx.DataDir, "accounts.json.bak"),
		filepath.Join(sbx.DataDir, "accounts.json.tmp"),
		filepath.Join(sbx.DataDir, "admin_session.json"),
	} {
		if err := os.WriteFile(noise, []byte("noise-"+accountToken), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	store, err := config.Load(config.LoadOptions{
		Path:    sbx.ConfigPath,
		Version: "2.0.0",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	backupDir := ""
	if withBackupDir {
		backupDir = sbx.BackupDir
	}
	handler := NewWithOptions(Options{
		Config:  store,
		Logger:  observability.NewLogger(nil),
		Calls:   observability.NewCallRecorder(),
		Storage: storage.Memory{
			AuthKeys: []map[string]any{
				{"id": "user-1", "name": "LegacyUser", "role": "user", "key_hash": auth.HashKey(userKey), "enabled": true},
			},
		},
		BackupDir:  backupDir,
		DataDir:    sbx.DataDir,
		ConfigPath: sbx.ConfigPath,
		WebRoot:    sbx.WebRoot,
	})

	return &backupTestEnv{
		sandbox:     sbx,
		handler:     handler,
		adminKey:    adminKey,
		userKey:     userKey,
		secrets:     []string{adminKey, userKey, keyHash, accountToken, refreshToken, proxySecret, "proxypass888"},
		expectedRaw: expectedRaw,
	}
}

func doBackupHTTP(t *testing.T, handler http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := newAdminAuthedRequest(t, handler, token, method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func buildTestZIPBytes(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAdminBackupAuthAndMethodMatrix(t *testing.T) {
	env := newBackupTestEnv(t, true)

	// 未登录访问 → 401；应用 API Key 访问 → 401；缺 CSRF 的管理会话写请求 → 403。
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/backups", ""},
		{http.MethodPost, "/api/backups", `{}`},
		{http.MethodPost, "/api/backups/restore", `{"id":"x","target_data_dir":"y"}`},
	} {
		unauth := doBackupHTTP(t, env.handler, tc.method, tc.path, "", tc.body)
		if unauth.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth status = %d body=%s", tc.method, tc.path, unauth.Code, unauth.Body.String())
		}
		apiKeyRejected := doBackupHTTP(t, env.handler, tc.method, tc.path, env.userKey, tc.body)
		if apiKeyRejected.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s api key status = %d body=%s", tc.method, tc.path, apiKeyRejected.Code, apiKeyRejected.Body.String())
		}
		if tc.method == http.MethodPost {
			cookie, _ := loginAdminTestSession(t, env.handler, env.adminKey)
			noCSRFReq := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			noCSRFReq.AddCookie(cookie)
			noCSRFRec := httptest.NewRecorder()
			env.handler.ServeHTTP(noCSRFRec, noCSRFReq)
			if noCSRFRec.Code != http.StatusForbidden {
				t.Fatalf("%s %s missing CSRF status = %d body=%s", tc.method, tc.path, noCSRFRec.Code, noCSRFRec.Body.String())
			}
		}
	}

	// 非允许方法 → 405。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPut, "/api/backups"},
		{http.MethodDelete, "/api/backups"},
		{http.MethodGet, "/api/backups/restore"},
		{http.MethodHead, "/api/backups/restore"},
		{http.MethodDelete, "/api/backups/restore"},
	} {
		rec := doBackupHTTP(t, env.handler, tc.method, tc.path, env.adminKey, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status = %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminBackupNotConfiguredReturns503(t *testing.T) {
	env := newBackupTestEnv(t, false)

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/backups", ""},
		{http.MethodHead, "/api/backups", ""},
		{http.MethodPost, "/api/backups", `{}`},
		{http.MethodPost, "/api/backups/restore", `{}`},
	} {
		rec := doBackupHTTP(t, env.handler, tc.method, tc.path, env.adminKey, tc.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if tc.method == http.MethodHead {
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD must not return body, got %q", rec.Body.String())
			}
			continue
		}
		payload := decodeResult(t, rec)
		detail, _ := payload["detail"].(map[string]any)
		if detail["code"] != "backup_not_configured" {
			t.Fatalf("%s %s detail = %#v", tc.method, tc.path, detail)
		}
	}
}

func TestAdminBackupCreateListAndIsolatedRestoreRoundTrip(t *testing.T) {
	env := newBackupTestEnv(t, true)

	// 1. 初始空列表。
	listEmpty := doBackupHTTP(t, env.handler, http.MethodGet, "/api/backups", env.adminKey, "")
	if listEmpty.Code != http.StatusOK {
		t.Fatalf("empty list status = %d body=%s", listEmpty.Code, listEmpty.Body.String())
	}
	emptyPayload := decodeResult(t, listEmpty)
	if emptyPayload["total"] != float64(0) || emptyPayload["format_version"] != backup.FormatVersion {
		t.Fatalf("empty list payload = %#v", emptyPayload)
	}
	if items, ok := emptyPayload["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("empty items must be [], got %#v", emptyPayload["items"])
	}

	// HEAD /api/backups 无响应体。
	headRec := doBackupHTTP(t, env.handler, http.MethodHead, "/api/backups", env.adminKey, "")
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/backups status=%d len=%d", headRec.Code, headRec.Body.Len())
	}

	// 2. POST /api/backups 创建同版本备份。
	createRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups", env.adminKey, "")
	if createRec.Code != http.StatusOK {
		t.Fatalf("create backup status = %d body=%s", createRec.Code, createRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "POST /api/backups", createRec.Body.String(), env.secrets...)
	createPayload := decodeResult(t, createRec)
	itemMap, _ := createPayload["item"].(map[string]any)
	if createPayload["ok"] != true || itemMap == nil {
		t.Fatalf("create payload = %#v", createPayload)
	}
	backupID, _ := itemMap["id"].(string)
	fileName, _ := itemMap["file_name"].(string)
	if backupID == "" || fileName == "" || itemMap["format_version"] != backup.FormatVersion {
		t.Fatalf("created item = %#v", itemMap)
	}
	if itemMap["file_count"] != float64(len(env.expectedRaw)) {
		t.Fatalf("file_count = %v, want %d", itemMap["file_count"], len(env.expectedRaw))
	}

	// 3. GET /api/backups 返回脱敏列表，且忽略同目录下的非 v2 / 损坏 zip。
	if err := os.WriteFile(filepath.Join(env.sandbox.BackupDir, "corrupt.zip"), []byte("corrupt-"+env.secrets[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	listRec := doBackupHTTP(t, env.handler, http.MethodGet, "/api/backups", env.adminKey, "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", listRec.Code, listRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "GET /api/backups", listRec.Body.String(), env.secrets...)
	listPayload := decodeResult(t, listRec)
	listedItems, _ := listPayload["items"].([]any)
	if len(listedItems) != 1 {
		t.Fatalf("listed items = %#v", listPayload)
	}

	// 4. POST /api/backups/restore 恢复到全新独立目录并逐文件核对字节。
	restoreRoot := t.TempDir()
	targetDataDir := filepath.Join(restoreRoot, "new-data")
	targetConfigPath := filepath.Join(restoreRoot, "new-config.json")
	restoreBody, _ := json.Marshal(map[string]any{
		"id":                 backupID,
		"target_data_dir":    targetDataDir,
		"target_config_path": targetConfigPath,
	})
	restoreRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(restoreBody))
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("restore status = %d body=%s", restoreRec.Code, restoreRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "POST /api/backups/restore", restoreRec.Body.String(),
		append(append([]string{}, env.secrets...), targetDataDir, targetConfigPath, env.sandbox.DataDir)...)
	restorePayload := decodeResult(t, restoreRec)
	if restorePayload["ok"] != true || restorePayload["backup_id"] != backupID || restorePayload["restored_files"] != float64(len(env.expectedRaw)) {
		t.Fatalf("restore payload = %#v", restorePayload)
	}

	for archiveName, wantBytes := range env.expectedRaw {
		var dstPath string
		if archiveName == "config.json" {
			dstPath = targetConfigPath
		} else {
			dstPath = filepath.Join(targetDataDir, filepath.FromSlash(strings.TrimPrefix(archiveName, "data/")))
		}
		gotBytes, err := os.ReadFile(dstPath)
		if err != nil {
			t.Fatalf("missing restored file %s: %v", archiveName, err)
		}
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("restored file %s mismatch", archiveName)
		}
	}
}

func TestAdminBackupRejectsLegacySourceWith409(t *testing.T) {
	env := newBackupTestEnv(t, true)
	// 在源 DataDir 放入旧版 register.json → backup.ErrLegacySource → 409。
	if err := os.WriteFile(filepath.Join(env.sandbox.DataDir, "register.json"), []byte(`{"legacy":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups", env.adminKey, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("legacy source status = %d body=%s", rec.Code, rec.Body.String())
	}
	testkit.AssertNoSecrets(t, "legacy source error", rec.Body.String(), append(env.secrets, env.sandbox.DataDir)...)
	detail, _ := decodeResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "legacy_source_rejected" {
		t.Fatalf("detail = %#v", detail)
	}
}

func TestAdminBackupRestoreSecurityAndErrorMappings(t *testing.T) {
	env := newBackupTestEnv(t, true)

	// 先创建一份合法备份供目录保护与冲突测试使用。
	created := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups", env.adminKey, "")
	if created.Code != http.StatusOK {
		t.Fatalf("seed create failed: %d %s", created.Code, created.Body.String())
	}
	validItem := decodeResult(t, created)["item"].(map[string]any)
	validID := validItem["id"].(string)
	validFile := validItem["file_name"].(string)

	// 1. 路径穿越与非法 id / file_name → 400。
	for _, bad := range []map[string]any{
		{"id": "../escape", "target_data_dir": filepath.Join(t.TempDir(), "d")},
		{"id": `..\escape`, "target_data_dir": filepath.Join(t.TempDir(), "d")},
		{"file_name": "../outside.zip", "target_data_dir": filepath.Join(t.TempDir(), "d")},
		{"file_name": "nested/inside.zip", "target_data_dir": filepath.Join(t.TempDir(), "d")},
		{"file_name": "not-a-zip.txt", "target_data_dir": filepath.Join(t.TempDir(), "d")},
		{"file_name": ".hidden.zip", "target_data_dir": filepath.Join(t.TempDir(), "d")},
	} {
		raw, _ := json.Marshal(bad)
		rec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(raw))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("traversal input %v status = %d body=%s", bad, rec.Code, rec.Body.String())
		}
	}

	// 2. 不存在的备份 → 404。
	missingBody, _ := json.Marshal(map[string]any{
		"id":              "jovemage-backup-20990101T000000Z-deadbeef",
		"target_data_dir": filepath.Join(t.TempDir(), "d"),
	})
	missingRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(missingBody))
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing backup status = %d body=%s", missingRec.Code, missingRec.Body.String())
	}

	// 3. 禁止恢复到当前运行中的 s.DataDir、s.BackupDir 或覆盖 s.ConfigPath → 409。
	for _, conflictTarget := range []map[string]any{
		{"id": validID, "target_data_dir": env.sandbox.DataDir},
		{"id": validID, "target_data_dir": filepath.Join(env.sandbox.DataDir, "sub")},
		{"id": validID, "target_data_dir": env.sandbox.BackupDir},
		{"id": validID, "target_data_dir": filepath.Join(t.TempDir(), "clean-data"), "target_config_path": env.sandbox.ConfigPath},
	} {
		raw, _ := json.Marshal(conflictTarget)
		rec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(raw))
		if rec.Code != http.StatusConflict {
			t.Fatalf("active target protection %v status = %d body=%s", conflictTarget, rec.Code, rec.Body.String())
		}
		testkit.AssertNoSecrets(t, "active target conflict", rec.Body.String(),
			env.sandbox.DataDir, env.sandbox.BackupDir, env.sandbox.ConfigPath)
	}

	// 4. 目标目录非空 → backup.ErrTargetNotEmpty → 409，且原文件不被覆盖。
	nonEmptyDir := t.TempDir()
	keepFile := filepath.Join(nonEmptyDir, "keep.txt")
	if err := os.WriteFile(keepFile, []byte("keep-original"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonEmptyBody, _ := json.Marshal(map[string]any{
		"file_name":       validFile,
		"target_data_dir": nonEmptyDir,
	})
	nonEmptyRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(nonEmptyBody))
	if nonEmptyRec.Code != http.StatusConflict {
		t.Fatalf("non-empty target status = %d body=%s", nonEmptyRec.Code, nonEmptyRec.Body.String())
	}
	if detail := decodeResult(t, nonEmptyRec)["detail"].(map[string]any); detail["code"] != "target_not_empty" {
		t.Fatalf("detail = %#v", detail)
	}
	if got, _ := os.ReadFile(keepFile); string(got) != "keep-original" {
		t.Fatalf("existing file in non-empty target was altered: %q", got)
	}

	// 5. 旧格式无 manifest.json → backup.ErrIncompatibleFormat → 400。
	legacyZip := buildTestZIPBytes(t, map[string][]byte{
		"accounts.json": []byte(`[{"access_token":"` + env.secrets[3] + `"}]`),
	})
	if err := os.WriteFile(filepath.Join(env.sandbox.BackupDir, "legacy.zip"), legacyZip, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyTarget := filepath.Join(t.TempDir(), "legacy-out")
	legacyBody, _ := json.Marshal(map[string]any{
		"file_name":       "legacy.zip",
		"target_data_dir": legacyTarget,
	})
	legacyRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(legacyBody))
	if legacyRec.Code != http.StatusBadRequest {
		t.Fatalf("incompatible format status = %d body=%s", legacyRec.Code, legacyRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "incompatible format error", legacyRec.Body.String(), env.secrets...)
	if detail := decodeResult(t, legacyRec)["detail"].(map[string]any); detail["code"] != "incompatible_format" {
		t.Fatalf("detail = %#v", detail)
	}
	if _, err := os.Stat(legacyTarget); !os.IsNotExist(err) {
		t.Fatalf("failed restore must not create target directory")
	}

	// 6. SHA-256 完整性不匹配 → backup.ErrIntegrityCheck → 400。
	tamperedManifest, _ := json.Marshal(backup.Manifest{
		FormatVersion: backup.FormatVersion,
		BackupID:      "tampered",
		CreatedAt:     "2026-12-22T09:00:00Z",
		Files: []backup.ManifestEntry{
			{
				Name:   "data/accounts.json",
				Size:   2,
				SHA256: strings.Repeat("0", 64),
			},
		},
	})
	tamperedZip := buildTestZIPBytes(t, map[string][]byte{
		backup.ManifestFileName: tamperedManifest,
		"data/accounts.json":    []byte(`[]`),
	})
	if err := os.WriteFile(filepath.Join(env.sandbox.BackupDir, "tampered.zip"), tamperedZip, 0o600); err != nil {
		t.Fatal(err)
	}
	tamperedTarget := filepath.Join(t.TempDir(), "tampered-out")
	tamperedBody, _ := json.Marshal(map[string]any{
		"file_name":       "tampered.zip",
		"target_data_dir": tamperedTarget,
	})
	tamperedRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(tamperedBody))
	if tamperedRec.Code != http.StatusBadRequest {
		t.Fatalf("tampered archive status = %d body=%s", tamperedRec.Code, tamperedRec.Body.String())
	}
	if detail := decodeResult(t, tamperedRec)["detail"].(map[string]any); detail["code"] != "integrity_check_failed" {
		t.Fatalf("detail = %#v", detail)
	}
	if _, err := os.Stat(tamperedTarget); !os.IsNotExist(err) {
		t.Fatalf("tampered restore must not commit target directory")
	}

	// 7. 归档内 zip-slip 条目 → backup.ErrArchiveSecurity → 400。
	zipSlip := buildTestZIPBytes(t, map[string][]byte{
		backup.ManifestFileName: tamperedManifest,
		"../evil.json":          []byte(`{}`),
	})
	if err := os.WriteFile(filepath.Join(env.sandbox.BackupDir, "zipslip.zip"), zipSlip, 0o600); err != nil {
		t.Fatal(err)
	}
	slipBody, _ := json.Marshal(map[string]any{
		"file_name":       "zipslip.zip",
		"target_data_dir": filepath.Join(t.TempDir(), "slip-out"),
	})
	slipRec := doBackupHTTP(t, env.handler, http.MethodPost, "/api/backups/restore", env.adminKey, string(slipBody))
	if slipRec.Code != http.StatusBadRequest {
		t.Fatalf("zip-slip status = %d body=%s", slipRec.Code, slipRec.Body.String())
	}
	if detail := decodeResult(t, slipRec)["detail"].(map[string]any); detail["code"] != "archive_security_violation" {
		t.Fatalf("detail = %#v", detail)
	}
}
