package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/version"
)

const setupOperationTimeout = 15 * time.Second

// setupManager 统一管理全新实例的网页首装与启动自动初始化（两条主路径共用同一 initializeFreshInstance）：
//   - 单进程串行执行，先获取执行权再复核状态；并发提交仅允许一次成功，其余立即返回 409；
//   - 检查失败且尚未写盘时保持待安装态，允许用户修正表单字段后重试；
//   - 成功后同进程原子热切换为正常登录/运行态，无需重启，且永久关闭首装写入口。
type setupManager struct {
	mu          sync.Mutex
	inProgress  atomic.Bool
	installed   atomic.Bool
	interrupted atomic.Bool

	dataDir       string
	configPath    string
	versionPath   string
	appVersion    string
	env           config.EnvLookup
	baseConfigRaw map[string]any
	resolved      storage.ResolvedStorageConfig

	// 仅供包内故障注入单测模拟两处落盘中断点，生产路径恒为 nil。
	testAfterInstallingPersist func() error
	testAfterDBInit            func() error

	app *App
}

func (m *setupManager) Status() httpapi.SetupStatus {
	if m == nil || m.installed.Load() {
		return httpapi.SetupStatus{
			Installed:  true,
			NeedsSetup: false,
		}
	}
	if m.interrupted.Load() {
		return httpapi.SetupStatus{
			Installed:   false,
			NeedsSetup:  false,
			Interrupted: true,
		}
	}
	return httpapi.SetupStatus{
		Installed:  false,
		NeedsSetup: true,
		Database: &httpapi.SetupDatabaseView{
			Backend:             m.resolved.Backend,
			BackendManagedByEnv: m.resolved.EnvManagedBackend,
			DSNManagedByEnv:     m.resolved.EnvManagedDSN,
			SupportedBackends:   []string{storage.BackendSQLite, storage.BackendMySQL, storage.BackendPostgres},
		},
	}
}

func (m *setupManager) Complete(ctx context.Context, req httpapi.SetupSubmitRequest) error {
	if m == nil || m.installed.Load() {
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "already_installed",
			Message: "实例已完成安装，首次安装入口已永久关闭",
		}
	}
	if m.interrupted.Load() {
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "setup_interrupted",
			Message: "首次安装在中途中断，已锁定已写入凭据禁止覆写；请重启服务自动续办或检查数据库与配置状态",
		}
	}
	if !m.inProgress.CompareAndSwap(false, true) {
		if m.installed.Load() {
			return &httpapi.SetupError{
				Status:  http.StatusConflict,
				Code:    "already_installed",
				Message: "实例已完成安装，首次安装入口已永久关闭",
			}
		}
		if m.interrupted.Load() {
			return &httpapi.SetupError{
				Status:  http.StatusConflict,
				Code:    "setup_interrupted",
				Message: "首次安装在中途中断，已锁定已写入凭据禁止覆写；请重启服务自动续办或检查数据库与配置状态",
			}
		}
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "setup_in_progress",
			Message: "已有安装提交正在执行中，请勿重复提交",
		}
	}
	defer m.inProgress.Store(false)

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.installed.Load() {
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "already_installed",
			Message: "实例已完成安装，首次安装入口已永久关闭",
		}
	}
	if m.interrupted.Load() {
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "setup_interrupted",
			Message: "首次安装在中途中断，已锁定已写入凭据禁止覆写；请重启服务自动续办或检查数据库与配置状态",
		}
	}

	target, err := m.resolveWebSubmitTarget(req.Database)
	if err != nil {
		return err
	}
	adminHash, err := config.HashAdminPassword(req.AdminPassword)
	if err != nil {
		return &httpapi.SetupError{
			Status:  http.StatusBadRequest,
			Code:    "validation_error",
			Message: "管理员密码格式无效",
		}
	}

	opCtx := ctx
	if opCtx == nil {
		opCtx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(opCtx, setupOperationTimeout)
	defer cancel()

	// 仅在真正进入落盘阶段后因错误/panic 未完成时置位 interrupted（LIFO 早于解锁与释放 inProgress），
	// 避免正常写入在途期间提前对外暴露 interrupted=true 导致并发请求误报中断（W-R2-1）。
	writeStarted := false
	completed := false
	defer func() {
		if writeStarted && !completed {
			m.interrupted.Store(true)
		}
	}()

	store, sqlStore, err := initializeFreshInstance(opCtx, freshInitParams{
		DataDir:                    m.dataDir,
		ConfigPath:                 m.configPath,
		VersionPath:                m.versionPath,
		AppVersion:                 m.appVersion,
		Env:                        m.env,
		BaseConfigRaw:              m.baseConfigRaw,
		AdminPasswordHash:          adminHash,
		Target:                     target,
		OnWriteStarted:             func() { writeStarted = true },
		TestAfterInstallingPersist: m.testAfterInstallingPersist,
		TestAfterDBInit:            m.testAfterDBInit,
	})
	if err != nil {
		if writeStarted {
			m.interrupted.Store(true)
			return &httpapi.SetupError{
				Status:  http.StatusConflict,
				Code:    "setup_interrupted",
				Message: "首次安装在写入阶段中断，已锁定已写入凭据禁止重复认领；请重启服务自动续办同一安装或检查数据库后修复",
			}
		}
		return mapInitErrorToSetupError(err)
	}

	proxyReg := proxy.LoadGroupRegistry(store.Raw())
	if m.app == nil {
		_ = sqlStore.Close()
		return &httpapi.SetupError{
			Status:  http.StatusServiceUnavailable,
			Code:    "server_shutting_down",
			Message: "服务正在关闭，已完成持久化写入，请重启服务进入正常模式",
		}
	}
	activated, actErr := m.app.activateInstalledRuntime(store, sqlStore, proxyReg)
	if actErr != nil {
		return &httpapi.SetupError{
			Status:  http.StatusServiceUnavailable,
			Code:    "runtime_activation_failed",
			Message: "数据库与管理员初始化已完成，但业务域激活失败，请重启服务完成加载",
		}
	}
	if !activated {
		return &httpapi.SetupError{
			Status:  http.StatusServiceUnavailable,
			Code:    "server_shutting_down",
			Message: "服务正在关闭，已完成持久化写入，请重启服务进入正常模式",
		}
	}
	completed = true
	m.installed.Store(true)
	return nil
}

func (m *setupManager) resolveWebSubmitTarget(input storage.StructuredDBInput) (storage.ResolvedStorageConfig, error) {
	hasExternalInput := strings.TrimSpace(input.Host) != "" ||
		input.Port != 0 ||
		strings.TrimSpace(input.Database) != "" ||
		strings.TrimSpace(input.Username) != "" ||
		input.Password != "" ||
		strings.TrimSpace(input.TLSMode) != ""

	formBackend := strings.ToLower(strings.TrimSpace(input.Backend))
	if formBackend == "postgresql" {
		formBackend = storage.BackendPostgres
	}

	if m.resolved.EnvManagedBackend && formBackend != "" && formBackend != m.resolved.Backend {
		return storage.ResolvedStorageConfig{}, &httpapi.SetupError{
			Status:  http.StatusBadRequest,
			Code:    "env_managed_conflict",
			Message: "数据库类型已由环境变量接管，不可通过网页表单修改",
		}
	}
	if m.resolved.EnvManagedDSN {
		if hasExternalInput {
			return storage.ResolvedStorageConfig{}, &httpapi.SetupError{
				Status:  http.StatusBadRequest,
				Code:    "env_managed_conflict",
				Message: "数据库连接信息已由环境变量接管，不可通过网页表单覆盖",
			}
		}
		target := m.resolved
		target.NeedsDSNInSetup = false
		return target, nil
	}

	effectiveInput := input
	if m.resolved.EnvManagedBackend {
		effectiveInput.Backend = m.resolved.Backend
	} else if strings.TrimSpace(effectiveInput.Backend) == "" {
		effectiveInput.Backend = m.resolved.Backend
	}

	// 若 config.json 已预置同后端连接且网页未重新填写外部字段，则复用配置目标；
	// 否则严格按网页结构化字段由服务端构造 DSN。
	if !hasExternalInput && m.resolved.DSNSource == storage.SourceConfig &&
		strings.EqualFold(effectiveInput.Backend, m.resolved.Backend) && !m.resolved.NeedsDSNInSetup {
		return m.resolved, nil
	}

	backend, builtDSN, err := storage.BuildStructuredDSN(effectiveInput, m.dataDir)
	if err != nil {
		return storage.ResolvedStorageConfig{}, mapInitErrorToSetupError(err)
	}
	var baseStorageMap map[string]any
	if m.baseConfigRaw != nil {
		baseStorageMap, _ = m.baseConfigRaw[config.StorageConfigKey].(map[string]any)
	}
	poolCfg, poolErr := storage.ResolvePoolConfig(backend, baseStorageMap, m.env)
	if poolErr != nil {
		return storage.ResolvedStorageConfig{}, mapInitErrorToSetupError(poolErr)
	}
	out := storage.ResolvedStorageConfig{
		Backend:           backend,
		DSN:               builtDSN,
		BackendSource:     storage.SourceConfig,
		DSNSource:         storage.SourceConfig,
		EnvManagedBackend: m.resolved.EnvManagedBackend,
		EnvManagedDSN:     false,
		Pool:              poolCfg,
	}
	if backend == storage.BackendSQLite {
		out.SQLitePath = builtDSN
		out.PersistableDSN = ""
	} else {
		out.PersistableDSN = builtDSN
	}
	return out, nil
}

type freshInitParams struct {
	DataDir                    string
	ConfigPath                 string
	VersionPath                string
	AppVersion                 string
	Env                        config.EnvLookup
	BaseConfigRaw              map[string]any
	AdminPasswordHash          string
	Target                     storage.ResolvedStorageConfig
	OnWriteStarted             func()
	TestAfterInstallingPersist func() error
	TestAfterDBInit            func() error
}

// initializeFreshInstance 是自动初始化与网页首装共用的唯一落盘状态机：
//  1. 写入前复核数据目录空白、配置文件尚未进入安装态且限时探测目标库为空（此阶段失败零写入）；
//  2. 生成 instance_id，通知进入写盘阶段并原子持久化 installing 状态至受限 config.json 与数据目录标记；
//  3. 按 instance_id 初始化数据库元数据表并提交 installed；
//  4. 原子更新本地 config.json 与数据目录标记为 installed，并以正常 config.Load 验证可读。
func initializeFreshInstance(ctx context.Context, p freshInitParams) (*config.Store, *storage.SQLStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !config.IsAdminPasswordHash(p.AdminPasswordHash) {
		return nil, nil, fmt.Errorf("%w: invalid PBKDF2 admin hash", config.ErrInvalidBootstrapCredential)
	}

	dirInsp, err := storage.InspectSQLDataDirWithConfig(p.DataDir, p.ConfigPath)
	if err != nil {
		return nil, nil, err
	}
	if dirInsp.State != storage.DataDirFresh {
		return nil, nil, fmt.Errorf("app: data directory %q is already initialized or in progress", p.DataDir)
	}
	// 同步复检磁盘配置文件：若半写盘中断已落盘 install_state / instance_id，严禁覆写既有管理员哈希（C2）。
	cfgInsp, cfgErr := config.InspectBootstrap(p.ConfigPath, p.Env)
	if cfgErr != nil {
		return nil, nil, cfgErr
	}
	if cfgInsp.InstallState != "" || cfgInsp.InstanceID != "" {
		return nil, nil, fmt.Errorf("%w: configuration file already recorded installation state %q", config.ErrInvalidInstallState, cfgInsp.InstallState)
	}

	openOpts := storage.SQLOpenOptions{
		Backend:        p.Target.Backend,
		DSN:            p.Target.DSN,
		SQLitePath:     p.Target.SQLitePath,
		Pool:           p.Target.Pool,
		AppVersion:     p.AppVersion,
		ConnectTimeout: 10 * time.Second,
		QueryTimeout:   10 * time.Second,
	}

	// Step 1: 写入前先检查目标库连通性与空库前提（绝不建表、绝不落盘）。
	if err := storage.ProbeEmptyTarget(ctx, openOpts); err != nil {
		return nil, nil, err
	}

	// Step 2: 持久化 installing 状态（先定归属与密码哈希，再初始化数据库）。
	instanceID, err := storage.GenerateInstanceID()
	if err != nil {
		return nil, nil, err
	}

	cfgRaw := cloneAnyMap(p.BaseConfigRaw)
	if cfgRaw == nil {
		cfgRaw = map[string]any{}
	}
	if _, exists := cfgRaw["log_levels"]; !exists {
		cfgRaw["log_levels"] = []string{"info", "warning", "error"}
	}
	delete(cfgRaw, "auth-key")
	cfgRaw[config.InstanceIDKey] = instanceID
	cfgRaw[config.InstallStateKey] = config.InstallStateInstalling
	cfgRaw[config.AdminPasswordHashKey] = p.AdminPasswordHash
	cfgRaw[config.StorageConfigKey] = buildPersistableStorageMap(cfgRaw[config.StorageConfigKey], p.Target)

	if p.OnWriteStarted != nil {
		p.OnWriteStarted()
	}
	if err := config.WriteBootstrapConfig(ctx, p.ConfigPath, cfgRaw); err != nil {
		return nil, nil, fmt.Errorf("app: persist installing config: %w", err)
	}

	marker := storage.InstanceMarker{
		FormatVersion: storage.InstanceMarkerFormatVer,
		InstanceID:    instanceID,
		Backend:       p.Target.Backend,
		State:         storage.InstallStateInstalling,
		SchemaVersion: storage.CurrentSchemaVersion,
	}
	if err := storage.WriteInstanceMarker(ctx, p.DataDir, marker); err != nil {
		return nil, nil, fmt.Errorf("app: persist installing marker: %w", err)
	}
	if p.TestAfterInstallingPersist != nil {
		if err := p.TestAfterInstallingPersist(); err != nil {
			return nil, nil, err
		}
	}

	// Step 3: 初始化数据库元数据表并写回已安装状态。
	openOpts.Mode = storage.OpenModeInitializeFresh
	openOpts.InstanceID = instanceID
	sqlStore, err := storage.OpenSQL(ctx, openOpts)
	if err != nil {
		return nil, nil, err
	}
	if p.TestAfterDBInit != nil {
		if err := p.TestAfterDBInit(); err != nil {
			_ = sqlStore.Close()
			return nil, nil, err
		}
	}

	// Step 4: 原子提交本地 config.json 与数据目录标记为 installed，并经正常 config.Load 验证。
	cfgRaw[config.InstallStateKey] = config.InstallStateInstalled
	if err := config.WriteBootstrapConfig(ctx, p.ConfigPath, cfgRaw); err != nil {
		_ = sqlStore.Close()
		return nil, nil, fmt.Errorf("app: finalize installed config: %w", err)
	}
	marker.State = storage.InstallStateInstalled
	marker.SchemaVersion = sqlStore.SchemaVersion()
	if err := storage.WriteInstanceMarker(ctx, p.DataDir, marker); err != nil {
		_ = sqlStore.Close()
		return nil, nil, fmt.Errorf("app: finalize installed marker: %w", err)
	}

	store, err := config.Load(config.LoadOptions{
		Path:        p.ConfigPath,
		VersionPath: p.VersionPath,
		Env:         p.Env,
	})
	if err != nil {
		_ = sqlStore.Close()
		return nil, nil, fmt.Errorf("app: load finalized config: %w", err)
	}
	return store, sqlStore, nil
}

// resumeInterruptedInstall 仅续办可证明属于同一 instance_id 的未完成安装：
// 绝不覆写管理员密码、绝不清理陌生库表、绝不重新开放网页认领。
func resumeInterruptedInstall(
	ctx context.Context,
	dataDir string,
	cfgInsp config.BootstrapInspection,
	dirInsp storage.DataDirInspection,
	resolved storage.ResolvedStorageConfig,
	versionPath string,
	appVersion string,
	env config.EnvLookup,
) (*config.Store, *storage.SQLStore, error) {
	if !cfgInsp.Exists || !cfgInsp.HasAdminHash || strings.TrimSpace(cfgInsp.InstanceID) == "" {
		return nil, nil, errors.New("app: interrupted installation lacks persisted instance identity or admin password hash; manual repair required")
	}
	if dirInsp.Marker != nil {
		if dirInsp.Marker.InstanceID != cfgInsp.InstanceID {
			return nil, nil, fmt.Errorf("%w: interrupted install marker mismatch", storage.ErrInstanceMismatch)
		}
		if dirInsp.Marker.Backend != resolved.Backend {
			return nil, nil, fmt.Errorf("%w: interrupted install backend %q conflicts with %q", storage.ErrInstanceMismatch, dirInsp.Marker.Backend, resolved.Backend)
		}
	}
	if cfgInsp.StorageRaw != nil {
		if cfgBackend, _ := cfgInsp.StorageRaw["backend"].(string); strings.TrimSpace(cfgBackend) != "" {
			if norm := storage.NormalizeBackend(cfgBackend); norm != resolved.Backend {
				return nil, nil, fmt.Errorf("%w: interrupted install config backend %q conflicts with %q", storage.ErrInstanceMismatch, norm, resolved.Backend)
			}
		}
	}

	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:        resolved.Backend,
		DSN:            resolved.DSN,
		SQLitePath:     resolved.SQLitePath,
		Pool:           resolved.Pool,
		Mode:           storage.OpenModeResumeInstall,
		InstanceID:     cfgInsp.InstanceID,
		AppVersion:     appVersion,
		ConnectTimeout: 10 * time.Second,
		QueryTimeout:   10 * time.Second,
	})
	if err != nil {
		return nil, nil, err
	}

	nextRaw := cloneAnyMap(cfgInsp.Raw)
	if nextRaw == nil {
		nextRaw = map[string]any{}
	}
	delete(nextRaw, "auth-key")
	nextRaw[config.InstanceIDKey] = cfgInsp.InstanceID
	nextRaw[config.InstallStateKey] = config.InstallStateInstalled
	nextRaw[config.AdminPasswordHashKey] = cfgInsp.AdminHash
	nextRaw[config.StorageConfigKey] = buildPersistableStorageMap(nextRaw[config.StorageConfigKey], resolved)

	if err := config.WriteBootstrapConfig(ctx, cfgInsp.Path, nextRaw); err != nil {
		_ = sqlStore.Close()
		return nil, nil, fmt.Errorf("app: finalize resumed config: %w", err)
	}
	marker := storage.InstanceMarker{
		FormatVersion: storage.InstanceMarkerFormatVer,
		InstanceID:    cfgInsp.InstanceID,
		Backend:       resolved.Backend,
		State:         storage.InstallStateInstalled,
		SchemaVersion: sqlStore.SchemaVersion(),
	}
	if dirInsp.Marker != nil && dirInsp.Marker.CreatedAt != "" {
		marker.CreatedAt = dirInsp.Marker.CreatedAt
	}
	if err := storage.WriteInstanceMarker(ctx, dataDir, marker); err != nil {
		_ = sqlStore.Close()
		return nil, nil, fmt.Errorf("app: finalize resumed marker: %w", err)
	}

	store, err := config.Load(config.LoadOptions{
		Path:        cfgInsp.Path,
		VersionPath: versionPath,
		Env:         env,
	})
	if err != nil {
		_ = sqlStore.Close()
		return nil, nil, err
	}
	return store, sqlStore, nil
}

func buildPersistableStorageMap(existing any, target storage.ResolvedStorageConfig) map[string]any {
	out := map[string]any{}
	if prev, ok := existing.(map[string]any); ok && prev != nil {
		for _, k := range []string{"max_open_conns", "max_idle_conns", "conn_max_lifetime_secs", "conn_max_idle_time_secs"} {
			if v, exists := prev[k]; exists && v != nil {
				out[k] = v
			}
		}
	}
	out["backend"] = target.Backend
	// 严禁把环境变量注入的 STORAGE_DSN 回写进 config.json；仅持久化配置文件/网页提交的非空 DSN。
	if !target.EnvManagedDSN && strings.TrimSpace(target.PersistableDSN) != "" {
		out["dsn"] = target.PersistableDSN
	}
	return out
}

func mapInitErrorToSetupError(err error) *httpapi.SetupError {
	if err == nil {
		return nil
	}
	var existing *httpapi.SetupError
	if errors.As(err, &existing) {
		return existing
	}
	switch {
	case errors.Is(err, storage.ErrUnsupportedBackend):
		return &httpapi.SetupError{
			Status:  http.StatusBadRequest,
			Code:    "unsupported_backend",
			Message: "不支持的数据库类型，仅支持 SQLite、MySQL 或 PostgreSQL",
		}
	case errors.Is(err, storage.ErrInvalidStorageConfig), errors.Is(err, storage.ErrMissingDSN), errors.Is(err, storage.ErrCrossBackendMismatch):
		return &httpapi.SetupError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_database_config",
			Message: sanitizeSetupUserError(err),
		}
	case errors.Is(err, storage.ErrTargetNotEmpty):
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "database_not_empty",
			Message: "目标数据库非空（已存在其他表或视图），请准备全新的空数据库或独立空 Schema 后重试",
		}
	case errors.Is(err, storage.ErrLegacyDataDir):
		return &httpapi.SetupError{
			Status:  http.StatusConflict,
			Code:    "legacy_data_detected",
			Message: "检测到旧版数据目录，本版本仅支持全新安装，请更换全新数据目录",
		}
	case errors.Is(err, storage.ErrDatabaseUnavailable):
		return &httpapi.SetupError{
			Status:  http.StatusBadGateway,
			Code:    "database_connection_failed",
			Message: "无法连接目标数据库，请检查主机地址、端口、库名、用户名、密码及 TLS/SSL 设置后重试",
		}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &httpapi.SetupError{
			Status:  http.StatusServiceUnavailable,
			Code:    "setup_timeout",
			Message: "连接目标数据库超时，请检查网络与数据库服务状态后重试",
		}
	default:
		return &httpapi.SetupError{
			Status:  http.StatusInternalServerError,
			Code:    "setup_failed",
			Message: "初始化失败，请检查数据目录权限与数据库状态后重试",
		}
	}
}

func sanitizeSetupUserError(err error) string {
	msg := storage.SanitizeDBError(err)
	// 仅保留面向用户的安全提示文本，剥离底层哨兵前缀。
	if idx := strings.LastIndex(msg, ": "); idx >= 0 && idx+2 < len(msg) {
		return msg[idx+2:]
	}
	return "数据库连接参数格式无效，请检查后重试"
}

func resolveBootstrapListen(explicit string, env config.EnvLookup) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if env == nil {
		env = os.LookupEnv
	}
	if v, ok := env(config.ListenEnv); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	host, _ := env(config.HostEnv)
	port, _ := env(config.PortEnv)
	host = strings.TrimSpace(host)
	port = strings.TrimSpace(port)
	if host == "" && port == "" {
		return config.DefaultListen
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if port == "" {
		port = "8000"
	}
	return host + ":" + port
}

func resolveConfigPath(explicit string, env config.EnvLookup) string {
	p := strings.TrimSpace(explicit)
	if p != "" {
		return p
	}
	if env == nil {
		env = os.LookupEnv
	}
	if envCfg, ok := env(config.ConfigPathEnv); ok && strings.TrimSpace(envCfg) != "" {
		return strings.TrimSpace(envCfg)
	}
	return config.DefaultConfigFile
}

func resolveAppVersion(versionPath string) string {
	return version.Read(version.Resolve(versionPath))
}

func cloneAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		if nested, ok := v.(map[string]any); ok {
			out[k] = cloneAnyMap(nested)
		} else {
			out[k] = v
		}
	}
	return out
}
