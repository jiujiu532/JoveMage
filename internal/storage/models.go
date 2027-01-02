package storage

import (
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// JSONText 是跨数据库（SQLite / MySQL / PostgreSQL）的长文本/JSON 字段类型：
// MySQL 使用 LONGTEXT 避免 64 KiB TEXT 截断，SQLite 与 PostgreSQL 使用 TEXT。
type JSONText string

// GormDBDataType 实现 gorm/schema.GormDBDataTypeInterface，按驱动生成无截断列类型。
func (JSONText) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	if db != nil && db.Dialector != nil && strings.EqualFold(db.Dialector.Name(), "mysql") {
		return "longtext"
	}
	return "text"
}

// Scan 实现 sql.Scanner，确保三库存量行中可空文本列（如 recovery_json）为 SQL NULL 时安全读作空串。
func (j *JSONText) Scan(value any) error {
	if j == nil {
		return nil
	}
	switch v := value.(type) {
	case nil:
		*j = ""
		return nil
	case []byte:
		*j = JSONText(v)
		return nil
	case string:
		*j = JSONText(v)
		return nil
	default:
		return fmt.Errorf("storage: cannot scan %T into JSONText", value)
	}
}

// Value 实现 driver.Valuer，按普通字符串写出底层文本内容。
func (j JSONText) Value() (driver.Value, error) {
	return string(j), nil
}

// HashKeySHA256 生成小写 64 位十六进制 SHA-256 摘要，用于在 SQLite/MySQL/PostgreSQL 三库间
// 实现严格区分大小写、且不触发 MySQL 默认排序规则折叠或 InnoDB 索引长度超限的唯一约束键。
func HashKeySHA256(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// 业务域名称常量（与 P2UnreadyBusinessDomains 保持严格一致）。
const (
	DomainAccounts      = "accounts"
	DomainAccountGroups = "account_groups"
	DomainAuthKeys      = "auth_keys"
	DomainChannelUsage  = "channel_usage"
	DomainImageTasks    = "image_tasks"
	DomainGallery       = "gallery"
	DomainLogs          = "logs"
	DomainBackup        = "backup"
)

// AllBusinessDomains 定义 P3 需全部接入后方可对外报告整体就绪的 8 个业务域。
var AllBusinessDomains = []string{
	DomainAccounts,
	DomainAccountGroups,
	DomainAuthKeys,
	DomainChannelUsage,
	DomainImageTasks,
	DomainGallery,
	DomainLogs,
	DomainBackup,
}

// 业务表名常量（单一事实源，供迁移核验、逻辑备份导出与覆盖恢复共用）。
// 注意：jm_call_stats / jm_call_stats_state 属于可重建派生统计表，
// jm_admin_operations / jm_admin_operation_items / jm_admin_operation_events / jm_call_records
// 属于实例本地控制台旁表，均严禁混入逻辑备份归档集合（jovemage-v3 固定 12 张业务表）。
const (
	TableDomainMeta     = "jm_domain_meta"
	TableAccounts       = "jm_accounts"
	TableAccountGroups  = "jm_account_groups"
	TableAuthKeys       = "jm_auth_keys"
	TableSystemPolicies = "jm_system_policies"
	TableImageTasks     = "jm_image_tasks"
	TableDedupFacts     = "jm_dedup_facts"
	TableChannelUsage   = "jm_channel_usage"
	TableGalleryItems   = "jm_gallery_items"
	TableGalleryTags    = "jm_gallery_tags"
	TableMediaSyncJobs  = "jm_media_sync_jobs"
	TableCallLogs       = "jm_call_logs"
	TableRestoreState   = "jm_restore_state"

	// 可重建派生统计表（Schema v5 新增，由 jm_call_logs 异步构建，不进入逻辑备份归档）。
	TableCallStats      = "jm_call_stats"
	TableCallStatsState = "jm_call_stats_state"

	// 实例本地控制台旁表（Schema v6 新增，不进入逻辑备份归档，按 console_generation 隔离恢复前后历史）。
	TableAdminOperations      = "jm_admin_operations"
	TableAdminOperationItems  = "jm_admin_operation_items"
	TableAdminOperationEvents = "jm_admin_operation_events"
	TableCallRecords          = "jm_call_records"
)

// DomainMetaRow 记录各业务域的持久化单调 generation（替代旧版文件 sidecar generation）。
type DomainMetaRow struct {
	Domain      string `gorm:"column:domain;type:varchar(64);primaryKey"`
	Generation  uint64 `gorm:"column:generation;not null;default:0"`
	UpdatedAtMs int64  `gorm:"column:updated_at_ms;not null;default:0"`
}

func (DomainMetaRow) TableName() string { return TableDomainMeta }

// AccountRow 持久化上游账号池记录（内部 SeqID 与稳定不透明 AccountID 分离）。
type AccountRow struct {
	SeqID                uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	AccountID            string   `gorm:"column:account_id;type:varchar(128);not null;index:idx_jm_accounts_id"`
	AccountIDHash        string   `gorm:"column:account_id_hash;type:varchar(64);not null;uniqueIndex:uk_jm_accounts_id_hash"`
	TokenHash            string   `gorm:"column:token_hash;type:varchar(64);not null;default:'';index:idx_jm_accounts_token_hash"`
	ChannelID            string   `gorm:"column:channel_id;type:varchar(32);not null;default:'';index:idx_jm_accounts_channel_status,priority:1"`
	SourceType           string   `gorm:"column:source_type;type:varchar(32);not null;default:''"`
	IsCodex              bool     `gorm:"column:is_codex;not null;default:false"`
	Status               string   `gorm:"column:status;type:varchar(32);not null;default:'';index:idx_jm_accounts_channel_status,priority:2"`
	GroupID              string   `gorm:"column:group_id;type:varchar(128);not null;default:'';index:idx_jm_accounts_group"`
	Quota                int      `gorm:"column:quota;not null;default:0"`
	ImageQuotaUnknown    bool     `gorm:"column:image_quota_unknown;not null"`
	RemainingCredits     *float64 `gorm:"column:remaining_credits"`
	CooldownUntilMs      int64    `gorm:"column:cooldown_until_ms;not null;default:0"`
	UploadCooldownUntil  int64    `gorm:"column:upload_cooldown_until_ms;not null;default:0"`
	LastRemoteCheckedMs  int64    `gorm:"column:last_remote_checked_ms;not null;default:0"`
	PayloadJSON          JSONText `gorm:"column:payload_json;not null"`
	Version              uint64   `gorm:"column:version;not null;default:1"`
	CreatedAtMs          int64    `gorm:"column:created_at_ms;not null;default:0"`
	UpdatedAtMs          int64    `gorm:"column:updated_at_ms;not null;default:0;index:idx_jm_accounts_updated"`
}

func (AccountRow) TableName() string { return TableAccounts }

// AccountGroupRow 持久化账号分组配置（名称、代理绑定、启停状态与备注）。
type AccountGroupRow struct {
	SeqID        uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	GroupID      string   `gorm:"column:group_id;type:varchar(128);not null;index:idx_jm_account_groups_id"`
	GroupIDHash  string   `gorm:"column:group_id_hash;type:varchar(64);not null;uniqueIndex:uk_jm_account_groups_id_hash"`
	Name         string   `gorm:"column:name;type:varchar(255);not null"`
	Proxy        string   `gorm:"column:proxy;type:varchar(1024);not null;default:''"`
	ProxyGroupID string   `gorm:"column:proxy_group_id;type:varchar(128);not null;default:''"`
	Enabled      bool     `gorm:"column:enabled;not null"`
	Notes        JSONText `gorm:"column:notes;not null"`
	ExtraJSON    JSONText `gorm:"column:extra_json;not null"`
	Version      uint64   `gorm:"column:version;not null;default:1"`
	CreatedAtMs  int64    `gorm:"column:created_at_ms;not null;default:0"`
	UpdatedAtMs  int64    `gorm:"column:updated_at_ms;not null;default:0"`
}

func (AccountGroupRow) TableName() string { return TableAccountGroups }

// AuthKeyRow 持久化无角色独立应用 API Key 及其单密钥 IP/CIDR 黑白名单策略（P1-Q4）。
// 高频业务鉴权直接命中 uk_jm_auth_keys_hash 唯一索引，避免全表扫描。
type AuthKeyRow struct {
	SeqID               uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	KeyID               string   `gorm:"column:key_id;type:varchar(128);not null;uniqueIndex:uk_jm_auth_keys_id"`
	KeyHash             string   `gorm:"column:key_hash;type:varchar(64);not null;uniqueIndex:uk_jm_auth_keys_hash"`
	KeyPrefix           string   `gorm:"column:key_prefix;type:varchar(64);not null;default:''"`
	Name                string   `gorm:"column:name;type:varchar(255);not null;default:''"`
	Enabled             bool     `gorm:"column:enabled;not null;index:idx_jm_auth_keys_enabled_created,priority:1"`
	AllowedChannelsJSON JSONText `gorm:"column:allowed_channels_json;not null"`
	AllowedRoutesJSON   JSONText `gorm:"column:allowed_routes_json;not null"`
	IPAllowJSON         JSONText `gorm:"column:ip_allow_json;not null"`
	IPDenyJSON          JSONText `gorm:"column:ip_deny_json;not null"`
	ExtraJSON           JSONText `gorm:"column:extra_json;not null"`
	Version             uint64   `gorm:"column:version;not null;default:1"`
	CreatedAtMs         int64    `gorm:"column:created_at_ms;not null;default:0;index:idx_jm_auth_keys_enabled_created,priority:2"`
	UpdatedAtMs         int64    `gorm:"column:updated_at_ms;not null;default:0"`
}

func (AuthKeyRow) TableName() string { return TableAuthKeys }

// SystemPolicyRow 持久化全局访问控制策略（全局 IP 黑白名单、可信代理列表）及可跨库同步的系统策略项。
type SystemPolicyRow struct {
	PolicyKey   string   `gorm:"column:policy_key;type:varchar(64);primaryKey"`
	PayloadJSON JSONText `gorm:"column:payload_json;not null"`
	Version     uint64   `gorm:"column:version;not null;default:1"`
	UpdatedAtMs int64    `gorm:"column:updated_at_ms;not null;default:0"`
}

func (SystemPolicyRow) TableName() string { return TableSystemPolicies }

// ImageTaskRow 持久化生图/编辑任务生命周期、调用方隔离幂等、P6 自动恢复检查点与人工待核验状态。
// ScopeHash 在无幂等键时为 NULL（三库 UNIQUE 索引均允许多条 NULL），有幂等键时以 SHA-256 强制大小写敏感唯一。
type ImageTaskRow struct {
	SeqID           uint64   `gorm:"column:seq_id;primaryKey;autoIncrement;index:idx_jm_image_tasks_recovery_due,priority:3;index:idx_jm_image_tasks_created_seq,priority:2;index:idx_jm_image_tasks_status_created,priority:3;index:idx_jm_image_tasks_channel_created,priority:3"`
	TaskID          string   `gorm:"column:task_id;type:varchar(128);not null;uniqueIndex:uk_jm_image_tasks_id"`
	ScopeHash       *string  `gorm:"column:scope_hash;type:varchar(64);uniqueIndex:uk_jm_image_tasks_scope_hash"`
	ScopeKey        string   `gorm:"column:scope_key;type:varchar(512);not null;default:''"`
	CallerKind      string   `gorm:"column:caller_kind;type:varchar(32);not null;index:idx_jm_image_tasks_caller_created,priority:1"`
	CallerID        string   `gorm:"column:caller_id;type:varchar(128);not null;index:idx_jm_image_tasks_caller_created,priority:2"`
	CallerName      string   `gorm:"column:caller_name;type:varchar(255);not null;default:''"`
	IdempotencyKey  string   `gorm:"column:idempotency_key;type:varchar(255);not null;default:''"`
	Fingerprint     string   `gorm:"column:fingerprint;type:varchar(128);not null;default:''"`
	RequestID       string   `gorm:"column:request_id;type:varchar(128);not null;default:''"`
	TraceID         string   `gorm:"column:trace_id;type:varchar(128);not null;default:''"`
	Operation       string   `gorm:"column:operation;type:varchar(32);not null;default:''"`
	ChannelID       string   `gorm:"column:channel_id;type:varchar(32);not null;default:'';index:idx_jm_image_tasks_channel_created,priority:1"`
	LineID          string   `gorm:"column:line_id;type:varchar(32);not null;default:''"`
	Model           string   `gorm:"column:model;type:varchar(128);not null;default:''"`
	ResponseFormat  string   `gorm:"column:response_format;type:varchar(32);not null;default:''"`
	AccountID       string   `gorm:"column:account_id;type:varchar(128);not null;default:''"`
	ProxySource     string   `gorm:"column:proxy_source;type:varchar(128);not null;default:''"`
	UpstreamID      string   `gorm:"column:upstream_id;type:varchar(255);not null;default:''"`
	RequestedCount  int      `gorm:"column:requested_count;not null;default:1"`
	OutboundCount   int      `gorm:"column:outbound_count;not null;default:0"`
	SucceededCount  int      `gorm:"column:succeeded_count;not null;default:0"`
	Status          string   `gorm:"column:status;type:varchar(32);not null;index:idx_jm_image_tasks_status_updated,priority:1;index:idx_jm_image_tasks_recovery_due,priority:1;index:idx_jm_image_tasks_status_created,priority:1"`
	SavedImagesJSON JSONText `gorm:"column:saved_images_json;not null"`
	UsageRecorded   bool     `gorm:"column:usage_recorded;not null;default:false"`
	ErrorHTTPStatus int      `gorm:"column:error_http_status;not null;default:0"`
	ErrorCode       string   `gorm:"column:error_code;type:varchar(64);not null;default:''"`
	ErrorType       string   `gorm:"column:error_type;type:varchar(64);not null;default:''"`
	ErrorMessage    JSONText `gorm:"column:error_message;not null"`
	RetryAfterSecs  int      `gorm:"column:retry_after_secs;not null;default:0"`
	ElapsedMs       int64    `gorm:"column:elapsed_ms;not null;default:0"`
	RecoveryJSON    JSONText `gorm:"column:recovery_json"`
	RecoveryNextAtS int64    `gorm:"column:recovery_next_at_s;not null;default:0;index:idx_jm_image_tasks_recovery_due,priority:2"`
	Version         uint64   `gorm:"column:version;not null;default:1"`
	CreatedAtS      int64    `gorm:"column:created_at_s;not null;default:0;index:idx_jm_image_tasks_caller_created,priority:3;index:idx_jm_image_tasks_created_seq,priority:1;index:idx_jm_image_tasks_status_created,priority:2;index:idx_jm_image_tasks_channel_created,priority:2"`
	UpdatedAtS      int64    `gorm:"column:updated_at_s;not null;default:0;index:idx_jm_image_tasks_status_updated,priority:2"`
}

func (ImageTaskRow) TableName() string { return TableImageTasks }

// DedupFactRow 是 Q5 独立持久化的防重提交、实际结算与待核验事实账本：
//   - 原地覆盖恢复时，可见业务历史回退到备份时间点，但本表保留目标实例已发生的真实上游受理、
//     结算去重与待核验事实，防止恢复后同一幂等键或跨快照检查点重复出站或重复计费；
//   - 本表绝不并入可见用量统计（jm_channel_usage）。
type DedupFactRow struct {
	SeqID           uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	TaskID          string   `gorm:"column:task_id;type:varchar(128);not null;uniqueIndex:uk_jm_dedup_facts_task_id"`
	ScopeHash       *string  `gorm:"column:scope_hash;type:varchar(64);uniqueIndex:uk_jm_dedup_facts_scope_hash"`
	SettleKey       string   `gorm:"column:settle_key;type:varchar(160);not null;default:'';index:idx_jm_dedup_facts_settle"`
	CallerKind      string   `gorm:"column:caller_kind;type:varchar(32);not null;default:''"`
	CallerID        string   `gorm:"column:caller_id;type:varchar(128);not null;default:''"`
	IdempotencyKey  string   `gorm:"column:idempotency_key;type:varchar(255);not null;default:''"`
	Fingerprint     string   `gorm:"column:fingerprint;type:varchar(128);not null;default:''"`
	ChannelID       string   `gorm:"column:channel_id;type:varchar(32);not null;default:''"`
	Model           string   `gorm:"column:model;type:varchar(128);not null;default:''"`
	Operation       string   `gorm:"column:operation;type:varchar(32);not null;default:''"`
	Status          string   `gorm:"column:status;type:varchar(32);not null;default:'';index:idx_jm_dedup_facts_status"`
	UpstreamID      string   `gorm:"column:upstream_id;type:varchar(255);not null;default:''"`
	OutboundCount   int      `gorm:"column:outbound_count;not null;default:0"`
	UsageSettled    bool     `gorm:"column:usage_settled;not null;default:false"`
	SavedImagesJSON JSONText `gorm:"column:saved_images_json;not null"`
	ErrorCode       string   `gorm:"column:error_code;type:varchar(64);not null;default:''"`
	ErrorMessage    JSONText `gorm:"column:error_message;not null"`
	CreatedAtS      int64    `gorm:"column:created_at_s;not null;default:0"`
	UpdatedAtS      int64    `gorm:"column:updated_at_s;not null;default:0"`
}

func (DedupFactRow) TableName() string { return TableDedupFacts }

// ChannelUsageRow 持久化渠道用量明细与日聚合记录（以 EntryIDHash 保证大小写敏感唯一结算）。
type ChannelUsageRow struct {
	SeqID       uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	EntryID     string   `gorm:"column:entry_id;type:varchar(160);not null"`
	EntryIDHash string   `gorm:"column:entry_id_hash;type:varchar(64);not null;uniqueIndex:uk_jm_usage_entry_hash"`
	TS          float64  `gorm:"column:ts;not null;default:0;index:idx_jm_usage_ts;index:idx_jm_usage_channel_ts,priority:2;index:idx_jm_usage_account_ts,priority:2;index:idx_jm_usage_agg_ts,priority:2"`
	DayKey      string   `gorm:"column:day_key;type:varchar(16);not null;default:'';index:idx_jm_usage_day"`
	Channel     string   `gorm:"column:channel;type:varchar(32);not null;default:'';index:idx_jm_usage_channel_ts,priority:1"`
	AccountID   string   `gorm:"column:account_id;type:varchar(128);not null;default:'';index:idx_jm_usage_account_ts,priority:1"`
	APIKeyID    string   `gorm:"column:api_key_id;type:varchar(128);not null;default:'';index:idx_jm_usage_apikey_result,priority:1"`
	Action      string   `gorm:"column:action;type:varchar(64);not null;default:''"`
	Result      string   `gorm:"column:result;type:varchar(64);not null;default:'';index:idx_jm_usage_apikey_result,priority:2"`
	TraceID     string   `gorm:"column:trace_id;type:varchar(128);not null;default:'';index:idx_jm_usage_trace"`
	IsAggregate bool     `gorm:"column:is_aggregate;not null;default:false;index:idx_jm_usage_agg_ts,priority:1"`
	QuotaCost   float64  `gorm:"column:quota_cost;not null;default:0"`
	CreditsCost float64  `gorm:"column:credits_cost;not null;default:0"`
	PayloadJSON JSONText `gorm:"column:payload_json;not null"`
}

func (ChannelUsageRow) TableName() string { return TableChannelUsage }

// GalleryItemRow 持久化图库图片索引、私有归属（OwnerKeyID）、任务溯源及 P4 副本契约字段（不存图片字节）。
type GalleryItemRow struct {
	SeqID           uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	RelHash         string   `gorm:"column:rel_hash;type:varchar(64);not null;uniqueIndex:uk_jm_gallery_rel_hash"`
	Rel             string   `gorm:"column:rel;type:varchar(512);not null"`
	Filename        string   `gorm:"column:filename;type:varchar(255);not null;default:''"`
	MediaType       string   `gorm:"column:media_type;type:varchar(32);not null;default:'image'"`
	DateStr         string   `gorm:"column:date_str;type:varchar(16);not null;default:'';index:idx_jm_gallery_date_mtime,priority:1"`
	SizeBytes       int64    `gorm:"column:size_bytes;not null;default:0"`
	Width           *int     `gorm:"column:width"`
	Height          *int     `gorm:"column:height"`
	SHA256          string   `gorm:"column:sha256;type:varchar(64);not null;default:''"`
	OwnerKeyID      string   `gorm:"column:owner_key_id;type:varchar(128);not null;default:'';index:idx_jm_gallery_owner"`
	TaskID          string   `gorm:"column:task_id;type:varchar(128);not null;default:'';index:idx_jm_gallery_task,priority:1"`
	ImageIndex      int      `gorm:"column:image_index;not null;default:0;index:idx_jm_gallery_task,priority:2"`
	ChannelID       string   `gorm:"column:channel_id;type:varchar(32);not null;default:''"`
	Model           string   `gorm:"column:model;type:varchar(128);not null;default:''"`
	Operation       string   `gorm:"column:operation;type:varchar(32);not null;default:''"`
	CallID          string   `gorm:"column:call_id;type:varchar(128);not null;default:''"`
	TraceID         string   `gorm:"column:trace_id;type:varchar(128);not null;default:''"`
	StorageMode      string   `gorm:"column:storage_mode;type:varchar(32);not null;default:'local'"`
	LocalAvailable   bool     `gorm:"column:local_available;not null"`
	WebDAVAvailable  bool     `gorm:"column:webdav_available;not null;default:false;index:idx_jm_gallery_remote_retention,priority:1"`
	WebDAVNodeID     string   `gorm:"column:webdav_node_id;type:varchar(64);not null;default:'';index:idx_jm_gallery_webdav_node"`
	RemoteObjectPath string   `gorm:"column:remote_object_path;type:varchar(512);not null;default:''"`
	RemoteURL        string   `gorm:"column:remote_url;type:varchar(1024);not null;default:''"`
	StagingPath      string   `gorm:"column:staging_path;type:varchar(512);not null;default:''"`
	StagingAvailable bool     `gorm:"column:staging_available;not null;default:false"`
	FirstVerifiedAtS *int64   `gorm:"column:first_verified_at_s;index:idx_jm_gallery_first_verified;index:idx_jm_gallery_remote_retention,priority:3"`
	LocalExpired     bool     `gorm:"column:local_expired;not null;default:false"`
	RemoteExpired    bool     `gorm:"column:remote_expired;not null;default:false;index:idx_jm_gallery_remote_retention,priority:2"`
	LastSyncError    string   `gorm:"column:last_sync_error;type:varchar(512);not null;default:''"`
	Version          uint64   `gorm:"column:version;not null;default:1"`
	ReplicaStatus    string   `gorm:"column:replica_status;type:varchar(32);not null;default:'available';index:idx_jm_gallery_replica"`
	CreatedAtStr     string   `gorm:"column:created_at_str;type:varchar(64);not null;default:''"`
	MTimeS           int64    `gorm:"column:mtime_s;not null;default:0;index:idx_jm_gallery_mtime;index:idx_jm_gallery_date_mtime,priority:2"`
	ExtraJSON        JSONText `gorm:"column:extra_json;not null"`
}

func (GalleryItemRow) TableName() string { return TableGalleryItems }

// MediaSyncJobRow 持久化 P4 WebDAV 后台补传、手动历史同步与暂存清理队列（支持崩溃续办与按图去重）。
const (
	MediaSyncStatusPending            = "pending"
	MediaSyncStatusRunning            = "running"
	MediaSyncStatusCleanupStaging     = "cleanup_staging"
	MediaSyncStatusSucceeded          = "succeeded"
	MediaSyncStatusFailed             = "failed"
	MediaSyncStatusPausedNodeDisabled = "paused_node_disabled"

	MediaSyncSourceLocal   = "local"
	MediaSyncSourceStaging = "staging"
)

type MediaSyncJobRow struct {
	SeqID            uint64 `gorm:"column:seq_id;primaryKey;autoIncrement"`
	JobID            string `gorm:"column:job_id;type:varchar(128);not null;uniqueIndex:uk_jm_media_sync_job_id"`
	RelHash          string `gorm:"column:rel_hash;type:varchar(64);not null;uniqueIndex:uk_jm_media_sync_rel_hash"`
	Rel              string `gorm:"column:rel;type:varchar(512);not null"`
	NodeID           string `gorm:"column:node_id;type:varchar(64);not null;default:'';index:idx_jm_media_sync_node"`
	RemoteObjectPath string `gorm:"column:remote_object_path;type:varchar(512);not null;default:''"`
	SourceKind       string `gorm:"column:source_kind;type:varchar(32);not null;default:'local'"`
	BatchID          string `gorm:"column:batch_id;type:varchar(128);not null;default:'';index:idx_jm_media_sync_batch"`
	Status           string `gorm:"column:status;type:varchar(32);not null;default:'pending';index:idx_jm_media_sync_due,priority:1"`
	Attempts         int    `gorm:"column:attempts;not null;default:0"`
	MaxAttempts      int    `gorm:"column:max_attempts;not null;default:8"`
	NextAttemptAtS   int64  `gorm:"column:next_attempt_at_s;not null;default:0;index:idx_jm_media_sync_due,priority:2"`
	LeaseUntilS      int64  `gorm:"column:lease_until_s;not null;default:0"`
	LastError        string `gorm:"column:last_sync_error;type:varchar(512);not null;default:''"`
	Version          uint64 `gorm:"column:version;not null;default:1"`
	CreatedAtS       int64  `gorm:"column:created_at_s;not null;default:0"`
	UpdatedAtS       int64  `gorm:"column:updated_at_s;not null;default:0"`
}

func (MediaSyncJobRow) TableName() string { return TableMediaSyncJobs }

// GalleryTagRow 持久化图库图片与标签的多对多关系（RelHash + TagHash 强制大小写敏感唯一）。
type GalleryTagRow struct {
	SeqID       uint64 `gorm:"column:seq_id;primaryKey;autoIncrement"`
	RelHash     string `gorm:"column:rel_hash;type:varchar(64);not null;uniqueIndex:uk_jm_gallery_tag_pair,priority:1"`
	Rel         string `gorm:"column:rel;type:varchar(512);not null"`
	TagHash     string `gorm:"column:tag_hash;type:varchar(64);not null;uniqueIndex:uk_jm_gallery_tag_pair,priority:2;index:idx_jm_gallery_tag_hash"`
	Tag         string `gorm:"column:tag;type:varchar(128);not null"`
	CreatedAtMs int64  `gorm:"column:created_at_ms;not null;default:0"`
}

func (GalleryTagRow) TableName() string { return TableGalleryTags }

// CallLogRow 持久化 Q6 异步批量写入的脱敏普通调用日志（不作为结算或恢复依据）。
type CallLogRow struct {
	SeqID          uint64   `gorm:"column:seq_id;primaryKey;autoIncrement"`
	LogID          string   `gorm:"column:log_id;type:varchar(128);not null"`
	LogIDHash      string   `gorm:"column:log_id_hash;type:varchar(64);not null;uniqueIndex:uk_jm_call_logs_id_hash"`
	LogType        string   `gorm:"column:log_type;type:varchar(32);not null;default:'call';index:idx_jm_call_logs_date_type,priority:2"`
	TimeStr        string   `gorm:"column:time_str;type:varchar(32);not null;default:''"`
	DateStr        string   `gorm:"column:date_str;type:varchar(16);not null;default:'';index:idx_jm_call_logs_date_type,priority:1"`
	CreatedAtMs    int64    `gorm:"column:created_at_ms;not null;default:0;index:idx_jm_call_logs_created;index:idx_jm_call_logs_status_created,priority:2;index:idx_jm_call_logs_endpoint_created,priority:2"`
	StatusCode     int      `gorm:"column:status_code;not null;default:0"`
	StatusBucket   string   `gorm:"column:status_bucket;type:varchar(32);not null;default:'';index:idx_jm_call_logs_status_created,priority:1"`
	Endpoint       string   `gorm:"column:endpoint;type:varchar(128);not null;default:'';index:idx_jm_call_logs_endpoint_created,priority:1"`
	Model          string   `gorm:"column:model;type:varchar(128);not null;default:''"`
	ChannelID      string   `gorm:"column:channel_id;type:varchar(32);not null;default:''"`
	AccountID      string   `gorm:"column:account_id;type:varchar(128);not null;default:''"`
	ConversationID string   `gorm:"column:conversation_id;type:varchar(128);not null;default:''"`
	TraceID        string   `gorm:"column:trace_id;type:varchar(128);not null;default:'';index:idx_jm_call_logs_trace"`
	Summary        string   `gorm:"column:summary;type:varchar(512);not null;default:''"`
	DetailJSON     JSONText `gorm:"column:detail_json;not null"`
}

func (CallLogRow) TableName() string { return TableCallLogs }

// RestoreStateRow 持久化 Q4 原地覆盖恢复的阶段状态机（固定主键 id=1），协调数据库、文件与配置切换。
const (
	RestoreStateIdle           = "idle"
	RestoreStateMaintenance    = "maintenance"
	RestoreStateRestoring      = "restoring"
	RestoreStateVerifying      = "verifying"
	RestoreStateRollbackFailed = "rollback_failed"

	restoreStateRowID = 1
)

type RestoreStateRow struct {
	ID                 uint     `gorm:"column:id;primaryKey;autoIncrement:false"`
	RestoreID          string   `gorm:"column:restore_id;type:varchar(128);not null;default:''"`
	State              string   `gorm:"column:state;type:varchar(32);not null;default:'idle'"`
	ArchiveSHA256      string   `gorm:"column:archive_sha256;type:varchar(64);not null;default:''"`
	SafetySnapshotPath string   `gorm:"column:safety_snapshot_path;type:varchar(1024);not null;default:''"`
	ErrorMessage       JSONText `gorm:"column:error_message;not null"`
	ConsoleGeneration  uint64   `gorm:"column:console_generation;not null;default:1"`
	StartedAtMs        int64    `gorm:"column:started_at_ms;not null;default:0"`
	UpdatedAtMs        int64    `gorm:"column:updated_at_ms;not null;default:0"`
}

func (RestoreStateRow) TableName() string { return TableRestoreState }

// 派生调用统计表粒度、状态常量与单例控制行主键（Schema v5）。
const (
	CallStatsGranularityHour   = "hour"
	CallStatsGranularityMinute = "minute"

	CallStatsStatusReady       = "ready"
	CallStatsStatusBuilding    = "building"
	CallStatsStatusLagging     = "lagging"
	CallStatsStatusInvalidated = "invalidated"

	CallStatsStateRowID = 1
)

// CallStatRow 持久化按代次、粒度（hour/minute）、UTC 起始分钟与规范维度哈希聚合的可重建调用统计桶（Schema v5）。
// 仅保存聚合计数与有效耗时累加器，绝不存日志明细、凭据、账号、追踪 ID 或提示词；
// 严禁在 bool 列使用 default:true，字符串维度唯一定位统一走 64 位小写 SHA-256 哈希 DimKeyHash 免疫 MySQL 大小写折叠。
type CallStatRow struct {
	SeqID          uint64 `gorm:"column:seq_id;primaryKey;autoIncrement"`
	Generation     uint64 `gorm:"column:generation;not null;uniqueIndex:uk_jm_call_stats_dim,priority:1;index:idx_jm_call_stats_read,priority:1"`
	Granularity    string `gorm:"column:granularity;type:varchar(16);not null;uniqueIndex:uk_jm_call_stats_dim,priority:2;index:idx_jm_call_stats_read,priority:2"`
	BucketStartMin int64  `gorm:"column:bucket_start_min;not null;uniqueIndex:uk_jm_call_stats_dim,priority:3;index:idx_jm_call_stats_read,priority:3"`
	DimKeyHash     string `gorm:"column:dim_key_hash;type:varchar(64);not null;uniqueIndex:uk_jm_call_stats_dim,priority:4"`
	ChannelPresent bool   `gorm:"column:channel_present;not null"`
	ChannelID      string `gorm:"column:channel_id;type:varchar(64);not null;default:''"`
	ModelPresent   bool   `gorm:"column:model_present;not null"`
	Model          string `gorm:"column:model;type:varchar(128);not null;default:''"`
	TotalCount     int64  `gorm:"column:total_count;not null;default:0"`
	SuccessCount   int64  `gorm:"column:success_count;not null;default:0"`
	FailedCount    int64  `gorm:"column:failed_count;not null;default:0"`
	LimitedCount   int64  `gorm:"column:limited_count;not null;default:0"`
	UnknownCount   int64  `gorm:"column:unknown_count;not null;default:0"`
	DurationSumMs  int64  `gorm:"column:duration_sum_ms;not null;default:0"`
	DurationCount  int64  `gorm:"column:duration_count;not null;default:0"`
	UpdatedAtMs    int64  `gorm:"column:updated_at_ms;not null;default:0"`
}

func (CallStatRow) TableName() string { return TableCallStats }

// CallStatsStateRow 是派生调用统计的单例控制记录（固定主键 id=1），追踪当前代次、修订号、
// 历史回填与增量游标、统计截止点及分钟桶保留边界；严禁在 bool 列使用 default:true。
type CallStatsStateRow struct {
	ID                 uint   `gorm:"column:id;primaryKey;autoIncrement:false"`
	Generation         uint64 `gorm:"column:generation;not null;default:1"`
	Revision           uint64 `gorm:"column:revision;not null;default:1"`
	Status             string `gorm:"column:status;type:varchar(24);not null;default:'building'"`
	BoundarySeqID      uint64 `gorm:"column:boundary_seq_id;not null;default:0"`
	BackfillCursor     uint64 `gorm:"column:backfill_cursor;not null;default:0"`
	BackfillDone       bool   `gorm:"column:backfill_done;not null"`
	LiveCursor         uint64 `gorm:"column:live_cursor;not null;default:0"`
	WatermarkMs        int64  `gorm:"column:watermark_ms;not null;default:0"`
	MinuteRetentionMin int64  `gorm:"column:minute_retention_min;not null;default:0"`
	LastSuccessAtMs    int64  `gorm:"column:last_success_at_ms;not null;default:0"`
	LastError          string `gorm:"column:last_error;type:varchar(512);not null;default:''"`
	UpdatedAtMs        int64  `gorm:"column:updated_at_ms;not null;default:0"`
}

func (CallStatsStateRow) TableName() string { return TableCallStatsState }

// AdminOperationRow 持久化实例本地控制台的同步管理操作与异步并行批次头记录（Schema v6）。
// 仅保存在实例本地旁表（不进入 jovemage-v3 逻辑备份归档），通过 InstanceGeneration 隔离恢复前后历史；
// 严禁在 bool 列使用 default:true，幂等键哈希 IdempotencyKeyHash 允许多个 NULL 并在非 NULL 时严格唯一。
type AdminOperationRow struct {
	SeqID              uint64   `gorm:"column:seq_id;primaryKey;autoIncrement;index:idx_jm_admin_ops_gen_created,priority:3;index:idx_jm_admin_ops_mod_status_created,priority:4;index:idx_jm_admin_ops_target_created,priority:4;index:idx_jm_admin_ops_status_updated,priority:3"`
	OperationID        string   `gorm:"column:operation_id;type:varchar(64);not null;uniqueIndex:uk_jm_admin_ops_id"`
	InstanceGeneration uint64   `gorm:"column:instance_generation;not null;default:1;index:idx_jm_admin_ops_gen_created,priority:1"`
	Module             string   `gorm:"column:module;type:varchar(32);not null;default:'';index:idx_jm_admin_ops_mod_status_created,priority:1"`
	Action             string   `gorm:"column:action;type:varchar(64);not null;default:''"`
	Kind               string   `gorm:"column:kind;type:varchar(16);not null;default:'sync'"`
	Status             string   `gorm:"column:status;type:varchar(32);not null;default:'';index:idx_jm_admin_ops_mod_status_created,priority:2;index:idx_jm_admin_ops_status_updated,priority:1"`
	ActorType          string   `gorm:"column:actor_type;type:varchar(32);not null;default:'admin'"`
	ActorID            string   `gorm:"column:actor_id;type:varchar(64);not null;default:''"`
	SourceIP           string   `gorm:"column:source_ip;type:varchar(64);not null;default:''"`
	TargetType         string   `gorm:"column:target_type;type:varchar(32);not null;default:'';index:idx_jm_admin_ops_target_created,priority:1"`
	TargetID           string   `gorm:"column:target_id;type:varchar(128);not null;default:'';index:idx_jm_admin_ops_target_created,priority:2"`
	TargetLabel        string   `gorm:"column:target_label;type:varchar(255);not null;default:''"`
	ScopeKind          string   `gorm:"column:scope_kind;type:varchar(16);not null;default:'single'"`
	ScopeDigest        string   `gorm:"column:scope_digest;type:varchar(64);not null;default:''"`
	ScopeJSON          JSONText `gorm:"column:scope_json;not null"`
	IdempotencyKeyHash *string  `gorm:"column:idempotency_key_hash;type:varchar(64);uniqueIndex:uk_jm_admin_ops_idem"`
	RequestFingerprint string   `gorm:"column:request_fingerprint;type:varchar(64);not null;default:''"`
	Revision           uint64   `gorm:"column:revision;not null;default:1"`
	CanCancel          bool     `gorm:"column:can_cancel;not null"`
	CancelRequested    bool     `gorm:"column:cancel_requested;not null"`
	TotalCount         int      `gorm:"column:total_count;not null;default:0"`
	QueuedCount        int      `gorm:"column:queued_count;not null;default:0"`
	RunningCount       int      `gorm:"column:running_count;not null;default:0"`
	SucceededCount     int      `gorm:"column:succeeded_count;not null;default:0"`
	SkippedCount       int      `gorm:"column:skipped_count;not null;default:0"`
	FailedCount        int      `gorm:"column:failed_count;not null;default:0"`
	CancelledCount     int      `gorm:"column:cancelled_count;not null;default:0"`
	UnknownCount       int      `gorm:"column:unknown_count;not null;default:0"`
	ReasonCode         string   `gorm:"column:reason_code;type:varchar(64);not null;default:''"`
	Summary            string   `gorm:"column:summary;type:varchar(512);not null;default:''"`
	DiffJSON           JSONText `gorm:"column:diff_json;not null"`
	CreatedAtMs        int64    `gorm:"column:created_at_ms;not null;default:0;index:idx_jm_admin_ops_gen_created,priority:2;index:idx_jm_admin_ops_mod_status_created,priority:3;index:idx_jm_admin_ops_target_created,priority:3"`
	StartedAtMs        int64    `gorm:"column:started_at_ms;not null;default:0"`
	UpdatedAtMs        int64    `gorm:"column:updated_at_ms;not null;default:0;index:idx_jm_admin_ops_status_updated,priority:2"`
	FinishedAtMs       int64    `gorm:"column:finished_at_ms;not null;default:0"`
}

func (AdminOperationRow) TableName() string { return TableAdminOperations }

// AdminOperationItemRow 持久化异步批量管理操作的逐目标冻结明细与结果槽（Schema v6）。
// 使用 (operation_id, target_id_hash) 唯一索引免疫 MySQL 默认大小写折叠，保证每个目标仅占一个结果槽。
type AdminOperationItemRow struct {
	SeqID        uint64   `gorm:"column:seq_id;primaryKey;autoIncrement;index:idx_jm_admin_op_items_op_seq,priority:3;index:idx_jm_admin_op_items_op_status,priority:4"`
	OperationID  string   `gorm:"column:operation_id;type:varchar(64);not null;uniqueIndex:uk_jm_admin_op_items_op_target,priority:1;index:idx_jm_admin_op_items_op_seq,priority:1;index:idx_jm_admin_op_items_op_status,priority:1"`
	TargetIndex  int      `gorm:"column:target_index;not null;default:0;index:idx_jm_admin_op_items_op_seq,priority:2;index:idx_jm_admin_op_items_op_status,priority:3"`
	TargetType   string   `gorm:"column:target_type;type:varchar(32);not null;default:''"`
	TargetID     string   `gorm:"column:target_id;type:varchar(128);not null;default:''"`
	TargetIDHash string   `gorm:"column:target_id_hash;type:varchar(64);not null;uniqueIndex:uk_jm_admin_op_items_op_target,priority:2"`
	TargetLabel  string   `gorm:"column:target_label;type:varchar(255);not null;default:''"`
	Status       string   `gorm:"column:status;type:varchar(24);not null;default:'queued';index:idx_jm_admin_op_items_op_status,priority:2"`
	ReasonCode   string   `gorm:"column:reason_code;type:varchar(64);not null;default:''"`
	ErrorMessage string   `gorm:"column:error_message;type:varchar(512);not null;default:''"`
	AttemptCount int      `gorm:"column:attempt_count;not null;default:0"`
	ResultJSON   JSONText `gorm:"column:result_json;not null"`
	StartedAtMs  int64    `gorm:"column:started_at_ms;not null;default:0"`
	FinishedAtMs int64    `gorm:"column:finished_at_ms;not null;default:0"`
	UpdatedAtMs  int64    `gorm:"column:updated_at_ms;not null;default:0"`
}

func (AdminOperationItemRow) TableName() string { return TableAdminOperationItems }

// AdminOperationEventRow 持久化管理操作的有界阶段与状态变更事件流（Schema v6）。
type AdminOperationEventRow struct {
	SeqID       uint64   `gorm:"column:seq_id;primaryKey;autoIncrement;index:idx_jm_admin_op_events_op_seq,priority:2"`
	OperationID string   `gorm:"column:operation_id;type:varchar(64);not null;index:idx_jm_admin_op_events_op_seq,priority:1"`
	Level       string   `gorm:"column:level;type:varchar(16);not null;default:'info'"`
	EventType   string   `gorm:"column:event_type;type:varchar(32);not null;default:''"`
	Message     string   `gorm:"column:message;type:varchar(512);not null;default:''"`
	MetaJSON    JSONText `gorm:"column:meta_json;not null"`
	CreatedAtMs int64    `gorm:"column:created_at_ms;not null;default:0"`
}

func (AdminOperationEventRow) TableName() string { return TableAdminOperationEvents }

// CallRecordRow 持久化实例本地控制台的对外 `/v1` 请求级读模型与有界脱敏快照（Schema v6）。
// 严禁在 bool 列使用 default:true，并通过 InstanceGeneration 隔离恢复前后历史，不进入逻辑备份归档。
type CallRecordRow struct {
	SeqID              uint64   `gorm:"column:seq_id;primaryKey;autoIncrement;index:idx_jm_call_records_gen_started,priority:3;index:idx_jm_call_records_status_started,priority:3;index:idx_jm_call_records_key_started,priority:3;index:idx_jm_call_records_acct_started,priority:3;index:idx_jm_call_records_channel_started,priority:4;index:idx_jm_call_records_model_started,priority:3;index:idx_jm_call_records_task,priority:2;index:idx_jm_call_records_trace,priority:2;index:idx_jm_call_records_req,priority:2"`
	CallID             string   `gorm:"column:call_id;type:varchar(64);not null;uniqueIndex:uk_jm_call_records_id"`
	InstanceGeneration uint64   `gorm:"column:instance_generation;not null;default:1;index:idx_jm_call_records_gen_started,priority:1"`
	RequestID          string   `gorm:"column:request_id;type:varchar(128);not null;default:'';index:idx_jm_call_records_req,priority:1"`
	TraceID            string   `gorm:"column:trace_id;type:varchar(128);not null;default:'';index:idx_jm_call_records_trace,priority:1"`
	Endpoint           string   `gorm:"column:endpoint;type:varchar(64);not null;default:''"`
	Method             string   `gorm:"column:method;type:varchar(16);not null;default:''"`
	Operation          string   `gorm:"column:operation;type:varchar(32);not null;default:''"`
	CallerKind         string   `gorm:"column:caller_kind;type:varchar(32);not null;default:''"`
	APIKeyID           string   `gorm:"column:api_key_id;type:varchar(128);not null;default:'';index:idx_jm_call_records_key_started,priority:1"`
	APIKeyName         string   `gorm:"column:api_key_name;type:varchar(255);not null;default:''"`
	ChannelID          string   `gorm:"column:channel_id;type:varchar(32);not null;default:'';index:idx_jm_call_records_channel_started,priority:1"`
	LineID             string   `gorm:"column:line_id;type:varchar(32);not null;default:'';index:idx_jm_call_records_channel_started,priority:2"`
	Model              string   `gorm:"column:model;type:varchar(128);not null;default:'';index:idx_jm_call_records_model_started,priority:1"`
	AccountID          string   `gorm:"column:account_id;type:varchar(128);not null;default:'';index:idx_jm_call_records_acct_started,priority:1"`
	AccountLabel       string   `gorm:"column:account_label;type:varchar(255);not null;default:''"`
	TaskID             string   `gorm:"column:task_id;type:varchar(128);not null;default:'';index:idx_jm_call_records_task,priority:1"`
	IdempotencyOutcome string   `gorm:"column:idempotency_outcome;type:varchar(32);not null;default:'none'"`
	HTTPStatus         int      `gorm:"column:http_status;not null;default:0"`
	FinalStatus        string   `gorm:"column:final_status;type:varchar(32);not null;default:'';index:idx_jm_call_records_status_started,priority:1"`
	ErrorCode          string   `gorm:"column:error_code;type:varchar(64);not null;default:''"`
	ErrorStage         string   `gorm:"column:error_stage;type:varchar(32);not null;default:''"`
	Summary            string   `gorm:"column:summary;type:varchar(512);not null;default:''"`
	StartedAtMs        int64    `gorm:"column:started_at_ms;not null;default:0;index:idx_jm_call_records_gen_started,priority:2;index:idx_jm_call_records_status_started,priority:2;index:idx_jm_call_records_key_started,priority:2;index:idx_jm_call_records_acct_started,priority:2;index:idx_jm_call_records_channel_started,priority:3;index:idx_jm_call_records_model_started,priority:2"`
	EndedAtMs          int64    `gorm:"column:ended_at_ms;not null;default:0"`
	DurationMs         int64    `gorm:"column:duration_ms;not null;default:0"`
	RequestedCount     int      `gorm:"column:requested_count;not null;default:0"`
	SucceededCount     int      `gorm:"column:succeeded_count;not null;default:0"`
	OutboundAttempts   int      `gorm:"column:outbound_attempts;not null;default:0"`
	HasImages          bool     `gorm:"column:has_images;not null"`
	StagesTruncated    bool     `gorm:"column:stages_truncated;not null"`
	SnapshotTruncated  bool     `gorm:"column:snapshot_truncated;not null"`
	DetailJSON         JSONText `gorm:"column:detail_json;not null"`
}

func (CallRecordRow) TableName() string { return TableCallRecords }

// schemaModelSpec 描述单张业务表的模型、演进期显式增量列与必需索引，供显式有序迁移与结构核验使用。
type schemaModelSpec struct {
	TableName       string
	Model           any
	AdditiveColumns []string
	Indexes         []string
}

// businessSchemaSpecs 按显式有序依赖列出 P3 全部 12 张业务表及必需索引名。
func businessSchemaSpecs() []schemaModelSpec {
	return []schemaModelSpec{
		{
			TableName: TableDomainMeta,
			Model:     &DomainMetaRow{},
		},
		{
			TableName: TableAccounts,
			Model:     &AccountRow{},
			Indexes: []string{
				"idx_jm_accounts_id",
				"uk_jm_accounts_id_hash",
				"idx_jm_accounts_token_hash",
				"idx_jm_accounts_channel_status",
				"idx_jm_accounts_group",
				"idx_jm_accounts_updated",
			},
		},
		{
			TableName: TableAccountGroups,
			Model:     &AccountGroupRow{},
			Indexes: []string{
				"idx_jm_account_groups_id",
				"uk_jm_account_groups_id_hash",
			},
		},
		{
			TableName: TableAuthKeys,
			Model:     &AuthKeyRow{},
			Indexes: []string{
				"uk_jm_auth_keys_id",
				"uk_jm_auth_keys_hash",
				"idx_jm_auth_keys_enabled_created",
			},
		},
		{
			TableName: TableSystemPolicies,
			Model:     &SystemPolicyRow{},
		},
		{
			TableName: TableImageTasks,
			Model:     &ImageTaskRow{},
			AdditiveColumns: []string{
				"RecoveryJSON",
				"RecoveryNextAtS",
			},
			Indexes: []string{
				"uk_jm_image_tasks_id",
				"uk_jm_image_tasks_scope_hash",
				"idx_jm_image_tasks_status_updated",
				"idx_jm_image_tasks_caller_created",
				"idx_jm_image_tasks_recovery_due",
				"idx_jm_image_tasks_created_seq",
				"idx_jm_image_tasks_status_created",
				"idx_jm_image_tasks_channel_created",
			},
		},
		{
			TableName: TableDedupFacts,
			Model:     &DedupFactRow{},
			Indexes: []string{
				"uk_jm_dedup_facts_task_id",
				"uk_jm_dedup_facts_scope_hash",
				"idx_jm_dedup_facts_settle",
				"idx_jm_dedup_facts_status",
			},
		},
		{
			TableName: TableChannelUsage,
			Model:     &ChannelUsageRow{},
			Indexes: []string{
				"uk_jm_usage_entry_hash",
				"idx_jm_usage_ts",
				"idx_jm_usage_day",
				"idx_jm_usage_channel_ts",
				"idx_jm_usage_account_ts",
				"idx_jm_usage_apikey_result",
				"idx_jm_usage_trace",
				"idx_jm_usage_agg_ts",
			},
		},
		{
			TableName: TableGalleryItems,
			Model:     &GalleryItemRow{},
			AdditiveColumns: []string{
				"WebDAVNodeID",
				"RemoteObjectPath",
				"StagingPath",
				"StagingAvailable",
				"FirstVerifiedAtS",
				"LocalExpired",
				"RemoteExpired",
				"LastSyncError",
				"Version",
			},
			Indexes: []string{
				"uk_jm_gallery_rel_hash",
				"idx_jm_gallery_date_mtime",
				"idx_jm_gallery_mtime",
				"idx_jm_gallery_owner",
				"idx_jm_gallery_task",
				"idx_jm_gallery_replica",
				"idx_jm_gallery_webdav_node",
				"idx_jm_gallery_first_verified",
				"idx_jm_gallery_remote_retention",
			},
		},
		{
			TableName: TableGalleryTags,
			Model:     &GalleryTagRow{},
			Indexes: []string{
				"uk_jm_gallery_tag_pair",
				"idx_jm_gallery_tag_hash",
			},
		},
		{
			TableName: TableMediaSyncJobs,
			Model:     &MediaSyncJobRow{},
			Indexes: []string{
				"uk_jm_media_sync_job_id",
				"uk_jm_media_sync_rel_hash",
				"idx_jm_media_sync_node",
				"idx_jm_media_sync_batch",
				"idx_jm_media_sync_due",
			},
		},
		{
			TableName: TableCallLogs,
			Model:     &CallLogRow{},
			Indexes: []string{
				"uk_jm_call_logs_id_hash",
				"idx_jm_call_logs_created",
				"idx_jm_call_logs_date_type",
				"idx_jm_call_logs_status_created",
				"idx_jm_call_logs_endpoint_created",
				"idx_jm_call_logs_trace",
			},
		},
		{
			TableName: TableRestoreState,
			Model:     &RestoreStateRow{},
			AdditiveColumns: []string{
				"ConsoleGeneration",
			},
		},
	}
}

// derivedSchemaSpecs 按显式顺序列出 Schema v5 可重建派生统计表及必需索引名（不进入逻辑备份归档）。
func derivedSchemaSpecs() []schemaModelSpec {
	return []schemaModelSpec{
		{
			TableName: TableCallStats,
			Model:     &CallStatRow{},
			Indexes: []string{
				"uk_jm_call_stats_dim",
				"idx_jm_call_stats_read",
			},
		},
		{
			TableName: TableCallStatsState,
			Model:     &CallStatsStateRow{},
		},
	}
}

// consoleLocalSchemaSpecs 按显式顺序列出 Schema v6 实例本地控制台旁表及必需索引名（不进入逻辑备份归档）。
func consoleLocalSchemaSpecs() []schemaModelSpec {
	return []schemaModelSpec{
		{
			TableName: TableAdminOperations,
			Model:     &AdminOperationRow{},
			Indexes: []string{
				"uk_jm_admin_ops_id",
				"uk_jm_admin_ops_idem",
				"idx_jm_admin_ops_gen_created",
				"idx_jm_admin_ops_mod_status_created",
				"idx_jm_admin_ops_target_created",
				"idx_jm_admin_ops_status_updated",
			},
		},
		{
			TableName: TableAdminOperationItems,
			Model:     &AdminOperationItemRow{},
			Indexes: []string{
				"uk_jm_admin_op_items_op_target",
				"idx_jm_admin_op_items_op_seq",
				"idx_jm_admin_op_items_op_status",
			},
		},
		{
			TableName: TableAdminOperationEvents,
			Model:     &AdminOperationEventRow{},
			Indexes: []string{
				"idx_jm_admin_op_events_op_seq",
			},
		},
		{
			TableName: TableCallRecords,
			Model:     &CallRecordRow{},
			Indexes: []string{
				"uk_jm_call_records_id",
				"idx_jm_call_records_gen_started",
				"idx_jm_call_records_status_started",
				"idx_jm_call_records_key_started",
				"idx_jm_call_records_acct_started",
				"idx_jm_call_records_channel_started",
				"idx_jm_call_records_model_started",
				"idx_jm_call_records_task",
				"idx_jm_call_records_trace",
				"idx_jm_call_records_req",
			},
		},
	}
}

// managedSchemaSpecs 返回除 jovemage_install_meta 外的全部物理受管表模型（核心业务/恢复表 + 可重建派生统计表 + 实例本地控制台旁表）。
func managedSchemaSpecs() []schemaModelSpec {
	biz := businessSchemaSpecs()
	derived := derivedSchemaSpecs()
	consoleLocal := consoleLocalSchemaSpecs()
	out := make([]schemaModelSpec, 0, len(biz)+len(derived)+len(consoleLocal))
	out = append(out, biz...)
	out = append(out, derived...)
	out = append(out, consoleLocal...)
	return out
}

// KnownBusinessTableNames 返回核心业务与恢复状态表名（不含 jovemage_install_meta、可重建派生统计表及实例本地控制台旁表）。
func KnownBusinessTableNames() []string {
	specs := businessSchemaSpecs()
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.TableName)
	}
	return out
}

// KnownDerivedTableNames 返回可重建派生统计表名（jm_call_stats、jm_call_stats_state），与业务归档表及控制台旁表严格分离。
func KnownDerivedTableNames() []string {
	specs := derivedSchemaSpecs()
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.TableName)
	}
	return out
}

// KnownConsoleLocalTableNames 返回 Schema v6 实例本地控制台旁表名（与业务归档表、可重建派生统计表严格分离）。
func KnownConsoleLocalTableNames() []string {
	specs := consoleLocalSchemaSpecs()
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.TableName)
	}
	return out
}

// KnownSchemaTableNames 返回包括安装元数据表、核心业务/恢复表、可重建派生统计表与实例本地控制台旁表在内的全部物理受管表名。
func KnownSchemaTableNames() []string {
	biz := KnownBusinessTableNames()
	derived := KnownDerivedTableNames()
	consoleLocal := KnownConsoleLocalTableNames()
	out := make([]string, 0, len(biz)+len(derived)+len(consoleLocal)+1)
	out = append(out, InstallMetaTableName)
	out = append(out, biz...)
	out = append(out, derived...)
	out = append(out, consoleLocal...)
	return out
}
