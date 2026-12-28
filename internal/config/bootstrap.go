package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	// InstanceIDKey 是持久化在 config.json 顶层的实例唯一标识键。
	InstanceIDKey = "instance_id"
	// InstallStateKey 是持久化在 config.json 顶层的安装状态键（installing / installed）。
	InstallStateKey = "install_state"
	// StorageConfigKey 是持久化在 config.json 顶层的数据库配置段键。
	StorageConfigKey = "storage"

	InstallStateInstalling = "installing"
	InstallStateInstalled  = "installed"

	// ConfigFilePerm 是包含敏感凭据（管理员密码哈希、外部数据库凭据）时的受限文件权限。
	ConfigFilePerm os.FileMode = 0o600
)

var (
	// ErrCorruptConfig 表示主配置文件与 .bak 均存在但无法解析为合法 JSON 对象。
	ErrCorruptConfig = errors.New("config: configuration file is corrupt")
	// ErrInvalidInstallState 表示配置中的安装元数据（install_state / instance_id）损坏或冲突。
	ErrInvalidInstallState = errors.New("config: invalid installation state in configuration")
	// ErrInvalidBootstrapCredential 表示管理员密码或哈希格式非法（绝不回退为未安装）。
	ErrInvalidBootstrapCredential = errors.New("config: invalid admin credential")
)

// BootstrapInspection 是只读引导预检结果：在不放宽正常 config.Load 密码校验的前提下，
// 帮助组合根判断当前实例属于“已安装”、“安装中断可续办”还是“全新待安装”。
type BootstrapInspection struct {
	Path             string
	Exists           bool
	UsedBak          bool
	Raw              map[string]any
	InstanceID       string
	InstallState     string
	HasAdminHash     bool
	AdminHash        string
	HasLegacyAuthKey bool
	HasEnvAdmin      bool
	EnvAdminKey      string
	StorageRaw       map[string]any
}

// InspectBootstrap 只读检查目标配置文件与引导环境变量：
//   - 若配置文件不存在（含 .bak 均不存在）：Exists=false，仍校验环境变量管理员凭据格式；
//   - 若配置文件为目录、JSON 损坏、含旧版禁止字段或已删除渠道、含畸形哈希或非法 install_state：
//     立即返回错误，拒绝静默回退为全新安装。
func InspectBootstrap(path string, env EnvLookup) (BootstrapInspection, error) {
	if env == nil {
		env = os.LookupEnv
	}
	resolved := strings.TrimSpace(path)
	if resolved == "" {
		if value, ok := env(ConfigPathEnv); ok {
			resolved = strings.TrimSpace(value)
		}
	}
	if resolved == "" {
		resolved = DefaultConfigFile
	}

	out := BootstrapInspection{
		Path: resolved,
		Raw:  map[string]any{},
	}

	// 检查配置文件及 .bak 存在性与完整性（存在但损坏必须 fail-closed，不得当成空白全新安装）。
	primaryInfo, primaryStatErr := os.Stat(resolved)
	if primaryStatErr == nil && primaryInfo.IsDir() {
		return BootstrapInspection{}, fmt.Errorf("%w: %s is a directory", ErrCorruptConfig, resolved)
	}
	if primaryStatErr != nil && !errors.Is(primaryStatErr, os.ErrNotExist) {
		return BootstrapInspection{}, fmt.Errorf("%w: %v", ErrCorruptConfig, primaryStatErr)
	}
	bakPath := jsonio.BackupPath(resolved)
	bakInfo, bakStatErr := os.Stat(bakPath)
	if bakStatErr == nil && bakInfo.IsDir() {
		return BootstrapInspection{}, fmt.Errorf("%w: %s is a directory", ErrCorruptConfig, bakPath)
	}
	if bakStatErr != nil && !errors.Is(bakStatErr, os.ErrNotExist) {
		return BootstrapInspection{}, fmt.Errorf("%w: %v", ErrCorruptConfig, bakStatErr)
	}

	hasPrimary := primaryStatErr == nil
	hasBak := bakStatErr == nil
	if hasPrimary || hasBak {
		raw, usedBak, readErr := readStrictBootstrapJSONObject(resolved)
		if readErr != nil {
			return BootstrapInspection{}, fmt.Errorf("%w: %v", ErrCorruptConfig, readErr)
		}
		out.Exists = true
		out.UsedBak = usedBak
		out.Raw = cloneMap(raw)
		if out.Raw == nil {
			out.Raw = map[string]any{}
		}
	}

	if legacyKeys := detectLegacyConfigKeys(out.Raw); len(legacyKeys) > 0 {
		return BootstrapInspection{}, &LegacyConfigError{Keys: legacyKeys}
	}
	if deleted := detectDeletedChannelKeys(out.Raw); len(deleted) > 0 {
		return BootstrapInspection{}, &LegacyConfigError{Keys: deleted}
	}

	// 校验 config 中的安装状态字段。
	if rawInst, exists := out.Raw[InstanceIDKey]; exists && rawInst != nil {
		s, ok := rawInst.(string)
		if !ok {
			return BootstrapInspection{}, fmt.Errorf("%w: %s must be a string", ErrInvalidInstallState, InstanceIDKey)
		}
		out.InstanceID = strings.TrimSpace(s)
	}
	if rawState, exists := out.Raw[InstallStateKey]; exists && rawState != nil {
		s, ok := rawState.(string)
		if !ok {
			return BootstrapInspection{}, fmt.Errorf("%w: %s must be a string", ErrInvalidInstallState, InstallStateKey)
		}
		out.InstallState = strings.ToLower(strings.TrimSpace(s))
		switch out.InstallState {
		case "", InstallStateInstalling, InstallStateInstalled:
		default:
			return BootstrapInspection{}, fmt.Errorf("%w: unsupported %s %q", ErrInvalidInstallState, InstallStateKey, out.InstallState)
		}
	}
	if out.InstallState != "" && out.InstanceID == "" {
		return BootstrapInspection{}, fmt.Errorf("%w: %s is set without %s", ErrInvalidInstallState, InstallStateKey, InstanceIDKey)
	}
	if out.InstanceID != "" && out.InstallState == "" {
		return BootstrapInspection{}, fmt.Errorf("%w: %s is set without %s", ErrInvalidInstallState, InstanceIDKey, InstallStateKey)
	}

	// 校验磁盘中的管理员凭据格式（畸形哈希或非字符串一律阻断）。
	if rawHashVal, exists := out.Raw[AdminPasswordHashKey]; exists && rawHashVal != nil {
		hashStr, isStr := rawHashVal.(string)
		if !isStr {
			return BootstrapInspection{}, fmt.Errorf("%w: %s must be a string", ErrInvalidBootstrapCredential, AdminPasswordHashKey)
		}
		trimmed := strings.TrimSpace(hashStr)
		if trimmed != "" {
			if !IsAdminPasswordHash(trimmed) {
				return BootstrapInspection{}, fmt.Errorf("%w: malformed PBKDF2 hash in %s", ErrInvalidBootstrapCredential, AdminPasswordHashKey)
			}
			out.HasAdminHash = true
			out.AdminHash = trimmed
		}
	}
	if rawAuthKey, exists := out.Raw["auth-key"]; exists && rawAuthKey != nil {
		keyStr, isStr := rawAuthKey.(string)
		if !isStr {
			return BootstrapInspection{}, fmt.Errorf("%w: auth-key must be a string", ErrInvalidBootstrapCredential)
		}
		trimmed := strings.TrimSpace(keyStr)
		if trimmed != "" {
			if strings.HasPrefix(trimmed, pbkdf2Prefix) && !IsAdminPasswordHash(trimmed) {
				return BootstrapInspection{}, fmt.Errorf("%w: malformed PBKDF2 hash in auth-key", ErrInvalidBootstrapCredential)
			}
			out.HasLegacyAuthKey = true
		}
	}

	// 检查环境变量管理员引导凭据（按既有严格优先级：首个存在的变量若为空白或畸形哈希则报错）。
	for _, envKey := range []string{AdminPasswordEnv, CompatAdminPasswordEnv, AuthKeyEnv} {
		if val, ok := env(envKey); ok {
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				// 已持久化磁盘哈希时，磁盘哈希权威优先；仅在尚无磁盘哈希时空白引导变量阻断启动。
				if !out.HasAdminHash {
					return BootstrapInspection{}, fmt.Errorf("%w: environment variable %s must not be blank", ErrInvalidBootstrapCredential, envKey)
				}
				break
			}
			if strings.HasPrefix(trimmed, pbkdf2Prefix) && !IsAdminPasswordHash(trimmed) {
				if !out.HasAdminHash {
					return BootstrapInspection{}, fmt.Errorf("%w: environment variable %s contains malformed PBKDF2 hash", ErrInvalidBootstrapCredential, envKey)
				}
				break
			}
			out.HasEnvAdmin = true
			out.EnvAdminKey = envKey
			break
		}
	}

	if storageRaw, exists := out.Raw[StorageConfigKey]; exists && storageRaw != nil {
		storageMap, ok := storageRaw.(map[string]any)
		if !ok {
			return BootstrapInspection{}, fmt.Errorf("%w: %s must be a JSON object", ErrCorruptConfig, StorageConfigKey)
		}
		out.StorageRaw = cloneMap(storageMap)
	}

	return out, nil
}

// ResolveBootstrapAdminHash 按“已保存 admin_password_hash > 环境变量引导密码 > 配置明文 auth-key”
// 计算首次/自动安装应持久化的 PBKDF2 哈希；绝不返回明文密码供写盘，也不允许引导密码覆盖既有哈希。
func ResolveBootstrapAdminHash(insp BootstrapInspection, env EnvLookup) (hash string, hasCredential bool, err error) {
	if insp.HasAdminHash && strings.TrimSpace(insp.AdminHash) != "" {
		return insp.AdminHash, true, nil
	}
	if env == nil {
		env = os.LookupEnv
	}
	for _, envKey := range []string{AdminPasswordEnv, CompatAdminPasswordEnv, AuthKeyEnv} {
		if val, ok := env(envKey); ok {
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return "", false, fmt.Errorf("%w: environment variable %s must not be blank", ErrInvalidBootstrapCredential, envKey)
			}
			if IsAdminPasswordHash(trimmed) {
				return trimmed, true, nil
			}
			if strings.HasPrefix(trimmed, pbkdf2Prefix) {
				return "", false, fmt.Errorf("%w: environment variable %s contains malformed PBKDF2 hash", ErrInvalidBootstrapCredential, envKey)
			}
			hashed, hashErr := HashAdminPassword(trimmed)
			if hashErr != nil {
				return "", false, hashErr
			}
			return hashed, true, nil
		}
	}
	if insp.HasLegacyAuthKey {
		legacy := strings.TrimSpace(asString(insp.Raw["auth-key"]))
		if IsAdminPasswordHash(legacy) {
			return legacy, true, nil
		}
		hashed, hashErr := HashAdminPassword(legacy)
		if hashErr != nil {
			return "", false, hashErr
		}
		return hashed, true, nil
	}
	return "", false, nil
}

// WriteBootstrapConfig 以受限权限（0o600）原子写入主配置与 .bak 副本，确保外部数据库凭据与密码哈希均受保护。
func WriteBootstrapConfig(ctx context.Context, path string, raw map[string]any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return errors.New("config: config file path is required")
	}
	if raw == nil {
		raw = map[string]any{}
	}
	if legacyKeys := detectLegacyConfigKeys(raw); len(legacyKeys) > 0 {
		return &LegacyConfigError{Keys: legacyKeys}
	}
	if dir := filepath.Dir(cleaned); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return jsonio.WriteJSON(
		ctx,
		cleaned,
		raw,
		jsonio.WithBackup(),
		jsonio.WithPerm(ConfigFilePerm),
		jsonio.WithSync(),
	)
}

func detectDeletedChannelKeys(raw map[string]any) []string {
	if len(raw) == 0 {
		return nil
	}
	var found []string
	seen := map[string]bool{}
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			found = append(found, k)
		}
	}
	for k := range raw {
		lower := strings.ToLower(strings.TrimSpace(k))
		for deleted := range deletedChannelIDs {
			if lower == deleted || strings.HasPrefix(lower, deleted+"_") {
				add(k)
				break
			}
		}
	}
	if chs := mapOf(raw["channels"]); chs != nil {
		for k := range chs {
			lower := strings.ToLower(strings.TrimSpace(k))
			if _, deleted := deletedChannelIDs[lower]; deleted {
				add("channels." + lower)
			}
		}
	}
	return found
}

// publicStorage 脱敏投影 config.json 中的 storage 配置段：
// 绝不输出 dsn、password、username、host 或文件路径，仅暴露非敏感的后端名、连接池数值与 has_dsn 标记。
func publicStorage(settings map[string]any) map[string]any {
	if settings == nil {
		return nil
	}
	out := map[string]any{
		"backend": strings.ToLower(strings.TrimSpace(asString(settings["backend"]))),
		"has_dsn": strings.TrimSpace(asString(settings["dsn"])) != "",
	}
	for _, intKey := range []string{
		"max_open_conns",
		"max_idle_conns",
		"conn_max_lifetime_secs",
		"conn_max_idle_time_secs",
	} {
		if v, ok := settings[intKey]; ok && v != nil {
			if n := asInt(v, 0); n > 0 {
				out[intKey] = n
			}
		}
	}
	return out
}

// readStrictBootstrapJSONObject 严格读取 JSON 对象（拒绝顶级 null / 数组 / 标量，主文件损坏时回退 .bak）。
func readStrictBootstrapJSONObject(path string) (map[string]any, bool, error) {
	tryRead := func(candidate string) (map[string]any, error) {
		rawBytes, err := os.ReadFile(candidate)
		if err != nil {
			return nil, err
		}
		var payload any
		if err := jsonio.Unmarshal(rawBytes, &payload); err != nil {
			return nil, err
		}
		obj, ok := payload.(map[string]any)
		if !ok || obj == nil {
			return nil, errors.New("top-level JSON value must be an object")
		}
		return obj, nil
	}
	if obj, err := tryRead(path); err == nil {
		return obj, false, nil
	} else if bakObj, bakErr := tryRead(jsonio.BackupPath(path)); bakErr == nil {
		return bakObj, true, nil
	} else {
		return nil, false, fmt.Errorf("primary: %v; backup: %v", err, bakErr)
	}
}
