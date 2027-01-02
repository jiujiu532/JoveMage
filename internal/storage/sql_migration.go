package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// InstallMetaTableName 是 P2/P3+ 共享的安装与结构版本元数据表名（单行 id=1）。
	InstallMetaTableName = "jovemage_install_meta"
	// P2SchemaVersion 是 P2 仅含安装元数据表的结构版本基线。
	P2SchemaVersion = 1
	// P3SchemaVersion 是 P3 业务持久化业务表的结构版本基线。
	P3SchemaVersion = 2
	// P4SchemaVersion 是 P4 WebDAV 副本与持久化同步队列的结构版本基线。
	P4SchemaVersion = 3
	// P6SchemaVersion 是 P6 运维定位与图片任务恢复检查点的结构版本基线。
	P6SchemaVersion = 4
	// F2SchemaVersion 是 F2 历史调用可重建派生统计表的结构版本基线。
	F2SchemaVersion = 5
	// CurrentSchemaVersion 是当前控制台实例本地旁表与恢复代次隔离的结构版本号（支持 v1/v2/v3/v4/v5->v6 显式幂等升级）。
	CurrentSchemaVersion = 6
	installMetaRowID     = 1

	// defaultMigrationTimeout 为建表、增量加列与补索引等 DDL 迁移提供独立有界超时（≥60s），
	// 避免大库或远端 MySQL/PostgreSQL 升级被 10s 连接探测超时误杀，同时尊重父上下文取消。
	defaultMigrationTimeout = 2 * time.Minute
)

// testFailAfterV2Table 仅供包内故障注入单测模拟 v1->v2 迁移在指定表建完后中断，生产路径恒为空。
var testFailAfterV2Table string

var (
	// ErrTargetNotEmpty 表示全新安装检查时发现目标数据库/Schema 已包含非空表或视图。
	ErrTargetNotEmpty = errors.New("storage: target database is not empty")
	// ErrTargetNotInitialized 表示已安装实例打开目标数据库时未找到合法安装元数据。
	ErrTargetNotInitialized = errors.New("storage: target database is not initialized")
	// ErrSchemaVersionUnsupported 表示数据库结构版本未知或高于当前程序支持版本，禁止自动降级。
	ErrSchemaVersionUnsupported = errors.New("storage: unsupported database schema version")
	// ErrInstanceMismatch 表示数据库中的实例标识或后端类型与本地实例不匹配。
	ErrInstanceMismatch = errors.New("storage: database instance identity mismatch")
	// ErrDatabaseUnavailable 表示数据库无法连通、已关闭或处于不可用状态。
	ErrDatabaseUnavailable = errors.New("storage: database unavailable")
)

// InstallMeta 记录数据库级的实例归属、结构版本与安装状态（固定主键 id=1）。
type InstallMeta struct {
	ID            uint      `gorm:"primaryKey;autoIncrement:false"`
	InstanceID    string    `gorm:"type:varchar(64);not null"`
	SchemaVersion int       `gorm:"not null"`
	Backend       string    `gorm:"type:varchar(32);not null"`
	State         string    `gorm:"type:varchar(32);not null"`
	AppVersion    string    `gorm:"type:varchar(64);not null"`
	CreatedAt     time.Time `gorm:"not null"`
	UpdatedAt     time.Time `gorm:"not null"`
}

// TableName 固定元数据表名为 jovemage_install_meta。
func (InstallMeta) TableName() string {
	return InstallMetaTableName
}

// ListUserTables 在执行任何 DDL 前只读探测当前目标库/Schema 中的用户表、视图与物化视图，绝不自动建表。
func ListUserTables(ctx context.Context, db *gorm.DB, backend string, secrets ...string) ([]string, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil gorm db", ErrDatabaseUnavailable)
	}
	var query string
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case BackendSQLite:
		query = "SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%' ORDER BY name"
	case BackendMySQL:
		query = "SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() ORDER BY table_name"
	case BackendPostgres:
		var currentSchema string
		if err := db.WithContext(ctx).Raw("SELECT COALESCE(current_schema(), '')").Scan(&currentSchema).Error; err != nil {
			return nil, fmt.Errorf("%w: 检查 PostgreSQL 目标 Schema 失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
		}
		if strings.TrimSpace(currentSchema) == "" {
			return nil, fmt.Errorf("%w: PostgreSQL 当前连接的 current_schema 为空，请先创建目标 Schema 或检查 search_path", ErrDatabaseUnavailable)
		}
		query = "SELECT tablename FROM pg_tables WHERE schemaname = current_schema() UNION SELECT viewname FROM pg_views WHERE schemaname = current_schema() UNION SELECT matviewname FROM pg_matviews WHERE schemaname = current_schema() ORDER BY 1"
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
	}

	var tables []string
	if err := db.WithContext(ctx).Raw(query).Scan(&tables).Error; err != nil {
		return nil, fmt.Errorf("%w: 检查目标数据库表结构失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	sort.Strings(tables)
	return tables, nil
}

// QueryDatabaseServerVersion 只读查询数据库服务端版本字符串（用于运维观测与三库证据记录）。
func QueryDatabaseServerVersion(ctx context.Context, db *gorm.DB, backend string) string {
	if db == nil {
		return ""
	}
	var query string
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case BackendSQLite:
		query = "SELECT sqlite_version()"
	case BackendMySQL:
		query = "SELECT VERSION()"
	case BackendPostgres:
		query = "SHOW server_version"
	default:
		return ""
	}
	var ver string
	if err := db.WithContext(ctx).Raw(query).Scan(&ver).Error; err != nil {
		return ""
	}
	return strings.TrimSpace(ver)
}

func readInstallMeta(ctx context.Context, db *gorm.DB, secrets ...string) (InstallMeta, bool, error) {
	var meta InstallMeta
	err := db.WithContext(ctx).Where("id = ?", installMetaRowID).First(&meta).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return InstallMeta{}, false, nil
	}
	if err != nil {
		return InstallMeta{}, false, fmt.Errorf("%w: 读取安装元数据失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	return meta, true, nil
}

func hasOnlyInstallMetaTable(tables []string) bool {
	if len(tables) != 1 {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(tables[0]), InstallMetaTableName)
}

func containsInstallMetaTable(tables []string) bool {
	for _, t := range tables {
		if strings.EqualFold(strings.TrimSpace(t), InstallMetaTableName) {
			return true
		}
	}
	return false
}

func knownSchemaTableSet() map[string]struct{} {
	names := KnownSchemaTableNames()
	out := make(map[string]struct{}, len(names))
	for _, name := range names {
		out[strings.ToLower(name)] = struct{}{}
	}
	return out
}

// allTablesKnownForSchema 核验当前库中所有表均属于本程序已知受管表白名单，
// 拒绝任何同名/未知陌生表混入升级或续办流程。
func allTablesKnownForSchema(tables []string) bool {
	known := knownSchemaTableSet()
	for _, t := range tables {
		if _, ok := known[strings.ToLower(strings.TrimSpace(t))]; !ok {
			return false
		}
	}
	return true
}

// missingBusinessTables 返回目标库中缺失的核心业务/恢复表名列表。
func missingBusinessTables(tables []string) []string {
	existing := make(map[string]struct{}, len(tables))
	for _, t := range tables {
		existing[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	var missing []string
	for _, want := range KnownBusinessTableNames() {
		if _, ok := existing[strings.ToLower(want)]; !ok {
			missing = append(missing, want)
		}
	}
	return missing
}

// missingManagedTables 返回目标库中缺失的受管表名列表（含核心业务/恢复表、Schema v5 派生统计表与 Schema v6 控制台旁表，不含 jovemage_install_meta）。
func missingManagedTables(tables []string) []string {
	existing := make(map[string]struct{}, len(tables))
	for _, t := range tables {
		existing[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	var missing []string
	for _, spec := range managedSchemaSpecs() {
		if _, ok := existing[strings.ToLower(spec.TableName)]; !ok {
			missing = append(missing, spec.TableName)
		}
	}
	return missing
}

// initFreshInstallMeta 仅在已确认目标库为空后建表并写入 installing -> v1->v2 业务建表 -> installed 元数据，并读回核验。
func initFreshInstallMeta(ctx context.Context, db *gorm.DB, backend, instanceID, appVersion string, secrets ...string) (InstallMeta, error) {
	if strings.TrimSpace(instanceID) == "" {
		return InstallMeta{}, fmt.Errorf("%w: missing instance_id", ErrInvalidStorageConfig)
	}
	if err := db.WithContext(ctx).Migrator().CreateTable(&InstallMeta{}); err != nil {
		return InstallMeta{}, fmt.Errorf("%w: 初始化安装元数据表失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	now := time.Now().UTC()
	meta := InstallMeta{
		ID:            installMetaRowID,
		InstanceID:    strings.TrimSpace(instanceID),
		SchemaVersion: P2SchemaVersion,
		Backend:       backend,
		State:         InstallStateInstalling,
		AppVersion:    strings.TrimSpace(appVersion),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := db.WithContext(ctx).Create(&meta).Error; err != nil {
		return InstallMeta{}, fmt.Errorf("%w: 写入安装元数据失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}
	if _, err := upgradeSchemaToCurrent(ctx, db, backend, instanceID, appVersion, P2SchemaVersion, secrets...); err != nil {
		return InstallMeta{}, err
	}
	return finalizeInstallMeta(ctx, db, backend, instanceID, appVersion, secrets...)
}

// requiredGalleryV3Columns 定义 P4 Schema v3 在 jm_gallery_items 上必须全部存在的扩展列。
var requiredGalleryV3Columns = []string{
	"webdav_node_id",
	"remote_object_path",
	"staging_path",
	"staging_available",
	"first_verified_at_s",
	"local_expired",
	"remote_expired",
	"last_sync_error",
	"version",
}

// requiredImageTasksV4Columns 定义 P6 Schema v4 在 jm_image_tasks 上必须全部存在的扩展列。
var requiredImageTasksV4Columns = []string{
	"recovery_json",
	"recovery_next_at_s",
}

// requiredCallStatsV5Columns 定义 F2 Schema v5 在 jm_call_stats 上必须全部存在的列。
var requiredCallStatsV5Columns = []string{
	"seq_id",
	"generation",
	"granularity",
	"bucket_start_min",
	"dim_key_hash",
	"channel_present",
	"channel_id",
	"model_present",
	"model",
	"total_count",
	"success_count",
	"failed_count",
	"limited_count",
	"unknown_count",
	"duration_sum_ms",
	"duration_count",
	"updated_at_ms",
}

// requiredCallStatsStateV5Columns 定义 F2 Schema v5 在 jm_call_stats_state 上必须全部存在的列。
var requiredCallStatsStateV5Columns = []string{
	"id",
	"generation",
	"revision",
	"status",
	"boundary_seq_id",
	"backfill_cursor",
	"backfill_done",
	"live_cursor",
	"watermark_ms",
	"minute_retention_min",
	"last_success_at_ms",
	"last_error",
	"updated_at_ms",
}

// requiredRestoreStateV6Columns 定义 Schema v6 在 jm_restore_state 上必须存在的增量代次列。
var requiredRestoreStateV6Columns = []string{
	"console_generation",
}

// requiredAdminOperationsV6Columns 定义 Schema v6 在 jm_admin_operations 上必须全部存在的列。
var requiredAdminOperationsV6Columns = []string{
	"seq_id",
	"operation_id",
	"instance_generation",
	"module",
	"action",
	"kind",
	"status",
	"actor_type",
	"actor_id",
	"source_ip",
	"target_type",
	"target_id",
	"target_label",
	"scope_kind",
	"scope_digest",
	"scope_json",
	"idempotency_key_hash",
	"request_fingerprint",
	"revision",
	"can_cancel",
	"cancel_requested",
	"total_count",
	"queued_count",
	"running_count",
	"succeeded_count",
	"skipped_count",
	"failed_count",
	"cancelled_count",
	"unknown_count",
	"reason_code",
	"summary",
	"diff_json",
	"created_at_ms",
	"started_at_ms",
	"updated_at_ms",
	"finished_at_ms",
}

// requiredAdminOperationItemsV6Columns 定义 Schema v6 在 jm_admin_operation_items 上必须全部存在的列。
var requiredAdminOperationItemsV6Columns = []string{
	"seq_id",
	"operation_id",
	"target_index",
	"target_type",
	"target_id",
	"target_id_hash",
	"target_label",
	"status",
	"reason_code",
	"error_message",
	"attempt_count",
	"result_json",
	"started_at_ms",
	"finished_at_ms",
	"updated_at_ms",
}

// requiredAdminOperationEventsV6Columns 定义 Schema v6 在 jm_admin_operation_events 上必须全部存在的列。
var requiredAdminOperationEventsV6Columns = []string{
	"seq_id",
	"operation_id",
	"level",
	"event_type",
	"message",
	"meta_json",
	"created_at_ms",
}

// requiredCallRecordsV6Columns 定义 Schema v6 在 jm_call_records 上必须全部存在的列。
var requiredCallRecordsV6Columns = []string{
	"seq_id",
	"call_id",
	"instance_generation",
	"request_id",
	"trace_id",
	"endpoint",
	"method",
	"operation",
	"caller_kind",
	"api_key_id",
	"api_key_name",
	"channel_id",
	"line_id",
	"model",
	"account_id",
	"account_label",
	"task_id",
	"idempotency_outcome",
	"http_status",
	"final_status",
	"error_code",
	"error_stage",
	"summary",
	"started_at_ms",
	"ended_at_ms",
	"duration_ms",
	"requested_count",
	"succeeded_count",
	"outbound_attempts",
	"has_images",
	"stages_truncated",
	"snapshot_truncated",
	"detail_json",
}

// withMigrationTimeout 为 DDL 迁移分配有界的独立超时上下文，尊重父 ctx 的显式取消与更短 deadline。
func withMigrationTimeout(ctx context.Context, minTimeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := defaultMigrationTimeout
	if minTimeout > timeout {
		timeout = minTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func wrapSchemaMetadataError(ctx context.Context, action string, err error, secrets ...string) error {
	if err == nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w: %s: %s", ErrDatabaseUnavailable, action, SanitizeDBError(err, secrets...))
}

func isSafeSQLIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

// schemaColumnsQuery 返回指定后端的批量列元数据查询 SQL（SQLite 采用按需 PRAGMA table_info，返回空串）。
func schemaColumnsQuery(backend string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case BackendMySQL:
		return "SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = DATABASE()", nil
	case BackendPostgres:
		return "SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = current_schema()", nil
	case BackendSQLite:
		return "", nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
	}
}

// schemaIndexesQuery 返回指定后端的单次全库索引元数据查询 SQL。
func schemaIndexesQuery(backend string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case BackendMySQL:
		return "SELECT DISTINCT table_name, index_name FROM information_schema.statistics WHERE table_schema = DATABASE()", nil
	case BackendPostgres:
		return "SELECT tablename, indexname FROM pg_indexes WHERE schemaname = current_schema()", nil
	case BackendSQLite:
		return "SELECT tbl_name, name FROM sqlite_master WHERE type = 'index' AND name IS NOT NULL AND tbl_name IS NOT NULL", nil
	default:
		return "", fmt.Errorf("%w: %s", ErrUnsupportedBackend, backend)
	}
}

// sqliteTableInfoQuery 为指定受管表构造只读 PRAGMA table_info 查询（绝不改写非 WAL SQLite 文件）。
func sqliteTableInfoQuery(tableName string) (string, error) {
	trimmed := strings.TrimSpace(tableName)
	if !isSafeSQLIdentifier(trimmed) {
		return "", fmt.Errorf("%w: invalid sqlite table identifier %q", ErrInvalidStorageConfig, tableName)
	}
	return `PRAGMA table_info("` + trimmed + `")`, nil
}

func addMetadataEntry(m map[string]map[string]struct{}, tableName, itemName string) {
	tbl := strings.ToLower(strings.TrimSpace(tableName))
	item := strings.ToLower(strings.TrimSpace(itemName))
	if tbl == "" || item == "" {
		return
	}
	set, ok := m[tbl]
	if !ok {
		set = make(map[string]struct{})
		m[tbl] = set
	}
	set[item] = struct{}{}
}

func hasMetadataEntry(m map[string]map[string]struct{}, tableName, itemName string) bool {
	if len(m) == 0 {
		return false
	}
	set, ok := m[strings.ToLower(strings.TrimSpace(tableName))]
	if !ok {
		return false
	}
	_, exists := set[strings.ToLower(strings.TrimSpace(itemName))]
	return exists
}

// resolveModelColumnName 使用纯内存 GORM schema 解析将模型字段名（如 RecoveryJSON）或列名映射到小写 SQL 列名，不触发任何数据库访问。
func resolveModelColumnName(db *gorm.DB, model any, fieldOrCol string) (string, error) {
	if db == nil {
		return "", fmt.Errorf("%w: nil gorm db", ErrDatabaseUnavailable)
	}
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		return "", err
	}
	if f := stmt.Schema.LookUpField(fieldOrCol); f != nil && strings.TrimSpace(f.DBName) != "" {
		return strings.ToLower(strings.TrimSpace(f.DBName)), nil
	}
	return strings.ToLower(strings.TrimSpace(fieldOrCol)), nil
}

// querySchemaColumns 按后端执行只读批量列元数据查询：
//   - MySQL/PostgreSQL：单次查询 information_schema.columns；
//   - SQLite：仅对 sqliteTables 中的受管表按需执行只读 PRAGMA table_info，确保零字节改写非 WAL 文件；
//   - 任何查询失败或 ctx 取消/超时均原样/脱敏返回错误，绝不静默伪装为缺列。
func querySchemaColumns(ctx context.Context, db *gorm.DB, backend string, sqliteTables []string, secrets ...string) (map[string]map[string]struct{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, fmt.Errorf("%w: nil gorm db", ErrDatabaseUnavailable)
	}

	normBackend := strings.ToLower(strings.TrimSpace(backend))
	out := make(map[string]map[string]struct{})

	if normBackend == BackendSQLite {
		seen := make(map[string]struct{}, len(sqliteTables))
		for _, rawTbl := range sqliteTables {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			tbl := strings.TrimSpace(rawTbl)
			key := strings.ToLower(tbl)
			if key == "" {
				continue
			}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}

			query, qErr := sqliteTableInfoQuery(tbl)
			if qErr != nil {
				return nil, qErr
			}
			rows, err := db.WithContext(ctx).Raw(query).Rows()
			if err != nil {
				return nil, wrapSchemaMetadataError(ctx, fmt.Sprintf("查询 SQLite 表 %s 列元数据失败", tbl), err, secrets...)
			}
			for rows.Next() {
				var (
					cid     int
					name    sql.NullString
					colType sql.NullString
					notNull int
					dflt    sql.NullString
					pk      int
				)
				if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
					_ = rows.Close()
					return nil, wrapSchemaMetadataError(ctx, fmt.Sprintf("读取 SQLite 表 %s 列元数据失败", tbl), scanErr, secrets...)
				}
				if name.Valid {
					addMetadataEntry(out, tbl, name.String)
				}
			}
			rowsErr := rows.Err()
			_ = rows.Close()
			if rowsErr != nil {
				return nil, wrapSchemaMetadataError(ctx, fmt.Sprintf("遍历 SQLite 表 %s 列元数据失败", tbl), rowsErr, secrets...)
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return out, nil
	}

	query, qErr := schemaColumnsQuery(normBackend)
	if qErr != nil {
		return nil, qErr
	}
	rows, err := db.WithContext(ctx).Raw(query).Rows()
	if err != nil {
		return nil, wrapSchemaMetadataError(ctx, "批量查询表列元数据失败", err, secrets...)
	}
	for rows.Next() {
		var tbl, col sql.NullString
		if scanErr := rows.Scan(&tbl, &col); scanErr != nil {
			_ = rows.Close()
			return nil, wrapSchemaMetadataError(ctx, "读取表列元数据失败", scanErr, secrets...)
		}
		if tbl.Valid && col.Valid {
			addMetadataEntry(out, tbl.String, col.String)
		}
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	if rowsErr != nil {
		return nil, wrapSchemaMetadataError(ctx, "遍历表列元数据失败", rowsErr, secrets...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// querySchemaIndexes 按后端执行单次全库索引元数据只读查询，绝不吞掉底层错误或上下文超时。
func querySchemaIndexes(ctx context.Context, db *gorm.DB, backend string, secrets ...string) (map[string]map[string]struct{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, fmt.Errorf("%w: nil gorm db", ErrDatabaseUnavailable)
	}
	query, qErr := schemaIndexesQuery(backend)
	if qErr != nil {
		return nil, qErr
	}
	rows, err := db.WithContext(ctx).Raw(query).Rows()
	if err != nil {
		return nil, wrapSchemaMetadataError(ctx, "批量查询索引元数据失败", err, secrets...)
	}
	out := make(map[string]map[string]struct{})
	for rows.Next() {
		var tbl, idx sql.NullString
		if scanErr := rows.Scan(&tbl, &idx); scanErr != nil {
			_ = rows.Close()
			return nil, wrapSchemaMetadataError(ctx, "读取索引元数据失败", scanErr, secrets...)
		}
		if tbl.Valid && idx.Valid {
			addMetadataEntry(out, tbl.String, idx.String)
		}
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	if rowsErr != nil {
		return nil, wrapSchemaMetadataError(ctx, "遍历索引元数据失败", rowsErr, secrets...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// verifyRequiredSchemaColumns 通过按后端批量元数据查询核验 Schema v3/v4/v6 必需扩展列与 Schema v5/v6 受管旁表必需列全部存在；
// 底层查询报错或 ctx 取消/超时原样/脱敏返回，仅在元数据成功返回且确证缺列时返回 ErrTargetNotInitialized。
func verifyRequiredSchemaColumns(ctx context.Context, db *gorm.DB, backend string, secrets ...string) error {
	colsByTable, err := querySchemaColumns(ctx, db, backend, []string{
		TableGalleryItems,
		TableImageTasks,
		TableCallStats,
		TableCallStatsState,
		TableRestoreState,
		TableAdminOperations,
		TableAdminOperationItems,
		TableAdminOperationEvents,
		TableCallRecords,
	}, secrets...)
	if err != nil {
		return err
	}
	for _, col := range requiredGalleryV3Columns {
		if !hasMetadataEntry(colsByTable, TableGalleryItems, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableGalleryItems, col)
		}
	}
	for _, col := range requiredImageTasksV4Columns {
		if !hasMetadataEntry(colsByTable, TableImageTasks, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableImageTasks, col)
		}
	}
	for _, col := range requiredCallStatsV5Columns {
		if !hasMetadataEntry(colsByTable, TableCallStats, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableCallStats, col)
		}
	}
	for _, col := range requiredCallStatsStateV5Columns {
		if !hasMetadataEntry(colsByTable, TableCallStatsState, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableCallStatsState, col)
		}
	}
	for _, col := range requiredRestoreStateV6Columns {
		if !hasMetadataEntry(colsByTable, TableRestoreState, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableRestoreState, col)
		}
	}
	for _, col := range requiredAdminOperationsV6Columns {
		if !hasMetadataEntry(colsByTable, TableAdminOperations, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableAdminOperations, col)
		}
	}
	for _, col := range requiredAdminOperationItemsV6Columns {
		if !hasMetadataEntry(colsByTable, TableAdminOperationItems, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableAdminOperationItems, col)
		}
	}
	for _, col := range requiredAdminOperationEventsV6Columns {
		if !hasMetadataEntry(colsByTable, TableAdminOperationEvents, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableAdminOperationEvents, col)
		}
	}
	for _, col := range requiredCallRecordsV6Columns {
		if !hasMetadataEntry(colsByTable, TableCallRecords, col) {
			return fmt.Errorf("%w: %s 缺少必需列 %s", ErrTargetNotInitialized, TableCallRecords, col)
		}
	}
	return nil
}

// verifyRequiredSchemaIndexes 通过单次批量元数据查询核验全部物理受管表（含业务表、v5 派生统计表与 v6 控制台旁表）声明的必需索引均已创建就绪；
// 底层查询报错或 ctx 取消/超时原样/脱敏返回，仅在元数据成功返回且确证缺索引时返回 ErrTargetNotInitialized。
func verifyRequiredSchemaIndexes(ctx context.Context, db *gorm.DB, backend string, secrets ...string) error {
	indexesByTable, err := querySchemaIndexes(ctx, db, backend, secrets...)
	if err != nil {
		return err
	}
	for _, spec := range managedSchemaSpecs() {
		for _, idx := range spec.Indexes {
			if !hasMetadataEntry(indexesByTable, spec.TableName, idx) {
				return fmt.Errorf("%w: %s 缺少必需索引 %s", ErrTargetNotInitialized, spec.TableName, idx)
			}
		}
	}
	return nil
}

// upgradeSchemaToCurrent 在已核实实例归属的前提下，将同实例 schema_version（v1/v2/v3/v4/v5）显式幂等升级至当前 v6：
//   - 补建全部受管表（含 P4 jm_media_sync_jobs、F2 jm_call_stats / jm_call_stats_state 与 v6 4 张控制台旁表）
//     并补齐 jm_gallery_items v3、jm_image_tasks v4 与 jm_restore_state v6（console_generation）扩展列及索引；
//   - 升级阶段绝不扫描历史 jm_call_logs，仅幂等播种 jm_call_stats_state 单例控制行（status='building', backfill_done=false, generation=1, revision=1）；
//   - 列与索引存在性均通过按后端批量元数据查询判定，避免逐表/逐列/逐索引串行 RTT；
//   - 分配有界的独立迁移超时（默认 2 分钟，尊重父 ctx 取消），避免 DDL 被短连接探测超时误杀；
//   - MySQL DDL 可能隐式提交，因此每步均为幂等核验式建表/补列/补索引，中断后同实例重启可安全续办，绝不接管未知陌生表；
//   - 仅在全量物理受管表清单、v3/v4/v5/v6 关键列与全部必需索引核验通过后才原子推进 schema_version 至 CurrentSchemaVersion。
func upgradeSchemaToCurrent(ctx context.Context, db *gorm.DB, backend, instanceID, appVersion string, fromVersion int, secrets ...string) (InstallMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return InstallMeta{}, err
	}
	migCtx, cancelMig := withMigrationTimeout(ctx, 0)
	defer cancelMig()

	tables, err := ListUserTables(migCtx, db, backend, secrets...)
	if err != nil {
		return InstallMeta{}, err
	}
	if !containsInstallMetaTable(tables) {
		return InstallMeta{}, fmt.Errorf("%w: 升级前缺少 %s 元数据表", ErrTargetNotInitialized, InstallMetaTableName)
	}
	if !allTablesKnownForSchema(tables) {
		return InstallMeta{}, fmt.Errorf("%w: 检测到不属于本程序的未知表，拒绝执行 v%d->v%d 迁移", ErrTargetNotEmpty, fromVersion, CurrentSchemaVersion)
	}

	existingTables := make(map[string]struct{}, len(tables))
	for _, tbl := range tables {
		existingTables[strings.ToLower(strings.TrimSpace(tbl))] = struct{}{}
	}

	specs := managedSchemaSpecs()
	var (
		additiveExistingTables   []string
		anyExistingBusinessTable bool
	)
	for _, spec := range specs {
		if _, exists := existingTables[strings.ToLower(spec.TableName)]; exists {
			anyExistingBusinessTable = true
			if len(spec.AdditiveColumns) > 0 {
				additiveExistingTables = append(additiveExistingTables, spec.TableName)
			}
		}
	}

	var existingCols map[string]map[string]struct{}
	if len(additiveExistingTables) > 0 {
		existingCols, err = querySchemaColumns(migCtx, db, backend, additiveExistingTables, secrets...)
		if err != nil {
			return InstallMeta{}, err
		}
	}
	var existingIndexes map[string]map[string]struct{}
	if anyExistingBusinessTable {
		existingIndexes, err = querySchemaIndexes(migCtx, db, backend, secrets...)
		if err != nil {
			return InstallMeta{}, err
		}
	}

	migrator := db.WithContext(migCtx).Migrator()
	createdAnyNewTable := false
	for _, spec := range specs {
		if err := migCtx.Err(); err != nil {
			return InstallMeta{}, err
		}
		tblKey := strings.ToLower(spec.TableName)
		if _, tableExists := existingTables[tblKey]; !tableExists {
			if err := migrator.CreateTable(spec.Model); err != nil {
				return InstallMeta{}, fmt.Errorf("%w: 创建业务表 %s 失败: %s", ErrDatabaseUnavailable, spec.TableName, SanitizeDBError(err, secrets...))
			}
			existingTables[tblKey] = struct{}{}
			createdAnyNewTable = true
		} else {
			// v2->v3->v4 或中断续办场景：仅执行显式增量 AddColumn，绝不触发 SQLite __temp 重建表或修改既有列数据。
			for _, field := range spec.AdditiveColumns {
				if err := migCtx.Err(); err != nil {
					return InstallMeta{}, err
				}
				colName, resolveErr := resolveModelColumnName(db, spec.Model, field)
				if resolveErr != nil {
					return InstallMeta{}, fmt.Errorf("%w: 解析业务表 %s 列定义 %s 失败: %s", ErrDatabaseUnavailable, spec.TableName, field, SanitizeDBError(resolveErr, secrets...))
				}
				if !hasMetadataEntry(existingCols, spec.TableName, colName) {
					if err := migrator.AddColumn(spec.Model, field); err != nil {
						return InstallMeta{}, fmt.Errorf("%w: 为业务表 %s 增量添加列 %s 失败: %s", ErrDatabaseUnavailable, spec.TableName, field, SanitizeDBError(err, secrets...))
					}
					if existingCols == nil {
						existingCols = make(map[string]map[string]struct{})
					}
					addMetadataEntry(existingCols, spec.TableName, colName)
				}
			}
			for _, idx := range spec.Indexes {
				if err := migCtx.Err(); err != nil {
					return InstallMeta{}, err
				}
				if !hasMetadataEntry(existingIndexes, spec.TableName, idx) {
					if err := migrator.CreateIndex(spec.Model, idx); err != nil {
						return InstallMeta{}, fmt.Errorf("%w: 创建索引 %s.%s 失败: %s", ErrDatabaseUnavailable, spec.TableName, idx, SanitizeDBError(err, secrets...))
					}
					if existingIndexes == nil {
						existingIndexes = make(map[string]map[string]struct{})
					}
					addMetadataEntry(existingIndexes, spec.TableName, idx)
				}
			}
		}
		if testFailAfterV2Table != "" && strings.EqualFold(testFailAfterV2Table, spec.TableName) {
			return InstallMeta{}, fmt.Errorf("%w: injected migration interruption after table %s", ErrDatabaseUnavailable, spec.TableName)
		}
	}

	// 若本次新建了业务表，执行一次批量索引巡检并在极少数驱动未随 CreateTable 建齐索引时补齐。
	if createdAnyNewTable {
		postIndexes, idxErr := querySchemaIndexes(migCtx, db, backend, secrets...)
		if idxErr != nil {
			return InstallMeta{}, idxErr
		}
		for _, spec := range specs {
			for _, idx := range spec.Indexes {
				if err := migCtx.Err(); err != nil {
					return InstallMeta{}, err
				}
				if !hasMetadataEntry(postIndexes, spec.TableName, idx) {
					if err := migrator.CreateIndex(spec.Model, idx); err != nil {
						return InstallMeta{}, fmt.Errorf("%w: 创建索引 %s.%s 失败: %s", ErrDatabaseUnavailable, spec.TableName, idx, SanitizeDBError(err, secrets...))
					}
				}
			}
		}
	}

	// 初始化单行恢复状态记录（id=1, state=idle, console_generation=1），幂等不覆盖已有中断恢复状态。
	nowMs := time.Now().UTC().UnixMilli()
	var stateRow RestoreStateRow
	if err := db.WithContext(migCtx).Where("id = ?", restoreStateRowID).First(&stateRow).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		seed := RestoreStateRow{
			ID:                restoreStateRowID,
			State:             RestoreStateIdle,
			ConsoleGeneration: 1,
			UpdatedAtMs:       nowMs,
		}
		if createErr := db.WithContext(migCtx).Create(&seed).Error; createErr != nil {
			return InstallMeta{}, fmt.Errorf("%w: 初始化恢复状态表失败: %s", ErrDatabaseUnavailable, SanitizeDBError(createErr, secrets...))
		}
	} else if err != nil {
		return InstallMeta{}, fmt.Errorf("%w: 检查恢复状态表失败: %s", ErrDatabaseUnavailable, SanitizeDBError(err, secrets...))
	}

	// 初始化单行派生调用统计控制记录（id=1）：迁移阶段绝不扫描历史 jm_call_logs，
	// 统一安全置 status='building'、backfill_done=false、generation=1、revision=1，幂等不覆盖已有行。
	seedStats := CallStatsStateRow{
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
	if createErr := db.WithContext(migCtx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoNothing: true,
	}).Create(&seedStats).Error; createErr != nil {
		return InstallMeta{}, fmt.Errorf("%w: 初始化调用统计状态表失败: %s", ErrDatabaseUnavailable, SanitizeDBError(createErr, secrets...))
	}

	// 推进版本号前全量回查物理受管表清单、v3/v4/v5 关键列与全部必需索引，确保受管结构无一遗漏。
	afterTables, err := ListUserTables(migCtx, db, backend, secrets...)
	if err != nil {
		return InstallMeta{}, err
	}
	if missing := missingManagedTables(afterTables); len(missing) > 0 {
		return InstallMeta{}, fmt.Errorf("%w: 升级后仍缺少受管表: %s", ErrTargetNotInitialized, strings.Join(missing, ", "))
	}
	if err := verifyRequiredSchemaColumns(migCtx, db, backend, secrets...); err != nil {
		return InstallMeta{}, err
	}
	if err := verifyRequiredSchemaIndexes(migCtx, db, backend, secrets...); err != nil {
		return InstallMeta{}, err
	}

	now := time.Now().UTC()
	updates := map[string]any{
		"schema_version": CurrentSchemaVersion,
		"updated_at":     now,
	}
	if strings.TrimSpace(appVersion) != "" {
		updates["app_version"] = strings.TrimSpace(appVersion)
	}
	res := db.WithContext(migCtx).Model(&InstallMeta{}).
		Where("id = ? AND instance_id = ? AND backend = ? AND schema_version = ?",
			installMetaRowID, strings.TrimSpace(instanceID), backend, fromVersion).
		Updates(updates)
	if res.Error != nil {
		return InstallMeta{}, fmt.Errorf("%w: 推进数据库结构版本至 v%d 失败: %s", ErrDatabaseUnavailable, CurrentSchemaVersion, SanitizeDBError(res.Error, secrets...))
	}
	verified, found, err := readInstallMeta(migCtx, db, secrets...)
	if err != nil {
		return InstallMeta{}, err
	}
	if !found || verified.InstanceID != strings.TrimSpace(instanceID) || verified.SchemaVersion != CurrentSchemaVersion {
		return InstallMeta{}, fmt.Errorf("%w: 数据库结构版本升级回读校验失败", ErrInstanceMismatch)
	}
	return verified, nil
}

func finalizeInstallMeta(ctx context.Context, db *gorm.DB, backend, instanceID, appVersion string, secrets ...string) (InstallMeta, error) {
	now := time.Now().UTC()
	updates := map[string]any{
		"state":      InstallStateInstalled,
		"updated_at": now,
	}
	if strings.TrimSpace(appVersion) != "" {
		updates["app_version"] = strings.TrimSpace(appVersion)
	}
	res := db.WithContext(ctx).Model(&InstallMeta{}).
		Where("id = ? AND instance_id = ? AND backend = ?", installMetaRowID, strings.TrimSpace(instanceID), backend).
		Updates(updates)
	if res.Error != nil {
		return InstallMeta{}, fmt.Errorf("%w: 提交安装完成状态失败: %s", ErrDatabaseUnavailable, SanitizeDBError(res.Error, secrets...))
	}
	if res.RowsAffected != 1 {
		return InstallMeta{}, fmt.Errorf("%w: 无法确认目标数据库安装归属", ErrInstanceMismatch)
	}
	verified, found, err := readInstallMeta(ctx, db, secrets...)
	if err != nil {
		return InstallMeta{}, err
	}
	if !found || verified.InstanceID != strings.TrimSpace(instanceID) || verified.State != InstallStateInstalled {
		return InstallMeta{}, fmt.Errorf("%w: 安装元数据回读校验失败", ErrInstanceMismatch)
	}
	return verified, nil
}

func verifyInstallMetaRecord(meta InstallMeta, expectedInstanceID, expectedBackend string, requireInstalled bool) error {
	if strings.TrimSpace(meta.InstanceID) == "" {
		return fmt.Errorf("%w: 数据库安装元数据缺少 instance_id", ErrInstanceMismatch)
	}
	if meta.SchemaVersion < 1 || meta.SchemaVersion > CurrentSchemaVersion {
		return fmt.Errorf("%w: 数据库结构版本 %d 不受当前程序支持（支持版本 <= %d），拒绝降级启动", ErrSchemaVersionUnsupported, meta.SchemaVersion, CurrentSchemaVersion)
	}
	if strings.TrimSpace(expectedBackend) != "" && !strings.EqualFold(strings.TrimSpace(meta.Backend), strings.TrimSpace(expectedBackend)) {
		return fmt.Errorf("%w: 数据库元数据后端 %q 与当前配置 %q 不匹配", ErrInstanceMismatch, meta.Backend, expectedBackend)
	}
	if strings.TrimSpace(expectedInstanceID) != "" && strings.TrimSpace(meta.InstanceID) != strings.TrimSpace(expectedInstanceID) {
		return fmt.Errorf("%w: 数据库实例标识与本地配置不匹配，拒绝接入其他实例数据库", ErrInstanceMismatch)
	}
	if requireInstalled && meta.State != InstallStateInstalled {
		return fmt.Errorf("%w: 数据库安装状态为 %q 而非已完成", ErrTargetNotInitialized, meta.State)
	}
	if meta.State != InstallStateInstalling && meta.State != InstallStateInstalled {
		return fmt.Errorf("%w: 未识别的安装状态 %q", ErrTargetNotInitialized, meta.State)
	}
	return nil
}
