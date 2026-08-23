package storage

import (
	"os"
	"strings"
)

const (
	BackendJSON     = "json"
	BackendSQLite   = "sqlite"
	BackendPostgres = "postgres"
	BackendGit      = "git"
	BackendMemory   = "memory"
	BackendEnv      = "STORAGE_BACKEND"
)

func NormalizeBackend(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", BackendJSON:
		return BackendJSON
	case BackendSQLite, "database":
		return BackendSQLite
	case BackendPostgres, "postgresql":
		return BackendPostgres
	case "mysql":
		return "mysql"
	case BackendGit:
		return BackendGit
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

func JSONCompatible(kind string) bool {
	return NormalizeBackend(kind) == BackendJSON
}

type OpenOptions struct {
	DataDir string
	Kind    string
	Env     func(string) (string, bool)
}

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
		Reason: "slice1_json_reader_only",
	}
	return unsupported, unsupported.Backend()
}

// Unsupported 明确拒绝非 json 后端：不把缺失的 data/accounts.json 当成健康空池。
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
			"message":  "Go Slice 1 only reads JSON storage; " + kind + " is not loaded as an empty JSON pool",
		},
	}
}

var _ Reader = Unsupported{}
