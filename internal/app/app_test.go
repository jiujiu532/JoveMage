package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type appAdminSession struct {
	cookie *http.Cookie
	csrf   string
}

func loginAppAdmin(t *testing.T, application *App, password string) appAdminSession {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/login", bytes.NewReader(payload))
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /auth/login failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatal("POST /auth/login did not issue session cookie")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	csrf, _ := body["csrf_token"].(string)
	if csrf == "" {
		t.Fatal("POST /auth/login did not return csrf_token")
	}
	return appAdminSession{cookie: sessionCookie, csrf: csrf}
}

func (s appAdminSession) newRequest(method, path, body string) *http.Request {
	target := path
	if strings.HasPrefix(target, "/") {
		target = "http://127.0.0.1" + target
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = "127.0.0.1"
	req.AddCookie(s.cookie)
	if auth.IsMutatingMethod(method) {
		req.Header.Set(auth.CSRFHeaderName, s.csrf)
		req.Header.Set("Origin", "http://127.0.0.1")
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func newAppAdminRequest(t *testing.T, application *App, password, method, path, body string) *http.Request {
	t.Helper()
	return loginAppAdmin(t, application, password).newRequest(method, path, body)
}

func TestNewServesHealthWithoutPython(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
}

// TestFreshEmptyDirColdStartWriteShutdownAndRestart 验证 P2 全新安装单进程闭环（AC2、R4）：
// 全新尚不存在的空目录 + 新配置文件路径 + 环境变量密钥可一键单进程启动，不将环境变量
// 密钥写入 config.json，支持直接写入配置/账号/API 用户/用量数据、优雅停机并在重启后
// 完整读回，且全程不产生 register.json 或 go_migrate。
func TestFreshEmptyDirColdStartWriteShutdownAndRestart(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "fresh-env-admin-secret")
	root := t.TempDir()
	dataDir := filepath.Join(root, "fresh-data")
	configPath := filepath.Join(root, "conf", "config.json")

	first, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatalf("fresh cold start failed: %v", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if wantBackupDir := filepath.Join(dataDir, "backups"); first.BackupDir != wantBackupDir {
		t.Fatalf("BackupDir = %q, want %q", first.BackupDir, wantBackupDir)
	}
	// 数据目录与新配置文件已自动初始化。
	if info, statErr := os.Stat(dataDir); statErr != nil || !info.IsDir() {
		t.Fatalf("expected fresh dataDir to be created as directory: %v", statErr)
	}
	initCfgBytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("expected config file to be initialized: %v", err)
	}
	if strings.Contains(string(initCfgBytes), "fresh-env-admin-secret") {
		t.Fatalf("env auth key must never be persisted to disk config.json: %s", initCfgBytes)
	}
	if !strings.Contains(string(initCfgBytes), "log_levels") {
		t.Fatalf("initialized config should contain default log_levels: %s", initCfgBytes)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- first.Run(ctx)
	}()

	firstSess := loginAppAdmin(t, first, "fresh-env-admin-secret")
	do := func(app *App, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := firstSess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 单进程直接写入配置、账号、子密钥与用量流水（无需任何迁移控制面切换）。
	if rec := do(first, http.MethodPost, "/api/settings", `{"base_url":"https://studio.example.test"}`); rec.Code != http.StatusOK {
		cancel()
		<-runDone
		t.Fatalf("POST /api/settings = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(first, http.MethodPost, "/api/accounts", `{"tokens":["tok-fresh-1"]}`); rec.Code != http.StatusOK {
		cancel()
		<-runDone
		t.Fatalf("POST /api/accounts = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(first, http.MethodPost, "/api/keys", `{"name":"FreshStudioKey"}`); rec.Code != http.StatusOK {
		cancel()
		<-runDone
		t.Fatalf("POST /api/keys = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(first, http.MethodPost, "/api/usage/append", `{"id":"u-fresh-1","trace_id":"tr-1","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success"}`); rec.Code != http.StatusOK {
		cancel()
		<-runDone
		t.Fatalf("POST /api/usage/append = %d %s", rec.Code, rec.Body.String())
	}

	// 优雅停机。
	cancel()
	select {
	case runErr := <-runDone:
		if runErr != nil {
			t.Fatalf("first.Run graceful shutdown error: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first.Run did not exit on context cancel")
	}

	assertNoLegacyArtifacts(t, dataDir, configPath)

	// 原地重启第二个实例，验证所有持久化数据完好且无旧版残留。
	second, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		BackupDir:  filepath.Join(root, "custom-backups"),
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatalf("restart failed: %v", err)
	}
	if want := filepath.Join(root, "custom-backups"); second.BackupDir != want {
		t.Fatalf("explicit BackupDir = %q, want %q", second.BackupDir, want)
	}
	if got := second.Config.BaseURL(); got != "https://studio.example.test" {
		t.Fatalf("restarted BaseURL = %q, want https://studio.example.test", got)
	}
	if snaps := second.Accounts.Snapshot(accounts.Filter{}); len(snaps) != 1 {
		t.Fatalf("restarted account pool len = %d, want 1", len(snaps))
	}
	loadedAccounts := second.Storage.LoadAccounts()
	if len(loadedAccounts) != 1 || loadedAccounts[0]["access_token"] != "tok-fresh-1" {
		t.Fatalf("restarted LoadAccounts = %#v", loadedAccounts)
	}
	loadedKeys := second.Storage.LoadAuthKeys()
	if len(loadedKeys) != 1 || loadedKeys[0]["name"] != "FreshStudioKey" {
		t.Fatalf("restarted LoadAuthKeys = %#v", loadedKeys)
	}
	loadedUsage := second.Storage.LoadChannelUsage()
	if len(loadedUsage) != 1 || loadedUsage[0]["id"] != "u-fresh-1" {
		t.Fatalf("restarted LoadChannelUsage = %#v", loadedUsage)
	}
	afterCfgBytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(afterCfgBytes), "fresh-env-admin-secret") {
		t.Fatalf("env auth key leaked into config.json after settings update: %s", afterCfgBytes)
	}
	assertNoLegacyArtifacts(t, dataDir, configPath)
}

// TestEnvBootstrappedAdminPasswordResetPersistsAcrossAppRestart 验证携带 CHATGPT2API_AUTH_KEY
// 环境变量引导启动后，通过 POST /api/auth/password 修改管理员密码，带着同一环境变量重启
// app.New 后旧引导口令返回 401 拒绝，新密码返回 200 登录成功。
func TestEnvBootstrappedAdminPasswordResetPersistsAcrossAppRestart(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "boot-pw")
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "config.json")

	first, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("first app start failed: %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })

	sess := loginAppAdmin(t, first, "boot-pw")
	resetReq := sess.newRequest(http.MethodPost, "/api/auth/password", `{"current_password":"boot-pw","new_password":"new-pw-2026"}`)
	resetRec := httptest.NewRecorder()
	first.Handler().ServeHTTP(resetRec, resetReq)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/password = %d %s", resetRec.Code, resetRec.Body.String())
	}
	_ = first.Close()

	// 带着同一 CHATGPT2API_AUTH_KEY="boot-pw" 环境变量模拟进程重启。
	restarted, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("restarted app failed: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })

	oldLoginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/login", strings.NewReader(`{"password":"boot-pw"}`))
	oldLoginReq.Host = "127.0.0.1"
	oldLoginReq.Header.Set("Content-Type", "application/json")
	oldLoginRec := httptest.NewRecorder()
	restarted.Handler().ServeHTTP(oldLoginRec, oldLoginReq)
	if oldLoginRec.Code != http.StatusUnauthorized {
		t.Fatalf("old env bootstrap password must be 401 after restart, got %d body=%s", oldLoginRec.Code, oldLoginRec.Body.String())
	}

	newSess := loginAppAdmin(t, restarted, "new-pw-2026")
	settingsRec := httptest.NewRecorder()
	restarted.Handler().ServeHTTP(settingsRec, newSess.newRequest(http.MethodGet, "/api/settings", ""))
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings with new password session = %d %s", settingsRec.Code, settingsRec.Body.String())
	}
}

// TestNewRejectsLegacyDataDirAndLegacyConfigWithoutDestroyingFiles 验证 R4 全新安装门禁：
// 数据目录含旧版 register.json 或 go_migrate、路径为普通文件、或 config.json 含 go_migrate 时，
// 组合根直接 fail-closed 拒绝启动，且绝不删除、清空或改写原有文件。
func TestNewRejectsLegacyDataDirAndLegacyConfigWithoutDestroyingFiles(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "fresh-env-admin-secret")

	t.Run("data_dir_with_register_json", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "legacy-data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		regPath := filepath.Join(dataDir, "register.json")
		orig := []byte("{\"legacy_register\":true}\n")
		if err := os.WriteFile(regPath, orig, 0o644); err != nil {
			t.Fatal(err)
		}
		missingCfg := filepath.Join(root, "should-not-create-config.json")

		_, err := New(Options{
			ConfigPath: missingCfg,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
		})
		if !errors.Is(err, storage.ErrLegacyDataDir) {
			t.Fatalf("expected storage.ErrLegacyDataDir, got %v", err)
		}
		got, readErr := os.ReadFile(regPath)
		if readErr != nil || !bytes.Equal(got, orig) {
			t.Fatalf("register.json was destroyed or altered: err=%v got=%q", readErr, got)
		}
		if _, statErr := os.Stat(missingCfg); !os.IsNotExist(statErr) {
			t.Fatalf("rejected startup must not initialize new config file: %v", statErr)
		}
	})

	t.Run("data_dir_with_go_migrate", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "legacy-migrate-data")
		ownerFile := filepath.Join(dataDir, "go_migrate", "owners", "settings.json")
		if err := os.MkdirAll(filepath.Dir(ownerFile), 0o755); err != nil {
			t.Fatal(err)
		}
		orig := []byte("{\"domain\":\"settings\",\"owner\":\"python\"}\n")
		if err := os.WriteFile(ownerFile, orig, 0o644); err != nil {
			t.Fatal(err)
		}
		missingCfg := filepath.Join(root, "should-not-create-config.json")

		_, err := New(Options{
			ConfigPath: missingCfg,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
		})
		if !errors.Is(err, storage.ErrLegacyDataDir) {
			t.Fatalf("expected storage.ErrLegacyDataDir, got %v", err)
		}
		got, readErr := os.ReadFile(ownerFile)
		if readErr != nil || !bytes.Equal(got, orig) {
			t.Fatalf("go_migrate file was destroyed or altered: err=%v got=%q", readErr, got)
		}
		if _, statErr := os.Stat(missingCfg); !os.IsNotExist(statErr) {
			t.Fatalf("rejected startup must not initialize new config file: %v", statErr)
		}
	})

	t.Run("data_dir_is_regular_file", func(t *testing.T) {
		root := t.TempDir()
		fileAsDir := filepath.Join(root, "not-a-dir")
		orig := []byte("regular-file-content")
		if err := os.WriteFile(fileAsDir, orig, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := New(Options{
			ConfigPath: filepath.Join(root, "should-not-create.json"),
			DataDir:    fileAsDir,
			Listen:     "127.0.0.1:0",
		})
		if !errors.Is(err, storage.ErrInvalidDataDir) {
			t.Fatalf("expected storage.ErrInvalidDataDir, got %v", err)
		}
		got, readErr := os.ReadFile(fileAsDir)
		if readErr != nil || !bytes.Equal(got, orig) {
			t.Fatalf("regular file at DataDir was altered: err=%v got=%q", readErr, got)
		}
	})

	t.Run("config_json_with_go_migrate", func(t *testing.T) {
		root := t.TempDir()
		legacyCfg := filepath.Join(root, "config.json")
		origCfg := []byte("{\n  \"auth-key\": \"legacy-key\",\n  \"go_migrate\": {\"settings\": {\"enabled\": true}}\n}\n")
		if err := os.WriteFile(legacyCfg, origCfg, 0o644); err != nil {
			t.Fatal(err)
		}
		uncreatedDataDir := filepath.Join(root, "fresh-data-not-created")

		_, err := New(Options{
			ConfigPath: legacyCfg,
			DataDir:    uncreatedDataDir,
			Listen:     "127.0.0.1:0",
		})
		var legacyErr *config.LegacyConfigError
		if !errors.As(err, &legacyErr) {
			t.Fatalf("expected *config.LegacyConfigError, got %T: %v", err, err)
		}
		gotCfg, readErr := os.ReadFile(legacyCfg)
		if readErr != nil || !bytes.Equal(gotCfg, origCfg) {
			t.Fatalf("legacy config.json was altered: err=%v got=%q", readErr, gotCfg)
		}
		if _, statErr := os.Stat(uncreatedDataDir); !os.IsNotExist(statErr) {
			t.Fatalf("rejected config startup must not create dataDir: %v", statErr)
		}
	})
}

// TestSameVersionBackupExportRestoreAndStartApp 验证同版本备份导出 → 独立新空目录恢复 →
// 直接 app.New 启动并读回一致账号与配置记录的完整闭环（AC2、AC4）。
func TestSameVersionBackupExportRestoreAndStartApp(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	srcRoot := t.TempDir()
	srcDataDir := filepath.Join(srcRoot, "data")
	srcConfigPath := filepath.Join(srcRoot, "config.json")
	if err := os.WriteFile(srcConfigPath, []byte(`{"auth-key":"backup-admin-key","base_url":"https://origin.example.test"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	srcApp, err := New(Options{
		ConfigPath: srcConfigPath,
		DataDir:    srcDataDir,
		Env:        noEnv,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: srcDataDir}),
	})
	if err != nil {
		t.Fatalf("source app start failed: %v", err)
	}

	srcSess := loginAppAdmin(t, srcApp, "backup-admin-key")
	doSrc := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := srcSess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		srcApp.Handler().ServeHTTP(rec, req)
		return rec
	}

	if rec := doSrc(http.MethodPost, "/api/settings", `{"base_url":"https://backed-up.example.test"}`); rec.Code != http.StatusOK {
		t.Fatalf("source settings update = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doSrc(http.MethodPost, "/api/accounts", `{"tokens":["tok-backup-alpha","tok-backup-beta"]}`); rec.Code != http.StatusOK {
		t.Fatalf("source accounts create = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doSrc(http.MethodPost, "/api/keys", `{"name":"BackupClient"}`); rec.Code != http.StatusOK {
		t.Fatalf("source api key create = %d %s", rec.Code, rec.Body.String())
	}

	summary, err := backup.Create(context.Background(), backup.CreateOptions{
		BackupDir:  srcApp.BackupDir,
		DataDir:    srcDataDir,
		ConfigPath: srcApp.Config.Path(),
		AppVersion: srcApp.Config.Version(),
	})
	if err != nil {
		t.Fatalf("backup.Create failed: %v", err)
	}
	archivePath := filepath.Join(srcApp.BackupDir, summary.FileName)

	dstRoot := t.TempDir()
	dstDataDir := filepath.Join(dstRoot, "restored-data")
	dstConfigPath := filepath.Join(dstRoot, "restored-config.json")
	restoreRes, err := backup.Restore(context.Background(), backup.RestoreOptions{
		ArchivePath:      archivePath,
		TargetDataDir:    dstDataDir,
		TargetConfigPath: dstConfigPath,
	})
	if err != nil {
		t.Fatalf("backup.Restore failed: %v", err)
	}
	if restoreRes.FormatVersion != backup.FormatVersion {
		t.Fatalf("FormatVersion = %q, want %q", restoreRes.FormatVersion, backup.FormatVersion)
	}

	// 在恢复后的独立新目录与配置文件上直接启动新单进程实例（无需环境变量密钥）。
	restoredApp, err := New(Options{
		ConfigPath: dstConfigPath,
		DataDir:    dstDataDir,
		Env:        noEnv,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dstDataDir}),
	})
	if err != nil {
		t.Fatalf("restored app start failed: %v", err)
	}
	if got := restoredApp.Config.BaseURL(); got != "https://backed-up.example.test" {
		t.Fatalf("restored BaseURL = %q, want https://backed-up.example.test", got)
	}
	if snaps := restoredApp.Accounts.Snapshot(accounts.Filter{}); len(snaps) != 2 {
		t.Fatalf("restored account pool len = %d, want 2", len(snaps))
	}
	restoredAccounts := restoredApp.Storage.LoadAccounts()
	if len(restoredAccounts) != 2 {
		t.Fatalf("restored LoadAccounts = %#v", restoredAccounts)
	}
	seenTokens := map[string]bool{}
	for _, acc := range restoredAccounts {
		if tok, ok := acc["access_token"].(string); ok {
			seenTokens[tok] = true
		}
	}
	if !seenTokens["tok-backup-alpha"] || !seenTokens["tok-backup-beta"] {
		t.Fatalf("restored account tokens mismatch: %#v", restoredAccounts)
	}
	restoredKeys := restoredApp.Storage.LoadAuthKeys()
	if len(restoredKeys) != 1 || restoredKeys[0]["name"] != "BackupClient" {
		t.Fatalf("restored LoadAuthKeys = %#v", restoredKeys)
	}
	// 通过 HTTP 管理接口验证恢复后的配置与凭据可直接登录会话访问。
	restoredReq := newAppAdminRequest(t, restoredApp, "backup-admin-key", http.MethodGet, "/api/settings", "")
	restoredRec := httptest.NewRecorder()
	restoredApp.Handler().ServeHTTP(restoredRec, restoredReq)
	if restoredRec.Code != http.StatusOK {
		t.Fatalf("restored GET /api/settings = %d %s", restoredRec.Code, restoredRec.Body.String())
	}
	assertNoLegacyArtifacts(t, dstDataDir, dstConfigPath)
}

func assertNoLegacyArtifacts(t *testing.T, dataDir, configPath string) {
	t.Helper()
	for _, legacyName := range []string{"register.json", "register.json.bak", "go_migrate"} {
		target := filepath.Join(dataDir, legacyName)
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Fatalf("unexpected legacy artifact %s exists (err=%v)", target, err)
		}
	}
	if configPath != "" {
		if raw, err := os.ReadFile(configPath); err == nil {
			if strings.Contains(string(raw), "go_migrate") {
				t.Fatalf("config.json must not contain go_migrate: %s", raw)
			}
		}
	}
}

func TestNewReportsUnsupportedStorageBackend(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	// 显式指定 postgres 但缺少 STORAGE_DSN 时，P2 组合根必须直接 fail-closed，绝不回落 SQLite。
	t.Setenv("STORAGE_BACKEND", "postgres")
	if _, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
	}); !errors.Is(err, storage.ErrMissingDSN) {
		t.Fatalf("postgres without DSN = %v, want storage.ErrMissingDSN", err)
	}

	// 注入 storage.Unsupported 时，匿名 /health 返回最小 503 {"status":"unavailable"}（R10 / AC10）。
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Unsupported{Kind: "postgres", Reason: "unsupported_storage_backend"},
	})
	if err != nil {
		t.Fatal(err)
	}
	backendInfo := application.Storage.Backend()
	if backendInfo.Type != "postgres" || backendInfo.OK || backendInfo.Status != "unsupported" {
		t.Fatalf("storage backend = %+v", backendInfo)
	}

	req := httptest.NewRequest(http.MethodGet, "/health?format=json", nil)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"status":"unavailable"}` {
		t.Fatalf("health body = %q, want minimal unavailable payload", rec.Body.String())
	}
}

func TestNewWiresMemoryAccountPoolAndTaskManager(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	mgr := tasks.NewManager()
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Accounts:   pool,
		Tasks:      mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if application.Accounts != pool {
		t.Fatal("account pool was not injected")
	}
	if application.Tasks != mgr {
		t.Fatal("task manager was not injected")
	}
}

func TestNewSharesTaskManagerWithTasksAPI(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	mgr := tasks.NewManager()
	if _, err := mgr.Submit(tasks.SubmitOptions{Type: "account.refresh", Tier: tasks.TierHeavy}, nil); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Tasks:      mgr,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodGet, "/api/tasks", "")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/tasks = %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	items, ok := payload["tasks"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("/api/tasks must read the shared task manager: %#v", payload)
	}
}

// TestNewTaskCheckpointRecoversAcrossAppRestart 验证组合根在显式 TaskCheckpointPath 时
// 创建可恢复 Manager，二次启动从同一 checkpoint 恢复已提交任务。
func TestNewTaskCheckpointRecoversAcrossAppRestart(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dir := t.TempDir()
	checkpoint := filepath.Join(dir, "tasks.json")
	dataDir := filepath.Join(dir, "data")

	first, err := New(Options{
		ConfigPath:         filepath.Join(dir, "config.json"),
		DataDir:            dataDir,
		Listen:             "127.0.0.1:0",
		TaskCheckpointPath: checkpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if _, err := first.Tasks.Submit(tasks.SubmitOptions{Type: "media_generate", Total: 1, Tier: tasks.TierHeavy, ID: "app-task-1"}, func(ctx context.Context, task tasks.Handle) error {
		task.Bump(100, map[string]any{"produced": true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitAppStatus(t, first.Tasks, "app-task-1", tasks.StatusCompleted)
	if err := first.Tasks.Persist(); err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	second, err := New(Options{
		ConfigPath:         filepath.Join(dir, "config.json"),
		DataDir:            dataDir,
		Listen:             "127.0.0.1:0",
		TaskCheckpointPath: checkpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	snap, ok := second.Tasks.Get("app-task-1")
	if !ok || snap.Status != tasks.StatusCompleted {
		t.Fatalf("recovered task = %+v ok=%v", snap, ok)
	}
}

func TestNewWiresMediaGalleryFromDataDir(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "2026", "08", "a.png"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_index.json"), []byte(`{"items":{"2026/08/a.png":{"rel":"2026/08/a.png","size":5,"created_at":"2026-08-20 10:00:00","date":"2026-08-20"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_tags.json"), []byte(`{"2026/08/a.png":["studio","keep"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Media == nil {
		t.Fatal("media gallery was not wired")
	}

	sess := loginAppAdmin(t, application, "local-dev-key")
	do := func(method, path string, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := sess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "/api/images", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images = %d %s", rec.Code, rec.Body.String())
	}
	var list map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list["total"].(float64) != 1 {
		t.Fatalf("/api/images total = %v body=%s", list["total"], rec.Body.String())
	}

	rec = do(http.MethodGet, "/api/images/tags", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images/tags = %d %s", rec.Code, rec.Body.String())
	}
	var tags map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &tags); err != nil {
		t.Fatal(err)
	}
	items, ok := tags["tags"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("/api/images/tags = %#v", tags)
	}

	rec = do(http.MethodGet, "/api/images/storage", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/images/storage = %d %s", rec.Code, rec.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats["image_count"].(float64) != 1 {
		t.Fatalf("storage image_count = %v body=%s", stats["image_count"], rec.Body.String())
	}
	if stats["image_size_bytes"].(float64) != 5 {
		t.Fatalf("storage image_size_bytes = %v", stats["image_size_bytes"])
	}
	for _, key := range []string{"disk_total_mb", "disk_used_mb", "disk_free_mb"} {
		if value, ok := stats[key].(float64); !ok || value < 0 {
			t.Fatalf("%s = %v", key, stats[key])
		}
	}
}

// TestNewWiresGalleryTagsSharedWithHTTPServer 验证组合根只从 Gallery 自身暴露的
// JSONCatalog/JSONTagStore 同源 path 装配 GalleryTags 写域，并把同一 repository 注入 HTTP。
func TestNewWiresGalleryTagsSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "image_index.json"), []byte(`{"items":{"2026/08/a.png":{"rel":"2026/08/a.png","local":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tagsPath := filepath.Join(dataDir, "image_tags.json")
	application, err := New(Options{ConfigPath: configPath, DataDir: dataDir, Listen: "127.0.0.1:0", Storage: storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir})})
	if err != nil {
		t.Fatal(err)
	}
	if application.GalleryTags == nil {
		t.Fatal("JSON Gallery must assemble GalleryTags")
	}
	if application.apiServer.GalleryTags != application.GalleryTags {
		t.Fatal("HTTP server must receive the exact same GalleryTags repository")
	}
	if _, err := os.Stat(tagsPath); !os.IsNotExist(err) {
		t.Fatalf("startup must not pre-create image_tags.json: %v", err)
	}
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/images/tags", `{"path":"2026/08/a.png","tags":["studio"]}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("set tags=%d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["generation"] != float64(1) {
		t.Fatalf("generation=%#v", payload)
	}
	raw, err := os.ReadFile(tagsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"2026/08/a.png"`) || !strings.Contains(string(raw), `"studio"`) {
		t.Fatalf("wrong tags path written: %s", raw)
	}
}

func TestNewGalleryTagsInjectionAndNonJSONGalleryFailClosed(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := &galleryRepoStub{}
	application, err := New(Options{
		ConfigPath:  filepath.Join(t.TempDir(), "config.json"),
		DataDir:     t.TempDir(),
		Listen:      "127.0.0.1:0",
		Media:       &media.Gallery{Catalog: media.NewMemoryCatalog(), Tags: media.NewMemoryTagStore()},
		GalleryTags: injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if application.GalleryTags != injected || application.apiServer.GalleryTags != injected {
		t.Fatal("explicit GalleryTags repository must be preserved and shared")
	}

	dataDir := t.TempDir()
	application2, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Media:      &media.Gallery{Catalog: media.NewMemoryCatalog(), Tags: media.NewMemoryTagStore()},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application2.Close() })
	if application2.GalleryTags != nil || application2.apiServer.GalleryTags != nil {
		t.Fatal("non-JSON Gallery must not guess a writer path from DataDir")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "image_tags.json")); !os.IsNotExist(err) {
		t.Fatalf("composition root created guessed image_tags.json: %v", err)
	}
}

type galleryRepoStub struct{}

func (*galleryRepoStub) Generation() uint64 { return 0 }
func (*galleryRepoStub) SetTags(context.Context, string, []string, media.GalleryWriteMeta, media.GalleryActor) (media.GalleryTagResult, error) {
	return media.GalleryTagResult{}, nil
}
func (*galleryRepoStub) DeleteTag(context.Context, string, media.GalleryWriteMeta, media.GalleryActor) (media.GalleryTagResult, error) {
	return media.GalleryTagResult{}, nil
}

func TestOpenMediaGallerySkipsWebDAVOnlyMode(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": "test-admin",
		"image_storage": map[string]any{
			"enabled": true,
			"mode":    "webdav",
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("webdav-only mode must not wire a local blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("webdav-only mode must not wire a thumbnail store")
	}
	if gallery.Catalog == nil || gallery.Tags == nil {
		t.Fatal("catalog/tags should still be wired in webdav mode")
	}
}

func TestOpenMediaGalleryDoesNotCreateImagesDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("missing images dir must not wire a blob store")
	}
	if _, err := os.Stat(dataDir); err == nil {
		t.Fatal("openMediaGallery must not create the data dir")
	}
	if gallery.Catalog == nil || gallery.Tags == nil {
		t.Fatal("catalog/tags should be wired as empty stores even when files are missing")
	}
}

func TestOpenMediaGalleryDoesNotCreateThumbnailsDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("missing thumbnails dir must not wire a thumbnail store")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "image_thumbnails")); err == nil {
		t.Fatal("openMediaGallery must not create the image_thumbnails dir")
	}
}

func TestOpenMediaGalleryWiresThumbnailsFromExistingDir(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(filepath.Join(thumbDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails == nil {
		t.Fatal("existing thumbnails dir should wire a thumbnail store")
	}
	if media.RootsOverlap(gallery.Blobs.Root(), gallery.Thumbnails.Root()) {
		t.Fatalf("blob root %q and thumbnail root %q must not overlap", gallery.Blobs.Root(), gallery.Thumbnails.Root())
	}
}

func TestOpenMediaGallerySkipsThumbnailsWithoutBlobRoot(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs != nil {
		t.Fatal("missing images dir must not wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("thumbnail store must not be wired without a local blob root")
	}
}

func TestOpenMediaGallerySkipsThumbnailsWhenRootsOverlap(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(imagesDir, "image_thumbnails")
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("overlapping thumbnail root must not be wired")
	}
}

func TestOpenMediaGallerySkipsThumbnailsWhenSymlinkResolvesUnderImages(t *testing.T) {
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "thumb-cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.Symlink(filepath.Join(imagesDir, "thumb-cache"), thumbDir); err != nil {
		t.Skipf("symlink unavailable on this host: %v", err)
	}

	gallery := openMediaGallery(store, dataDir)
	if gallery.Blobs == nil {
		t.Fatal("existing images dir should wire a blob store")
	}
	if gallery.Thumbnails != nil {
		t.Fatal("thumbnail symlink resolving inside images must not be wired")
	}
}

func TestSamePathDirResolvesSymlinkAlias(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable on this host: %v", err)
	}

	if !samePathDir(filepath.Join(linkDir, "a.json"), filepath.Join(realDir, "b.json")) {
		t.Fatalf("samePathDir should recognize symlink alias: %q vs %q",
			filepath.Join(linkDir, "a.json"), filepath.Join(realDir, "b.json"))
	}
	if !samePathDir(filepath.Join(realDir, "a.json"), filepath.Join(realDir, "b.json")) {
		t.Fatal("samePathDir should match identical real dirs")
	}
	other := filepath.Join(base, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if samePathDir(filepath.Join(linkDir, "a.json"), filepath.Join(other, "c.json")) {
		t.Fatal("samePathDir incorrectly matched distinct directories")
	}
}

func TestSamePathDirFailClosedOnMissingDir(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "does-not-exist")
	if samePathDir(filepath.Join(missing, "a.json"), filepath.Join(missing, "b.json")) {
		t.Fatal("samePathDir should fail-closed when directory is missing")
	}
	if samePathDir(filepath.Join(missing, "a.json"), filepath.Join(t.TempDir(), "b.json")) {
		t.Fatal("samePathDir should fail-closed when one directory is missing")
	}
}

func TestNewWiresMediaStaticRoutes(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	imagesDir := filepath.Join(dataDir, "images")
	if err := os.MkdirAll(filepath.Join(imagesDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "2026", "08", "a.png"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	thumbDir := filepath.Join(dataDir, "image_thumbnails")
	if err := os.MkdirAll(filepath.Join(thumbDir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(thumbDir, "2026", "08", "a.png.png"), []byte("thumb"), 0o644); err != nil {
		t.Fatal(err)
	}

	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 未鉴权请求进入外部 API Key 分支，必须返回 401 且保留无凭据跨域头供第三方网页读取错误。
	unauthReq := httptest.NewRequest(http.MethodGet, "/images/2026/08/a.png", nil)
	unauthRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed image expected 401, got %d body=%q", unauthRec.Code, unauthRec.Body.String())
	}
	if origin := unauthRec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("unauthed image cors origin = %q, want *", origin)
	}

	sess := loginAppAdmin(t, application, "local-dev-key")

	req := sess.newRequest(http.MethodGet, "/images/2026/08/a.png", "")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("admin image = %d body=%q", rec.Code, rec.Body.String())
	}
	if ctype := rec.Header().Get("Content-Type"); ctype != "image/png" {
		t.Fatalf("admin image content-type = %q", ctype)
	}
	// 管理员会话 Cookie 读图分支严守同源（P1-Q1 / W-5）：不暴露 Allow-Origin 且设置 CORP: same-origin。
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "" {
		t.Fatalf("admin image must not expose cors origin, got %q", origin)
	}
	if corp := rec.Header().Get("Cross-Origin-Resource-Policy"); corp != "same-origin" {
		t.Fatalf("admin image CORP = %q, want same-origin", corp)
	}

	req = sess.newRequest(http.MethodGet, "/image-thumbnails/2026/08/a.png", "")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "thumb" {
		t.Fatalf("admin thumbnail = %d body=%q", rec.Code, rec.Body.String())
	}

	req = sess.newRequest(http.MethodHead, "/images/2026/08/a.png", "")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("admin image HEAD = %d body=%q", rec.Code, rec.Body.String())
	}

	req = sess.newRequest(http.MethodGet, "/image-thumbnails/2026/08/missing.png", "")
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing thumbnail = %d body=%q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(thumbDir, "2026", "08", "missing.png.png")); err == nil {
		t.Fatal("missing thumbnail GET must not create a cache file")
	}
}

func TestNewMediaStaticRoutesFailSafeWhenUnwired(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Memory{},
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := loginAppAdmin(t, application, "local-dev-key")
	for _, path := range []string{"/images/x.png", "/image-thumbnails/x.png"} {
		unauthRec := httptest.NewRecorder()
		application.Handler().ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, path, nil))
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthed %s = %d body=%q", path, unauthRec.Code, unauthRec.Body.String())
		}
		if origin := unauthRec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
			t.Fatalf("unauthed %s cors origin = %q, want *", path, origin)
		}
		req := sess.newRequest(http.MethodGet, path, "")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d body=%q", path, rec.Code, rec.Body.String())
		}
		if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "" {
			t.Fatalf("admin %s must not expose cors origin, got %q", path, origin)
		}
		if corp := rec.Header().Get("Cross-Origin-Resource-Policy"); corp != "same-origin" {
			t.Fatalf("admin %s CORP = %q, want same-origin", path, corp)
		}
	}
}

func TestNewWiresProxyRegistryLoadedFromConfig(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{
		"auth-key": "local-dev-key",
		"proxy_profiles": [{"id": "office", "proxy": "http://user:pass@office:8080"}],
		"proxy_groups": [{"id": "east", "nodes": [{"id": "n1", "url": "http://east:1080"}]}],
		"account_groups": [{"id": "sales", "proxy": "group:east"}],
		"proxy": "http://default:9090",
		"fallback_proxy": "group:east",
		"proxy_runtime": {"enabled": true, "egress_mode": "single_proxy", "proxy_url": "http://runtime:7000"}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		Listen:     "127.0.0.1:0",
		DataDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if application.Proxy == nil {
		t.Fatal("proxy registry must be wired")
	}
	if got := application.Proxy.DefaultReference(); got != "http://default:9090" {
		t.Fatalf("default ref = %q", got)
	}
	if got := application.Proxy.FallbackReference(); got != "group:east" {
		t.Fatalf("fallback ref = %q", got)
	}
	profiles := application.Proxy.NamedProfiles()
	if len(profiles) != 1 || profiles[0].ID != "office" || !strings.Contains(profiles[0].Proxy, "user:pass") {
		t.Fatalf("profiles = %#v", profiles)
	}
	groups := application.Proxy.Groups()
	if len(groups) != 1 || groups[0].ID != "east" || len(groups[0].Nodes) != 1 {
		t.Fatalf("groups = %#v", groups)
	}
	runtime := application.Proxy.Runtime()
	if !runtime.Enabled || runtime.EgressMode != proxy.EgressModeSingleProxy {
		t.Fatalf("runtime = %+v", runtime)
	}

	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodGet, "/api/proxy", "")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/proxy = %d %s", rec.Code, rec.Body.String())
	}
	text := rec.Body.String()
	if strings.Contains(text, "user:pass") {
		t.Fatalf("/api/proxy leaked raw secret: %s", text)
	}
	if !strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("/api/proxy expected masked urls: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["fallback_ref"] != "group:east" {
		t.Fatalf("fallback_ref projection = %#v", payload["fallback_ref"])
	}
	if payload["default_ref"] == "" {
		t.Fatalf("default_ref projection missing: %s", text)
	}
}

func TestNewInjectsSameProxyRegistryIntoHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := proxy.NewGroupRegistry()
	if _, err := injected.UpsertNamedProfile(proxy.NamedProfile{ID: "office", Proxy: "http://office:8080"}); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Proxy:      injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if application.Proxy != injected {
		t.Fatal("injected proxy registry was replaced")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.Proxy != injected {
		t.Fatal("httpapi server must receive the same proxy registry instance")
	}
}

func TestNewProxyRegistryLoadsWithoutMutatingExistingConfig(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := filepath.Join(t.TempDir(), "data")
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{
		"auth-key": "local-dev-key",
		"proxy_profiles": [{"id": "office", "proxy": "http://office:8080"}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		Listen:     "127.0.0.1:0",
		DataDir:    dataDir,
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("proxy config loading must not modify existing config.json")
	}

	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodGet, "/api/proxy/profiles", "")
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/proxy/profiles = %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Profiles []map[string]any `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Profiles) != 1 || payload.Profiles[0]["id"] != "office" {
		t.Fatalf("profiles = %#v", payload.Profiles)
	}
}

func TestNewWiresKeysRepositoryAndSessionsSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Sessions == nil {
		t.Fatal("composition root must assemble a session manager")
	}
	if application.Keys == nil {
		t.Fatal("JSON backend must assemble an API keys repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.Sessions != application.Sessions {
		t.Fatal("httpapi server must receive the same session manager")
	}
	if application.apiServer.Keys != application.Keys {
		t.Fatal("httpapi server must receive the same API keys repository")
	}
}

func TestNewInjectedJSONStorageUsesReaderAuthKeysPath(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	readerDir := t.TempDir()
	wrongDir := t.TempDir()
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: readerDir})
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    wrongDir,
		Listen:     "127.0.0.1:0",
		Storage:    reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Keys == nil {
		t.Fatal("injected JSON reader with explicit path must assemble API keys repository")
	}
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/keys", `{"name":"PathCheck"}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(readerDir, "auth_keys.json")); err != nil {
		t.Fatalf("reader auth_keys path was not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wrongDir, "auth_keys.json")); !os.IsNotExist(err) {
		t.Fatalf("writer must not use opts.DataDir when Storage was injected: %v", err)
	}
}

type jsonPathlessReader struct{}

func (jsonPathlessReader) LoadAccounts() []map[string]any     { return nil }
func (jsonPathlessReader) LoadAuthKeys() []map[string]any     { return nil }
func (jsonPathlessReader) LoadChannelUsage() []map[string]any { return nil }
func (jsonPathlessReader) QueryChannelUsage(storage.UsageQuery) []map[string]any {
	return nil
}
func (jsonPathlessReader) Backend() storage.BackendInfo {
	return storage.BackendInfo{Type: storage.BackendJSON, OK: true, Status: "healthy"}
}

func TestNewJSONBackendWithoutPathLeavesKeysNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Keys != nil {
		t.Fatal("JSON reader without auth_keys_path must fail closed")
	}
}

func TestNewWiresAccountGroupsSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{
		"auth-key": "local-dev-key",
		"account_groups": [],
		"proxy_groups": [{"id":"east","nodes":[{"id":"n1","url":"http://east:1080"}]}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(`[{"access_token":"tok-a","source_type":"web","group_id":""}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups == nil {
		t.Fatal("JSON backend must assemble an account groups repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.AccountGroups != application.AccountGroups {
		t.Fatal("httpapi server must receive the same account groups repository")
	}
	if application.apiServer.Proxy != application.Proxy {
		t.Fatal("httpapi server must receive the same proxy registry")
	}
	if application.apiServer.Accounts != application.Accounts {
		t.Fatal("httpapi server must receive the same account pool")
	}
	sess := loginAppAdmin(t, application, "local-dev-key")
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := sess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := do(http.MethodPost, "/api/account-groups", `{"id":"sales","name":"Sales","enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := application.Proxy.AccountGroup("sales"); !ok {
		t.Fatal("upsert must refresh the shared proxy registry")
	}
	rec = do(http.MethodPost, "/api/accounts/group", `{"access_tokens":["tok-a"],"group_id":"sales"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := application.Accounts.AppliedGeneration(); got != 2 {
		t.Fatalf("shared pool applied generation = %d, want 2", got)
	}
	rec = do(http.MethodGet, "/api/account-groups", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestNewInjectedJSONStorageUsesReaderAccountsPath(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	readerDir := t.TempDir()
	wrongDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(readerDir, "accounts.json"), []byte(`[{"access_token":"tok-a","source_type":"web","group_id":""}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: readerDir})
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    wrongDir,
		Listen:     "127.0.0.1:0",
		Storage:    reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups == nil {
		t.Fatal("injected JSON reader with explicit accounts path must assemble account groups repository")
	}
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/accounts/group", `{"access_tokens":["tok-a"],"group_id":""}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bind status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(readerDir, "accounts.json")); err != nil {
		t.Fatalf("reader accounts path was not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wrongDir, "accounts.json")); !os.IsNotExist(err) {
		t.Fatalf("writer must not use opts.DataDir when Storage was injected: %v", err)
	}
}

func TestNewJSONBackendWithoutPathLeavesAccountGroupsNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups != nil {
		t.Fatal("JSON reader without accounts_path must fail closed")
	}
}

func TestNewNonJSONBackendLeavesAccountGroupsNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Unsupported{Kind: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups != nil {
		t.Fatal("non-JSON backend must not assemble an account groups repository")
	}
}

func TestNewAccountGroupsWriteFailClosedWhenNotWired(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/account-groups", `{"id":"g","name":"G"}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("pathless JSON upsert status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("pathless JSON envelope = %s", rec.Body.String())
	}

	application, err = New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Unsupported{Kind: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	req = newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/account-groups", `{"id":"g","name":"G"}`)
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("non-JSON upsert status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "storage_backend_unsupported") {
		t.Fatalf("non-JSON envelope = %s", rec.Body.String())
	}
}

func TestNewNonJSONBackendLeavesKeysNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Unsupported{Kind: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.Keys != nil {
		t.Fatal("non-JSON backend must not assemble a JSON API keys repository")
	}
}

func TestNewPartialAccountRepositoryInjectionFailsClosed(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dataDir})
	accountsPath, _, _ := writer.Paths()
	store, err := config.Load(config.LoadOptions{Path: configPath, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	injectedGroup := accounts.NewAccountGroupRepository(store, writer, accountsPath, proxy.NewGroupRegistry(), nil)

	application, err := New(Options{
		ConfigPath:    configPath,
		DataDir:       dataDir,
		Listen:        "127.0.0.1:0",
		Storage:       storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
		AccountGroups: injectedGroup,
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountGroups != injectedGroup {
		t.Fatal("composition root must preserve the injected group repository")
	}
	if application.AccountRepository != nil || application.apiServer.AccountsRepo != nil {
		t.Fatalf("partial injection must fail closed instead of creating a split domain: %T", application.AccountRepository)
	}
}

func TestNewWiresAccountsRepositorySharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	configPath := filepath.Join(dataDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"auth-key":"local-dev-key"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{
		ConfigPath: configPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Storage:    storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountRepository == nil {
		t.Fatal("JSON backend must assemble an accounts repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.AccountsRepo != application.AccountRepository {
		t.Fatal("httpapi server must receive the same accounts repository")
	}
	groupRepo, okG := application.apiServer.AccountGroups.(*accounts.AccountGroupsRepository)
	accountsRepo, okA := application.apiServer.AccountsRepo.(*accounts.AccountsRepository)
	if !okG || !okA {
		t.Fatalf("unexpected concrete repo types: %T / %T", application.apiServer.AccountGroups, application.apiServer.AccountsRepo)
	}
	if groupRepo.AccountsDomain != accountsRepo.AccountsDomain {
		t.Fatal("AccountGroups and AccountsRepository must share the exact same AccountsDomain")
	}
	if groupRepo.AccountsDomain == nil {
		t.Fatal("shared AccountsDomain must be wired")
	}

	sess := loginAppAdmin(t, application, "local-dev-key")
	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := sess.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := do(http.MethodPost, "/api/account-groups", `{"id":"sales","name":"Sales","enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodPost, "/api/accounts", `{"tokens":["tok-b"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["generation"] != float64(2) {
		t.Fatalf("shared generation = %#v", payload)
	}
	if got := application.Accounts.AppliedGeneration(); got != 2 {
		t.Fatalf("shared pool applied generation = %d, want 2", got)
	}
}

func TestNewJSONBackendWithoutPathLeavesAccountsRepoNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountRepository != nil {
		t.Fatal("JSON reader without accounts_path must fail closed")
	}
}

func TestNewNonJSONBackendLeavesAccountsRepoNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Unsupported{Kind: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.AccountRepository != nil {
		t.Fatal("non-JSON backend must not assemble an accounts repository")
	}
}

func TestNewAccountsWriteFailClosedWhenNotWired(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/accounts", `{"tokens":["tok-a"]}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("pathless JSON create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("pathless JSON envelope = %s", rec.Body.String())
	}

	application, err = New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    storage.Unsupported{Kind: "postgres"},
	})
	if err != nil {
		t.Fatal(err)
	}
	req = newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/accounts", `{"tokens":["tok-a"]}`)
	rec = httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("non-JSON create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "storage_backend_unsupported") {
		t.Fatalf("non-JSON envelope = %s", rec.Body.String())
	}
}

func TestNewWiresLogsRepoSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	logsPath := filepath.Join(dataDir, "logs.jsonl")
	if err := os.WriteFile(logsPath, []byte("{\"id\":\"a\",\"type\":\"call\"}\n{\"id\":\"b\",\"type\":\"call\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	application, err := New(Options{ConfigPath: filepath.Join(t.TempDir(), "config.json"), DataDir: dataDir, Listen: "127.0.0.1:0", Storage: storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir})})
	if err != nil {
		t.Fatal(err)
	}
	if application.LogsRepo == nil {
		t.Fatal("JSON backend must assemble a logs repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.LogsRepo != application.LogsRepo {
		t.Fatal("httpapi server must receive the same logs repository")
	}
	req := newAppAdminRequest(t, application, "local-dev-key", http.MethodPost, "/api/logs/delete", `{"ids":["a"]}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(logsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{\"id\":\"b\",\"type\":\"call\"}\n" {
		t.Fatalf("logs.jsonl after delete = %q", raw)
	}
	if _, err := os.Stat(logsPath + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

func TestNewLogsRepoInjectionAndDefaultNoSideEffects(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := &logsRepoStub{}
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		LogsRepo:   injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if application.LogsRepo != injected || application.apiServer.LogsRepo != injected {
		t.Fatal("explicit LogsRepo must be preserved and shared")
	}

	dataDir := t.TempDir()
	application2, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application2.Close() })
	if _, err := os.Stat(filepath.Join(dataDir, "logs.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("startup created logs.jsonl: %v", err)
	}
}

type logsRepoStub struct{}

func (*logsRepoStub) Generation() uint64 { return 0 }
func (*logsRepoStub) Delete(context.Context, []string, logs.WriteMeta, logs.Actor) (logs.DeleteResult, error) {
	return logs.DeleteResult{}, nil
}

type usageRepoStub struct{}

func (*usageRepoStub) Generation() uint64 { return 0 }
func (*usageRepoStub) Append(context.Context, usage.Entry, usage.WriteMeta, usage.Actor) (usage.AppendResult, error) {
	return usage.AppendResult{}, nil
}
func (*usageRepoStub) RunRetention(context.Context, int, usage.WriteMeta, usage.Actor) (usage.RetentionResult, error) {
	return usage.RetentionResult{}, nil
}
func (*usageRepoStub) Query(context.Context, storage.UsageQuery) ([]map[string]any, error) {
	return []map[string]any{}, nil
}

func TestNewWiresUsageRepoSharedWithHTTPServer(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	dataDir := t.TempDir()
	usagePath := filepath.Join(dataDir, "channel_usage.json")
	application, err := New(Options{ConfigPath: filepath.Join(t.TempDir(), "config.json"), DataDir: dataDir, Listen: "127.0.0.1:0", Storage: storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir})})
	if err != nil {
		t.Fatal(err)
	}
	if application.UsageRepo == nil {
		t.Fatal("JSON backend must assemble a usage repository")
	}
	if application.apiServer == nil {
		t.Fatal("httpapi server must be held by the composition root")
	}
	if application.apiServer.UsageRepo != application.UsageRepo {
		t.Fatal("httpapi server must receive the same usage repository")
	}
	if _, statErr := os.Stat(usagePath); !os.IsNotExist(statErr) {
		t.Fatal("startup must not pre-create channel_usage.json")
	}
	sess := loginAppAdmin(t, application, "local-dev-key")
	req := sess.newRequest(http.MethodPost, "/api/usage/append",
		`{"id":"app-1","trace_id":"t","channel":"chatgpt","account_id":"a","action":"image","result":"success"}`)
	rec := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("append status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"id": "app-1"`) {
		t.Fatalf("channel_usage.json after append = %q", raw)
	}
	// 首次创建新文件时无旧主文件可备份，二次追加产生 .bak。
	req2 := sess.newRequest(http.MethodPost, "/api/usage/append",
		`{"id":"app-2","trace_id":"t2","channel":"chatgpt","account_id":"a","action":"image","result":"success"}`)
	rec2 := httptest.NewRecorder()
	application.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second append status = %d body=%s", rec2.Code, rec2.Body.String())
	}
	if _, err := os.Stat(usagePath + ".bak"); err != nil {
		t.Fatalf("expected backup after second write: %v", err)
	}
}

func TestNewUsageRepoInjectionAndDefaultNoSideEffects(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	injected := &usageRepoStub{}
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		UsageRepo:  injected,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if application.UsageRepo != injected || application.apiServer.UsageRepo != injected {
		t.Fatal("explicit UsageRepo must be preserved and shared")
	}

	dataDir := t.TempDir()
	application2, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application2.Close() })
	if _, err := os.Stat(filepath.Join(dataDir, "channel_usage.json")); !os.IsNotExist(err) {
		t.Fatalf("startup created channel_usage.json: %v", err)
	}
}

func TestNewJSONBackendWithoutPathLeavesUsageRepoNil(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "local-dev-key")
	application, err := New(Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DataDir:    t.TempDir(),
		Listen:     "127.0.0.1:0",
		Storage:    &jsonPathlessReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if application.UsageRepo != nil {
		t.Fatal("reader without channel_usage_path must leave UsageRepo nil")
	}
	if application.apiServer.UsageRepo != nil {
		t.Fatal("http server must receive nil UsageRepo when not assembled")
	}
}

// waitAppStatus 轮询 Manager 直到任务进入终态。
func waitAppStatus(t *testing.T, mgr *tasks.Manager, id string, want tasks.Status) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := mgr.Get(id)
		if ok && snap.Status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := mgr.Get(id)
	t.Fatalf("task %s status = %s want %s", id, snap.Status, want)
}
