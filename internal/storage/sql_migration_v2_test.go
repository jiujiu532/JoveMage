package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"gorm.io/gorm"
)

// TestP3SchemaV2FreshUpgradeInterruptResumeAndGuards 验证 P3-1 全部结构演进与安全不变量：
//  1. 全新初始化创建 13 张受管表（元数据表 + 12 张业务表）与必需索引，schema_version=2；
//  2. 既有 P2（schema_version=1）同实例无缝升级至 v2，保留原 instance_id 与 created_at；
//  3. v1->v2 迁移中途故障注入：未完成时不推进 schema_version，重启同实例幂等续办并推进至 v2；
//  4. 含陌生表的 v1 实例拒绝升级且对非 WAL SQLite 文件零字节修改（SHA-256 守恒）；
//  5. 已升级 v2 库缺失必需业务表时 fail-closed（ErrTargetNotInitialized）；
//  6. 按域就绪（IsDomainReady / BusinessStorageReady）与维护模式（SetMaintenance）精确联动；
//  7. 大小写敏感哈希唯一约束（HashKeySHA256）、可空 ScopeHash 多 NULL 允许与非 NULL 防重、DomainMeta generation 跨重启递增。
func TestP3SchemaV2FreshUpgradeInterruptResumeAndGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("fresh_v2_creates_all_13_tables_and_indexes", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: "jm_p3_fresh_01",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("OpenSQL InitializeFresh v2 failed: %v", err)
		}
		defer func() { _ = store.Close() }()

		if store.SchemaVersion() != CurrentSchemaVersion || store.SchemaVersion() != 5 {
			t.Fatalf("schema_version = %d, want 5", store.SchemaVersion())
		}
		tables, err := ListUserTables(ctx, store.DB(), BackendSQLite)
		if err != nil {
			t.Fatal(err)
		}
		if missing := missingBusinessTables(tables); len(missing) > 0 {
			t.Fatalf("fresh v2 missing tables: %v", missing)
		}
		if len(tables) != len(KnownSchemaTableNames()) {
			t.Fatalf("table count = %d (%v), want %d", len(tables), tables, len(KnownSchemaTableNames()))
		}
		mig := store.DB().Migrator()
		for _, spec := range businessSchemaSpecs() {
			for _, idx := range spec.Indexes {
				if !mig.HasIndex(spec.Model, idx) {
					t.Fatalf("missing required index %s.%s", spec.TableName, idx)
				}
			}
		}
		st, err := store.ReadRestoreState(ctx)
		if err != nil || st.State != RestoreStateIdle {
			t.Fatalf("initial restore state = %+v err=%v, want idle", st, err)
		}
	})

	t.Run("p2_v1_same_instance_upgrades_cleanly_and_survives_mid_upgrade_crash", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_p2_upgrade_01"
		seedP2V1SQLite(t, dbPath, instID, false)

		// 1. 注入中途中断：在建完 jm_auth_keys 后模拟失败 -> schema_version 必须保持 1。
		testFailAfterV2Table = TableAuthKeys
		_, crashErr := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		testFailAfterV2Table = ""
		if crashErr == nil {
			t.Fatal("expected injected migration error after jm_auth_keys")
		}

		// 验证中断后 schema_version 仍为 1（绝不提前推进版本）。
		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		var ver int
		if err := rawDB.QueryRow("SELECT schema_version FROM jovemage_install_meta WHERE id = 1").Scan(&ver); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		_ = rawDB.Close()
		if ver != P2SchemaVersion {
			t.Fatalf("schema_version after mid-upgrade crash = %d, want 1", ver)
		}

		// 2. 再次以同一 instance_id 打开 -> 幂等续办剩余业务表并升级到 schema_version=2。
		upgraded, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("resume v1->v2 upgrade failed: %v", err)
		}
		if upgraded.SchemaVersion() != CurrentSchemaVersion || upgraded.InstanceID() != instID {
			_ = upgraded.Close()
			t.Fatalf("unexpected upgraded meta: ver=%d inst=%s", upgraded.SchemaVersion(), upgraded.InstanceID())
		}
		_ = upgraded.Close()

		// 3. 破坏性测试：删除一张必需业务表后再次打开 v2 库 -> fail-closed ErrTargetNotInitialized。
		rawDB2, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rawDB2.Exec("DROP TABLE " + TableAuthKeys); err != nil {
			_ = rawDB2.Close()
			t.Fatal(err)
		}
		_ = rawDB2.Close()
		if _, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		}); !errors.Is(err, ErrTargetNotInitialized) {
			t.Fatalf("v2 missing table open = %v, want ErrTargetNotInitialized", err)
		}
	})

	t.Run("v1_with_foreign_table_rejected_with_zero_byte_mutation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v1_foreign.db")
		instID := "jm_p2_foreign_01"
		seedP2V1SQLite(t, dbPath, instID, true)

		origBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		origSum := sha256.Sum256(origBytes)

		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeOpenExisting,
			InstanceID: instID,
		})
		if store != nil {
			_ = store.Close()
		}
		if !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("v1 with foreign table = %v, want ErrTargetNotEmpty", err)
		}
		afterBytes, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(afterBytes) != origSum {
			t.Fatal("rejected v1 database with foreign table was mutated!")
		}
		for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
			if _, statErr := os.Stat(sidecar); !os.IsNotExist(statErr) {
				t.Fatalf("unexpected sidecar created on rejection: %s", sidecar)
			}
		}
	})

	t.Run("domain_readiness_maintenance_generation_and_unique_constraints", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
		instID := "jm_p3_ready_01"
		store, err := OpenSQL(ctx, SQLOpenOptions{
			Backend:    BackendSQLite,
			SQLitePath: dbPath,
			Mode:       OpenModeInitializeFresh,
			InstanceID: instID,
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()

		// 1. 初始全部未就绪；部分接入时 BusinessStorageReady 仍为 false；8 域全接入后转 true。
		if store.BusinessStorageReady() || len(store.UnreadyDomains()) != len(AllBusinessDomains) {
			t.Fatalf("initial readiness wrong: ready=%v unready=%v", store.BusinessStorageReady(), store.UnreadyDomains())
		}
		store.MarkDomainReady(DomainAccounts)
		if !store.IsDomainReady(DomainAccounts) || store.IsDomainReady(DomainAuthKeys) || store.BusinessStorageReady() {
			t.Fatalf("partial readiness wrong: acc=%v key=%v all=%v",
				store.IsDomainReady(DomainAccounts), store.IsDomainReady(DomainAuthKeys), store.BusinessStorageReady())
		}
		store.SetReadyDomains(AllBusinessDomains...)
		if !store.BusinessStorageReady() || len(store.UnreadyDomains()) != 0 {
			t.Fatalf("all-ready state wrong: ready=%v unready=%v", store.BusinessStorageReady(), store.UnreadyDomains())
		}

		// 2. 维护模式开启后：整体与单域就绪均关闭，Backend() 报告 maintenance。
		store.SetMaintenance(true, "in_place_restore")
		if store.BusinessStorageReady() || store.IsDomainReady(DomainAccounts) {
			t.Fatal("maintenance mode must block BusinessStorageReady and IsDomainReady")
		}
		info := store.Backend()
		if info.OK || info.Status != "maintenance" || info.Reason != "in_place_restore" {
			t.Fatalf("unexpected maintenance BackendInfo: %+v", info)
		}
		store.SetMaintenance(false, "")
		if !store.BusinessStorageReady() || !store.Backend().OK {
			t.Fatal("clearing maintenance must restore readiness")
		}

		// 3. DomainMeta generation 事务内单调递增并持久化。
		var prev, next uint64
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			var genErr error
			prev, next, genErr = store.NextDomainGeneration(tx, DomainAuthKeys, time.Now().UTC().UnixMilli())
			return genErr
		}); err != nil || prev != 0 || next != 1 {
			t.Fatalf("first NextDomainGeneration = (%d, %d, %v), want (0, 1, nil)", prev, next, err)
		}
		if err := store.WithTx(ctx, func(tx *gorm.DB) error {
			var genErr error
			prev, next, genErr = store.NextDomainGeneration(tx, DomainAuthKeys, time.Now().UTC().UnixMilli())
			return genErr
		}); err != nil || prev != 1 || next != 2 {
			t.Fatalf("second NextDomainGeneration = (%d, %d, %v), want (1, 2, nil)", prev, next, err)
		}
		gotGen, err := store.GetDomainGeneration(ctx, DomainAuthKeys)
		if err != nil || gotGen != 2 {
			t.Fatalf("GetDomainGeneration = (%d, %v), want (2, nil)", gotGen, err)
		}

		// 4. 大小写敏感唯一键（HashKeySHA256）+ 多 NULL ScopeHash 允许 + 非 NULL 重复 ScopeHash 拒绝。
		upperHash := HashKeySHA256("api_key|1:k|3:Foo")
		lowerHash := HashKeySHA256("api_key|1:k|3:foo")
		if upperHash == lowerHash {
			t.Fatal("HashKeySHA256 must preserve case sensitivity")
		}
		tasks := []ImageTaskRow{
			{TaskID: "t_null_1", ScopeHash: nil, CallerKind: "api_key", CallerID: "k1", Status: "succeeded", SavedImagesJSON: "[]", ErrorMessage: ""},
			{TaskID: "t_null_2", ScopeHash: nil, CallerKind: "api_key", CallerID: "k1", Status: "succeeded", SavedImagesJSON: "[]", ErrorMessage: ""},
			{TaskID: "t_upper", ScopeHash: &upperHash, CallerKind: "api_key", CallerID: "k", IdempotencyKey: "Foo", Status: "succeeded", SavedImagesJSON: "[]", ErrorMessage: ""},
			{TaskID: "t_lower", ScopeHash: &lowerHash, CallerKind: "api_key", CallerID: "k", IdempotencyKey: "foo", Status: "succeeded", SavedImagesJSON: "[]", ErrorMessage: ""},
		}
		for _, row := range tasks {
			if err := store.DB().Create(&row).Error; err != nil {
				t.Fatalf("insert distinct task %s failed: %v", row.TaskID, err)
			}
		}
		dupScope := upperHash
		dupErr := store.DB().Create(&ImageTaskRow{
			TaskID: "t_dup", ScopeHash: &dupScope, CallerKind: "api_key", CallerID: "k", IdempotencyKey: "Foo", Status: "submitting", SavedImagesJSON: "[]", ErrorMessage: "",
		}).Error
		if dupErr == nil {
			t.Fatal("duplicate non-NULL ScopeHash must fail UNIQUE constraint")
		}
		if strings.Contains(dupErr.Error(), "secret") {
			t.Fatalf("unexpected error: %v", dupErr)
		}
	})
}

func seedP2V1SQLite(t *testing.T, dbPath, instID string, withForeignTable bool) {
	t.Helper()
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("seed v1 sqlite open: %v", err)
	}
	defer func() { _ = rawDB.Close() }()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	stmts := []string{
		`PRAGMA journal_mode=DELETE;`,
		`CREATE TABLE jovemage_install_meta (
			id INTEGER PRIMARY KEY,
			instance_id VARCHAR(64) NOT NULL,
			schema_version INTEGER NOT NULL,
			backend VARCHAR(32) NOT NULL,
			state VARCHAR(32) NOT NULL,
			app_version VARCHAR(64) NOT NULL,
			created_at DATETIME NOT NULL,
			updated_at DATETIME NOT NULL
		);`,
		`INSERT INTO jovemage_install_meta (id, instance_id, schema_version, backend, state, app_version, created_at, updated_at)
		 VALUES (1, '` + instID + `', 1, 'sqlite', 'installed', '0.9.1', '` + now + `', '` + now + `');`,
	}
	if withForeignTable {
		stmts = append(stmts, `CREATE TABLE stray_foreign_table (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO stray_foreign_table(note) VALUES ('keep');`)
	}
	for _, stmt := range stmts {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatalf("seed v1 stmt %q: %v", stmt, err)
		}
	}
}

// TestP3SchemaV2ExplicitFalseBoolPersistence 回归验证 C1：
// 去除 4 个 bool 字段的 GORM default:true 标签后，直接 tx.Create(&struct) 写入显式 false
// 不会被 GORM 忽略而静默翻转成 true。
func TestP3SchemaV2ExplicitFalseBoolPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_p3_c1_bool_01",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 1. AccountRow.ImageQuotaUnknown = false
	accID := "acc-known-quota"
	if err := store.DB().Create(&AccountRow{
		AccountID:         accID,
		AccountIDHash:     HashKeySHA256(accID),
		ChannelID:         "chatgpt",
		Status:            "正常",
		Quota:             12,
		ImageQuotaUnknown: false,
		PayloadJSON:       `{"id":"acc-known-quota"}`,
		Version:           1,
	}).Error; err != nil {
		t.Fatalf("create AccountRow(ImageQuotaUnknown=false): %v", err)
	}
	var gotAcc AccountRow
	if err := store.DB().Where("account_id_hash = ?", HashKeySHA256(accID)).First(&gotAcc).Error; err != nil {
		t.Fatal(err)
	}
	if gotAcc.ImageQuotaUnknown {
		t.Fatalf("AccountRow.ImageQuotaUnknown flipped to true on Create")
	}

	// 2. AccountGroupRow.Enabled = false
	grpID := "grp-disabled"
	if err := store.DB().Create(&AccountGroupRow{
		GroupID:     grpID,
		GroupIDHash: HashKeySHA256(grpID),
		Name:        "Disabled Group",
		Enabled:     false,
		Notes:       "",
		ExtraJSON:   "{}",
		Version:     1,
	}).Error; err != nil {
		t.Fatalf("create AccountGroupRow(Enabled=false): %v", err)
	}
	var gotGrp AccountGroupRow
	if err := store.DB().Where("group_id_hash = ?", HashKeySHA256(grpID)).First(&gotGrp).Error; err != nil {
		t.Fatal(err)
	}
	if gotGrp.Enabled {
		t.Fatalf("AccountGroupRow.Enabled flipped to true on Create")
	}

	// 3. AuthKeyRow.Enabled = false
	keyID := "key-disabled"
	if err := store.DB().Create(&AuthKeyRow{
		KeyID:               keyID,
		KeyHash:             HashKeySHA256("sk-disabled-raw"),
		KeyPrefix:           "sk-dis...raw",
		Name:                "Disabled Key",
		Enabled:             false,
		AllowedChannelsJSON: "null",
		AllowedRoutesJSON:   "null",
		IPAllowJSON:         "[]",
		IPDenyJSON:          "[]",
		ExtraJSON:           "{}",
		Version:             1,
	}).Error; err != nil {
		t.Fatalf("create AuthKeyRow(Enabled=false): %v", err)
	}
	var gotKey AuthKeyRow
	if err := store.DB().Where("key_id = ?", keyID).First(&gotKey).Error; err != nil {
		t.Fatal(err)
	}
	if gotKey.Enabled {
		t.Fatalf("AuthKeyRow.Enabled flipped to true on Create")
	}

	// 4. GalleryItemRow.LocalAvailable = false
	rel := "2026-12-27/missing-local.png"
	if err := store.DB().Create(&GalleryItemRow{
		RelHash:        HashKeySHA256(rel),
		Rel:            rel,
		Filename:       "missing-local.png",
		MediaType:      "image",
		LocalAvailable: false,
		ReplicaStatus:  "missing_local",
		ExtraJSON:      "{}",
	}).Error; err != nil {
		t.Fatalf("create GalleryItemRow(LocalAvailable=false): %v", err)
	}
	var gotGal GalleryItemRow
	if err := store.DB().Where("rel_hash = ?", HashKeySHA256(rel)).First(&gotGal).Error; err != nil {
		t.Fatal(err)
	}
	if gotGal.LocalAvailable {
		t.Fatalf("GalleryItemRow.LocalAvailable flipped to true on Create")
	}
}

// TestP3SchemaV2CaseSensitiveIDNonUniqueIndexes 回归验证 W3：
// jm_accounts.account_id 与 jm_account_groups.group_id 使用普通索引（idx_*），
// 仅对应的 *_hash 列保持 UNIQUE 索引，避免 MySQL utf8mb4_0900_ai_ci 折叠大小写不同 ID。
func TestP3SchemaV2CaseSensitiveIDNonUniqueIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_p3_w3_idx_01",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	checkIndexUnique := func(table, indexName string, wantUnique bool) {
		t.Helper()
		type idxRow struct {
			Seq     int    `gorm:"column:seq"`
			Name    string `gorm:"column:name"`
			Unique  int    `gorm:"column:unique"`
			Origin  string `gorm:"column:origin"`
			Partial int    `gorm:"column:partial"`
		}
		var rows []idxRow
		if err := store.DB().Raw("PRAGMA index_list('" + table + "')").Scan(&rows).Error; err != nil {
			t.Fatalf("PRAGMA index_list(%s): %v", table, err)
		}
		found := false
		for _, r := range rows {
			if r.Name == indexName {
				found = true
				gotUnique := r.Unique != 0
				if gotUnique != wantUnique {
					t.Fatalf("%s.%s unique = %v, want %v", table, indexName, gotUnique, wantUnique)
				}
			}
		}
		if !found {
			t.Fatalf("index %s.%s not found in %+v", table, indexName, rows)
		}
	}

	mig := store.DB().Migrator()
	if mig.HasIndex(&AccountRow{}, "uk_jm_accounts_id") {
		t.Fatal("obsolete unique index uk_jm_accounts_id must not exist")
	}
	if mig.HasIndex(&AccountGroupRow{}, "uk_jm_account_groups_id") {
		t.Fatal("obsolete unique index uk_jm_account_groups_id must not exist")
	}
	checkIndexUnique(TableAccounts, "idx_jm_accounts_id", false)
	checkIndexUnique(TableAccounts, "uk_jm_accounts_id_hash", true)
	checkIndexUnique(TableAccountGroups, "idx_jm_account_groups_id", false)
	checkIndexUnique(TableAccountGroups, "uk_jm_account_groups_id_hash", true)

	// 大小写不同的 AccountID 与 GroupID 均可共存；相同精确哈希被 UNIQUE 拒绝。
	for _, id := range []string{"user-ABC", "user-abc"} {
		if err := store.DB().Create(&AccountRow{
			AccountID:         id,
			AccountIDHash:     HashKeySHA256(id),
			ImageQuotaUnknown: false,
			PayloadJSON:       "{}",
			Version:           1,
		}).Error; err != nil {
			t.Fatalf("insert case-distinct AccountRow(%s): %v", id, err)
		}
	}
	if err := store.DB().Create(&AccountRow{
		AccountID:         "user-ABC",
		AccountIDHash:     HashKeySHA256("user-ABC"),
		ImageQuotaUnknown: false,
		PayloadJSON:       "{}",
		Version:           1,
	}).Error; err == nil {
		t.Fatal("duplicate exact AccountIDHash must fail unique constraint")
	}

	for _, id := range []string{"grp-ABC", "grp-abc"} {
		if err := store.DB().Create(&AccountGroupRow{
			GroupID:     id,
			GroupIDHash: HashKeySHA256(id),
			Name:        id,
			Enabled:     true,
			Notes:       "",
			ExtraJSON:   "{}",
			Version:     1,
		}).Error; err != nil {
			t.Fatalf("insert case-distinct AccountGroupRow(%s): %v", id, err)
		}
	}
	if err := store.DB().Create(&AccountGroupRow{
		GroupID:     "grp-ABC",
		GroupIDHash: HashKeySHA256("grp-ABC"),
		Name:        "dup",
		Enabled:     true,
		Notes:       "",
		ExtraJSON:   "{}",
		Version:     1,
	}).Error; err == nil {
		t.Fatal("duplicate exact GroupIDHash must fail unique constraint")
	}
}

// TestP3NextDomainGenerationSafeSeedAndCASConflict 回归验证 W1：
// 1. 缺失域行通过 OnConflict DoNothing 播种 0 后再 CAS 推进 0->1（不依赖捕获唯一键异常）；
// 2. 并发播种已存在 0 值行时仍能安全推进 0->1；
// 3. 并发更新导致 CAS 条件未命中时返回 ErrGenerationConflict 并完整回滚事务。
func TestP3NextDomainGenerationSafeSeedAndCASConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultSQLiteFileName)
	store, err := OpenSQL(ctx, SQLOpenOptions{
		Backend:    BackendSQLite,
		SQLitePath: dbPath,
		Mode:       OpenModeInitializeFresh,
		InstanceID: "jm_p3_w1_gen_01",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 1. 首次创建：无行 -> OnConflict DoNothing 播种 0 -> CAS 0->1。
	var prev, next uint64
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var genErr error
		prev, next, genErr = store.NextDomainGeneration(tx, DomainChannelUsage, 1000)
		return genErr
	}); err != nil || prev != 0 || next != 1 {
		t.Fatalf("first NextDomainGeneration = (%d, %d, %v), want (0, 1, nil)", prev, next, err)
	}

	// 2. 预置 generation=0 的竞争播种行：验证 OnConflict DoNothing 不会引发错误，正确推进 0->1。
	if err := store.DB().Create(&DomainMetaRow{Domain: DomainGallery, Generation: 0, UpdatedAtMs: 1000}).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		var genErr error
		prev, next, genErr = store.NextDomainGeneration(tx, DomainGallery, 2000)
		return genErr
	}); err != nil || prev != 0 || next != 1 {
		t.Fatalf("pre-seeded NextDomainGeneration = (%d, %d, %v), want (0, 1, nil)", prev, next, err)
	}

	// 3. 通过独立克隆 Session 回调模拟 First 与 CAS Updates 之间发生并发 generation 递增 -> 返回 ErrGenerationConflict。
	injected := false
	err = store.WithTx(ctx, func(tx *gorm.DB) error {
		raceTx := tx.Session(&gorm.Session{NewDB: false})
		const cbName = "test:w1_bump_before_cas"
		if cbErr := raceTx.Callback().Update().Before("gorm:update").Register(cbName, func(db *gorm.DB) {
			if injected || db.Statement == nil || db.Statement.Table != TableDomainMeta {
				return
			}
			injected = true
			_ = tx.Exec("UPDATE "+TableDomainMeta+" SET generation = generation + 1 WHERE domain = ?", DomainChannelUsage).Error
		}); cbErr != nil {
			return cbErr
		}
		defer func() { _ = raceTx.Callback().Update().Remove(cbName) }()
		_, _, genErr := store.NextDomainGeneration(raceTx, DomainChannelUsage, 3000)
		return genErr
	})
	if !errors.Is(err, ErrGenerationConflict) {
		t.Fatalf("expected ErrGenerationConflict on CAS race, got %v", err)
	}
	// 验证事务已完整回滚，generation 仍为 1。
	gotGen, err := store.GetDomainGeneration(ctx, DomainChannelUsage)
	if err != nil || gotGen != 1 {
		t.Fatalf("generation after rolled-back CAS race = (%d, %v), want (1, nil)", gotGen, err)
	}
}
