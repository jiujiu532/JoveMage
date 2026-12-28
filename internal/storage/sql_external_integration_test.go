//go:build dbintegration

package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
)

// TestExternalSQLBackendsLiveIntegration 仅在显式启用 `-tags dbintegration` 并传入隔离空库 DSN 时执行：
//   - JOVEMAGE_TEST_MYSQL_DSN
//   - JOVEMAGE_TEST_POSTGRES_DSN
//
// 绝不触碰任何默认或生产数据库；未显式传入对应环境变量时记录未测并跳过。
func TestExternalSQLBackendsLiveIntegration(t *testing.T) {
	cases := []struct {
		name    string
		backend string
		envKey  string
	}{
		{name: "mysql", backend: BackendMySQL, envKey: "JOVEMAGE_TEST_MYSQL_DSN"},
		{name: "postgres", backend: BackendPostgres, envKey: "JOVEMAGE_TEST_POSTGRES_DSN"},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			if strings.TrimSpace(os.Getenv(tc.envKey)) == "" {
				t.Skipf("%s not set; live %s instance verification skipped", tc.envKey, tc.backend)
			}
			dsn := p7db.Require(t, tc.backend, false)
			ctx := context.Background()
			instID, err := GenerateInstanceID()
			if err != nil {
				t.Fatal(err)
			}

			// 1. 探测空目标（绝不建表）
			if err := ProbeEmptyTarget(ctx, SQLOpenOptions{
				Backend: tc.backend,
				DSN:     dsn,
			}); err != nil {
				t.Fatalf("ProbeEmptyTarget(%s) failed: %v", tc.backend, err)
			}

			// 2. 全新初始化并验证连接池上限与短事务回滚
			store, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:      tc.backend,
				DSN:          dsn,
				Pool:         PoolConfig{MaxOpenConns: 2, MaxIdleConns: 2, ConnMaxLifetime: 5 * time.Minute},
				Mode:         OpenModeInitializeFresh,
				InstanceID:   instID,
				AppVersion:   "0.9.1",
				QueryTimeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatalf("OpenSQL InitializeFresh(%s) failed: %v", tc.backend, err)
			}
			defer func() { _ = store.Close() }()
			t.Logf("%s server_version=%q schema_version=%d", tc.backend, store.ServerVersion(), store.SchemaVersion())

			// 3. 事务提交与数据写回滚（不依赖回滚 DDL）
			if err := store.DB().Exec("CREATE TABLE p2_tx_probe (id INT PRIMARY KEY, val VARCHAR(64) NOT NULL)").Error; err != nil {
				t.Fatalf("create probe table: %v", err)
			}
			// 仅在空库初始化成功后创建独立验证连接；测试中将多次关闭业务连接池。
			rawDB, _, openErr := openExternalHelperForTest(ctx, tc.backend, dsn)
			if openErr != nil {
				t.Fatalf("open helper: %v", openErr)
			}
			defer rawDB.Close()

			if err := store.WithTx(ctx, func(tx *gorm.DB) error {
				return tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (1, 'ok')").Error
			}); err != nil {
				t.Fatalf("commit tx: %v", err)
			}
			rollbackErr := errors.New("rollback probe")
			if err := store.WithTx(ctx, func(tx *gorm.DB) error {
				if err := tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (2, 'rolled')").Error; err != nil {
					return err
				}
				return rollbackErr
			}); !errors.Is(err, rollbackErr) {
				t.Fatalf("rollback tx err = %v", err)
			}
			var cnt int64
			if err := store.DB().Raw("SELECT COUNT(*) FROM p2_tx_probe").Scan(&cnt).Error; err != nil || cnt != 1 {
				t.Fatalf("probe count after rollback = %d err=%v, want 1", cnt, err)
			}

			// 4. 池并发等待、超时取消、长等待者排队与释放后复用
			held := make(chan error, 2)
			release := make(chan struct{})
			var holders sync.WaitGroup
			holderErrs := make([]error, 2)
			for i := range holderErrs {
				holders.Add(1)
				go func() {
					defer holders.Done()
					ready := false
					holderErrs[i] = store.WithTx(ctx, func(tx *gorm.DB) error {
						var n int
						if err := tx.Raw("SELECT 1").Scan(&n).Error; err != nil {
							return err
						}
						ready = true
						held <- nil
						<-release
						return nil
					})
					if !ready {
						held <- holderErrs[i]
					}
				}()
			}
			for range holderErrs {
				if err := <-held; err != nil {
					close(release)
					holders.Wait()
					t.Fatalf("acquire pool holder: %v", err)
				}
			}
			var shortWaiters, longWaiters sync.WaitGroup
			shortErrs := make([]error, 2)
			for i := 0; i < 2; i++ {
				shortWaiters.Add(1)
				go func(idx int) {
					defer shortWaiters.Done()
					shortCtx, cancelShort := context.WithTimeout(ctx, 60*time.Millisecond)
					defer cancelShort()
					shortErrs[idx] = store.WithTx(shortCtx, func(tx *gorm.DB) error {
						var n int
						return tx.Raw("SELECT 1").Scan(&n).Error
					})
				}(i)
			}
			longErrs := make([]error, 2)
			for i := 0; i < 2; i++ {
				longWaiters.Add(1)
				go func(idx int) {
					defer longWaiters.Done()
					longCtx, cancelLong := context.WithTimeout(ctx, 5*time.Second)
					defer cancelLong()
					longErrs[idx] = store.WithTx(longCtx, func(tx *gorm.DB) error {
						return tx.Exec("INSERT INTO p2_tx_probe(id, val) VALUES (?, 'long')", 100+idx).Error
					})
				}(i)
			}

			shortWaiters.Wait()
			close(release)
			holders.Wait()
			longWaiters.Wait()
			for i, err := range holderErrs {
				if err != nil {
					t.Fatalf("pool holder %d failed: %v", i, err)
				}
			}

			for i, err := range shortErrs {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("short waiter %d on %s = %v, want DeadlineExceeded", i, tc.backend, err)
				}
			}
			for i, err := range longErrs {
				if err != nil {
					t.Fatalf("long waiter %d on %s failed after release: %v", i, tc.backend, err)
				}
			}

			if err := store.WithTx(ctx, func(tx *gorm.DB) error {
				var n int
				return tx.Raw("SELECT 1").Scan(&n).Error
			}); err != nil {
				t.Fatalf("post-contention query failed on %s: %v", tc.backend, err)
			}
			stats := store.PoolStats()
			t.Logf("%s pool stats after contention: %+v", tc.backend, stats)
			if stats.MaxOpenConnections != 2 || stats.WaitCount < 2 || stats.InUse != 0 {
				t.Fatalf("unexpected %s pool stats: %+v", tc.backend, stats)
			}

			// 5. 关闭与重复打开验证 + 错误实例拒登 + 续办 + 高版本拒绝 + 陌生非空库保护
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    tc.backend,
				DSN:        dsn,
				Mode:       OpenModeOpenExisting,
				InstanceID: instID,
			})
			if err != nil {
				t.Fatalf("OpenExisting(%s) failed: %v", tc.backend, err)
			}
			if _, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    tc.backend,
				DSN:        dsn,
				Mode:       OpenModeOpenExisting,
				InstanceID: "jm_mismatch",
			}); !errors.Is(err, ErrInstanceMismatch) {
				_ = reopened.Close()
				t.Fatalf("mismatch instance on %s = %v, want ErrInstanceMismatch", tc.backend, err)
			}

			// 5a. 同实例 installing 中断续办验证（先移除测试探测表确保仅含元数据表）
			if err := reopened.DB().Exec("DROP TABLE IF EXISTS p2_tx_probe").Error; err != nil {
				_ = reopened.Close()
				t.Fatalf("drop probe table: %v", err)
			}
			if err := reopened.DB().Model(&InstallMeta{}).Where("id = ?", 1).Update("state", InstallStateInstalling).Error; err != nil {
				_ = reopened.Close()
				t.Fatalf("set installing state: %v", err)
			}
			_ = reopened.Close()

			if _, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    tc.backend,
				DSN:        dsn,
				Mode:       OpenModeResumeInstall,
				InstanceID: "jm_other_inst",
			}); !errors.Is(err, ErrInstanceMismatch) {
				t.Fatalf("resume wrong instance on %s = %v, want ErrInstanceMismatch", tc.backend, err)
			}
			resumed, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    tc.backend,
				DSN:        dsn,
				Mode:       OpenModeResumeInstall,
				InstanceID: instID,
				AppVersion: "0.9.1",
			})
			if err != nil {
				t.Fatalf("resume same instance on %s failed: %v", tc.backend, err)
			}

			// 5b. 未知高版本 schema_version 拒绝启动且不降级
			if err := resumed.DB().Model(&InstallMeta{}).Where("id = ?", 1).Update("schema_version", CurrentSchemaVersion+5).Error; err != nil {
				_ = resumed.Close()
				t.Fatalf("bump schema_version: %v", err)
			}
			_ = resumed.Close()
			if _, err := OpenSQL(ctx, SQLOpenOptions{
				Backend:    tc.backend,
				DSN:        dsn,
				Mode:       OpenModeOpenExisting,
				InstanceID: instID,
			}); !errors.Is(err, ErrSchemaVersionUnsupported) {
				t.Fatalf("future schema_version on %s = %v, want ErrSchemaVersionUnsupported", tc.backend, err)
			}

			// 5c. 仅含陌生业务表的非空库：ProbeEmpty / InitializeFresh / ResumeInstall 均拒绝且原表数据不变
			var version int
			var actualID string
			if err := rawDB.QueryRow("SELECT schema_version, instance_id FROM "+InstallMetaTableName).Scan(&version, &actualID); err != nil || version != CurrentSchemaVersion+5 || actualID != instID {
				t.Fatalf("future version changed: %d err=%v", version, err)
			}
			for _, tbl := range KnownSchemaTableNames() {
				if _, err := rawDB.Exec("DROP TABLE IF EXISTS " + tbl); err != nil {
					t.Fatalf("drop schema table %s: %v", tbl, err)
				}
			}
			if _, err := rawDB.Exec("CREATE TABLE p2_foreign_keep (id INT PRIMARY KEY, note VARCHAR(64) NOT NULL)"); err != nil {
				t.Fatalf("create foreign table: %v", err)
			}
			if _, err := rawDB.Exec("INSERT INTO p2_foreign_keep(id, note) VALUES (1, 'untouched')"); err != nil {
				t.Fatalf("seed foreign table: %v", err)
			}

			for _, mode := range []OpenMode{OpenModeProbeEmpty, OpenModeInitializeFresh, OpenModeResumeInstall} {
				s, modeErr := OpenSQL(ctx, SQLOpenOptions{
					Backend:    tc.backend,
					DSN:        dsn,
					Mode:       mode,
					InstanceID: "jm_new_attacker",
				})
				if s != nil {
					_ = s.Close()
				}
				if !errors.Is(modeErr, ErrTargetNotEmpty) {
					t.Fatalf("foreign non-empty %s mode=%d err=%v, want ErrTargetNotEmpty", tc.backend, mode, modeErr)
				}
			}
			var foreignNote string
			if err := rawDB.QueryRow("SELECT note FROM p2_foreign_keep WHERE id = 1").Scan(&foreignNote); err != nil || foreignNote != "untouched" {
				t.Fatalf("foreign table data changed on %s: note=%q err=%v", tc.backend, foreignNote, err)
			}
		})
	}
}

func openExternalHelperForTest(ctx context.Context, backend, dsn string) (*sql.DB, gorm.Dialector, error) {
	if backend == BackendMySQL {
		d, db, err := openMySQLDialector(ctx, dsn)
		return db, d, err
	}
	d, db, err := openPostgresDialector(ctx, dsn)
	return db, d, err
}
