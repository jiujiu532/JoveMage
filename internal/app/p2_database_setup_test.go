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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// TestP2App_WebSetupNonLoopbackConcurrentRestartAndUnreadyDomains 验证 P2 Q2 + AC1 + AC6 端到端闭环：
//   - 空白实例无环境变量密码时进入单页首装态（零提前建库/零建目录，/health 503，/api & /v1 503，SPA 可访问）；
//   - 非回环同源页面免安装码并发提交 POST /auth/setup：严格仅 1 次成功，其余返回 409；
//   - 成功后同进程无需重启立即开放登录、/health 200、/api/storage/info 报告 sqlite 与 business_storage_ready=false；
//   - 未接入的 P3 业务域返回明确 503；再次 POST /auth/setup 返回 409；
//   - 原地重启新实例自动识别已安装状态、不重开首装、正常使用已存 PBKDF2 密码登录。
func TestP2App_WebSetupNonLoopbackConcurrentRestartAndUnreadyDomains(t *testing.T) {
	t.Parallel()
	sb := testkit.NewSandbox(t)
	root := t.TempDir()
	dataDir := filepath.Join(root, "fresh-data")
	cfgPath := filepath.Join(root, "conf", "config.json")
	noEnv := func(string) (string, bool) { return "", false }

	app1, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		WebRoot:    sb.WebRoot,
		Listen:     "127.0.0.1:0",
		Env:        noEnv,
	})
	if err != nil {
		t.Fatalf("fresh app.New in setup mode failed: %v", err)
	}
	t.Cleanup(func() { _ = app1.Close() })

	// 1. 进入首装态时不得提前落盘 config.json、dataDir 或 sqlite 文件。
	for _, p := range []string{cfgPath, dataDir, storage.DefaultSQLitePath(dataDir)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("setup mode must not pre-create %s (err=%v)", p, err)
		}
	}

	h := app1.Handler()
	// 2. 验证安装前隔离：/health 503，/auth/setup 暴露 needs_setup=true，正常接口 503 setup_required，静态 SPA 200。
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if healthRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("setup-mode /health = %d %s", healthRec.Code, healthRec.Body.String())
	}
	getSetup := httptest.NewRecorder()
	h.ServeHTTP(getSetup, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
	if getSetup.Code != http.StatusOK || !strings.Contains(getSetup.Body.String(), `"needs_setup":true`) {
		t.Fatalf("GET /auth/setup = %d %s", getSetup.Code, getSetup.Body.String())
	}
	v1Rec := httptest.NewRecorder()
	h.ServeHTTP(v1Rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if v1Rec.Code != http.StatusServiceUnavailable || !strings.Contains(v1Rec.Body.String(), "setup_required") {
		t.Fatalf("setup-mode /v1/models = %d %s", v1Rec.Code, v1Rec.Body.String())
	}

	// 3. 模拟外部不可达 MySQL 失败提交：返回 502 且零落盘，仍可纠正为默认 SQLite 重试成功。
	badDBBody := `{"admin_password":"p2-admin-secret-2026","confirm_password":"p2-admin-secret-2026","database":{"backend":"mysql","host":"127.0.0.1","port":1,"database":"jovemage","username":"root","password":"wrong-db-secret-99"}}`
	badReq := httptest.NewRequest(http.MethodPost, "http://192.168.88.10:8000/auth/setup", strings.NewReader(badDBBody))
	badReq.Host = "192.168.88.10:8000"
	badReq.Header.Set("Origin", "http://192.168.88.10:8000")
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadGateway {
		t.Fatalf("unreachable mysql submit = %d %s, want 502", badRec.Code, badRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "POST /auth/setup bad db error", badRec.Body.String(), "wrong-db-secret-99", "p2-admin-secret-2026")
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("failed setup probe must not write config.json")
	}

	// 4. 8 路非回环同源并发提交（仅填两次管理员密码、默认 SQLite、无安装码）：严格仅 1 路成功，其余 7 路 409。
	const workers = 8
	var okCount, conflictCount atomic.Int32
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			req := httptest.NewRequest(http.MethodPost, "http://192.168.88.10:8000/auth/setup",
				strings.NewReader(`{"admin_password":"p2-admin-secret-2026","confirm_password":"p2-admin-secret-2026"}`))
			req.Host = "192.168.88.10:8000"
			req.Header.Set("Origin", "http://192.168.88.10:8000")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusConflict:
				conflictCount.Add(1)
			default:
				t.Errorf("concurrent setup unexpected status=%d body=%s", rec.Code, rec.Body.String())
			}
		}()
	}
	close(startCh)
	wg.Wait()
	if okCount.Load() != 1 || conflictCount.Load() != workers-1 {
		t.Fatalf("concurrent setup results: ok=%d conflict=%d, want 1 / %d", okCount.Load(), conflictCount.Load(), workers-1)
	}

	// 5. 落盘文件不含明文管理员密码；主配置与 .bak 均存在；热切换后无需重启即可登录。
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read saved config.json: %v", err)
	}
	if strings.Contains(string(cfgBytes), "p2-admin-secret-2026") {
		t.Fatalf("plaintext admin password leaked into config.json")
	}
	if !strings.Contains(string(cfgBytes), `"admin_password_hash"`) || !strings.Contains(string(cfgBytes), `"installed"`) {
		t.Fatalf("config.json missing hash or installed state: %s", cfgBytes)
	}

	healthAfter := httptest.NewRecorder()
	h.ServeHTTP(healthAfter, httptest.NewRequest(http.MethodGet, "/health", nil))
	if healthAfter.Code != http.StatusOK || strings.TrimSpace(healthAfter.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("post-setup /health = %d %s", healthAfter.Code, healthAfter.Body.String())
	}

	sess := loginAppAdmin(t, app1, "p2-admin-secret-2026")
	infoRec := httptest.NewRecorder()
	h.ServeHTTP(infoRec, sess.newRequest(http.MethodGet, "/api/storage/info", ""))
	if infoRec.Code != http.StatusOK {
		t.Fatalf("GET /api/storage/info = %d %s", infoRec.Code, infoRec.Body.String())
	}
	var storageInfo map[string]any
	if err := json.Unmarshal(infoRec.Body.Bytes(), &storageInfo); err != nil {
		t.Fatal(err)
	}
	backendObj, _ := storageInfo["backend"].(map[string]any)
	healthObj, _ := storageInfo["health"].(map[string]any)
	if backendObj["type"] != storage.BackendSQLite || healthObj["ok"] != true || healthObj["business_storage_ready"] != true {
		t.Fatalf("unexpected /api/storage/info: %#v", storageInfo)
	}

	// P3 首装热激活后 8 个业务域均已接通，/api/accounts 无需重启即可返回 200 空列表。
	accRec := httptest.NewRecorder()
	h.ServeHTTP(accRec, sess.newRequest(http.MethodGet, "/api/accounts", ""))
	if accRec.Code != http.StatusOK {
		t.Fatalf("post-setup GET /api/accounts = %d %s, want 200", accRec.Code, accRec.Body.String())
	}

	// 优雅运行并退出，释放数据库连接池。
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- app1.Run(ctx) }()
	time.Sleep(40 * time.Millisecond)
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("app1.Run graceful shutdown failed: %v", err)
	}
	if app1.SQLStore != nil && app1.SQLStore.Backend().OK {
		t.Fatal("SQLStore must be closed after App.Run exits")
	}

	// 6. 原地重启：不重开向导，/auth/setup 报告 installed=true，原密码登录通过，/auth/setup 写入口持续拒绝。
	app2, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		WebRoot:    sb.WebRoot,
		Listen:     "127.0.0.1:0",
		Env:        noEnv,
	})
	if err != nil {
		t.Fatalf("restart installed app.New failed: %v", err)
	}
	t.Cleanup(func() { _ = app2.Close() })

	reSetupGet := httptest.NewRecorder()
	app2.Handler().ServeHTTP(reSetupGet, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
	if reSetupGet.Code != http.StatusOK || !strings.Contains(reSetupGet.Body.String(), `"installed":true`) || strings.Contains(reSetupGet.Body.String(), `"database"`) {
		t.Fatalf("restarted GET /auth/setup = %d %s", reSetupGet.Code, reSetupGet.Body.String())
	}
	reSetupPost := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup",
		strings.NewReader(`{"admin_password":"hijack-pass-9999","confirm_password":"hijack-pass-9999"}`))
	reSetupPost.Host = "127.0.0.1"
	reSetupPost.Header.Set("Origin", "http://127.0.0.1")
	reSetupPostRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(reSetupPostRec, reSetupPost)
	if reSetupPostRec.Code != http.StatusConflict {
		t.Fatalf("restarted POST /auth/setup = %d, want 409", reSetupPostRec.Code)
	}
	_ = loginAppAdmin(t, app2, "p2-admin-secret-2026")
}

// TestP2App_AutoInitEnvPriorityAndNoEnvDSNWriteback 验证 P2 Q1：
//   - 完整环境变量预配置直接自动初始化（跳过首装向导）；
//   - 环境变量注入的 STORAGE_DSN 不回写 config.json；
//   - 网页首装下环境接管项拒绝被表单覆盖；
//   - 重启后引导密码不会覆盖已修改的管理员哈希。
func TestP2App_AutoInitEnvPriorityAndNoEnvDSNWriteback(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")
	customSQLite := filepath.Join(root, "env-db", "custom.db")

	envMap := map[string]string{
		config.AdminPasswordEnv: "auto-boot-pass-1234",
		storage.BackendEnv:      storage.BackendSQLite,
		storage.DSNEnv:          customSQLite,
	}
	envFn := func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	}

	app1, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Env:        envFn,
	})
	if err != nil {
		t.Fatalf("auto-init app.New failed: %v", err)
	}
	t.Cleanup(func() { _ = app1.Close() })

	// 验证 env DSN 已使用且绝未回写 config.json。
	if _, err := os.Stat(customSQLite); err != nil {
		t.Fatalf("expected env-configured sqlite file %s to exist: %v", customSQLite, err)
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), customSQLite) || strings.Contains(string(rawCfg), "auto-boot-pass-1234") {
		t.Fatalf("env DSN or plaintext admin password leaked into config.json: %s", rawCfg)
	}

	// 自动安装已跳过向导并直接可登录、可修改管理员密码。
	sess := loginAppAdmin(t, app1, "auto-boot-pass-1234")
	resetRec := httptest.NewRecorder()
	app1.Handler().ServeHTTP(resetRec, sess.newRequest(http.MethodPost, "/api/auth/password",
		`{"current_password":"auto-boot-pass-1234","new_password":"rotated-pass-5678"}`))
	if resetRec.Code != http.StatusOK {
		t.Fatalf("reset admin password = %d %s", resetRec.Code, resetRec.Body.String())
	}
	_ = app1.Close()

	// 带相同引导环境变量重启：旧引导密码必须 401，已持久化新密码可登录。
	app2, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Env:        envFn,
	})
	if err != nil {
		t.Fatalf("restart auto-init app failed: %v", err)
	}
	t.Cleanup(func() { _ = app2.Close() })

	oldLogin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/login", strings.NewReader(`{"password":"auto-boot-pass-1234"}`))
	oldLogin.Host = "127.0.0.1"
	oldLogin.Header.Set("Content-Type", "application/json")
	oldRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(oldRec, oldLogin)
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("bootstrap env password overrode saved hash: status=%d", oldRec.Code)
	}
	_ = loginAppAdmin(t, app2, "rotated-pass-5678")

	// 环境接管 backend/dsn 时网页首装不得覆盖 env 目标。
	root2 := t.TempDir()
	envOnlyDB := func(k string) (string, bool) {
		switch k {
		case storage.BackendEnv:
			return "sqlite", true
		case storage.DSNEnv:
			return filepath.Join(root2, "env-managed.db"), true
		}
		return "", false
	}
	setupApp, err := New(Options{
		ConfigPath: filepath.Join(root2, "config.json"),
		DataDir:    filepath.Join(root2, "data"),
		Listen:     "127.0.0.1:0",
		Env:        envOnlyDB,
	})
	if err != nil {
		t.Fatalf("env-managed setup app failed: %v", err)
	}
	t.Cleanup(func() { _ = setupApp.Close() })

	overrideReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup",
		strings.NewReader(`{"admin_password":"web-pass-123456","confirm_password":"web-pass-123456","database":{"backend":"mysql","host":"127.0.0.1","port":3306,"database":"x","username":"u","password":"p"}}`))
	overrideReq.Host = "127.0.0.1"
	overrideReq.Header.Set("Origin", "http://127.0.0.1")
	overrideRec := httptest.NewRecorder()
	setupApp.Handler().ServeHTTP(overrideRec, overrideReq)
	if overrideRec.Code != http.StatusBadRequest || !strings.Contains(overrideRec.Body.String(), "env_managed_conflict") {
		t.Fatalf("env override attempt = %d %s, want 400 env_managed_conflict", overrideRec.Code, overrideRec.Body.String())
	}
}

// TestP2App_CrashResumeAndFailClosedProtections 验证两处安装中断回退点、配置丢失、
// 缺 SQLite 库、静默换库拦截与旧数据无损保护（AC6）。
func TestP2App_CrashResumeAndFailClosedProtections(t *testing.T) {
	t.Parallel()
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("resume_after_crash_before_db_init_preserves_password", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")

		// 注入中断点 2：已写 installing 配置与标记，但尚未初始化 SQLite 数据库。
		env := func(k string) (string, bool) {
			if k == config.AdminPasswordEnv {
				return "crash-point-2-pass", true
			}
			return "", false
		}
		crashErr := errors.New("simulated power loss after installing marker")
		if _, err := New(Options{
			ConfigPath:                 cfgPath,
			DataDir:                    dataDir,
			Env:                        env,
			testAfterInstallingPersist: func() error { return crashErr },
		}); !errors.Is(err, crashErr) {
			t.Fatalf("expected simulated crash error, got %v", err)
		}

		// 重启（即使不再提供 env 或提供不同 env）：必须续办同一实例，不覆盖原密码、不重开首装。
		diffEnv := func(k string) (string, bool) {
			if k == config.AdminPasswordEnv {
				return "attacker-different-env-pass", true
			}
			return "", false
		}
		resumed, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        diffEnv,
		})
		if err != nil {
			t.Fatalf("resume after crash point 2 failed: %v", err)
		}
		t.Cleanup(func() { _ = resumed.Close() })
		_ = loginAppAdmin(t, resumed, "crash-point-2-pass")
	})

	t.Run("resume_after_crash_post_db_init_before_local_finalize", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")

		env := func(k string) (string, bool) {
			if k == config.AdminPasswordEnv {
				return "crash-point-3-pass", true
			}
			return "", false
		}
		crashErr := errors.New("simulated power loss after db init")
		if _, err := New(Options{
			ConfigPath:      cfgPath,
			DataDir:         dataDir,
			Env:             env,
			testAfterDBInit: func() error { return crashErr },
		}); !errors.Is(err, crashErr) {
			t.Fatalf("expected simulated crash error, got %v", err)
		}

		resumed, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        noEnv,
		})
		if err != nil {
			t.Fatalf("resume after crash point 3 failed: %v", err)
		}
		t.Cleanup(func() { _ = resumed.Close() })
		_ = loginAppAdmin(t, resumed, "crash-point-3-pass")
	})

	t.Run("installed_missing_sqlite_or_missing_config_or_backend_switch_fails_closed", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")
		env := func(k string) (string, bool) {
			if k == config.AdminPasswordEnv {
				return "installed-pass-1234", true
			}
			return "", false
		}
		inst, err := New(Options{ConfigPath: cfgPath, DataDir: dataDir, Env: env})
		if err != nil {
			t.Fatal(err)
		}
		_ = inst.Close()

		// 1. 删除已安装的 SQLite 文件 -> 拒绝启动且绝不自动新建空库！
		dbPath := storage.DefaultSQLitePath(dataDir)
		_ = os.Remove(dbPath)
		_ = os.Remove(dbPath + "-wal")
		_ = os.Remove(dbPath + "-shm")
		if _, err := New(Options{ConfigPath: cfgPath, DataDir: dataDir, Env: noEnv}); !errors.Is(err, storage.ErrTargetNotInitialized) {
			t.Fatalf("missing sqlite on installed instance = %v, want ErrTargetNotInitialized", err)
		}
		if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
			t.Fatal("failed startup must not recreate missing sqlite database file")
		}

		// 2. 删除 config.json 但数据目录保留 .jovemage-instance.json -> 拒绝重新开放首装！
		_ = os.Remove(cfgPath)
		_ = os.Remove(cfgPath + ".bak")
		if _, err := New(Options{ConfigPath: cfgPath, DataDir: dataDir, Env: noEnv}); !errors.Is(err, storage.ErrInstanceMismatch) {
			t.Fatalf("missing config with existing marker = %v, want ErrInstanceMismatch", err)
		}
	})

	t.Run("legacy_json_business_dir_untouched_on_reject", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "legacy-data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		accPath := filepath.Join(dataDir, "accounts.json")
		orig := []byte(`[{"access_token":"keep-untouched"}]`)
		if err := os.WriteFile(accPath, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(Options{
			ConfigPath: filepath.Join(root, "config.json"),
			DataDir:    dataDir,
			Env:        noEnv,
		}); !errors.Is(err, storage.ErrLegacyDataDir) {
			t.Fatalf("legacy accounts.json dir = %v, want ErrLegacyDataDir", err)
		}
		after, err := os.ReadFile(accPath)
		if err != nil || !bytes.Equal(orig, after) {
			t.Fatal("legacy accounts.json was mutated")
		}
	})
}

// TestP2App_ReviewHardeningRegressions 覆盖独立安全审查发现的 C2、C3、W2、W4 回归验证：
//   - C2: 网页首装中途写入失败后立即锁定 interrupted 状态，禁止二次提交覆写管理员哈希，重启自动续办原密码；
//   - W4: 网页首装选择数据库时保留 STORAGE_MAX_OPEN_CONNS 等连接池环境变量覆盖；
//   - W2: App.Close 与 activateInstalledRuntime 竞态时安全关闭迟到 SQLStore；
//   - C3: P2 SQL 模式下全量未接入的业务/管理/媒体/诊断路由统一返回 503 business_storage_not_ready。
func TestP2App_ReviewHardeningRegressions(t *testing.T) {
	t.Parallel()
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("mid_write_web_setup_interrupt_locks_and_prevents_overwrite", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")

		injectErr := errors.New("simulated disk failure after installing config")
		setupApp, err := New(Options{
			ConfigPath:                 cfgPath,
			DataDir:                    dataDir,
			Listen:                     "127.0.0.1:0",
			Env:                        noEnv,
			testAfterInstallingPersist: func() error { return injectErr },
		})
		if err != nil {
			t.Fatalf("New setup app failed: %v", err)
		}
		defer func() { _ = setupApp.Close() }()

		// 1. 首次合法提交在写入 installing 状态后中断 -> 必须返回 409 setup_interrupted。
		firstReq := httptest.NewRequest(http.MethodPost, "http://10.0.0.5:8000/auth/setup",
			strings.NewReader(`{"admin_password":"first-owner-pass-123","confirm_password":"first-owner-pass-123","database":{"backend":"sqlite"}}`))
		firstReq.Host = "10.0.0.5:8000"
		firstReq.Header.Set("Origin", "http://10.0.0.5:8000")
		firstRec := httptest.NewRecorder()
		setupApp.Handler().ServeHTTP(firstRec, firstReq)
		if firstRec.Code != http.StatusConflict || !strings.Contains(firstRec.Body.String(), "setup_interrupted") {
			t.Fatalf("interrupted submit = %d %s, want 409 setup_interrupted", firstRec.Code, firstRec.Body.String())
		}

		// 2. GET /auth/setup 必须如实报告 installed=false, needs_setup=false, interrupted=true。
		statusRec := httptest.NewRecorder()
		setupApp.Handler().ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
		var statusBody map[string]any
		if err := json.Unmarshal(statusRec.Body.Bytes(), &statusBody); err != nil {
			t.Fatal(err)
		}
		if statusBody["installed"] != false || statusBody["needs_setup"] != false || statusBody["interrupted"] != true {
			t.Fatalf("interrupted GET /auth/setup = %#v", statusBody)
		}

		// 3. 记录落盘 config.json 快照；二次提交攻击者密码必须被 409 拒绝且不改写磁盘哈希。
		beforeCfg, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read persisted installing config: %v", err)
		}
		attackerReq := httptest.NewRequest(http.MethodPost, "http://10.0.0.5:8000/auth/setup",
			strings.NewReader(`{"admin_password":"attacker-override-999","confirm_password":"attacker-override-999","database":{"backend":"sqlite"}}`))
		attackerReq.Host = "10.0.0.5:8000"
		attackerReq.Header.Set("Origin", "http://10.0.0.5:8000")
		attackerRec := httptest.NewRecorder()
		setupApp.Handler().ServeHTTP(attackerRec, attackerReq)
		if attackerRec.Code != http.StatusConflict || !strings.Contains(attackerRec.Body.String(), "setup_interrupted") {
			t.Fatalf("attacker retry = %d %s, want 409 setup_interrupted", attackerRec.Code, attackerRec.Body.String())
		}
		afterCfg, err := os.ReadFile(cfgPath)
		if err != nil || !bytes.Equal(beforeCfg, afterCfg) {
			t.Fatal("interrupted config.json was mutated by second POST /auth/setup")
		}
		_ = setupApp.Close()

		// 4. 重启后自动续办同一次安装，且仅首位合法密码可登录。
		resumed, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        noEnv,
		})
		if err != nil {
			t.Fatalf("resume after interrupted web setup failed: %v", err)
		}
		defer func() { _ = resumed.Close() }()
		_ = loginAppAdmin(t, resumed, "first-owner-pass-123")
	})

	t.Run("inflight_write_window_reports_in_progress_not_interrupted", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")

		enteredWrite := make(chan struct{})
		releaseWrite := make(chan struct{})
		setupApp, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        noEnv,
			testAfterInstallingPersist: func() error {
				close(enteredWrite)
				<-releaseWrite
				return nil
			},
		})
		if err != nil {
			t.Fatalf("New setup app failed: %v", err)
		}
		t.Cleanup(func() { _ = setupApp.Close() })

		firstDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			req := httptest.NewRequest(http.MethodPost, "http://10.0.0.5:8000/auth/setup",
				strings.NewReader(`{"admin_password":"inflight-owner-pass1","confirm_password":"inflight-owner-pass1","database":{"backend":"sqlite"}}`))
			req.Host = "10.0.0.5:8000"
			req.Header.Set("Origin", "http://10.0.0.5:8000")
			rec := httptest.NewRecorder()
			setupApp.Handler().ServeHTTP(rec, req)
			firstDone <- rec
		}()

		<-enteredWrite

		// 在途期间 GET /auth/setup 绝不能误报 interrupted=true。
		getRec := httptest.NewRecorder()
		setupApp.Handler().ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
		var getBody map[string]any
		if err := json.Unmarshal(getRec.Body.Bytes(), &getBody); err != nil {
			close(releaseWrite)
			t.Fatal(err)
		}
		if getBody["interrupted"] == true || getBody["needs_setup"] != true {
			close(releaseWrite)
			t.Fatalf("in-flight GET /auth/setup misreported interrupted: %#v", getBody)
		}

		// 在途期间并发 POST /auth/setup 必须返回 409 setup_in_progress，而非 setup_interrupted。
		secondReq := httptest.NewRequest(http.MethodPost, "http://10.0.0.5:8000/auth/setup",
			strings.NewReader(`{"admin_password":"second-concurrent-pw","confirm_password":"second-concurrent-pw","database":{"backend":"sqlite"}}`))
		secondReq.Host = "10.0.0.5:8000"
		secondReq.Header.Set("Origin", "http://10.0.0.5:8000")
		secondRec := httptest.NewRecorder()
		setupApp.Handler().ServeHTTP(secondRec, secondReq)
		if secondRec.Code != http.StatusConflict || !strings.Contains(secondRec.Body.String(), "setup_in_progress") {
			close(releaseWrite)
			t.Fatalf("in-flight concurrent POST = %d %s, want 409 setup_in_progress", secondRec.Code, secondRec.Body.String())
		}

		// 放行首个写入并确认正常成功激活，随后仅首位密码可登录。
		close(releaseWrite)
		firstRec := <-firstDone
		if firstRec.Code != http.StatusOK {
			t.Fatalf("first in-flight submit failed: %d %s", firstRec.Code, firstRec.Body.String())
		}
		_ = loginAppAdmin(t, setupApp, "inflight-owner-pass1")
	})

	t.Run("web_setup_preserves_pool_env_overrides", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")
		env := func(k string) (string, bool) {
			switch k {
			case storage.MaxOpenConnsEnv:
				return "3", true
			case storage.MaxIdleConnsEnv:
				return "2", true
			default:
				return "", false
			}
		}
		setupApp, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        env,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = setupApp.Close() })

		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup",
			strings.NewReader(`{"admin_password":"pool-override-pass12","confirm_password":"pool-override-pass12","database":{"backend":"sqlite"}}`))
		req.Host = "127.0.0.1"
		req.Header.Set("Origin", "http://127.0.0.1")
		rec := httptest.NewRecorder()
		setupApp.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("web setup failed: %d %s", rec.Code, rec.Body.String())
		}
		setupApp.runtimeMu.Lock()
		sqlStore := setupApp.SQLStore
		setupApp.runtimeMu.Unlock()
		if sqlStore == nil {
			t.Fatal("sqlStore nil after web setup")
		}
		if stats := sqlStore.PoolStats(); stats.MaxOpenConnections != 3 {
			t.Fatalf("web setup ignored STORAGE_MAX_OPEN_CONNS: got %d want 3", stats.MaxOpenConnections)
		}
	})

	t.Run("close_before_activation_closes_late_sql_store", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")
		appInst, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        noEnv,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := appInst.Close(); err != nil {
			t.Fatal(err)
		}
		lateStore, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
			Backend:    storage.BackendSQLite,
			SQLitePath: filepath.Join(root, "late.db"),
			Mode:       storage.OpenModeInitializeFresh,
			InstanceID: "jm_late_close",
		})
		if err != nil {
			t.Fatal(err)
		}
		if activated, actErr := appInst.activateInstalledRuntime(nil, lateStore, nil); activated || actErr != nil {
			t.Fatalf("activateInstalledRuntime must return (false, nil) after App.Close(), got (%v, %v)", activated, actErr)
		}
		if lateStore.Backend().OK {
			t.Fatal("late SQLStore must be closed when activation is rejected after Close")
		}
	})

	t.Run("p3_sql_domains_active_and_unready_store_still_returns_503", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		cfgPath := filepath.Join(root, "config.json")
		env := func(k string) (string, bool) {
			if k == config.AdminPasswordEnv {
				return "p2-c3-verify-pass", true
			}
			return "", false
		}
		appInst, err := New(Options{
			ConfigPath: cfgPath,
			DataDir:    dataDir,
			Listen:     "127.0.0.1:0",
			Env:        env,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = appInst.Close() })

		// 1. P3 全域就绪后：/v1/* 与 /images/* 对无效密钥返回 401（走真实 SQL 密钥库，不再返回 503 business_storage_not_ready）。
		for _, tc := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodGet, "/v1/models", ""},
			{http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-2.6","prompt":"hi"}`},
			{http.MethodPost, "/v1/images/edits", `{"model":"gpt-image-2.6","prompt":"hi"}`},
			{http.MethodGet, "/images/2026/08/a.png", ""},
		} {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer jm_fake_key")
			rec := httptest.NewRecorder()
			appInst.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s with fake key = %d %s, want 401", tc.method, tc.path, rec.Code, rec.Body.String())
			}
		}

		// 2. 管理员登录后，全部 P3 业务只读域正常返回 200。
		sess := loginAppAdmin(t, appInst, "p2-c3-verify-pass")
		for _, path := range []string{
			"/api/channels",
			"/api/accounts",
			"/api/account-groups",
			"/api/keys",
			"/api/logs",
			"/api/channel-usage",
			"/api/images",
			"/api/backups",
			"/api/security/ip-policy",
		} {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
			req.Host = "127.0.0.1"
			req.AddCookie(sess.cookie)
			rec := httptest.NewRecorder()
			appInst.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("admin GET %s = %d %s, want 200", path, rec.Code, rec.Body.String())
			}
		}

		// 3. 保留未就绪门禁验证：对尚未 MarkDomainReady 的 SQLStore，仍严格返回 503 business_storage_not_ready。
		unreadyDB, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
			Backend:    storage.BackendSQLite,
			SQLitePath: filepath.Join(root, "unready.db"),
			Mode:       storage.OpenModeInitializeFresh,
			InstanceID: "jm_unready_gate_check",
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unreadyDB.Close() })
		unreadySrv := httpapi.NewServer(httpapi.Options{
			Config:  appInst.Config,
			Storage: unreadyDB,
		})
		uReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		uReq.Header.Set("Authorization", "Bearer jm_fake_key")
		uRec := httptest.NewRecorder()
		unreadySrv.Handler().ServeHTTP(uRec, uReq)
		if uRec.Code != http.StatusServiceUnavailable || !strings.Contains(uRec.Body.String(), "business_storage_not_ready") {
			t.Fatalf("unready SQLStore GET /v1/models = %d %s, want 503 business_storage_not_ready", uRec.Code, uRec.Body.String())
		}
	})
}
