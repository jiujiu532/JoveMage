package storage

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
)

const (
	MaxOpenConnsEnv        = "STORAGE_MAX_OPEN_CONNS"
	MaxIdleConnsEnv        = "STORAGE_MAX_IDLE_CONNS"
	ConnMaxLifetimeSecsEnv = "STORAGE_CONN_MAX_LIFETIME_SECS"
	ConnMaxIdleTimeSecsEnv = "STORAGE_CONN_MAX_IDLE_TIME_SECS"

	SourceDefault = "default"
	SourceConfig  = "config"
	SourceEnv     = "env"
)

var (
	// ErrUnsupportedBackend 表示显式指定了不受支持的存储后端（含已废弃的 json 业务后端）。
	ErrUnsupportedBackend = errors.New("storage: unsupported database backend")
	// ErrInvalidStorageConfig 表示数据库连接配置、结构化输入或连接池参数非法。
	ErrInvalidStorageConfig = errors.New("storage: invalid database configuration")
	// ErrMissingDSN 表示选择了 MySQL 或 PostgreSQL 但缺少对应连接参数。
	ErrMissingDSN = errors.New("storage: external database DSN is required")
	// ErrCrossBackendMismatch 表示连接串格式与目标数据库类型不匹配（禁止跨后端拼接）。
	ErrCrossBackendMismatch = errors.New("storage: DSN does not match target database backend")
)

// PoolConfig 描述底层 database/sql 连接池边界（各库有独立安全默认值）。
type PoolConfig struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultPoolConfig 按数据库类型返回生产推荐的连接池基线：
//   - SQLite：单写连接基线（1/1），避免多连接争用写锁导致 SQLITE_BUSY；
//   - MySQL / PostgreSQL：有界连接池（64 最大连接 / 16 空闲 / 30m 生命周期 / 5m 空闲回收），
//     绝不按万级在途生图请求数放大连接池。
func DefaultPoolConfig(backend string) PoolConfig {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case BackendSQLite:
		return PoolConfig{
			MaxOpenConns:    1,
			MaxIdleConns:    1,
			ConnMaxLifetime: 0,
			ConnMaxIdleTime: 0,
		}
	case BackendMySQL, BackendPostgres:
		return PoolConfig{
			MaxOpenConns:    64,
			MaxIdleConns:    16,
			ConnMaxLifetime: 30 * time.Minute,
			ConnMaxIdleTime: 5 * time.Minute,
		}
	default:
		return PoolConfig{
			MaxOpenConns:    16,
			MaxIdleConns:    4,
			ConnMaxLifetime: 30 * time.Minute,
			ConnMaxIdleTime: 5 * time.Minute,
		}
	}
}

// ResolvedStorageConfig 是按“环境变量 > config.json > 默认 SQLite”解析后的最终数据库连接配置。
type ResolvedStorageConfig struct {
	Backend           string
	DSN               string
	SQLitePath        string
	BackendSource     string
	DSNSource         string
	EnvManagedBackend bool
	EnvManagedDSN     bool
	// PersistableDSN 仅在 DSN 来自配置文件（或网页提交）时非空；环境变量注入的 DSN 永不回写配置文件。
	PersistableDSN string
	Pool           PoolConfig
	// NeedsDSNInSetup 为 true 表示在全新安装态下显式通过 env 指定了外部库类型但尚未提供 DSN，
	// 允许网页安装表单补齐结构化连接信息。
	NeedsDSNInSetup bool
}

// ResolveStorageOptions 控制数据库配置解析优先级与安装态宽容度。
type ResolveStorageOptions struct {
	DataDir                 string
	ConfigStorage           map[string]any
	Env                     func(string) (string, bool)
	AllowIncompleteForSetup bool
}

// StructuredDBInput 是网页首装表单允许提交的唯一结构化数据库参数（不接收任意原始 DSN 或驱动扩展串）。
type StructuredDBInput struct {
	Backend  string `json:"backend"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
	TLSMode  string `json:"tls_mode"`
}

// ResolveStorageConfig 按严格优先级（环境变量 > config.json > 默认 SQLite）解析目标数据库配置：
//   - 未指定任何后端与连接参数时，默认使用 <data-dir>/jovemage.db；
//   - 显式指定 json 或未知后端时直接报错，绝不静默回落 SQLite；
//   - 禁止跨后端拼接：环境变量覆盖 backend 时绝不沿用 config.json 中属于另一后端的 DSN；
//   - 对 MySQL / PostgreSQL 执行驱动级语法解析校验，报错信息严禁回显原始 DSN 或密码。
func ResolveStorageConfig(opts ResolveStorageOptions) (ResolvedStorageConfig, error) {
	env := opts.Env
	if env == nil {
		env = os.LookupEnv
	}
	lookup := func(key string) (string, bool) {
		val, ok := env(key)
		if !ok {
			return "", false
		}
		return strings.TrimSpace(val), true
	}

	envBackendRaw, envHasBackendKey := lookup(BackendEnv)
	envDSNRaw, envHasDSNKey := lookup(DSNEnv)
	envBackendSet := envHasBackendKey && envBackendRaw != ""
	envDSNSet := envHasDSNKey && envDSNRaw != ""

	cfgBackendRaw := strings.TrimSpace(asString(opts.ConfigStorage["backend"]))
	cfgDSNRaw := strings.TrimSpace(asString(opts.ConfigStorage["dsn"]))
	cfgSQLitePath := strings.TrimSpace(asString(opts.ConfigStorage["sqlite_path"]))

	var (
		backend           string
		backendSource     string
		envManagedBackend bool
	)

	switch {
	case envBackendSet:
		norm, err := normalizeStrictSQLBackend(envBackendRaw)
		if err != nil {
			return ResolvedStorageConfig{}, err
		}
		backend = norm
		backendSource = SourceEnv
		envManagedBackend = true
	case cfgBackendRaw != "":
		norm, err := normalizeStrictSQLBackend(cfgBackendRaw)
		if err != nil {
			return ResolvedStorageConfig{}, err
		}
		backend = norm
		backendSource = SourceConfig
	case envDSNSet:
		inferred, err := inferBackendFromDSN(envDSNRaw)
		if err != nil {
			return ResolvedStorageConfig{}, err
		}
		backend = inferred
		backendSource = SourceEnv
		envManagedBackend = true
	case cfgDSNRaw != "":
		inferred, err := inferBackendFromDSN(cfgDSNRaw)
		if err != nil {
			return ResolvedStorageConfig{}, err
		}
		backend = inferred
		backendSource = SourceConfig
	case cfgSQLitePath != "":
		backend = BackendSQLite
		backendSource = SourceConfig
	default:
		backend = BackendSQLite
		backendSource = SourceDefault
	}

	// 判断 config.json 中的连接参数是否与最终 backend 同属同一数据库，禁止跨后端拼接。
	cfgBackendNorm := ""
	if cfgBackendRaw != "" {
		cfgBackendNorm, _ = normalizeStrictSQLBackend(cfgBackendRaw)
	} else if cfgDSNRaw != "" {
		cfgBackendNorm, _ = inferBackendFromDSN(cfgDSNRaw)
	} else if cfgSQLitePath != "" {
		cfgBackendNorm = BackendSQLite
	}
	sameBackendAsConfig := cfgBackendNorm == "" || cfgBackendNorm == backend

	out := ResolvedStorageConfig{
		Backend:           backend,
		BackendSource:     backendSource,
		EnvManagedBackend: envManagedBackend,
	}

	switch backend {
	case BackendSQLite:
		switch {
		case envDSNSet:
			sqlitePath, err := normalizeSQLiteDSN(envDSNRaw)
			if err != nil {
				return ResolvedStorageConfig{}, err
			}
			out.DSN = sqlitePath
			out.SQLitePath = sqlitePath
			out.DSNSource = SourceEnv
			out.EnvManagedDSN = true
		case sameBackendAsConfig && cfgDSNRaw != "":
			sqlitePath, err := normalizeSQLiteDSN(cfgDSNRaw)
			if err != nil {
				return ResolvedStorageConfig{}, err
			}
			out.DSN = sqlitePath
			out.SQLitePath = sqlitePath
			out.DSNSource = SourceConfig
			out.PersistableDSN = sqlitePath
		case sameBackendAsConfig && cfgSQLitePath != "":
			sqlitePath, err := normalizeSQLiteDSN(cfgSQLitePath)
			if err != nil {
				return ResolvedStorageConfig{}, err
			}
			out.DSN = sqlitePath
			out.SQLitePath = sqlitePath
			out.DSNSource = SourceConfig
			out.PersistableDSN = sqlitePath
		default:
			sqlitePath := DefaultSQLitePath(opts.DataDir)
			out.DSN = sqlitePath
			out.SQLitePath = sqlitePath
			out.DSNSource = SourceDefault
		}

	case BackendMySQL, BackendPostgres:
		switch {
		case envDSNSet:
			normalized, err := validateExternalDSN(backend, envDSNRaw)
			if err != nil {
				return ResolvedStorageConfig{}, err
			}
			out.DSN = normalized
			out.DSNSource = SourceEnv
			out.EnvManagedDSN = true
		case sameBackendAsConfig && cfgDSNRaw != "":
			normalized, err := validateExternalDSN(backend, cfgDSNRaw)
			if err != nil {
				return ResolvedStorageConfig{}, err
			}
			out.DSN = normalized
			out.DSNSource = SourceConfig
			out.PersistableDSN = normalized
		default:
			if opts.AllowIncompleteForSetup {
				out.NeedsDSNInSetup = true
			} else {
				return ResolvedStorageConfig{}, fmt.Errorf("%w: %s backend requires %s or config storage.dsn", ErrMissingDSN, backend, DSNEnv)
			}
		}
	}

	pool, err := resolvePoolConfig(backend, opts.ConfigStorage, lookup)
	if err != nil {
		return ResolvedStorageConfig{}, err
	}
	out.Pool = pool
	return out, nil
}

// BuildStructuredDSN 由服务端将网页安装表单的结构化字段安全拼装为目标数据库 DSN。
// 绝不接收任意原始 DSN、自定义 SQLite 路径或未白名单化的驱动扩展参数。
func BuildStructuredDSN(input StructuredDBInput, dataDir string) (backend string, dsn string, err error) {
	backend, err = normalizeStrictSQLBackend(firstNonEmpty(strings.TrimSpace(input.Backend), BackendSQLite))
	if err != nil {
		return "", "", err
	}

	switch backend {
	case BackendSQLite:
		if strings.TrimSpace(input.Host) != "" || input.Port != 0 ||
			strings.TrimSpace(input.Database) != "" || strings.TrimSpace(input.Username) != "" ||
			input.Password != "" || strings.TrimSpace(input.TLSMode) != "" {
			return "", "", fmt.Errorf("%w: sqlite 不接受外部主机或连接凭据参数", ErrInvalidStorageConfig)
		}
		return BackendSQLite, DefaultSQLitePath(dataDir), nil

	case BackendMySQL:
		host, err := validateStructuredHost(input.Host)
		if err != nil {
			return "", "", err
		}
		port := input.Port
		if port == 0 {
			port = 3306
		}
		if port < 1 || port > 65535 {
			return "", "", fmt.Errorf("%w: MySQL 端口必须在 1 到 65535 之间", ErrInvalidStorageConfig)
		}
		dbName, err := validateStructuredIdentifier("数据库名", input.Database)
		if err != nil {
			return "", "", err
		}
		user, err := validateStructuredUser(input.Username)
		if err != nil {
			return "", "", err
		}
		if strings.ContainsAny(user, ":@") {
			return "", "", fmt.Errorf("%w: MySQL 用户名不能包含 ':' 或 '@'", ErrInvalidStorageConfig)
		}
		if strings.ContainsRune(input.Password, 0) {
			return "", "", fmt.Errorf("%w: 数据库密码包含非法空字符", ErrInvalidStorageConfig)
		}
		tlsCfg, err := normalizeMySQLTLSMode(input.TLSMode)
		if err != nil {
			return "", "", err
		}
		cfg := mysqldriver.NewConfig()
		cfg.User = user
		cfg.Passwd = input.Password
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(host, strconv.Itoa(port))
		cfg.DBName = dbName
		cfg.ParseTime = true
		cfg.Loc = time.UTC
		cfg.Timeout = 10 * time.Second
		cfg.ReadTimeout = 30 * time.Second
		cfg.WriteTimeout = 30 * time.Second
		cfg.TLSConfig = tlsCfg
		cfg.Params = map[string]string{"charset": "utf8mb4"}
		formatted := cfg.FormatDSN()
		parsed, parseErr := mysqldriver.ParseDSN(formatted)
		if parseErr != nil || parsed == nil ||
			parsed.User != user || parsed.Passwd != input.Password ||
			parsed.DBName != dbName || parsed.Addr != cfg.Addr {
			return "", "", fmt.Errorf("%w: MySQL 连接参数无法安全编码为有效 DSN（请检查用户名或密码中的保留字符）", ErrInvalidStorageConfig)
		}
		return BackendMySQL, formatted, nil

	case BackendPostgres:
		host, err := validateStructuredHost(input.Host)
		if err != nil {
			return "", "", err
		}
		port := input.Port
		if port == 0 {
			port = 5432
		}
		if port < 1 || port > 65535 {
			return "", "", fmt.Errorf("%w: PostgreSQL 端口必须在 1 到 65535 之间", ErrInvalidStorageConfig)
		}
		dbName, err := validateStructuredIdentifier("数据库名", input.Database)
		if err != nil {
			return "", "", err
		}
		user, err := validateStructuredUser(input.Username)
		if err != nil {
			return "", "", err
		}
		if strings.ContainsRune(input.Password, 0) {
			return "", "", fmt.Errorf("%w: 数据库密码包含非法空字符", ErrInvalidStorageConfig)
		}
		sslMode, err := normalizePostgresSSLMode(input.TLSMode)
		if err != nil {
			return "", "", err
		}
		q := url.Values{}
		q.Set("sslmode", sslMode)
		q.Set("connect_timeout", "10")
		q.Set("TimeZone", "UTC")
		u := &url.URL{
			Scheme:   "postgres",
			User:     url.UserPassword(user, input.Password),
			Host:     net.JoinHostPort(host, strconv.Itoa(port)),
			Path:     "/" + dbName,
			RawQuery: q.Encode(),
		}
		formatted := u.String()
		if _, parseErr := pgx.ParseConfig(formatted); parseErr != nil {
			return "", "", fmt.Errorf("%w: PostgreSQL 连接参数格式无效", ErrInvalidStorageConfig)
		}
		return BackendPostgres, formatted, nil
	}
	return "", "", fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
}

func normalizeStrictSQLBackend(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case BackendSQLite:
		return BackendSQLite, nil
	case BackendMySQL:
		return BackendMySQL, nil
	case BackendPostgres, "postgresql":
		return BackendPostgres, nil
	case BackendJSON:
		return "", fmt.Errorf("%w: 业务存储不再支持 json 后端，请使用 sqlite、mysql 或 postgres", ErrUnsupportedBackend)
	default:
		return "", fmt.Errorf("%w: 不支持的数据库后端 %q（仅支持 sqlite、mysql、postgres）", ErrUnsupportedBackend, trimmed)
	}
}

func inferBackendFromDSN(dsn string) (string, error) {
	trimmed := strings.TrimSpace(dsn)
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		return BackendPostgres, nil
	case strings.HasPrefix(lower, "mysql://"), strings.Contains(lower, "@tcp("), strings.Contains(lower, "@unix("):
		return BackendMySQL, nil
	case strings.HasPrefix(lower, "sqlite://"), strings.HasPrefix(lower, "file:"):
		return BackendSQLite, nil
	default:
		return "", fmt.Errorf("%w: 已设置 %s 但无法确定数据库类型，请同时显式设置 %s（sqlite/mysql/postgres）", ErrInvalidStorageConfig, DSNEnv, BackendEnv)
	}
}

func normalizeSQLiteDSN(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: sqlite 路径不能为空", ErrInvalidStorageConfig)
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") ||
		strings.HasPrefix(lower, "postgresql://") ||
		strings.HasPrefix(lower, "mysql://") ||
		strings.Contains(lower, "@tcp(") ||
		strings.Contains(lower, "@unix(") {
		return "", fmt.Errorf("%w: sqlite 后端拒绝使用外部数据库连接串", ErrCrossBackendMismatch)
	}
	if strings.ContainsRune(trimmed, 0) || strings.ContainsAny(trimmed, "\r\n") {
		return "", fmt.Errorf("%w: sqlite 路径包含非法控制字符", ErrInvalidStorageConfig)
	}
	if strings.HasPrefix(lower, "sqlite://") {
		trimmed = strings.TrimSpace(trimmed[len("sqlite://"):])
	}
	if strings.HasPrefix(lower, "file:") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return "", fmt.Errorf("%w: sqlite URI 格式无效", ErrInvalidStorageConfig)
		}
		trimmed = strings.TrimSpace(u.Path)
		if trimmed == "" {
			trimmed = strings.TrimSpace(u.Opaque)
		}
	}
	if trimmed == "" || trimmed == ":memory:" {
		return "", fmt.Errorf("%w: 持久化 sqlite 必须指向有效本地文件路径", ErrInvalidStorageConfig)
	}
	return filepath.Clean(trimmed), nil
}

func validateExternalDSN(backend, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: %s 连接串不能为空", ErrMissingDSN, backend)
	}
	if strings.ContainsRune(trimmed, 0) || strings.ContainsAny(trimmed, "\r\n") {
		return "", fmt.Errorf("%w: 数据库连接串包含非法控制字符", ErrInvalidStorageConfig)
	}
	lower := strings.ToLower(trimmed)
	switch backend {
	case BackendMySQL:
		if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") || strings.HasPrefix(lower, "sqlite://") {
			return "", fmt.Errorf("%w: mysql 后端拒绝非 MySQL 协议连接串", ErrCrossBackendMismatch)
		}
		dsn := trimmed
		if strings.HasPrefix(lower, "mysql://") {
			converted, err := mysqlURLToDSN(trimmed)
			if err != nil {
				return "", err
			}
			dsn = converted
		}
		cfg, err := mysqldriver.ParseDSN(dsn)
		if err != nil || cfg == nil || strings.TrimSpace(cfg.Addr) == "" || strings.TrimSpace(cfg.DBName) == "" {
			return "", fmt.Errorf("%w: MySQL 连接串格式无效或缺少主机/数据库名", ErrInvalidStorageConfig)
		}
		cfg.ParseTime = true
		if cfg.Loc == nil {
			cfg.Loc = time.UTC
		}
		if cfg.Timeout == 0 {
			cfg.Timeout = 10 * time.Second
		}
		if cfg.Params == nil {
			cfg.Params = map[string]string{}
		}
		if _, ok := cfg.Params["charset"]; !ok {
			cfg.Params["charset"] = "utf8mb4"
		}
		return cfg.FormatDSN(), nil

	case BackendPostgres:
		if strings.HasPrefix(lower, "mysql://") || strings.HasPrefix(lower, "sqlite://") || strings.Contains(lower, "@tcp(") || strings.Contains(lower, "@unix(") {
			return "", fmt.Errorf("%w: postgres 后端拒绝非 PostgreSQL 连接串", ErrCrossBackendMismatch)
		}
		cfg, err := pgx.ParseConfig(trimmed)
		if err != nil || cfg == nil || strings.TrimSpace(cfg.Host) == "" || strings.TrimSpace(cfg.Database) == "" {
			return "", fmt.Errorf("%w: PostgreSQL 连接串格式无效或缺少主机/数据库名", ErrInvalidStorageConfig)
		}
		return trimmed, nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
	}
}

func mysqlURLToDSN(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("%w: MySQL URL 连接串格式无效", ErrInvalidStorageConfig)
	}
	dbName := strings.TrimPrefix(strings.TrimSpace(u.Path), "/")
	if dbName == "" || strings.Contains(dbName, "/") {
		return "", fmt.Errorf("%w: MySQL URL 缺少合法数据库名", ErrInvalidStorageConfig)
	}
	host := u.Host
	if _, _, splitErr := net.SplitHostPort(host); splitErr != nil {
		host = net.JoinHostPort(strings.Trim(host, "[]"), "3306")
	}
	cfg := mysqldriver.NewConfig()
	if u.User != nil {
		cfg.User = u.User.Username()
		cfg.Passwd, _ = u.User.Password()
	}
	cfg.Net = "tcp"
	cfg.Addr = host
	cfg.DBName = dbName
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Timeout = 10 * time.Second
	q := u.Query()
	if tlsVal := strings.TrimSpace(q.Get("tls")); tlsVal != "" {
		cfg.TLSConfig = tlsVal
	}
	cfg.Params = map[string]string{"charset": "utf8mb4"}
	if cs := strings.TrimSpace(q.Get("charset")); cs != "" {
		cfg.Params["charset"] = cs
	}
	return cfg.FormatDSN(), nil
}

// ResolvePoolConfig 按“环境变量 > config.json > 数据库默认基线”解析连接池参数，
// 供启动配置解析与网页首装提交共用，避免网页提交外部库时丢弃连接池覆盖项。
func ResolvePoolConfig(backend string, cfgStorage map[string]any, env func(string) (string, bool)) (PoolConfig, error) {
	if env == nil {
		env = os.LookupEnv
	}
	lookup := func(key string) (string, bool) {
		val, ok := env(key)
		if !ok {
			return "", false
		}
		return strings.TrimSpace(val), true
	}
	return resolvePoolConfig(backend, cfgStorage, lookup)
}

func resolvePoolConfig(backend string, cfgStorage map[string]any, lookup func(string) (string, bool)) (PoolConfig, error) {
	pool := DefaultPoolConfig(backend)

	readInt := func(envKey, cfgKey string, minVal, maxVal int) (int, bool, error) {
		if raw, ok := lookup(envKey); ok && raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < minVal || n > maxVal {
				return 0, true, fmt.Errorf("%w: 环境变量 %s 必须是 [%d, %d] 范围内的整数", ErrInvalidStorageConfig, envKey, minVal, maxVal)
			}
			return n, true, nil
		}
		if cfgStorage != nil {
			if raw, exists := cfgStorage[cfgKey]; exists && raw != nil {
				s := strings.TrimSpace(asString(raw))
				if s != "" && s != "0" {
					n, err := strconv.Atoi(s)
					if err != nil || n < minVal || n > maxVal {
						return 0, true, fmt.Errorf("%w: 配置项 storage.%s 必须是 [%d, %d] 范围内的整数", ErrInvalidStorageConfig, cfgKey, minVal, maxVal)
					}
					return n, true, nil
				}
			}
		}
		return 0, false, nil
	}

	if v, ok, err := readInt(MaxOpenConnsEnv, "max_open_conns", 1, 2000); err != nil {
		return PoolConfig{}, err
	} else if ok {
		pool.MaxOpenConns = v
	}
	if v, ok, err := readInt(MaxIdleConnsEnv, "max_idle_conns", 1, 2000); err != nil {
		return PoolConfig{}, err
	} else if ok {
		pool.MaxIdleConns = v
	}
	if pool.MaxIdleConns > pool.MaxOpenConns {
		pool.MaxIdleConns = pool.MaxOpenConns
	}
	if v, ok, err := readInt(ConnMaxLifetimeSecsEnv, "conn_max_lifetime_secs", 0, 86400); err != nil {
		return PoolConfig{}, err
	} else if ok {
		pool.ConnMaxLifetime = time.Duration(v) * time.Second
	}
	if v, ok, err := readInt(ConnMaxIdleTimeSecsEnv, "conn_max_idle_time_secs", 0, 86400); err != nil {
		return PoolConfig{}, err
	} else if ok {
		pool.ConnMaxIdleTime = time.Duration(v) * time.Second
	}
	return pool, nil
}

func validateStructuredHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	if host == "" {
		return "", fmt.Errorf("%w: 数据库主机地址不能为空", ErrInvalidStorageConfig)
	}
	if len(host) > 255 || strings.ContainsAny(host, " \t\r\n/@?\\#;\"'") || strings.ContainsRune(host, 0) {
		return "", fmt.Errorf("%w: 数据库主机地址格式非法", ErrInvalidStorageConfig)
	}
	return strings.Trim(host, "[]"), nil
}

func validateStructuredIdentifier(label, raw string) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" {
		return "", fmt.Errorf("%w: %s不能为空", ErrInvalidStorageConfig, label)
	}
	if len(val) > 128 || strings.ContainsAny(val, " \t\r\n/@?\\#;\"'") || strings.ContainsRune(val, 0) {
		return "", fmt.Errorf("%w: %s包含非法字符", ErrInvalidStorageConfig, label)
	}
	return val, nil
}

func validateStructuredUser(raw string) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" {
		return "", fmt.Errorf("%w: 数据库用户名不能为空", ErrInvalidStorageConfig)
	}
	if len(val) > 128 || strings.ContainsAny(val, "\r\n") || strings.ContainsRune(val, 0) {
		return "", fmt.Errorf("%w: 数据库用户名包含非法字符", ErrInvalidStorageConfig)
	}
	return val, nil
}

func normalizeMySQLTLSMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "preferred", "prefer":
		return "preferred", nil
	case "false", "disable", "disabled", "off":
		return "false", nil
	case "true", "require", "verify-full":
		return "true", nil
	case "skip-verify":
		return "skip-verify", nil
	default:
		return "", fmt.Errorf("%w: 不支持的 MySQL TLS 模式（允许 preferred/false/skip-verify/true）", ErrInvalidStorageConfig)
	}
}

func normalizePostgresSSLMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "prefer", "preferred":
		return "prefer", nil
	case "disable", "disabled", "false", "off":
		return "disable", nil
	case "require", "true":
		return "require", nil
	case "verify-ca":
		return "verify-ca", nil
	case "verify-full":
		return "verify-full", nil
	default:
		return "", fmt.Errorf("%w: 不支持的 PostgreSQL SSL 模式（允许 prefer/disable/require/verify-ca/verify-full）", ErrInvalidStorageConfig)
	}
}

var (
	reURLSecret       = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/@\s]+)@`)
	reMySQLDSNSecret  = regexp.MustCompile(`([^\s:@/]+):([^\s]*)@(tcp|unix)\(`)
	reLibpqPassSecret = regexp.MustCompile(`(?i)\b(password|passwd)=('[^']*'|\S+)`)
)

// ExtractDSNSecrets 从原始 DSN 中提取完整串、规范化串与解析出的密码片段，
// 供 SanitizeDBError 在日志或错误返回前彻底脱敏（含包含 '@'/':'/'/' 的复杂密码）。
func ExtractDSNSecrets(backend, rawDSN string) []string {
	trimmed := strings.TrimSpace(rawDSN)
	if trimmed == "" {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, 6)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if len(s) < 2 {
			return
		}
		if _, exists := seen[s]; exists {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	add(trimmed)

	switch strings.ToLower(strings.TrimSpace(backend)) {
	case BackendMySQL:
		dsn := trimmed
		if strings.HasPrefix(strings.ToLower(trimmed), "mysql://") {
			if u, err := url.Parse(trimmed); err == nil && u != nil && u.User != nil {
				if pass, ok := u.User.Password(); ok {
					add(pass)
					add(url.QueryEscape(pass))
					add(url.PathEscape(pass))
					if u.User.Username() != "" {
						add(u.User.Username() + ":" + pass)
					}
				}
			}
			if converted, err := mysqlURLToDSN(trimmed); err == nil {
				dsn = converted
				add(converted)
			}
		}
		if cfg, err := mysqldriver.ParseDSN(dsn); err == nil && cfg != nil {
			if cfg.Passwd != "" {
				add(cfg.Passwd)
				if cfg.User != "" {
					add(cfg.User + ":" + cfg.Passwd)
				}
			}
			add(cfg.FormatDSN())
		}
	case BackendPostgres, "postgresql":
		if u, err := url.Parse(trimmed); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok {
				add(pass)
				add(url.QueryEscape(pass))
				add(url.PathEscape(pass))
				if u.User.Username() != "" {
					add(u.User.Username() + ":" + pass)
				}
			}
		}
		if cfg, err := pgx.ParseConfig(trimmed); err == nil && cfg != nil && cfg.Password != "" {
			add(cfg.Password)
			if cfg.User != "" {
				add(cfg.User + ":" + cfg.Password)
			}
		}
	}
	return out
}

// SanitizeDBError 彻底清理底层数据库错误中的连接串、密码、用户名及显式传入的敏感值，
// 确保日志与 HTTP 错误绝不泄露任何凭据。
func SanitizeDBError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	for _, secret := range secrets {
		s := strings.TrimSpace(secret)
		if s != "" && len(s) >= 2 {
			msg = strings.ReplaceAll(msg, s, "[REDACTED]")
		}
	}
	msg = reURLSecret.ReplaceAllString(msg, "${1}[REDACTED]@")
	msg = reMySQLDSNSecret.ReplaceAllString(msg, "[REDACTED]@${3}(")
	msg = reLibpqPassSecret.ReplaceAllString(msg, "${1}=[REDACTED]")
	return msg
}
