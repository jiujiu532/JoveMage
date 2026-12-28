package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"
)

func TestResolveStorageConfigPriorityConflictsAndRedaction(t *testing.T) {
	t.Parallel()
	noEnv := func(string) (string, bool) { return "", false }

	t.Run("default_sqlite_when_unset", func(t *testing.T) {
		dir := t.TempDir()
		cfg, err := ResolveStorageConfig(ResolveStorageOptions{DataDir: dir, Env: noEnv})
		if err != nil {
			t.Fatalf("default resolve failed: %v", err)
		}
		if cfg.Backend != BackendSQLite || cfg.BackendSource != SourceDefault || cfg.DSNSource != SourceDefault {
			t.Fatalf("unexpected default resolved config: %+v", cfg)
		}
		if cfg.SQLitePath != DefaultSQLitePath(dir) || cfg.EnvManagedBackend || cfg.EnvManagedDSN {
			t.Fatalf("unexpected sqlite defaults: %+v", cfg)
		}
		if cfg.Pool.MaxOpenConns != 1 || cfg.Pool.MaxIdleConns != 1 {
			t.Fatalf("sqlite pool baseline = %+v, want 1/1", cfg.Pool)
		}
	})

	t.Run("rejects_json_and_unknown_backends_without_fallback", func(t *testing.T) {
		for _, bad := range []string{"json", "git", "mongodb"} {
			env := func(k string) (string, bool) {
				if k == BackendEnv {
					return bad, true
				}
				return "", false
			}
			if _, err := ResolveStorageConfig(ResolveStorageOptions{DataDir: t.TempDir(), Env: env}); !errors.Is(err, ErrUnsupportedBackend) {
				t.Fatalf("backend %q: expected ErrUnsupportedBackend, got %v", bad, err)
			}
		}
	})

	t.Run("env_overrides_config_and_never_persists_env_dsn", func(t *testing.T) {
		envDSN := "postgres://pguser:pg_env_secret_77@127.0.0.1:5432/jovemage?sslmode=disable"
		env := func(k string) (string, bool) {
			switch k {
			case BackendEnv:
				return "postgres", true
			case DSNEnv:
				return envDSN, true
			case MaxOpenConnsEnv:
				return "48", true
			}
			return "", false
		}
		cfg, err := ResolveStorageConfig(ResolveStorageOptions{
			DataDir: t.TempDir(),
			ConfigStorage: map[string]any{
				"backend":        "sqlite",
				"max_open_conns": 10,
			},
			Env: env,
		})
		if err != nil {
			t.Fatalf("resolve env postgres: %v", err)
		}
		if cfg.Backend != BackendPostgres || !cfg.EnvManagedBackend || !cfg.EnvManagedDSN {
			t.Fatalf("expected env-managed postgres: %+v", cfg)
		}
		if cfg.PersistableDSN != "" {
			t.Fatalf("env-injected DSN must never be persistable: %q", cfg.PersistableDSN)
		}
		if cfg.Pool.MaxOpenConns != 48 || cfg.Pool.MaxIdleConns != 16 {
			t.Fatalf("pool priority mismatch: %+v", cfg.Pool)
		}
	})

	t.Run("no_cross_backend_dsn_stitching_and_missing_external_dsn_fails_closed", func(t *testing.T) {
		env := func(k string) (string, bool) {
			if k == BackendEnv {
				return "mysql", true
			}
			return "", false
		}
		cfgStorage := map[string]any{
			"backend": "postgres",
			"dsn":     "postgres://u:secret@127.0.0.1:5432/db?sslmode=disable",
		}
		if _, err := ResolveStorageConfig(ResolveStorageOptions{
			DataDir:       t.TempDir(),
			ConfigStorage: cfgStorage,
			Env:           env,
		}); !errors.Is(err, ErrMissingDSN) {
			t.Fatalf("expected ErrMissingDSN when env switches backend without DSN, got %v", err)
		}

		// 同环境下显式配错协议 DSN 必须报 ErrCrossBackendMismatch。
		badEnv := func(k string) (string, bool) {
			switch k {
			case BackendEnv:
				return "mysql", true
			case DSNEnv:
				return "postgres://u:secret@127.0.0.1:5432/db", true
			}
			return "", false
		}
		if _, err := ResolveStorageConfig(ResolveStorageOptions{DataDir: t.TempDir(), Env: badEnv}); !errors.Is(err, ErrCrossBackendMismatch) {
			t.Fatalf("expected ErrCrossBackendMismatch, got %v", err)
		}
	})

	t.Run("structured_dsn_builder_handles_special_password_and_rejects_bad_inputs", func(t *testing.T) {
		specialPass := "p@ss:w/rd?#% space!"
		backend, mysqlDSN, err := BuildStructuredDSN(StructuredDBInput{
			Backend:  "mysql",
			Host:     "127.0.0.1",
			Port:     3306,
			Database: "jovemage_test",
			Username: "jm_user",
			Password: specialPass,
			TLSMode:  "preferred",
		}, t.TempDir())
		if err != nil || backend != BackendMySQL {
			t.Fatalf("mysql structured build failed: backend=%q err=%v", backend, err)
		}
		if _, err := validateExternalDSN(BackendMySQL, mysqlDSN); err != nil {
			t.Fatalf("built mysql DSN failed validation: %v", err)
		}

		backend, pgDSN, err := BuildStructuredDSN(StructuredDBInput{
			Backend:  "postgres",
			Host:     "127.0.0.1",
			Port:     5432,
			Database: "jovemage_test",
			Username: "jm_user",
			Password: specialPass,
			TLSMode:  "prefer",
		}, t.TempDir())
		if err != nil || backend != BackendPostgres {
			t.Fatalf("postgres structured build failed: backend=%q err=%v", backend, err)
		}
		if _, err := validateExternalDSN(BackendPostgres, pgDSN); err != nil {
			t.Fatalf("built postgres DSN failed validation: %v", err)
		}

		// SQLite 不允许携带外部连接字段。
		if _, _, err := BuildStructuredDSN(StructuredDBInput{
			Backend: "sqlite",
			Host:    "127.0.0.1",
		}, t.TempDir()); !errors.Is(err, ErrInvalidStorageConfig) {
			t.Fatalf("sqlite with host must fail, got %v", err)
		}

		// 错误脱敏必须屏蔽密码与连接串。
		sanitized := SanitizeDBError(errors.New("dial failed for "+pgDSN+" and "+mysqlDSN), specialPass)
		if strings.Contains(sanitized, specialPass) || strings.Contains(sanitized, "jm_user:") {
			t.Fatalf("SanitizeDBError leaked credentials: %s", sanitized)
		}
	})
}

func TestInspectSQLDataDirRejectsLegacyAndUnknownWithoutMutating(t *testing.T) {
	t.Parallel()

	for _, legacyFile := range []string{
		"register.json",
		"accounts.json",
		"auth_keys.json",
		"channel_usage.json",
		"image_tasks.json",
		"image_index.json",
		"image_tags.json",
		"logs.jsonl",
		"jovemage-backup-20261227.zip",
	} {
		t.Run("legacy_"+legacyFile, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, legacyFile)
			orig := []byte("legacy-data-" + legacyFile)
			if err := os.WriteFile(p, orig, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := InspectSQLDataDir(dir); !errors.Is(err, ErrLegacyDataDir) {
				t.Fatalf("expected ErrLegacyDataDir for %s, got %v", legacyFile, err)
			}
			after, err := os.ReadFile(p)
			if err != nil || !bytes.Equal(orig, after) {
				t.Fatalf("%s was modified or deleted", legacyFile)
			}
		})
	}

	t.Run("unknown_file_without_marker_rejected", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "stray.db")
		orig := []byte("not-our-db")
		if err := os.WriteFile(p, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectSQLDataDir(dir); !errors.Is(err, ErrUnknownDataDir) {
			t.Fatalf("expected ErrUnknownDataDir, got %v", err)
		}
		after, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(orig, after) {
			t.Fatalf("stray file was mutated")
		}
	})

	t.Run("corrupt_instance_marker_fails_closed", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, InstanceMarkerFile), []byte(`{corrupt`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectSQLDataDir(dir); !errors.Is(err, ErrCorruptInstanceMarker) {
			t.Fatalf("expected ErrCorruptInstanceMarker, got %v", err)
		}
	})
}

func TestSQLiteLifecycleVersioningResumeTxRollbackAndPoolWaitRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("fresh_probe_init_reopen_version_mismatch_and_close", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, DefaultSQLiteFileName)
		instID, err := GenerateInstanceID()
		if err != nil {
			t.Fatal(err)
		}

		// 1. 空白目录探测不创建数据库文件。
		if err := ProbeEmptyTarget(ctx, SQLOpenOptions{Backend: BackendSQLite, SQLitePath: dbPath}); err != nil {
			t.Fatalf("ProbeEmptyTarget fresh failed: %v", err)
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Fatalf("ProbeEmptyTarget must not create sqlite file, stat err=%v", err)
		}

		// 2. 已安装模式打开不存在的 SQLite 文件必须拒绝且不自动创建。
		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		}); !errors.Is(err, ErrTargetNotInitialized) {
			t.Fatalf("OpenExisting missing sqlite = %v, want ErrTargetNotInitialized", err)
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Fatalf("OpenExisting must not auto-create missing sqlite file")
		}

		// 3. 全新初始化并核验 WAL、元数据、SchemaVersion 与业务未就绪声明。
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("OpenSQL InitializeFresh failed: %v", err)
		}
		if store.SchemaVersion() != CurrentSchemaVersion || store.InstanceID() != instID {
			t.Fatalf("unexpected meta: schema=%d inst=%s", store.SchemaVersion(), store.InstanceID())
		}
		if store.BusinessStorageReady() {
			t.Fatal("P2 SQLStore must not claim BusinessStorageReady=true")
		}
		var journalMode string
		if err := store.DB().Raw("PRAGMA journal_mode").Scan(&journalMode).Error; err != nil {
			t.Fatal(err)
		}
		if !strings.EqualFold(journalMode, "wal") {
			t.Fatalf("sqlite journal_mode = %q, want wal", journalMode)
		}
		info := store.Backend()
		if !info.OK || info.Type != BackendSQLite || info.Details["business_storage_ready"] != false {
			t.Fatalf("unexpected BackendInfo: %+v", info)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		// 幂等二次关闭且关闭后探测不健康。
		if err := store.Close(); err != nil {
			t.Fatalf("second Close failed: %v", err)
		}
		if store.Backend().OK {
			t.Fatal("closed SQLStore must report OK=false")
		}

		// 4. 对已初始化库再次执行 InitializeFresh 必须拒接，避免覆盖。
		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: "jm_other",
		}); !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("InitializeFresh on non-empty DB = %v, want ErrTargetNotEmpty", err)
		}

		// 5. 正确实例 ID 可重复打开；错误实例 ID 被拒绝。
		reopened, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		})
		if err != nil {
			t.Fatalf("OpenExisting valid failed: %v", err)
		}
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: "jm_wrong_instance",
		}); !errors.Is(err, ErrInstanceMismatch) {
			t.Fatalf("wrong instance open = %v, want ErrInstanceMismatch", err)
		}

		// 6. 未知高版本号拒绝启动且不降级。
		bumpStore, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := bumpStore.DB().Model(&InstallMeta{}).Where("id = ?", 1).Update("schema_version", CurrentSchemaVersion+5).Error; err != nil {
			_ = bumpStore.Close()
			t.Fatal(err)
		}
		_ = bumpStore.Close()

		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		}); !errors.Is(err, ErrSchemaVersionUnsupported) {
			t.Fatalf("future schema version = %v, want ErrSchemaVersionUnsupported", err)
		}
	})

	t.Run("resume_install_empty_and_same_instance_only", func(t *testing.T) {
		// 1. 续办空 SQLite 目标 -> 自动建表并提交 installed。
		dir1 := t.TempDir()
		db1 := filepath.Join(dir1, DefaultSQLiteFileName)
		s1, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: db1,
			Mode:       OpenModeResumeInstall,
			InstanceID: "jm_resume_1",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("resume on empty db failed: %v", err)
		}
		_ = s1.Close()

		// 2. 续办仅含同 instance_id installing 行的库 -> 成功转 installed。
		dir2 := t.TempDir()
		db2 := filepath.Join(dir2, DefaultSQLiteFileName)
		s2, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: db2,
			Mode:       OpenModeInitializeFresh,
			InstanceID: "jm_resume_2",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.DB().Model(&InstallMeta{}).Where("id = ?", 1).Update("state", InstallStateInstalling).Error; err != nil {
			_ = s2.Close()
			t.Fatal(err)
		}
		_ = s2.Close()

		// 另一实例 ID 试图续办 -> ErrInstanceMismatch。
		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: db2,
			Mode:       OpenModeResumeInstall,
			InstanceID: "jm_other_attacker",
		}); !errors.Is(err, ErrInstanceMismatch) {
			t.Fatalf("resume wrong instance = %v, want ErrInstanceMismatch", err)
		}

		// 同实例续办 -> 成功提交 installed。
		s2Resumed, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: db2,
			Mode:       OpenModeResumeInstall,
			InstanceID: "jm_resume_2",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("resume same instance failed: %v", err)
		}
		_ = s2Resumed.Close()

		// 3. 含额外陌生表的库禁止续办。
		sForeign, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: db2,
			Mode:       OpenModeOpenExisting,
			InstanceID: "jm_resume_2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := sForeign.DB().Exec("CREATE TABLE stray_unknown (id INTEGER PRIMARY KEY)").Error; err != nil {
			_ = sForeign.Close()
			t.Fatal(err)
		}
		_ = sForeign.Close()
		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: db2,
			Mode:       OpenModeResumeInstall,
			InstanceID: "jm_resume_2",
		}); !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("resume with unknown extra table = %v, want ErrTargetNotEmpty", err)
		}
	})

	t.Run("tx_rollback_context_cancel_and_pool_wait_recovery", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "pool_tx.db")
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:      BackendSQLite,
			SQLitePath:   dbPath,
			Pool:         PoolConfig{MaxOpenConns: 1, MaxIdleConns: 1},
			Mode:         OpenModeInitializeFresh,
			InstanceID:   "jm_pool_test",
			AppVersion:   "0.9.1",
			QueryTimeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("OpenSQL pool_tx failed: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })

		if err := store.DB().Exec("CREATE TABLE p2_tx_probe (id INTEGER PRIMARY KEY, val TEXT NOT NULL)").Error; err != nil {
			t.Fatal(err)
		}

		// 1. 事务提交与错误回滚验证。
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			return tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (1, 'committed')").Error
		}); err != nil {
			t.Fatalf("committed tx failed: %v", err)
		}
		sentinel := errors.New("intentional rollback")
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			if err := tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (2, 'rolled-back')").Error; err != nil {
				return err
			}
			return sentinel
		}); !errors.Is(err, sentinel) {
			t.Fatalf("expected rollback sentinel, got %v", err)
		}
		var count int64
		if err := store.DB().Raw("SELECT COUNT(*) FROM p2_tx_probe").Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("row count after rollback = %d, want 1", count)
		}

		// 2. 已取消上下文立即返回。
		cancelledCtx, cancelNow := context.WithCancel(ctx)
		cancelNow()
		if err := store.WithTx(cancelledCtx, func(tx *gorm.DB) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled tx = %v, want context.Canceled", err)
		}

		// 3. 单连接池饱和、并发等待、超时取消及压力解除后的连接复用。
		entered := make(chan struct{})
		release := make(chan struct{})
		holderDone := make(chan error, 1)
		go func() {
			holderDone <- store.WithTx(ctx, func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (3, 'holder')").Error; err != nil {
					return err
				}
				close(entered)
				<-release
				return nil
			})
		}()
		<-entered

		// 4 个并发等待者：2 个短超时应被取消，2 个充裕超时应在释放后复用连接成功。
		var wg sync.WaitGroup
		shortErrs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				shortCtx, c := context.WithTimeout(ctx, 40*time.Millisecond)
				defer c()
				shortErrs[idx] = store.WithTx(shortCtx, func(tx *gorm.DB) error {
					return tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (?, 'short')", 10+idx).Error
				})
			}(i)
		}
		longErrs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				longCtx, c := context.WithTimeout(ctx, 3*time.Second)
				defer c()
				longErrs[idx] = store.WithTx(longCtx, func(tx *gorm.DB) error {
					return tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (?, 'long')", 20+idx).Error
				})
			}(i)
		}

		time.Sleep(120 * time.Millisecond)
		close(release)
		wg.Wait()
		if err := <-holderDone; err != nil {
			t.Fatalf("holder tx failed: %v", err)
		}
		for i, err := range shortErrs {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("short waiter %d err = %v, want DeadlineExceeded", i, err)
			}
		}
		for i, err := range longErrs {
			if err != nil {
				t.Fatalf("long waiter %d failed after release: %v", i, err)
			}
		}

		stats := store.PoolStats()
		if stats.MaxOpenConnections != 1 || stats.WaitCount < 2 || stats.InUse != 0 {
			t.Fatalf("unexpected pool stats after contention recovery: %+v", stats)
		}
	})
}

// TestMySQLAndPostgresOfflineDriverFailClosedAndSanitized 验证 MySQL 与 PostgreSQL 驱动已完整编译接线：
// 对不可达回环闭端口发起限时连接时在超时内 fail-closed 返回 ErrDatabaseUnavailable，且绝不泄露密码或 DSN。
// （不连接任何外部真实 MySQL / PostgreSQL 实例。）
func TestMySQLAndPostgresOfflineDriverFailClosedAndSanitized(t *testing.T) {
	t.Parallel()

	closedPort := func(t *testing.T) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}

	const secret = "offline_driver_secret_pw_8899"

	t.Run("mysql_driver_unreachable_sanitized", func(t *testing.T) {
		addr := closedPort(t)
		dsn := "jm_user:" + secret + "@tcp(" + addr + ")/jovemage?charset=utf8mb4&parseTime=True&timeout=1s"
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:        BackendMySQL,
			DSN:            dsn,
			Mode:           OpenModeProbeEmpty,
			ConnectTimeout: 1500 * time.Millisecond,
		})
		if !errors.Is(err, ErrDatabaseUnavailable) {
			t.Fatalf("mysql closed port = %v, want ErrDatabaseUnavailable", err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "jm_user:") {
			t.Fatalf("mysql error leaked credential: %v", err)
		}
	})

	t.Run("postgres_driver_unreachable_sanitized", func(t *testing.T) {
		addr := closedPort(t)
		dsn := "postgres://jm_user:" + secret + "@" + addr + "/jovemage?sslmode=disable&connect_timeout=1"
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:        BackendPostgres,
			DSN:            dsn,
			Mode:           OpenModeProbeEmpty,
			ConnectTimeout: 1500 * time.Millisecond,
		})
		if !errors.Is(err, ErrDatabaseUnavailable) {
			t.Fatalf("postgres closed port = %v, want ErrDatabaseUnavailable", err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "jm_user:") {
			t.Fatalf("postgres error leaked credential: %v", err)
		}
	})
}

// TestSQLiteReadOnlyPreflightZeroByteMutation 验证 C1：
// 对任何已有非 WAL 陌生 SQLite 文件执行 ProbeEmpty / OpenExisting / InitializeFresh / ResumeInstall 拒绝时，
// 原文件字节 SHA-256 严格零变更，且绝不产生 -wal / -shm 旁路文件。
func TestSQLiteReadOnlyPreflightZeroByteMutation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "foreign_nonwal.db")

	// 以传统 rollback journal（非 WAL）创建含陌生表的 SQLite 文件并关闭。
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := rawDB.Exec(`PRAGMA journal_mode=DELETE; CREATE TABLE legacy_items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO legacy_items(name) VALUES ('keep');`); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed raw sqlite: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	origBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read seed sqlite: %v", err)
	}
	origSum := sha256.Sum256(origBytes)

	ctx := context.Background()
	cases := []struct {
		name    string
		mode    OpenMode
		wantErr error
	}{
		{"probe_empty", OpenModeProbeEmpty, ErrTargetNotEmpty},
		{"initialize_fresh", OpenModeInitializeFresh, ErrTargetNotEmpty},
		{"resume_install", OpenModeResumeInstall, ErrTargetNotEmpty},
		{"open_existing", OpenModeOpenExisting, ErrTargetNotInitialized},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, openErr := OpenSQL(ctx, SQLOpenOptions{
				Backend:    BackendSQLite,
				SQLitePath: dbPath,
				Mode:       tc.mode,
				InstanceID: "jm_test_ro_guard",
			})
			if store != nil {
				_ = store.Close()
			}
			if !errors.Is(openErr, tc.wantErr) {
				t.Fatalf("mode %s err = %v, want %v", tc.name, openErr, tc.wantErr)
			}
			for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
				if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
					t.Fatalf("mode %s created unexpected sidecar %s", tc.name, sidecar)
				}
			}
			afterBytes, readErr := os.ReadFile(dbPath)
			if readErr != nil {
				t.Fatalf("read sqlite after %s: %v", tc.name, readErr)
			}
			if sha256.Sum256(afterBytes) != origSum {
				t.Fatalf("mode %s mutated foreign sqlite bytes!", tc.name)
			}
		})
	}
}

// TestMySQLStructuredUserValidationAndComplexSecretRedaction 验证 W3：
// MySQL 用户名含 ':'/'@' 必被拒绝、Azure PostgreSQL 风格 user@host 允许编码、
// 含 '@'/'/'/':' 的复杂密码经 ExtractDSNSecrets + SanitizeDBError 彻底脱敏。
func TestMySQLStructuredUserValidationAndComplexSecretRedaction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	for _, badUser := range []string{"alice:injected", "bob@host"} {
		if _, _, err := BuildStructuredDSN(StructuredDBInput{
			Backend:  BackendMySQL,
			Host:     "127.0.0.1",
			Port:     3306,
			Database: "jovemage",
			Username: badUser,
			Password: "valid-password",
		}, dir); !errors.Is(err, ErrInvalidStorageConfig) {
			t.Fatalf("MySQL user %q = %v, want ErrInvalidStorageConfig", badUser, err)
		}
	}

	// PostgreSQL 允许 Azure 风格带 @ 的用户名并由 url.UserPassword 安全转义。
	_, pgBuilt, err := BuildStructuredDSN(StructuredDBInput{
		Backend:  BackendPostgres,
		Host:     "pg.internal",
		Port:     5432,
		Database: "jovemage",
		Username: "admin@pgserver",
		Password: "p@ss/w:ord#99",
		TLSMode:  "require",
	}, dir)
	if err != nil {
		t.Fatalf("PostgreSQL user@host failed: %v", err)
	}
	pgSecrets := ExtractDSNSecrets(BackendPostgres, pgBuilt)
	pgSanitized := SanitizeDBError(errors.New("connect failed: "+pgBuilt+" raw=p@ss/w:ord#99"), pgSecrets...)
	if strings.Contains(pgSanitized, "p@ss/w:ord#99") || strings.Contains(pgSanitized, "p%40ss") {
		t.Fatalf("Postgres complex password leaked: %s", pgSanitized)
	}

	// MySQL 含 '@'/':'/'/' 的复杂密码在驱动错误和 DSN 文本中均被完全脱敏。
	complexMySQLPass := "s3cr@t/p:ss!99"
	rawMySQLDSN := "jm_user:" + complexMySQLPass + "@tcp(127.0.0.1:3306)/jovemage?parseTime=true"
	mysqlSecrets := ExtractDSNSecrets(BackendMySQL, rawMySQLDSN)
	mysqlSanitized := SanitizeDBError(
		errors.New("dial tcp failed for "+rawMySQLDSN+" with secret "+complexMySQLPass),
		mysqlSecrets...,
	)
	if strings.Contains(mysqlSanitized, complexMySQLPass) || strings.Contains(mysqlSanitized, "jm_user:") {
		t.Fatalf("MySQL complex password leaked: %s", mysqlSanitized)
	}
	// 即便不传 secrets，正则兜底也必须覆盖含 '@' 与 '/' 的 MySQL DSN 凭据段。
	regexOnly := SanitizeDBError(errors.New("failed " + rawMySQLDSN))
	if strings.Contains(regexOnly, complexMySQLPass) || strings.Contains(regexOnly, "jm_user:") {
		t.Fatalf("MySQL regex fallback leaked complex password: %s", regexOnly)
	}
}
