package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

const (
	defaultConnectTimeout = 10 * time.Second
	defaultQueryTimeout   = 10 * time.Second
	defaultPingTimeout    = 2 * time.Second
)

// OpenMode 控制 OpenSQL 的目标检查与建表策略（绝不对未知库盲目 AutoMigrate）。
type OpenMode uint8

const (
	// OpenModeOpenExisting 仅打开已初始化且与本地实例标识匹配的目标数据库；SQLite 缺文件绝不自动创建。
	OpenModeOpenExisting OpenMode = iota
	// OpenModeProbeEmpty 仅限时探测连接并确认目标数据库为空（0 用户表/视图），绝不建表、绝不写入。
	OpenModeProbeEmpty
	// OpenModeInitializeFresh 确认目标数据库为空后创建安装元数据表并标记完成（仅用于首次/自动安装）。
	OpenModeInitializeFresh
	// OpenModeResumeInstall 仅用于同一实例安装中断后的续办：允许空库或仅含同一 instance_id 元数据表。
	OpenModeResumeInstall
)

// SQLOpenOptions 描述打开 GORM 三数据库基础设施的全部参数。
type SQLOpenOptions struct {
	Backend        string
	DSN            string
	SQLitePath     string
	Pool           PoolConfig
	Mode           OpenMode
	InstanceID     string
	AppVersion     string
	ConnectTimeout time.Duration
	QueryTimeout   time.Duration
}

// PoolStats 对外暴露脱敏后的连接池运行指标（源自 sql.DB.Stats()）。
type PoolStats struct {
	MaxOpenConnections int   `json:"max_open_connections"`
	OpenConnections    int   `json:"open_connections"`
	InUse              int   `json:"in_use"`
	Idle               int   `json:"idle"`
	WaitCount          int64 `json:"wait_count"`
	WaitDurationMs     int64 `json:"wait_duration_ms"`
	MaxIdleClosed      int64 `json:"max_idle_closed"`
	MaxIdleTimeClosed  int64 `json:"max_idle_time_closed"`
	MaxLifetimeClosed  int64 `json:"max_lifetime_closed"`
}

// P2UnreadyBusinessDomains 保留兼容性别名，指向全部 8 个业务域清单。
var P2UnreadyBusinessDomains = AllBusinessDomains

// SQLStore 是统一的 GORM 三数据库基础设施句柄：持有唯一共享 GORM 实例与底层 sql.DB 连接池，
// 提供短事务入口、健康探测、池观测、按域就绪管理、维护态门禁与幂等关闭。
type SQLStore struct {
	db            *gorm.DB
	sqlDB         *sql.DB
	backend       string
	serverVersion string
	instanceID    string
	schemaVersion int
	poolConfig    PoolConfig
	queryTimeout  time.Duration
	secrets       []string

	readyMu           sync.RWMutex
	readyDomains      map[string]bool
	maintenanceActive atomic.Bool
	maintenanceReason atomic.Value
	maintenanceEpoch  atomic.Uint64

	closeOnce sync.Once
	closed    atomic.Bool
}

// ProbeEmptyTarget 限时验证数据库连接并核实目标库为空（不建表、不写任何数据、完毕立即关闭连接池）。
// 用于网页首装/自动安装写入本地 installing 状态之前的前置核验。
func ProbeEmptyTarget(ctx context.Context, opts SQLOpenOptions) error {
	probeOpts := opts
	probeOpts.Mode = OpenModeProbeEmpty
	store, err := OpenSQL(ctx, probeOpts)
	if store != nil {
		_ = store.Close()
	}
	return err
}

// OpenSQL 按指定 OpenMode 打开 SQLite / MySQL / PostgreSQL，配置有界连接池，执行目标表结构预检与版本核验。
// 任意步骤失败都会立即释放底层连接池，避免文件句柄或数据库连接泄漏。
func OpenSQL(ctx context.Context, opts SQLOpenOptions) (*SQLStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	backend, err := normalizeStrictSQLBackend(opts.Backend)
	if err != nil {
		return nil, err
	}
	connectTimeout := opts.ConnectTimeout
	if connectTimeout <= 0 {
		connectTimeout = defaultConnectTimeout
	}
	queryTimeout := opts.QueryTimeout
	if queryTimeout <= 0 {
		queryTimeout = defaultQueryTimeout
	}

	opCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	var (
		dialector gorm.Dialector
		sqlDB     *sql.DB
		secrets   []string
	)

	switch backend {
	case BackendSQLite:
		targetPath := strings.TrimSpace(opts.SQLitePath)
		if targetPath == "" {
			targetPath = strings.TrimSpace(opts.DSN)
		}
		targetPath, err = normalizeSQLiteDSN(targetPath)
		if err != nil {
			return nil, err
		}
		secrets = append(secrets, targetPath)
		_, existsErr := osStatNotExist(targetPath)
		fileExists := errors.Is(existsErr, os.ErrExist)
		if existsErr != nil && !fileExists {
			return nil, fmt.Errorf("%w: 检查 SQLite 文件状态失败: %v", ErrDatabaseUnavailable, existsErr)
		}
		if opts.Mode == OpenModeProbeEmpty {
			if !fileExists {
				// 文件尚不存在：仅检查父目录路径合法性，不提前创建空 .db 文件。
				if dirErr := checkSQLiteParentWritable(targetPath); dirErr != nil {
					return nil, dirErr
				}
				return nil, nil
			}
			// 文件已存在：严格以只读模式探测表结构，零字节改写且不生成 -wal/-shm（C1 / AC6）。
			if err := probeSQLiteReadOnly(opCtx, targetPath, opts.Mode, "", secrets...); err != nil {
				return nil, err
			}
			return nil, nil
		}
		if opts.Mode == OpenModeOpenExisting {
			if !fileExists {
				return nil, fmt.Errorf("%w: 已安装 SQLite 数据库文件不存在，拒绝自动新建空库", ErrTargetNotInitialized)
			}
			// 先以只读模式完成表结构、instance_id、backend 与 schema_version 核验，
			// 确认归属无误后才允许读写打开并启用 WAL，避免篡改陌生/高版本 SQLite 文件头（C1 / AC6）。
			if err := probeSQLiteReadOnly(opCtx, targetPath, OpenModeOpenExisting, opts.InstanceID, secrets...); err != nil {
				return nil, err
			}
		}
		if opts.Mode == OpenModeInitializeFresh && fileExists {
			// 已存在的 SQLite 文件先以只读方式核验是否为空库，拒绝前绝不写入 WAL 头（C1）。
			if err := probeSQLiteReadOnly(opCtx, targetPath, OpenModeProbeEmpty, "", secrets...); err != nil {
				return nil, err
			}
		}
		if opts.Mode == OpenModeResumeInstall && fileExists {
			if err := probeSQLiteReadOnly(opCtx, targetPath, OpenModeResumeInstall, opts.InstanceID, secrets...); err != nil {
				return nil, err
			}
		}
		createIfMissing := opts.Mode == OpenModeInitializeFresh || opts.Mode == OpenModeResumeInstall
		dialector, sqlDB, err = openSQLiteDialector(opCtx, targetPath, createIfMissing, false)
	case BackendMySQL:
		secrets = ExtractDSNSecrets(BackendMySQL, opts.DSN)
		dialector, sqlDB, err = openMySQLDialector(opCtx, opts.DSN)
	case BackendPostgres:
		secrets = ExtractDSNSecrets(BackendPostgres, opts.DSN)
		dialector, sqlDB, err = openPostgresDialector(opCtx, opts.DSN)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
	}
	if err != nil {
		return nil, err
	}

	cleanupOnErr := func(cause error) (*SQLStore, error) {
		if sqlDB != nil {
			_ = sqlDB.Close()
		}
		return nil, cause
	}

	// 应用有界连接池配置（若未指定则回退该后端安全基线）。
	pool := opts.Pool
	if pool.MaxOpenConns <= 0 {
		pool = DefaultPoolConfig(backend)
	}
	if pool.MaxIdleConns <= 0 || pool.MaxIdleConns > pool.MaxOpenConns {
		pool.MaxIdleConns = pool.MaxOpenConns
	}
	sqlDB.SetMaxOpenConns(pool.MaxOpenConns)
	sqlDB.SetMaxIdleConns(pool.MaxIdleConns)
	sqlDB.SetConnMaxLifetime(pool.ConnMaxLifetime)
	sqlDB.SetConnMaxIdleTime(pool.ConnMaxIdleTime)

	// GORM 全局配置：关闭默认慢/SQL 明文日志（防凭据泄露）、开启 SkipDefaultTransaction 提升高并发单语句吞吐。
	gormDB, err := gorm.Open(dialector, &gorm.Config{
		Logger:                 gormlogger.Discard,
		SkipDefaultTransaction: true,
		PrepareStmt:            false,
		NowFunc:                func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return cleanupOnErr(fmt.Errorf("%w: 初始化 GORM 会话失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...)))
	}

	// 先查库内现有表，绝不对陌生或非空库盲目执行 AutoMigrate。
	tables, err := ListUserTables(opCtx, gormDB, backend, secrets...)
	if err != nil {
		return cleanupOnErr(err)
	}

	var meta InstallMeta
	switch opts.Mode {
	case OpenModeProbeEmpty:
		if len(tables) > 0 {
			return cleanupOnErr(fmt.Errorf("%w: 目标数据库已存在 %d 张表/视图，请使用全新空数据库或独立空 Schema", ErrTargetNotEmpty, len(tables)))
		}
		_ = sqlDB.Close()
		return nil, nil

	case OpenModeInitializeFresh:
		if len(tables) > 0 {
			return cleanupOnErr(fmt.Errorf("%w: 目标数据库已存在 %d 张表/视图，拒绝覆盖或接管非空数据库", ErrTargetNotEmpty, len(tables)))
		}
		migCtx, cancelMig := withMigrationTimeout(ctx, connectTimeout)
		meta, err = initFreshInstallMeta(migCtx, gormDB, backend, opts.InstanceID, opts.AppVersion, secrets...)
		cancelMig()
		if err != nil {
			return cleanupOnErr(err)
		}

	case OpenModeResumeInstall:
		switch {
		case len(tables) == 0:
			migCtx, cancelMig := withMigrationTimeout(ctx, connectTimeout)
			meta, err = initFreshInstallMeta(migCtx, gormDB, backend, opts.InstanceID, opts.AppVersion, secrets...)
			cancelMig()
			if err != nil {
				return cleanupOnErr(err)
			}
		case containsInstallMetaTable(tables) && allTablesKnownForSchema(tables):
			existing, found, readErr := readInstallMeta(opCtx, gormDB, secrets...)
			if readErr != nil {
				return cleanupOnErr(readErr)
			}
			if !found {
				return cleanupOnErr(fmt.Errorf("%w: 安装元数据表存在但记录缺失，无法确认归属", ErrInstanceMismatch))
			}
			if err := verifyInstallMetaRecord(existing, opts.InstanceID, backend, false); err != nil {
				return cleanupOnErr(err)
			}
			if existing.SchemaVersion < CurrentSchemaVersion {
				migCtx, cancelMig := withMigrationTimeout(ctx, connectTimeout)
				upgraded, upErr := upgradeSchemaToCurrent(migCtx, gormDB, backend, opts.InstanceID, opts.AppVersion, existing.SchemaVersion, secrets...)
				if upErr != nil {
					cancelMig()
					return cleanupOnErr(upErr)
				}
				existing = upgraded
				if existing.State == InstallStateInstalling {
					meta, err = finalizeInstallMeta(migCtx, gormDB, backend, opts.InstanceID, opts.AppVersion, secrets...)
					cancelMig()
					if err != nil {
						return cleanupOnErr(err)
					}
				} else {
					cancelMig()
					meta = existing
				}
			} else {
				if missing := missingManagedTables(tables); len(missing) > 0 {
					return cleanupOnErr(fmt.Errorf("%w: 续办安装检测到 v%d 受管表缺失: %s", ErrTargetNotInitialized, CurrentSchemaVersion, strings.Join(missing, ", ")))
				}
				if colErr := verifyRequiredSchemaColumns(opCtx, gormDB, backend, secrets...); colErr != nil {
					return cleanupOnErr(colErr)
				}
				if idxErr := verifyRequiredSchemaIndexes(opCtx, gormDB, backend, secrets...); idxErr != nil {
					return cleanupOnErr(idxErr)
				}
				if existing.State == InstallStateInstalling {
					meta, err = finalizeInstallMeta(opCtx, gormDB, backend, opts.InstanceID, opts.AppVersion, secrets...)
					if err != nil {
						return cleanupOnErr(err)
					}
				} else {
					meta = existing
				}
			}
		default:
			return cleanupOnErr(fmt.Errorf("%w: 续办安装时检测到未知表，无法确认目标数据库归属", ErrTargetNotEmpty))
		}

	case OpenModeOpenExisting:
		if !containsInstallMetaTable(tables) {
			return cleanupOnErr(fmt.Errorf("%w: 目标数据库缺少 %s 安装元数据表", ErrTargetNotInitialized, InstallMetaTableName))
		}
		existing, found, readErr := readInstallMeta(opCtx, gormDB, secrets...)
		if readErr != nil {
			return cleanupOnErr(readErr)
		}
		if !found {
			return cleanupOnErr(fmt.Errorf("%w: 目标数据库安装元数据记录为空", ErrTargetNotInitialized))
		}
		if err := verifyInstallMetaRecord(existing, opts.InstanceID, backend, true); err != nil {
			return cleanupOnErr(err)
		}
		if existing.SchemaVersion < CurrentSchemaVersion {
			// P2（schema_version=1）、P3（v2）、P4（v3）、P6（v4）或 F2（v5）同实例平滑升级至当前 v6：仅允许已知受管表存在。
			migCtx, cancelMig := withMigrationTimeout(ctx, connectTimeout)
			upgraded, upErr := upgradeSchemaToCurrent(migCtx, gormDB, backend, opts.InstanceID, opts.AppVersion, existing.SchemaVersion, secrets...)
			cancelMig()
			if upErr != nil {
				return cleanupOnErr(upErr)
			}
			existing = upgraded
		} else {
			if missing := missingManagedTables(tables); len(missing) > 0 {
				return cleanupOnErr(fmt.Errorf("%w: 已安装数据库缺少必需受管表: %s", ErrTargetNotInitialized, strings.Join(missing, ", ")))
			}
			if colErr := verifyRequiredSchemaColumns(opCtx, gormDB, backend, secrets...); colErr != nil {
				return cleanupOnErr(colErr)
			}
			if idxErr := verifyRequiredSchemaIndexes(opCtx, gormDB, backend, secrets...); idxErr != nil {
				return cleanupOnErr(idxErr)
			}
		}
		meta = existing
	default:
		return cleanupOnErr(fmt.Errorf("%w: unknown open mode %d", ErrInvalidStorageConfig, opts.Mode))
	}

	verCtx := opCtx
	var cancelVer context.CancelFunc
	if verCtx.Err() != nil && ctx.Err() == nil {
		verCtx, cancelVer = context.WithTimeout(ctx, defaultPingTimeout)
	}
	serverVer := QueryDatabaseServerVersion(verCtx, gormDB, backend)
	if cancelVer != nil {
		cancelVer()
	}

	store := &SQLStore{
		db:            gormDB,
		sqlDB:         sqlDB,
		backend:       backend,
		serverVersion: serverVer,
		instanceID:    meta.InstanceID,
		schemaVersion: meta.SchemaVersion,
		poolConfig:    pool,
		queryTimeout:  queryTimeout,
		secrets:       secrets,
		readyDomains:  map[string]bool{},
	}
	store.maintenanceEpoch.Store(1)
	return store, nil
}

// DB 返回共享 *gorm.DB 句柄（供 P3 关系仓储使用，严禁业务层私自重建连接池）。
func (s *SQLStore) DB() *gorm.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// SQLDB 返回底层 *sql.DB（供测试和连接池统计使用）。
func (s *SQLStore) SQLDB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.sqlDB
}

func (s *SQLStore) BackendName() string {
	if s == nil {
		return ""
	}
	return s.backend
}

func (s *SQLStore) ServerVersion() string {
	if s == nil {
		return ""
	}
	return s.serverVersion
}

func (s *SQLStore) InstanceID() string {
	if s == nil {
		return ""
	}
	return s.instanceID
}

func (s *SQLStore) SchemaVersion() int {
	if s == nil {
		return 0
	}
	return s.schemaVersion
}

// WithTx 是 P2 向 P3 交付的统一短事务入口：
//   - 透传并强制有界超时（若调用方未设置 deadline 则自动附加 queryTimeout，尊重更短的调用方 deadline）；
//   - 禁止在 fn 内等待外部生图、代理 I/O 或 WebDAV 上传，仅做库内短读写；
//   - fn 返回非 nil 错误或发生 panic 时自动回滚并脱敏返回错误。
func (s *SQLStore) WithTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	if s == nil || s.db == nil || s.closed.Load() {
		return fmt.Errorf("%w: database store is closed", ErrDatabaseUnavailable)
	}
	if fn == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	txCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && s.queryTimeout > 0 {
		txCtx, cancel = context.WithTimeout(ctx, s.queryTimeout)
		defer cancel()
	}
	err := s.db.WithContext(txCtx).Transaction(func(tx *gorm.DB) error {
		return fn(tx)
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return &sanitizedTxError{cause: err, safe: SanitizeDBError(err, s.secrets...)}
	}
	return nil
}

type sanitizedTxError struct {
	cause error
	safe  string
}

func (e *sanitizedTxError) Error() string { return e.safe }
func (e *sanitizedTxError) Unwrap() error { return e.cause }

// Ping 限时检测数据库连接可用性。
func (s *SQLStore) Ping(ctx context.Context) error {
	if s == nil || s.sqlDB == nil || s.closed.Load() {
		return fmt.Errorf("%w: database store is closed", ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		pingCtx, cancel = context.WithTimeout(ctx, defaultPingTimeout)
		defer cancel()
	}
	if err := s.sqlDB.PingContext(pingCtx); err != nil {
		return fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(err, s.secrets...))
	}
	return nil
}

// PoolStats 返回当前连接池的实时统计快照（等待次数、累计等待时长、在用/空闲连接数）。
func (s *SQLStore) PoolStats() PoolStats {
	if s == nil || s.sqlDB == nil {
		return PoolStats{}
	}
	st := s.sqlDB.Stats()
	return PoolStats{
		MaxOpenConnections: st.MaxOpenConnections,
		OpenConnections:    st.OpenConnections,
		InUse:              st.InUse,
		Idle:               st.Idle,
		WaitCount:          st.WaitCount,
		WaitDurationMs:     st.WaitDuration.Milliseconds(),
		MaxIdleClosed:      st.MaxIdleClosed,
		MaxIdleTimeClosed:  st.MaxIdleTimeClosed,
		MaxLifetimeClosed:  st.MaxLifetimeClosed,
	}
}

// Close 幂等关闭底层数据库连接池（仅关闭一次）。
func (s *SQLStore) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		if s.sqlDB != nil {
			closeErr = s.sqlDB.Close()
		}
	})
	return closeErr
}

// MarkDomainReady 标记单个业务域已接入关系仓储且通过恢复核验。
func (s *SQLStore) MarkDomainReady(domain string) {
	if s == nil {
		return
	}
	name := strings.ToLower(strings.TrimSpace(domain))
	if name == "" {
		return
	}
	s.readyMu.Lock()
	if s.readyDomains == nil {
		s.readyDomains = map[string]bool{}
	}
	s.readyDomains[name] = true
	s.readyMu.Unlock()
}

// SetReadyDomains 以给定清单重置已就绪业务域集合（空参数表示全部未就绪）。
func (s *SQLStore) SetReadyDomains(domains ...string) {
	if s == nil {
		return
	}
	next := make(map[string]bool, len(domains))
	for _, d := range domains {
		if name := strings.ToLower(strings.TrimSpace(d)); name != "" {
			next[name] = true
		}
	}
	s.readyMu.Lock()
	s.readyDomains = next
	s.readyMu.Unlock()
}

// IsDomainReady 报告指定业务域是否已接入 SQL 仓储且当前未处于维护模式。
func (s *SQLStore) IsDomainReady(domain string) bool {
	if s == nil || s.closed.Load() || s.IsMaintenance() {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(domain))
	s.readyMu.RLock()
	ok := s.readyDomains[name]
	s.readyMu.RUnlock()
	return ok
}

// MaintenanceEpoch 返回当前进程内单调维护世代号（nil 接收者返回 1）。
// 该世代仅驻留进程内存，绝不持久化入库或从备份归档恢复，用于跨维护/恢复/回滚后立即作废旧裁决令牌。
func (s *SQLStore) MaintenanceEpoch() uint64 {
	if s == nil {
		return 1
	}
	if ep := s.maintenanceEpoch.Load(); ep > 0 {
		return ep
	}
	return 1
}

// BumpMaintenanceEpoch 原子递增进程内维护世代号并返回新世代号（nil 接收者返回 1）。
func (s *SQLStore) BumpMaintenanceEpoch() uint64 {
	if s == nil {
		return 1
	}
	for {
		cur := s.maintenanceEpoch.Load()
		next := cur + 1
		if cur == 0 {
			next = 2
		}
		if s.maintenanceEpoch.CompareAndSwap(cur, next) {
			return next
		}
	}
}

// SetMaintenance 切换维护模式状态（Q4 原地覆盖恢复或异常回滚未确认时阻断普通业务与管理写入），
// 每次调用均推进进程内维护世代，确保进入维护、退出维护或回滚切换后旧裁决令牌立即失效。
func (s *SQLStore) SetMaintenance(active bool, reason string) {
	if s == nil {
		return
	}
	if active {
		s.maintenanceReason.Store(strings.TrimSpace(reason))
		s.maintenanceActive.Store(true)
		s.BumpMaintenanceEpoch()
		return
	}
	// 退出维护模式前先递增世代，确保恢复开放后签发的任何新令牌均归属最新世代。
	s.BumpMaintenanceEpoch()
	s.maintenanceReason.Store(strings.TrimSpace(reason))
	s.maintenanceActive.Store(false)
}

// IsMaintenance 返回当前实例是否处于维护模式。
func (s *SQLStore) IsMaintenance() bool {
	if s == nil {
		return false
	}
	return s.maintenanceActive.Load()
}

// MaintenanceReason 返回进入维护模式的脱敏原因说明。
func (s *SQLStore) MaintenanceReason() string {
	if s == nil {
		return ""
	}
	if v, ok := s.maintenanceReason.Load().(string); ok {
		return v
	}
	return ""
}

// BusinessStorageReady 仅当全部 8 个业务域均已接入关系仓储且未处于维护态时返回 true。
func (s *SQLStore) BusinessStorageReady() bool {
	if s == nil || s.closed.Load() || s.IsMaintenance() {
		return false
	}
	s.readyMu.RLock()
	defer s.readyMu.RUnlock()
	for _, domain := range AllBusinessDomains {
		if !s.readyDomains[domain] {
			return false
		}
	}
	return true
}

// UnreadyDomains 返回当前尚未接入关系仓储的业务域列表（保持规范顺序）。
func (s *SQLStore) UnreadyDomains() []string {
	if s == nil {
		out := make([]string, len(AllBusinessDomains))
		copy(out, AllBusinessDomains)
		return out
	}
	s.readyMu.RLock()
	defer s.readyMu.RUnlock()
	out := make([]string, 0, len(AllBusinessDomains))
	for _, domain := range AllBusinessDomains {
		if !s.readyDomains[domain] {
			out = append(out, domain)
		}
	}
	return out
}

// ErrGenerationConflict 表示同一业务域的持久化 generation 发生并发 CAS 更新冲突。
var ErrGenerationConflict = errors.New("storage: concurrent generation update")

// NextDomainGeneration 在已开启的写事务内原子递增并返回指定业务域的单调 generation（prev -> next）。
// 首次缺失记录时使用 clause.OnConflict DoNothing 安全播种 generation=0 再执行条件 CAS 更新，
// 绝不依赖捕获唯一键冲突错误，避免 PostgreSQL 事务因重复键进入 25P02 aborted 状态。
func (s *SQLStore) NextDomainGeneration(tx *gorm.DB, domain string, nowMs int64) (prev uint64, next uint64, err error) {
	if tx == nil {
		return 0, 0, fmt.Errorf("%w: nil transaction", ErrDatabaseUnavailable)
	}
	key := strings.ToLower(strings.TrimSpace(domain))
	if key == "" {
		return 0, 0, fmt.Errorf("%w: empty domain key", ErrInvalidStorageConfig)
	}
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	var secrets []string
	if s != nil {
		secrets = s.secrets
	}
	var row DomainMetaRow
	findErr := tx.Where("domain = ?", key).First(&row).Error
	if errors.Is(findErr, gorm.ErrRecordNotFound) {
		seed := DomainMetaRow{
			Domain:      key,
			Generation:  0,
			UpdatedAtMs: nowMs,
		}
		if createErr := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "domain"}},
			DoNothing: true,
		}).Create(&seed).Error; createErr != nil {
			return 0, 0, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(createErr, secrets...))
		}
		if rereadErr := tx.Where("domain = ?", key).First(&row).Error; rereadErr != nil {
			return 0, 0, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(rereadErr, secrets...))
		}
	} else if findErr != nil {
		return 0, 0, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(findErr, secrets...))
	}

	prev = row.Generation
	next = prev + 1
	res := tx.Model(&DomainMetaRow{}).
		Where("domain = ? AND generation = ?", key, prev).
		Updates(map[string]any{
			"generation":    next,
			"updated_at_ms": nowMs,
		})
	if res.Error != nil {
		return 0, 0, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(res.Error, secrets...))
	}
	if res.RowsAffected != 1 {
		return 0, 0, fmt.Errorf("%w: domain %q", ErrGenerationConflict, key)
	}
	return prev, next, nil
}

// GetDomainGeneration 读取指定业务域当前持久化 generation（不存在时返回 0, nil）。
func (s *SQLStore) GetDomainGeneration(ctx context.Context, domain string) (uint64, error) {
	if s == nil || s.db == nil || s.closed.Load() {
		return 0, fmt.Errorf("%w: database store is closed", ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := strings.ToLower(strings.TrimSpace(domain))
	var row DomainMetaRow
	err := s.db.WithContext(ctx).Where("domain = ?", key).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(err, s.secrets...))
	}
	return row.Generation, nil
}

// SanitizeError 使用当前存储实例持有的连接密钥（DSN 密码/路径等）对数据库错误进行脱敏。
// 接收者为 nil 时安全回退至 storage.SanitizeDBError(err)。
func (s *SQLStore) SanitizeError(err error) string {
	if s == nil {
		return SanitizeDBError(err)
	}
	return SanitizeDBError(err, s.secrets...)
}

// InvalidateCallStatsTx 在给定事务内清空派生统计表并切换失效代次，同时使用当前存储实例的 secrets 脱敏错误。
func (s *SQLStore) InvalidateCallStatsTx(tx *gorm.DB, nowMs int64) (uint64, error) {
	if s == nil {
		return InvalidateCallStatsTx(tx, nowMs)
	}
	return InvalidateCallStatsTx(tx, nowMs, s.secrets...)
}

// InvalidateCallStatsTx 在给定事务内清空派生统计表 jm_call_stats 并原子切换 jm_call_stats_state（id=1）
// 至新代次失效态（generation+=1、revision+=1、status="invalidated"、backfill_done=false 及全部游标/水位清零），
// 使用 clause.OnConflict DoNothing 安全播种缺失单例行以免疫 PostgreSQL 25P02 事务中止，供 backup 与 logs 事务复用。
func InvalidateCallStatsTx(tx *gorm.DB, nowMs int64, secrets ...string) (uint64, error) {
	if tx == nil {
		return 0, fmt.Errorf("%w: nil transaction", ErrDatabaseUnavailable)
	}
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	if err := tx.Exec("DELETE FROM " + TableCallStats).Error; err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: 清空调用统计派生表失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	seed := CallStatsStateRow{
		ID:                 CallStatsStateRowID,
		Generation:         1,
		Revision:           1,
		Status:             CallStatsStatusBuilding,
		BoundarySeqID:      0,
		BackfillCursor:     0,
		BackfillDone:       false,
		LiveCursor:         0,
		WatermarkMs:        0,
		MinuteRetentionMin: 0,
		LastSuccessAtMs:    0,
		LastError:          "",
		UpdatedAtMs:        nowMs,
	}
	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoNothing: true,
	}).Create(&seed).Error; err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: 播种调用统计状态表失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	res := tx.Model(&CallStatsStateRow{}).
		Where("id = ?", CallStatsStateRowID).
		Updates(map[string]any{
			"generation":           gorm.Expr("generation + 1"),
			"revision":             gorm.Expr("revision + 1"),
			"status":               CallStatsStatusInvalidated,
			"boundary_seq_id":      0,
			"backfill_cursor":      0,
			"backfill_done":        false,
			"live_cursor":          0,
			"watermark_ms":         0,
			"minute_retention_min": 0,
			"last_success_at_ms":   0,
			"last_error":           "",
			"updated_at_ms":        nowMs,
		})
	if res.Error != nil {
		if errors.Is(res.Error, context.Canceled) || errors.Is(res.Error, context.DeadlineExceeded) {
			return 0, res.Error
		}
		return 0, fmt.Errorf("%w: 切换调用统计失效代次失败: %s", ErrDatabaseUnavailable, SanitizeDBError(res.Error, secrets...))
	}
	var updated CallStatsStateRow
	if err := tx.Where("id = ?", CallStatsStateRowID).First(&updated).Error; err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: 回读调用统计失效状态失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	return updated.Generation, nil
}

// ReadRestoreState 读取数据库持久化的单行恢复状态记录（id=1）。
func (s *SQLStore) ReadRestoreState(ctx context.Context) (RestoreStateRow, error) {
	if s == nil || s.db == nil || s.closed.Load() {
		return RestoreStateRow{}, fmt.Errorf("%w: database store is closed", ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var row RestoreStateRow
	err := s.db.WithContext(ctx).Where("id = ?", restoreStateRowID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RestoreStateRow{ID: restoreStateRowID, State: RestoreStateIdle, ConsoleGeneration: 1}, nil
	}
	if err != nil {
		return RestoreStateRow{}, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(err, s.secrets...))
	}
	return row, nil
}

// CurrentConsoleGeneration 读取持久化实例控制台代次（jm_restore_state.console_generation），
// 当记录不存在或代次为 0 时安全返回 1，供实例本地管理操作与请求读模型做恢复代次隔离。
func (s *SQLStore) CurrentConsoleGeneration(ctx context.Context) (uint64, error) {
	if s == nil || s.db == nil || s.closed.Load() {
		return 0, fmt.Errorf("%w: database store is closed", ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var row RestoreStateRow
	err := s.db.WithContext(ctx).Select("console_generation").Where("id = ?", restoreStateRowID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 1, nil
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: %s", ErrDatabaseUnavailable, SanitizeDBError(err, s.secrets...))
	}
	if row.ConsoleGeneration == 0 {
		return 1, nil
	}
	return row.ConsoleGeneration, nil
}

// BumpConsoleGenerationTx 在给定事务内原子递增 jm_restore_state(id=1).console_generation，
// 并使用当前存储实例的 secrets 脱敏数据库错误。
func (s *SQLStore) BumpConsoleGenerationTx(tx *gorm.DB, nowMs int64) (uint64, error) {
	if s == nil {
		return BumpConsoleGenerationTx(tx, nowMs)
	}
	return BumpConsoleGenerationTx(tx, nowMs, s.secrets...)
}

// BumpConsoleGenerationTx 在给定事务内原子递增 jm_restore_state(id=1).console_generation：
// 缺失行时使用 clause.OnConflict DoNothing 安全播种以免疫 PostgreSQL 25P02 事务中止，
// 再执行原子更新（<1 时置 2，否则 +1）并回读返回最新代次。
func BumpConsoleGenerationTx(tx *gorm.DB, nowMs int64, secrets ...string) (uint64, error) {
	if tx == nil {
		return 0, fmt.Errorf("%w: nil transaction", ErrDatabaseUnavailable)
	}
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	seed := RestoreStateRow{
		ID:                restoreStateRowID,
		State:             RestoreStateIdle,
		ConsoleGeneration: 1,
		UpdatedAtMs:       nowMs,
	}
	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoNothing: true,
	}).Create(&seed).Error; err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: 播种恢复状态控制台代次失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	res := tx.Model(&RestoreStateRow{}).
		Where("id = ?", restoreStateRowID).
		Updates(map[string]any{
			"console_generation": gorm.Expr("CASE WHEN console_generation < 1 THEN 2 ELSE console_generation + 1 END"),
			"updated_at_ms":      nowMs,
		})
	if res.Error != nil {
		if errors.Is(res.Error, context.Canceled) || errors.Is(res.Error, context.DeadlineExceeded) {
			return 0, res.Error
		}
		return 0, fmt.Errorf("%w: 推进实例控制台代次失败: %s", ErrDatabaseUnavailable, SanitizeDBError(res.Error, secrets...))
	}
	var updated RestoreStateRow
	if err := tx.Select("console_generation").Where("id = ?", restoreStateRowID).First(&updated).Error; err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: 回读实例控制台代次失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	return updated.ConsoleGeneration, nil
}

// SaveRestoreState 在短事务中更新持久化恢复状态机（id=1），绝不覆写已推进的 console_generation。
func (s *SQLStore) SaveRestoreState(ctx context.Context, row RestoreStateRow) error {
	row.ID = restoreStateRowID
	if row.UpdatedAtMs <= 0 {
		row.UpdatedAtMs = time.Now().UTC().UnixMilli()
	}
	return s.WithTx(ctx, func(tx *gorm.DB) error {
		var existing RestoreStateRow
		err := tx.Where("id = ?", restoreStateRowID).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if row.ConsoleGeneration < 1 {
				row.ConsoleGeneration = 1
			}
			return tx.Create(&row).Error
		}
		if err != nil {
			return err
		}
		return tx.Model(&RestoreStateRow{}).Where("id = ?", restoreStateRowID).Updates(map[string]any{
			"restore_id":           row.RestoreID,
			"state":                row.State,
			"archive_sha256":       row.ArchiveSHA256,
			"safety_snapshot_path": row.SafetySnapshotPath,
			"error_message":        row.ErrorMessage,
			"started_at_ms":        row.StartedAtMs,
			"updated_at_ms":        row.UpdatedAtMs,
		}).Error
	})
}

// 实现 storage.Reader 只读接口，绝不伪造业务数据，Backend() 如实报告连接健康、版本、连接池、维护态与未就绪业务域。
func (s *SQLStore) LoadAccounts() []map[string]any     { return []map[string]any{} }
func (s *SQLStore) LoadAuthKeys() []map[string]any     { return []map[string]any{} }
func (s *SQLStore) LoadChannelUsage() []map[string]any { return []map[string]any{} }
func (s *SQLStore) QueryChannelUsage(UsageQuery) []map[string]any {
	return []map[string]any{}
}

func (s *SQLStore) Backend() BackendInfo {
	if s == nil {
		return BackendInfo{Type: "unknown", OK: false, Status: "unavailable", Reason: "database_not_initialized"}
	}
	pingErr := s.Ping(context.Background())
	stats := s.PoolStats()
	details := map[string]any{
		"schema_version":         s.schemaVersion,
		"business_storage_ready": s.BusinessStorageReady(),
		"unready_domains":        s.UnreadyDomains(),
		"maintenance":            s.IsMaintenance(),
		"pool":                   stats,
	}
	if reason := s.MaintenanceReason(); s.IsMaintenance() && reason != "" {
		details["maintenance_reason"] = reason
	}
	if s.serverVersion != "" {
		details["server_version"] = s.serverVersion
	}
	if pingErr != nil {
		return BackendInfo{
			Type:    s.backend,
			OK:      false,
			Status:  "unavailable",
			Reason:  "database_unreachable",
			Details: details,
		}
	}
	if s.IsMaintenance() {
		return BackendInfo{
			Type:    s.backend,
			OK:      false,
			Status:  "maintenance",
			Reason:  firstNonEmpty(s.MaintenanceReason(), "restore_in_progress"),
			Details: details,
		}
	}
	return BackendInfo{
		Type:    s.backend,
		OK:      true,
		Status:  "healthy",
		Details: details,
	}
}

var (
	_ Reader            = (*SQLStore)(nil)
	_ BusinessReadiness = (*SQLStore)(nil)
	_ DomainReadiness   = (*SQLStore)(nil)
)

// probeSQLiteReadOnly 在不对 SQLite 文件执行任何写操作（不切 WAL、不创建 -wal/-shm）的前提下，
// 预先核验空库/既有库/续办库的表结构与归属元数据，避免在拒绝陌生/高版本库前篡改原文件（C1 / AC6）。
func probeSQLiteReadOnly(ctx context.Context, targetPath string, mode OpenMode, expectedInstanceID string, secrets ...string) error {
	dialector, sqlDB, err := openSQLiteDialector(ctx, targetPath, false, true)
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	gormDB, err := gorm.Open(dialector, &gorm.Config{
		Logger:                 gormlogger.Discard,
		SkipDefaultTransaction: true,
		NowFunc:                func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return fmt.Errorf("%w: 只读核验 SQLite 失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}

	tables, err := ListUserTables(ctx, gormDB, BackendSQLite, secrets...)
	if err != nil {
		return err
	}

	switch mode {
	case OpenModeProbeEmpty:
		if len(tables) > 0 {
			return fmt.Errorf("%w: 目标数据库已存在 %d 张表/视图，请使用全新空数据库或独立空 Schema", ErrTargetNotEmpty, len(tables))
		}
		return nil

	case OpenModeResumeInstall:
		if len(tables) == 0 {
			return nil
		}
		if !containsInstallMetaTable(tables) || !allTablesKnownForSchema(tables) {
			return fmt.Errorf("%w: 续办安装时检测到未知表，无法确认目标数据库归属", ErrTargetNotEmpty)
		}
		existing, found, readErr := readInstallMeta(ctx, gormDB, secrets...)
		if readErr != nil {
			return readErr
		}
		if !found {
			return fmt.Errorf("%w: 安装元数据表存在但记录缺失，无法确认归属", ErrInstanceMismatch)
		}
		if err := verifyInstallMetaRecord(existing, expectedInstanceID, BackendSQLite, false); err != nil {
			return err
		}
		if existing.SchemaVersion == CurrentSchemaVersion {
			if missing := missingManagedTables(tables); len(missing) > 0 {
				return fmt.Errorf("%w: 续办安装检测到 v%d 受管表缺失: %s", ErrTargetNotInitialized, CurrentSchemaVersion, strings.Join(missing, ", "))
			}
			if colErr := verifyRequiredSchemaColumns(ctx, gormDB, BackendSQLite, secrets...); colErr != nil {
				return colErr
			}
			if idxErr := verifyRequiredSchemaIndexes(ctx, gormDB, BackendSQLite, secrets...); idxErr != nil {
				return idxErr
			}
		}
		return nil

	case OpenModeOpenExisting:
		if !containsInstallMetaTable(tables) {
			return fmt.Errorf("%w: 目标数据库缺少 %s 安装元数据表", ErrTargetNotInitialized, InstallMetaTableName)
		}
		existing, found, readErr := readInstallMeta(ctx, gormDB, secrets...)
		if readErr != nil {
			return readErr
		}
		if !found {
			return fmt.Errorf("%w: 目标数据库安装元数据记录为空", ErrTargetNotInitialized)
		}
		if err := verifyInstallMetaRecord(existing, expectedInstanceID, BackendSQLite, true); err != nil {
			return err
		}
		if existing.SchemaVersion < CurrentSchemaVersion && !allTablesKnownForSchema(tables) {
			return fmt.Errorf("%w: 检测到不属于本程序的未知表，拒绝执行 v%d->v%d 迁移", ErrTargetNotEmpty, existing.SchemaVersion, CurrentSchemaVersion)
		}
		if existing.SchemaVersion == CurrentSchemaVersion {
			if missing := missingManagedTables(tables); len(missing) > 0 {
				return fmt.Errorf("%w: 已安装数据库缺少必需受管表: %s", ErrTargetNotInitialized, strings.Join(missing, ", "))
			}
			if colErr := verifyRequiredSchemaColumns(ctx, gormDB, BackendSQLite, secrets...); colErr != nil {
				return colErr
			}
			if idxErr := verifyRequiredSchemaIndexes(ctx, gormDB, BackendSQLite, secrets...); idxErr != nil {
				return idxErr
			}
		}
		return nil
	default:
		return nil
	}
}
