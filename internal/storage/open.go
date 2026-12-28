package storage

import (
	"os"
	"strings"
)

const (
	BackendJSON     = "json"
	BackendSQLite   = "sqlite"
	BackendMySQL    = "mysql"
	BackendPostgres = "postgres"
	BackendGit      = "git"
	BackendMemory   = "memory"
	BackendEnv      = "STORAGE_BACKEND"
	DSNEnv          = "STORAGE_DSN"
)

// NormalizeBackend 规范化存储后端名称。
// 留空时默认归为 sqlite（P2 正式默认后端）；历史别名 database 归为 sqlite，postgresql 归为 postgres。
func NormalizeBackend(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", BackendSQLite, "database":
		return BackendSQLite
	case BackendMySQL:
		return BackendMySQL
	case BackendPostgres, "postgresql":
		return BackendPostgres
	case BackendJSON:
		return BackendJSON
	case BackendGit:
		return BackendGit
	case BackendMemory:
		return BackendMemory
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

// IsSupportedSQLBackend 报告给定后端名是否属于本版本正式支持的三大 SQL 数据库之一。
func IsSupportedSQLBackend(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case BackendSQLite, BackendMySQL, BackendPostgres:
		return true
	default:
		return false
	}
}

// JSONCompatible 仅当显式传入 json 时返回 true（空字符串不再默认视作 json）。
func JSONCompatible(kind string) bool {
	return strings.ToLower(strings.TrimSpace(kind)) == BackendJSON
}

// BusinessReadiness 描述存储后端对业务仓储的就绪状态。
// P2 仅交付数据库基础设施与安装元数据，P3 按域逐一接入仓储并全部就绪后方可返回 true，
// 防止未接入的业务接口以空数据伪装就绪。
type BusinessReadiness interface {
	BusinessStorageReady() bool
	UnreadyDomains() []string
}

// DomainReadiness 是可选的按域就绪与维护模式观测端口（*SQLStore 实现），
// 用于 P3 渐进开放已接入域及 Q4 原地覆盖恢复期间进入维护态拦截业务写入。
type DomainReadiness interface {
	BusinessReadiness
	IsDomainReady(domain string) bool
	IsMaintenance() bool
	MaintenanceReason() string
}

type OpenOptions struct {
	DataDir string
	Kind    string
	Env     func(string) (string, bool)
}

// Open 保留给只读 JSON 单元测试或显式传入 json 夹具；生产组合根统一经 ResolveStorageConfig + OpenSQL 打开三库。
func Open(opts OpenOptions) (Reader, BackendInfo) {
	kind := strings.TrimSpace(opts.Kind)
	env := opts.Env
	if env == nil {
		env = os.LookupEnv
	}
	if kind == "" {
		if value, ok := env(BackendEnv); ok {
			kind = value
		}
	}
	kind = NormalizeBackend(kind)
	if JSONCompatible(kind) {
		reader := NewJSONReader(JSONOptions{DataDir: opts.DataDir})
		return reader, reader.Backend()
	}
	unsupported := Unsupported{
		Kind:   kind,
		Reason: "sql_open_required",
	}
	return unsupported, unsupported.Backend()
}

// Unsupported 明确拒绝未初始化或不支持的后端：绝不把缺失的 JSON 文件当成健康空池。
type Unsupported struct {
	Kind   string
	Reason string
}

func (u Unsupported) LoadAccounts() []map[string]any     { return []map[string]any{} }
func (u Unsupported) LoadAuthKeys() []map[string]any     { return []map[string]any{} }
func (u Unsupported) LoadChannelUsage() []map[string]any { return []map[string]any{} }
func (u Unsupported) QueryChannelUsage(UsageQuery) []map[string]any {
	return []map[string]any{}
}

func (u Unsupported) Backend() BackendInfo {
	kind := firstNonEmpty(u.Kind, "unknown")
	reason := u.Reason
	if reason == "" {
		reason = "unsupported_storage_backend"
	}
	return BackendInfo{
		Type:   kind,
		OK:     false,
		Status: "unsupported",
		Reason: reason,
		Details: map[string]any{
			"degraded": true,
			"message":  "storage backend " + kind + " is not available via legacy reader",
		},
	}
}

var _ Reader = Unsupported{}
