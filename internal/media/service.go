package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/usage"
	"gorm.io/gorm"
)

// CallerKind 区分外部独立应用 API Key 调用与管理员控制台单图检测。
type CallerKind string

const (
	CallerAPIKey          CallerKind = "api_key"
	CallerAdminDiagnostic CallerKind = "admin_diagnostic"
)

// Operation 区分文生图与参考图编辑操作。
type Operation string

const (
	OpGenerate Operation = "generate"
	OpEdit     Operation = "edit"
)

// OpenAI `/v1` 与管理端共用的错误类型枚举。
const (
	ErrTypeInvalidRequest = "invalid_request_error"
	ErrTypePermission     = "permission_error"
	ErrTypeRateLimit      = "rate_limit_error"
	ErrTypeServer         = "server_error"
)

// 标准化领域错误码枚举。
const (
	ErrCodeInvalidRequest       = "invalid_request"
	ErrCodeUnknownModel         = "unknown_model"
	ErrCodeChannelDisabled      = "channel_disabled"
	ErrCodeChannelUnavailable   = "channel_unavailable"
	ErrCodePermissionDenied     = "permission_denied"
	ErrCodeUnsupportedOperation = "unsupported_operation"
	ErrCodeInvalidImage         = "invalid_image"
	ErrCodeMissingImage         = "missing_image"
	ErrCodeIdempotencyConflict  = "idempotency_conflict"
	ErrCodeRequestInProgress    = "request_in_progress"
	ErrCodeVerificationPending  = "verification_pending"
	ErrCodeInsufficientQuota    = "insufficient_quota"
	ErrCodeRateLimitExceeded    = "rate_limit_exceeded"
	ErrCodeVerificationRequired = "verification_required"
	ErrCodeProxyUnavailable     = "proxy_unavailable"
	ErrCodeNoAvailableAccount   = "no_available_account"
	ErrCodeCircuitOpen          = "circuit_open"
	ErrCodeUpstreamError        = "upstream_error"
	ErrCodeImageUnavailable     = "image_unavailable"
)

// ErrUncertainUpstreamAcceptance 表示请求提交窗口内发生连接断开/超时，本地无法确认上游是否已受理生成；
// ImageService 捕获后将任务转入 pending_verification，严禁自动重试或重复扣费。
var ErrUncertainUpstreamAcceptance = errors.New("uncertain upstream acceptance after disconnect or timeout")

// ResolvedModel 描述由渠道目录解析出的目标图片模型及其能力与接线状态。
type ResolvedModel struct {
	ID             string
	ChannelID      string
	LineID         string
	OwnedBy        string
	SupportsImage  bool
	SupportsEdit   bool
	ChannelEnabled bool
	ProviderWired  bool
}

// ModelResolver 根据模型 ID 解析模型定义；未知或已删除渠道的模型返回 (_, false)。
type ModelResolver func(modelID string) (ResolvedModel, bool)

// ImageInput 表示调用方上传的一张参考图或蒙版原始输入。
type ImageInput struct {
	Bytes       []byte
	ContentType string
	FileName    string
}

// ExecutionObservation 汇总单次 ImageService.Execute 在响应收口时刻的只观测脱敏元数据，
// 供 C04 `/v1` 请求级调用日志准确记录任务关联、幂等结果、账号安全标识、代理来源、失败阶段与出站计数。
type ExecutionObservation struct {
	TaskID             string
	ChannelID          string
	LineID             string
	Model              string
	AccountID          string
	AccountLabel       string
	ProxySource        string
	IdempotencyOutcome string
	RequestedCount     int
	SucceededCount     int
	OutboundAttempts   int
	ErrorStage         string
}

// ExecuteRequest 是外部 `/v1/images/generations`、`/v1/images/edits` 与管理端 `/api/diagnostics/images` 共用的请求入参。
type ExecuteRequest struct {
	CallerKind      CallerKind
	CallerID        string
	CallerName      string
	AllowedChannels []string
	AllowedRoutes   []string
	IdempotencyKey  string
	RequestID       string
	TraceID         string
	Operation       Operation
	Model           string
	Prompt          string
	Size            string
	Quality         string
	ResponseFormat  string
	BaseURL         string
	N               int
	Images          []ImageInput
	Mask            *ImageInput
	// OnStage 可选只观测阶段回调（nil-safe），仅用于实时监控阶段事件采集，绝不改变执行逻辑或返回值。
	OnStage func(stage, status string)
	// OnSubStage 可选受控子事件回调（nil-safe），仅用于采集四线路真实上游子步骤（upload/requirements/submit/poll/stream/download/auth_refresh）。
	OnSubStage func(subStage, status, reason string)
	// OnMetaResolved 可选只观测元数据回调（nil-safe），用于同步已解析渠道、操作与规范模型名。
	OnMetaResolved func(channelID, operation, model string)
	// OnRouteAssigned 可选只观测线路归属回调（nil-safe），仅在本次请求选号首次确定真实执行线路后触发一次，
	// 绝不改变选号/风控/出站/重放控制流，且幂等重放不触发本次线路分配。
	OnRouteAssigned func(channelID, lineID string)
	// OnExecutionObserved 可选只观测执行结果回调（nil-safe），在 Execute 退出前汇报脱敏执行观测摘要。
	OnExecutionObserved func(obs ExecutionObservation)
}

// OpenAIImageItem 对齐 OpenAI Images API 响应中的单张结果项。
type OpenAIImageItem struct {
	B64JSON       string `json:"b64_json,omitempty"`
	URL           string `json:"url,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

// ExecuteResult 是图片生成或编辑成功后的统一返回结果。
type ExecuteResult struct {
	TaskID      string            `json:"task_id"`
	Created     int64             `json:"created"`
	ChannelID   string            `json:"channel_id"`
	LineID      string            `json:"line_id,omitempty"`
	Model       string            `json:"model"`
	ElapsedMS   int64             `json:"elapsed_ms"`
	Replayed    bool              `json:"replayed"`
	SavedRels   []string          `json:"saved_rels,omitempty"`
	AccountID   string            `json:"account_id,omitempty"`
	ProxySource string            `json:"proxy_source,omitempty"`
	Data        []OpenAIImageItem `json:"data"`
}

// ServiceError 是供 httpapi 精确映射 OpenAI `/v1` 错误对象与管理端脱敏响应的领域错误。
type ServiceError struct {
	HTTPStatus     int
	Code           string
	Type           string
	Message        string
	RetryAfterSecs int
}

func (e *ServiceError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

// OpenAIPayload 生成 OpenAI `/v1` 标准 `{"error": {...}}` 响应体。
func (e *ServiceError) OpenAIPayload() map[string]any {
	if e == nil {
		return map[string]any{}
	}
	return map[string]any{
		"error": map[string]any{
			"message": e.Message,
			"type":    firstNonEmpty(e.Type, ErrTypeServer),
			"param":   nil,
			"code":    firstNonEmpty(e.Code, ErrCodeUpstreamError),
		},
	}
}

func newServiceError(status int, code, errType, message string) *ServiceError {
	return &ServiceError{
		HTTPStatus: status,
		Code:       code,
		Type:       errType,
		Message:    sanitizePublicErrorMessage(message),
	}
}

// ProviderImage 是通过前置真实图像头校验后传入渠道执行器的标准化图片输入。
type ProviderImage struct {
	Bytes       []byte
	ContentType string
	FileName    string
	Width       int
	Height      int
}

// ProviderRequest 是 ImageService 向具体渠道执行器发出的标准化出站请求。
type ProviderRequest struct {
	TaskID              string
	RequestID           string
	TraceID             string
	Operation           Operation
	Model               ResolvedModel
	AccountID           string
	AccountSourceType   string
	AccountProviderView map[string]any
	ProxyURL            string
	RequireProxy        bool
	SkipSSLVerify       bool
	Prompt              string
	Size                string
	Quality             string
	N                   int
	Images              []ProviderImage
	Mask                *ProviderImage
	// OnAccepted 可选受理检查点回调：渠道收到可信上游异步受理号后立即同步通知持久化。
	OnAccepted AcceptanceCallback
	// OnSubStage 可选受控子事件回调（nil-safe），透传至具体渠道适配器采集真实子步骤。
	OnSubStage func(subStage, status, reason string)
}

// ProviderImageOutput 是渠道执行器产出的单张原始图像字节及可选修订提示词。
type ProviderImageOutput struct {
	Bytes         []byte
	ContentType   string
	RevisedPrompt string
}

// ProviderOutput 是渠道执行器成功完成一次上游生成/编辑后的产出。
type ProviderOutput struct {
	Images        []ProviderImageOutput
	RevisedPrompt string
	UpstreamID    string
	OutboundCount int
}

// ChannelExecutor 是解耦的渠道执行端口（主会话可在 internal/app 中桥接 chatgpt / vivify / igly 适配器）。
type ChannelExecutor interface {
	Execute(ctx context.Context, req ProviderRequest) (ProviderOutput, error)
}

// ChannelExecutorFunc 允许使用闭包直接实现 ChannelExecutor。
type ChannelExecutorFunc func(ctx context.Context, req ProviderRequest) (ProviderOutput, error)

func (f ChannelExecutorFunc) Execute(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
	return f(ctx, req)
}

// ProviderStage 标识渠道执行失败所处阶段（用于区分 upload 限流冷却与 image 生图冷却）。
type ProviderStage string

const (
	StageConnect  ProviderStage = "connect"
	StageUpload   ProviderStage = "upload"
	StageSubmit   ProviderStage = "submit"
	StagePoll     ProviderStage = "poll"
	StageDownload ProviderStage = "download"
)

// ProviderError 允许渠道适配器显式回传 5 类风控反馈、阶段、Retry-After 及上游受理确定性。
type ProviderError struct {
	FeedbackKind        policy.FeedbackKind
	Stage               ProviderStage
	StatusCode          int
	Headers             map[string]string
	Body                string
	Code                string
	Message             string
	RetryAfter          time.Duration
	Accepted            bool
	UncertainAcceptance bool
	// TerminalFailed 标识已受理任务经上游明确确认为整单终态失败且 0 输出（无结果冲突），
	// 允许 ImageService 直接走确定性 failed 分支并保留原 HTTP 状态码与错误码，而非覆写为 pending_verification。
	TerminalFailed bool
	UpstreamID     string
	Err            error
}

func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return sanitizePublicErrorMessage(e.Message)
	}
	if e.Err != nil {
		return sanitizePublicErrorMessage(e.Err.Error())
	}
	return "channel provider execution error"
}

func (e *ProviderError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// PendingResolutionAction 定义管理员人工核验 pending_verification 任务后的裁决动作。
type PendingResolutionAction string

const (
	// ResolutionConfirmFailed 人工确认上游未生成/已失败，将记录转为确定性 failed（不计成功用量）。
	ResolutionConfirmFailed PendingResolutionAction = "confirm_failed"
	// ResolutionAllowRetry 人工确认上游未受理且清除挂起幂等记录，允许原幂等键重新提交。
	ResolutionAllowRetry PendingResolutionAction = "allow_retry"
	// ResolutionConfirmSucceeded 人工确认上游已生成并附带取回的图片字节，校验入库并唯一记账一次。
	ResolutionConfirmSucceeded PendingResolutionAction = "confirm_succeeded"
)

// ResolvePendingInput 是管理员核验 pending_verification 任务的入参。
type ResolvePendingInput struct {
	TaskID           string
	Action           PendingResolutionAction
	Reason           string
	UpstreamID       string
	RecoveredOutputs []ProviderImageOutput
	// Condition 携带经 resolution_token 验签后的维护世代与版本/摘要条件；非 nil 时强校验 CAS。
	Condition *ResolutionCondition
}

// RecoverySummary 汇总服务启动恢复（RecoverOnStartup）的处理统计。
type RecoverySummary struct {
	Loaded                int  `json:"loaded"`
	TransitionedToPending int  `json:"transitioned_to_pending"`
	FinalizedSucceeded    int  `json:"finalized_succeeded"`
	Degraded              bool `json:"degraded"`
}

// ImageServiceConfig 配置统一图片生成与编辑核心服务。
type ImageServiceConfig struct {
	ExecutionStorePath    string
	ExecutionStore        *ExecutionStore
	ExecutionLedger       ExecutionLedger
	ResolveModel          ModelResolver
	Executor              ChannelExecutor
	Pool                  *accounts.Pool
	ProxyResolver         *proxy.Resolver
	ProxyLeaseManager     *proxy.LeaseManager
	ProxyLeaseWaitTimeout time.Duration
	SnapshotCoordinator   *backup.SnapshotCoordinator
	Cooldown              *policy.CooldownTracker
	Circuit               *policy.CircuitBreaker
	Budget                *policy.RateBudget
	Gallery               Gallery
	ReplicaManager        *ReplicaManager
	UsageRepo             usage.UsageRepository
	CallLogs              logs.CallAppender
	DailyLimitProvider     func() int
	Limits                 ImageLimits
	Now                    func() time.Time
	NewID                  func() string
	MaintenanceEpoch       func() uint64
	OnLocalRepairNeeded    func(taskID string)
	MaxExternalAttempts    int
	MaxLocalAttempts       int
	MaxRecoveryWindow      time.Duration
	RecoveryInitialBackoff time.Duration
}

type taskLockEntry struct {
	mu   sync.Mutex
	refs int
}

// ImageService 是独立于旧对话处理器、同时供外部 API Key 与管理员单图检测共用的媒体核心业务引擎。
type ImageService struct {
	store                 ExecutionLedger
	resolveModel          ModelResolver
	executor              ChannelExecutor
	pool                  *accounts.Pool
	proxyResolver         *proxy.Resolver
	proxyLease            *proxy.LeaseManager
	proxyLeaseWaitTimeout time.Duration
	snapshotCoord         *backup.SnapshotCoordinator
	cooldown              *policy.CooldownTracker
	circuit               *policy.CircuitBreaker
	budget                *policy.RateBudget
	gallery               Gallery
	replicaManager        *ReplicaManager
	usageRepo             usage.UsageRepository
	callLogs              logs.CallAppender
	dailyLimitProvider    func() int
	limits                ImageLimits
	now                   func() time.Time
	newID                 func() string

	maintenanceEpochFn     func() uint64
	localRepairMu          sync.RWMutex
	onLocalRepairNeeded    func(taskID string)
	maxExternalAttempts    int
	maxLocalAttempts       int
	maxRecoveryWindow      time.Duration
	recoveryInitialBackoff time.Duration

	activeTasks atomic.Int64

	inFlightMu    sync.RWMutex
	inFlightTasks map[string]struct{}

	taskLocksMu sync.Mutex
	taskLocks   map[string]*taskLockEntry

	resultSavedRetries    int
	resultSavedRetryDelay time.Duration

	// afterResultSavedHook 仅供单元测试注入「落盘 result_saved 后、完成记账前崩溃」故障模拟。
	afterResultSavedHook func(taskID string) error
	// beforePendingTransitionHook 仅供单元测试在 ResolvePendingVerification 落盘图库后、状态转换前注入并发竞态时序。
	beforePendingTransitionHook func(taskID string)
}

// NewImageService 校验核心依赖并构造 *ImageService。
func NewImageService(cfg ImageServiceConfig) (*ImageService, error) {
	if cfg.ResolveModel == nil {
		return nil, errors.New("media: ResolveModel is required")
	}
	if cfg.Executor == nil {
		return nil, errors.New("media: ChannelExecutor is required")
	}
	if cfg.Pool == nil {
		return nil, errors.New("media: accounts.Pool is required")
	}
	replicaMgr := cfg.ReplicaManager
	if replicaMgr == nil {
		replicaMgr = cfg.Gallery.Replicas
	}
	gallery := cfg.Gallery
	if replicaMgr != nil {
		if gallery.Catalog == nil {
			gallery.Catalog = replicaMgr.Catalog()
		}
		if gallery.Blobs == nil {
			gallery.Blobs = replicaMgr.Blobs()
		}
		if gallery.Replicas == nil {
			gallery.Replicas = replicaMgr
		}
	}
	if gallery.Blobs == nil || gallery.Catalog == nil {
		return nil, errors.New("media: Gallery.Blobs and Gallery.Catalog are required")
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	idFn := cfg.NewID
	if idFn == nil {
		idFn = defaultExecutionTaskID
	}

	var store ExecutionLedger
	switch {
	case cfg.ExecutionLedger != nil:
		store = cfg.ExecutionLedger
	case cfg.ExecutionStore != nil:
		store = cfg.ExecutionStore
	default:
		created, err := NewExecutionStore(cfg.ExecutionStorePath)
		if err != nil {
			return nil, err
		}
		store = created
	}

	cooldown := cfg.Cooldown
	if cooldown == nil {
		cooldown = policy.NewCooldownTracker(policy.CooldownConfig{Now: nowFn})
	}

	proxyLease := cfg.ProxyLeaseManager
	if proxyLease == nil && cfg.ProxyResolver != nil {
		proxyLease = proxy.NewLeaseManager(cfg.ProxyResolver, nowFn)
	}

	maintEpochFn := cfg.MaintenanceEpoch
	if maintEpochFn == nil {
		if sqlLedger, ok := store.(*SQLExecutionStore); ok && sqlLedger.Store() != nil {
			maintEpochFn = sqlLedger.Store().MaintenanceEpoch
		} else {
			maintEpochFn = func() uint64 { return 1 }
		}
	}
	maxExtAttempts := cfg.MaxExternalAttempts
	if maxExtAttempts <= 0 {
		maxExtAttempts = DefaultRecoveryMaxExternalAttempts
	}
	maxLocAttempts := cfg.MaxLocalAttempts
	if maxLocAttempts <= 0 {
		maxLocAttempts = DefaultRecoveryMaxLocalAttempts
	}
	maxRecWin := cfg.MaxRecoveryWindow
	if maxRecWin <= 0 {
		maxRecWin = DefaultRecoveryMaxWindow
	}
	initBackoff := cfg.RecoveryInitialBackoff
	if initBackoff <= 0 {
		initBackoff = DefaultRecoveryInitialBackoff
	}

	return &ImageService{
		store:                  store,
		resolveModel:           cfg.ResolveModel,
		executor:               cfg.Executor,
		pool:                   cfg.Pool,
		proxyResolver:          cfg.ProxyResolver,
		proxyLease:             proxyLease,
		proxyLeaseWaitTimeout:  cfg.ProxyLeaseWaitTimeout,
		snapshotCoord:          cfg.SnapshotCoordinator,
		cooldown:               cooldown,
		circuit:                cfg.Circuit,
		budget:                 cfg.Budget,
		gallery:                gallery,
		replicaManager:         replicaMgr,
		usageRepo:              cfg.UsageRepo,
		callLogs:               cfg.CallLogs,
		dailyLimitProvider:     cfg.DailyLimitProvider,
		limits:                 normalizeImageLimits(cfg.Limits),
		now:                    nowFn,
		newID:                  idFn,
		maintenanceEpochFn:     maintEpochFn,
		onLocalRepairNeeded:    cfg.OnLocalRepairNeeded,
		maxExternalAttempts:    maxExtAttempts,
		maxLocalAttempts:       maxLocAttempts,
		maxRecoveryWindow:      maxRecWin,
		recoveryInitialBackoff: initBackoff,
		inFlightTasks:          make(map[string]struct{}),
		taskLocks:              make(map[string]*taskLockEntry),
		resultSavedRetries:     2,
		resultSavedRetryDelay:  25 * time.Millisecond,
	}, nil
}

// SetLocalRepairNotifier 注册可选本地修复唤醒回调（通常由进程内 ImageRecoveryWorker 注册）。
func (s *ImageService) SetLocalRepairNotifier(fn func(taskID string)) {
	if s == nil {
		return
	}
	s.localRepairMu.Lock()
	s.onLocalRepairNeeded = fn
	s.localRepairMu.Unlock()
}

func (s *ImageService) notifyLocalRepair(taskID string) {
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" {
		return
	}
	s.localRepairMu.RLock()
	fn := s.onLocalRepairNeeded
	s.localRepairMu.RUnlock()
	if fn != nil {
		fn(id)
	}
}

// MaintenanceEpoch 返回当前进程内单调维护世代号，用于裁决条件与后台恢复栅栏校验。
func (s *ImageService) MaintenanceEpoch() uint64 {
	if s == nil || s.maintenanceEpochFn == nil {
		return 1
	}
	ep := s.maintenanceEpochFn()
	if ep == 0 {
		return 1
	}
	return ep
}

func (s *ImageService) markTaskInFlight(taskID string) func() {
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" {
		return func() {}
	}
	s.inFlightMu.Lock()
	if s.inFlightTasks == nil {
		s.inFlightTasks = make(map[string]struct{})
	}
	s.inFlightTasks[id] = struct{}{}
	s.inFlightMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.inFlightMu.Lock()
			delete(s.inFlightTasks, id)
			s.inFlightMu.Unlock()
		})
	}
}

// IsTaskInFlight 报告给定 taskID 是否正处于当前进程活跃执行期内，防止恢复工作器抢占活跃请求。
func (s *ImageService) IsTaskInFlight(taskID string) bool {
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" {
		return false
	}
	s.inFlightMu.RLock()
	_, ok := s.inFlightTasks[id]
	s.inFlightMu.RUnlock()
	return ok
}

// lockTask 按 taskID 获取任务级互斥锁，释放函数幂等并在无等待者时清理映射表防止内存增长。
func (s *ImageService) lockTask(taskID string) func() {
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" {
		return func() {}
	}
	s.taskLocksMu.Lock()
	if s.taskLocks == nil {
		s.taskLocks = make(map[string]*taskLockEntry)
	}
	entry := s.taskLocks[id]
	if entry == nil {
		entry = &taskLockEntry{}
		s.taskLocks[id] = entry
	}
	entry.refs++
	s.taskLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			s.taskLocksMu.Lock()
			entry.refs--
			if entry.refs <= 0 && s.taskLocks[id] == entry {
				delete(s.taskLocks, id)
			}
			s.taskLocksMu.Unlock()
		})
	}
}

func (s *ImageService) clockNow() time.Time {
	if s == nil || s.now == nil {
		return time.Now().UTC()
	}
	return s.now().UTC()
}

// RecoverOnStartup 在进程启动对外提供流量前扫描持久化账本：
//   - 对 `submitting` / `pending_verification` 任务，先检查图库中是否已存在该 task_id 对应的完整可读图片；
//     若存在（如检查点写入短暂失败后保留的已获图片），直接推进为 `result_saved` 并完成幂等结算与补记用量；
//   - 其余仍为 `submitting`（提交窗口内崩溃中断，无完整图片、受理结果未知）→ 自动转为 `pending_verification`，绝不自动重发；
//   - `result_saved`（图片已写入图库但用量记账前崩溃）→ 自动执行幂等去重用量补记并推进至 `succeeded`。
func (s *ImageService) RecoverOnStartup(ctx context.Context) (RecoverySummary, error) {
	if s == nil || s.store == nil {
		return RecoverySummary{}, errors.New("media: image service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.clockNow()

	// 先加载最新磁盘账本，优先把图库里已完整落盘的 submitting / pending_verification 任务抢救推进为 result_saved，
	// 防止检查点短暂写失败后保住的图片被误降级为 pending_verification 或 failed。
	reloadedDegraded, reloadErr := s.store.Reload(ctx)
	if reloadErr != nil {
		return RecoverySummary{Degraded: reloadedDegraded}, reloadErr
	}
	var deferredLocalRepairIDs []string
	for _, status := range []ExecutionStatus{ExecStatusSubmitting, ExecStatusPendingVerification} {
		candidates := s.store.ListByStatus(status)
		for _, rec := range candidates {
			unlockTask := s.lockTask(rec.TaskID)
			// 先核对 Q5 防重账本是否已结算，避免对已结算记录触发不必要的本地/远端图库回读。
			reconciled, recErr := s.store.ReconcileIfDedupSettled(ctx, rec.TaskID, now.Unix())
			var galleryErr error
			if recErr == nil && !reconciled {
				_, galleryErr = s.tryRecoverTaskFromGalleryWithSource(ctx, rec, now, RecoverySourceStartupGallery)
			}
			unlockTask()
			if recErr != nil {
				return RecoverySummary{Degraded: reloadedDegraded}, recErr
			}
			if galleryErr != nil {
				var replicaErr *galleryReplicaReadError
				if errors.As(galleryErr, &replicaErr) && ctx.Err() == nil {
					// 非数据库致命错误（底层副本/远端 WebDAV 临时读错）：记录脱敏告警并交后续启动状态推进与后台恢复工作器继续处理，
					// 绝不中断整个服务启动或 data_only 备份恢复。
					log.Printf("media startup recovery: skipping transient gallery replica read error (status=%s): %s", status, sanitizePublicErrorMessage(galleryErr.Error()))
					deferredLocalRepairIDs = append(deferredLocalRepairIDs, rec.TaskID)
					continue
				}
				return RecoverySummary{Degraded: reloadedDegraded}, galleryErr
			}
		}
	}

	loaded, toPending, savedList, degraded, err := s.store.InspectAndConvertOnStartup(ctx, now.Unix())
	if err != nil {
		return RecoverySummary{Loaded: loaded, Degraded: degraded || reloadedDegraded}, err
	}
	for _, id := range deferredLocalRepairIDs {
		s.notifyLocalRepair(id)
	}

	summary := RecoverySummary{
		Loaded:                loaded,
		TransitionedToPending: toPending,
		Degraded:              degraded || reloadedDegraded,
	}

	for _, rec := range savedList {
		if err := s.ensureCatalogEntriesForSaved(rec, now); err != nil {
			return summary, err
		}
		won, err := s.settleResultSavedRecord(ctx, rec.TaskID, true)
		if err != nil {
			return summary, err
		}
		if won {
			summary.FinalizedSucceeded++
		}
	}
	return summary, nil
}

// GetExecution 按 TaskID 查询单条脱敏执行记录副本。
func (s *ImageService) GetExecution(taskID string) (ExecutionRecord, bool) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, false
	}
	return s.store.Get(taskID)
}

type pendingDedupLister interface {
	ListPendingVerificationsIncludingDedup(ctx context.Context) ([]ExecutionRecord, error)
}

// ListPendingVerifications 列出所有处于 pending_verification 待人工核验的任务记录
// （SQL 模式下同时合并 Q5 覆盖恢复后仅保留在 jm_dedup_facts 中的孤立待核验记录）。
func (s *ImageService) ListPendingVerifications() []ExecutionRecord {
	if s == nil || s.store == nil {
		return nil
	}
	if lister, ok := s.store.(pendingDedupLister); ok {
		if list, err := lister.ListPendingVerificationsIncludingDedup(context.Background()); err == nil {
			return list
		}
	}
	return s.store.ListByStatus(ExecStatusPendingVerification)
}

// ActiveTaskCount 返回当前正在执行中的图片任务与人工裁决数量（供 Q4 覆盖恢复在途收敛门禁使用）。
func (s *ImageService) ActiveTaskCount() int {
	if s == nil {
		return 0
	}
	n := s.activeTasks.Load()
	if n < 0 {
		return 0
	}
	return int(n)
}

// ResolvePendingVerification 由管理员对处于 pending_verification 的任务执行人工核验裁决。
// 严格要求显式 action（拒绝空动作与未知动作，400）及可选并发/维护世代条件 CAS（过期 409、缺失 404）。
func (s *ImageService) ResolvePendingVerification(ctx context.Context, input ResolvePendingInput) (ExecutionRecord, error) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, errors.New("media: image service is not initialized")
	}
	s.activeTasks.Add(1)
	defer s.activeTasks.Add(-1)
	if ctx == nil {
		ctx = context.Background()
	}
	taskID := strings.TrimSpace(input.TaskID)
	if taskID == "" {
		return ExecutionRecord{}, newServiceError(http.StatusBadRequest, ErrCodeInvalidRequest, ErrTypeInvalidRequest, "task_id is required")
	}

	action := PendingResolutionAction(strings.TrimSpace(string(input.Action)))
	switch action {
	case ResolutionConfirmFailed, ResolutionAllowRetry, ResolutionConfirmSucceeded:
	default:
		return ExecutionRecord{}, newServiceError(
			http.StatusBadRequest,
			ErrCodeInvalidRequest,
			ErrTypeInvalidRequest,
			"explicit pending resolution action is required (confirm_failed, allow_retry, confirm_succeeded)",
		)
	}

	// 对同一 taskID 的人工裁决、幂等图库恢复与后台落库串行化，防止并发互相覆盖或误删胜出方图片。
	unlockTask := s.lockTask(taskID)
	needLocalRepair := false
	defer func() {
		unlockTask()
		if needLocalRepair {
			s.notifyLocalRepair(taskID)
		}
	}()

	cond := input.Condition
	if cond != nil && cond.RequireCondition {
		if strings.TrimSpace(cond.TaskID) != "" && strings.TrimSpace(cond.TaskID) != taskID {
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeStaleResolutionToken,
				ErrTypeInvalidRequest,
				"resolution token does not match target task",
			)
		}
		if cond.MaintenanceEpoch != s.MaintenanceEpoch() {
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeStaleResolutionToken,
				ErrTypeInvalidRequest,
				"resolution token expired after maintenance, restore, or restart; please refresh and retry",
			)
		}
	}

	rec, ok, getErr := s.store.GetStrict(ctx, taskID)
	if getErr != nil {
		return ExecutionRecord{}, newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeUpstreamError,
			ErrTypeServer,
			"failed to load target task state for verification",
		)
	}
	if !ok {
		return ExecutionRecord{}, newServiceError(http.StatusNotFound, ErrCodeInvalidRequest, ErrTypeInvalidRequest, "task not found")
	}
	if rec.Status != ExecStatusPendingVerification {
		return ExecutionRecord{}, newServiceError(
			http.StatusConflict,
			ErrCodeTaskStateConflict,
			ErrTypeInvalidRequest,
			fmt.Sprintf("task %q is in status %q, not pending_verification", taskID, rec.Status),
		)
	}

	if cond != nil && cond.RequireCondition {
		actualSource := PendingSourceImageTask
		if rec.FromDedupFact {
			actualSource = PendingSourceDedupFact
		}
		if cond.Source != actualSource {
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeTaskStateConflict,
				ErrTypeInvalidRequest,
				"task source changed concurrently; please refresh",
			)
		}
		if cond.CallerKind != "" && (rec.CallerKind != cond.CallerKind || rec.CallerID != cond.CallerID) {
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeTaskStateConflict,
				ErrTypeInvalidRequest,
				"task ownership condition mismatch",
			)
		}
		switch cond.Source {
		case PendingSourceImageTask:
			if rec.Version != cond.ExpectedVersion {
				return ExecutionRecord{}, newServiceError(
					http.StatusConflict,
					ErrCodeTaskStateConflict,
					ErrTypeInvalidRequest,
					"task state version changed concurrently; please refresh",
				)
			}
		case PendingSourceDedupFact:
			if strings.TrimSpace(cond.ExpectedFactDigest) == "" || rec.DedupFactDigest != cond.ExpectedFactDigest {
				return ExecutionRecord{}, newServiceError(
					http.StatusConflict,
					ErrCodeTaskStateConflict,
					ErrTypeInvalidRequest,
					"dedup fact state changed concurrently; please refresh",
				)
			}
		default:
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeStaleResolutionToken,
				ErrTypeInvalidRequest,
				"unsupported resolution condition source",
			)
		}
	}

	now := s.clockNow()

	switch action {
	case ResolutionAllowRetry:
		if conflictErr := s.verifySafeForNegativeResolution(ctx, rec); conflictErr != nil {
			return ExecutionRecord{}, conflictErr
		}
		removed, err := s.store.DeletePendingForRetryConditional(ctx, taskID, cond)
		if err != nil {
			return ExecutionRecord{}, err
		}
		if !removed {
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeTaskStateConflict,
				ErrTypeInvalidRequest,
				"task state changed concurrently or is already settled",
			)
		}
		rec.UpdatedAt = now.Unix()
		return rec, nil

	case ResolutionConfirmFailed:
		if conflictErr := s.verifySafeForNegativeResolution(ctx, rec); conflictErr != nil {
			return ExecutionRecord{}, conflictErr
		}
		reason := firstNonEmpty(strings.TrimSpace(input.Reason), "manually verified: upstream did not accept or generation failed")
		failErr := newServiceError(http.StatusBadGateway, ErrCodeUpstreamError, ErrTypeServer, reason)
		updated, changed, err := s.store.TransitionToFailedConditional(ctx, taskID, cond, failErr, input.UpstreamID, rec.OutboundCount, rec.ElapsedMS, now.Unix())
		if err != nil {
			return ExecutionRecord{}, err
		}
		if !changed {
			return ExecutionRecord{}, newServiceError(
				http.StatusConflict,
				ErrCodeTaskStateConflict,
				ErrTypeInvalidRequest,
				"task state changed concurrently or is already settled",
			)
		}
		return updated, nil

	case ResolutionConfirmSucceeded:
		if len(input.RecoveredOutputs) == 0 {
			return ExecutionRecord{}, newServiceError(http.StatusBadRequest, ErrCodeInvalidImage, ErrTypeInvalidRequest, "recovered image outputs are required for confirm_succeeded")
		}
		if rec.RequestedCount > 0 && len(input.RecoveredOutputs) != rec.RequestedCount {
			return ExecutionRecord{}, newServiceError(
				http.StatusBadRequest,
				ErrCodeInvalidImage,
				ErrTypeInvalidRequest,
				fmt.Sprintf("recovered image count (%d) does not match requested count (%d)", len(input.RecoveredOutputs), rec.RequestedCount),
			)
		}
		validated, valErr := s.validateOutputImages(input.RecoveredOutputs)
		if valErr != nil {
			return ExecutionRecord{}, valErr
		}
		// 人工核验落盘图库与推进 result_saved：仅在本地落盘与 DB 提交窗口持有快照协调共享读锁，不包裹远端 WebDAV 上传网络 I/O。
		savedRefs, unlockPersist, saveErr := s.persistImagesToGallery(ctx, rec.TaskID, rec.CallerKind, rec.CallerID, rec.ChannelID, rec.LineID, rec.Model, rec.Operation, rec.TraceID, input.UpstreamID, validated, input.RecoveredOutputs, "", true, now)
		if saveErr != nil {
			unlockPersist()
			return ExecutionRecord{}, saveErr
		}
		if s.beforePendingTransitionHook != nil {
			s.beforePendingTransitionHook(taskID)
		}
		_, transitioned, trErr := s.transitionToResultSavedConditionalWithRetry(ctx, taskID, cond, savedRefs, input.UpstreamID, rec.OutboundCount, rec.ElapsedMS, now.Unix(), "manual_confirm")
		unlockPersist()
		if trErr != nil {
			// 检查点持久化故障时严禁删除已写入图库的合法图片，保留并触发本地修复唤醒。
			needLocalRepair = true
			return ExecutionRecord{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to persist result_saved checkpoint; recovered images were preserved in gallery")
		}
		if !transitioned {
			s.cleanupSavedGalleryItemsForTask(taskID, savedRefs)
			return ExecutionRecord{}, newServiceError(http.StatusConflict, ErrCodeTaskStateConflict, ErrTypeInvalidRequest, "task state changed concurrently")
		}
		if _, err := s.settleResultSavedRecordWithSource(ctx, taskID, false, "manual_confirm"); err != nil {
			needLocalRepair = true
			return ExecutionRecord{}, err
		}
		finalRec, _ := s.store.Get(taskID)
		return finalRec, nil

	default:
		return ExecutionRecord{}, newServiceError(http.StatusBadRequest, ErrCodeInvalidRequest, ErrTypeInvalidRequest, "unsupported pending resolution action")
	}
}

// verifySafeForNegativeResolution 在执行 confirm_failed 或 allow_retry 前核验不存在在途执行、已结算或已存图证据，
// 防止覆盖并发已恢复结果或在图库读错误时盲目释放防重。
func (s *ImageService) verifySafeForNegativeResolution(ctx context.Context, rec ExecutionRecord) *ServiceError {
	if s.IsTaskInFlight(rec.TaskID) || s.store.IsSettling(rec.TaskID) || rec.UsageRecorded {
		return newServiceError(
			http.StatusConflict,
			ErrCodeTaskStateConflict,
			ErrTypeInvalidRequest,
			"task is currently in flight, settling, or already settled",
		)
	}
	reconciled, recErr := s.store.ReconcileIfDedupSettled(ctx, rec.TaskID, s.clockNow().Unix())
	if recErr != nil {
		return newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeUpstreamError,
			ErrTypeServer,
			"failed to verify dedup settlement state before resolution",
		)
	}
	if reconciled {
		return newServiceError(
			http.StatusConflict,
			ErrCodeTaskStateConflict,
			ErrTypeInvalidRequest,
			"task was already settled in dedup ledger; please refresh",
		)
	}
	insp, inspErr := s.inspectTaskGallery(ctx, rec)
	if inspErr != nil {
		return newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeUpstreamError,
			ErrTypeServer,
			"failed to verify gallery artifacts before resolution",
		)
	}
	if insp.State != galleryInspectEmpty {
		return newServiceError(
			http.StatusConflict,
			ErrCodeTaskStateConflict,
			ErrTypeInvalidRequest,
			"saved gallery artifacts already exist for this task; cannot confirm failed or allow retry",
		)
	}
	return nil
}

func emitObserveStage(fn func(stage, status string), stage, status string) {
	if fn == nil {
		return
	}
	fn(stage, status)
}

func emitObserveMeta(fn func(channelID, operation, model string), channelID, operation, model string) {
	if fn == nil {
		return
	}
	fn(channelID, operation, model)
}

func emitObserveRoute(fn func(channelID, lineID string), channelID, lineID string) {
	if fn == nil {
		return
	}
	fn(channelID, lineID)
}

func emitExecutionObservation(fn func(ExecutionObservation), obs ExecutionObservation) {
	if fn == nil {
		return
	}
	fn(obs)
}

func safeAccountLabelFromSnapshot(snap accounts.AccountSnapshot, rawAccountID string) string {
	if snap.Fields != nil {
		for _, key := range []string{"email", "display_name", "user_id"} {
			if raw, ok := snap.Fields[key].(string); ok {
				trimmed := strings.TrimSpace(raw)
				if trimmed != "" && !looksLikeSecretString(trimmed) && len(trimmed) <= 128 &&
					!strings.ContainsAny(trimmed, "\r\n\t") && !strings.Contains(trimmed, "://") {
					san := sanitizePublicErrorMessage(trimmed)
					if san != "" && !strings.Contains(san, "[REDACTED]") {
						return san
					}
				}
			}
		}
	}
	return safeOpaqueAccountID(rawAccountID)
}

// Execute 执行一次完整的图片生成或参考图编辑流程。
func (s *ImageService) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResult, error) {
	obs := ExecutionObservation{
		Model:              strings.TrimSpace(req.Model),
		IdempotencyOutcome: "none",
		RequestedCount:     req.N,
	}
	if obs.RequestedCount <= 0 {
		obs.RequestedCount = 1
	}
	defer func() {
		emitExecutionObservation(req.OnExecutionObserved, obs)
	}()

	if s == nil {
		obs.ErrorStage = observability.StageIngress
		return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeChannelUnavailable, ErrTypeServer, "image service is not initialized")
	}
	s.activeTasks.Add(1)
	defer s.activeTasks.Add(-1)
	if ctx == nil {
		ctx = context.Background()
	}
	emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusStarted)
	if err := ctx.Err(); err != nil {
		obs.ErrorStage = observability.StageIngress
		emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusFailed)
		return ExecuteResult{}, classifyContextError(err)
	}

	startedAt := s.clockNow()

	// 步骤 1：严格前置校验（权限先验！0 选号、0 出站、0 生成计量）。
	norm, valErr := validateAndNormalizeRequest(req, s.resolveModel, s.limits)
	if valErr != nil {
		obs.ErrorStage = observability.StageIngress
		emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusFailed)
		return ExecuteResult{}, valErr
	}
	obs.ChannelID = norm.Model.ChannelID
	if norm.Model.LineID != "" && !strings.EqualFold(strings.TrimSpace(norm.Model.LineID), "auto") {
		obs.LineID = norm.Model.LineID
	}
	obs.Model = norm.Model.ID
	obs.RequestedCount = norm.N
	emitObserveMeta(req.OnMetaResolved, norm.Model.ChannelID, string(norm.Operation), norm.Model.ID)

	// 步骤 2：按来源隔离的持久化幂等检查与并发飞途防重（CallerKind + ":" + CallerID + ":" + IdempotencyKey）。
	fp := computeExecutionFingerprint(norm)
	existing, inFlightConflict, fpConflict, releaseIdemGate, idemErr := s.store.AcquireIdempotencyGate(
		norm.CallerKind,
		norm.CallerID,
		norm.IdempotencyKey,
		fp,
	)
	if idemErr != nil {
		obs.ErrorStage = observability.StageIngress
		emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusFailed)
		return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "image execution store is unavailable")
	}
	defer releaseIdemGate()

	if fpConflict {
		obs.IdempotencyOutcome = "conflict"
		obs.ErrorStage = observability.StageIngress
		emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusFailed)
		return ExecuteResult{}, newServiceError(
			http.StatusConflict,
			ErrCodeIdempotencyConflict,
			ErrTypeInvalidRequest,
			"idempotency key was already used with different request parameters or reference images",
		)
	}
	if inFlightConflict {
		obs.IdempotencyOutcome = "in_progress"
		if existing != nil {
			obs.TaskID = existing.TaskID
		}
		obs.ErrorStage = observability.StageIngress
		emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusFailed)
		return ExecuteResult{}, newServiceError(
			http.StatusConflict,
			ErrCodeRequestInProgress,
			ErrTypeInvalidRequest,
			"an identical request with this idempotency key is currently in progress",
		)
	}
	if existing != nil {
		res, err := s.handleExistingExecution(ctx, norm, *existing)
		obs.TaskID = existing.TaskID
		obs.ChannelID = firstNonEmpty(existing.ChannelID, obs.ChannelID)
		if line := firstNonEmpty(existing.LineID, obs.LineID); line != "" && !strings.EqualFold(strings.TrimSpace(line), "auto") {
			obs.LineID = line
		}
		obs.Model = firstNonEmpty(existing.Model, obs.Model)
		obs.AccountID = safeOpaqueAccountID(existing.AccountID)
		if obs.AccountLabel == "" {
			obs.AccountLabel = obs.AccountID
		}
		obs.ProxySource = sanitizeProxySourceLabel(existing.ProxySource)
		obs.OutboundAttempts = 0
		if err == nil {
			obs.IdempotencyOutcome = "replayed"
			obs.SucceededCount = len(res.Data)
			obs.TaskID = firstNonEmpty(res.TaskID, obs.TaskID)
			emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusOK)
		} else {
			obs.ErrorStage = observability.StageIngress
			emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusFailed)
			var svcErr *ServiceError
			if errors.As(err, &svcErr) && svcErr != nil {
				switch svcErr.Code {
				case ErrCodeVerificationPending:
					obs.IdempotencyOutcome = "pending_verification"
				case ErrCodeRequestInProgress:
					obs.IdempotencyOutcome = "in_progress"
				case ErrCodeIdempotencyConflict:
					obs.IdempotencyOutcome = "conflict"
				default:
					obs.IdempotencyOutcome = "replayed"
				}
			} else {
				obs.IdempotencyOutcome = "replayed"
			}
		}
		return res, err
	}
	emitObserveStage(req.OnStage, observability.StageIngress, observability.StageStatusOK)

	// 步骤 3：风控预检、按渠道+线路隔离选号（含 UploadCooldown、DailyLimit 与 KnownZero 过滤）、
	// 解析实际执行线路后再隔离校验熔断器与速率预算，最后校验强制代理出口。
	resolved := norm.Model
	cooldownScope := operationCooldownScope(norm.Operation)
	emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusStarted)

	// 3.1 渠道级与显式线路级风控冷却预检
	if gate := s.cooldown.Check(resolved.ChannelID, "", cooldownScope); !gate.Allowed {
		obs.ErrorStage = observability.StageAccountSelect
		emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
		return ExecuteResult{}, serviceErrorFromGate(gate)
	}
	if resolved.LineID != "" && !strings.EqualFold(resolved.LineID, "auto") {
		if gate := s.cooldown.Check(resolved.ChannelID, "", resolved.LineID); !gate.Allowed {
			obs.ErrorStage = observability.StageAccountSelect
			emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
			return ExecuteResult{}, serviceErrorFromGate(gate)
		}
	}

	// 3.2 按渠道、线路授权（自动分流或限定 web/codex）、单号每日软上限与双轨冷却选号
	res, accountSnap, effectiveLine, selErr := s.selectAccountForModel(ctx, resolved, norm.Operation, norm.AllowedRoutes)
	if selErr != nil {
		obs.ErrorStage = observability.StageAccountSelect
		emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
		return ExecuteResult{}, selErr
	}
	accountReleased := false
	releaseAccount := func() {
		if !accountReleased {
			s.pool.Release(res)
			accountReleased = true
		}
	}
	defer releaseAccount()

	if effectiveLine != "" {
		resolved.LineID = effectiveLine
		norm.Model.LineID = effectiveLine
	}
	obs.ChannelID = resolved.ChannelID
	if resolved.LineID != "" && !strings.EqualFold(strings.TrimSpace(resolved.LineID), "auto") {
		obs.LineID = resolved.LineID
	}
	obs.AccountID = safeOpaqueAccountID(res.AccountID)
	obs.AccountLabel = safeAccountLabelFromSnapshot(accountSnap, res.AccountID)
	if resolved.ChannelID != "" && resolved.LineID != "" && !strings.EqualFold(resolved.LineID, "auto") {
		emitObserveRoute(req.OnRouteAssigned, resolved.ChannelID, resolved.LineID)
	}
	if effectiveLine != "" {
		if gate := s.cooldown.Check(resolved.ChannelID, "", effectiveLine); !gate.Allowed {
			obs.ErrorStage = observability.StageAccountSelect
			emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
			return ExecuteResult{}, serviceErrorFromGate(gate)
		}
	}

	// 3.3 对选定账号再次执行 CooldownTracker 校验（绝不换号绕过！）；
	// Codex 线路编辑直接内嵌参考图不走网页上传，豁免 upload 冷却轨道仅校验 image 轨道。
	accountCooldownScope := cooldownScope
	if norm.Operation == OpEdit && strings.EqualFold(resolved.ChannelID, "chatgpt") && strings.EqualFold(resolved.LineID, "codex") {
		accountCooldownScope = "image"
	}
	if gate := s.cooldown.Check(resolved.ChannelID, res.AccountID, accountCooldownScope); !gate.Allowed {
		obs.ErrorStage = observability.StageAccountSelect
		emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
		return ExecuteResult{}, serviceErrorFromGate(gate)
	}

	// 3.4 线路级熔断器预检（Web 与 Codex 独立熔断；带世代 CircuitPermit 防旧慢请求迟到误清后续熔断）
	circuitResource := circuitResourceKey(resolved.LineID)
	var (
		circuitPermit  policy.CircuitPermit
		probeChecked   bool
		circuitSettled bool
	)
	if s.circuit != nil {
		permit, allowed := s.circuit.AllowWithPermit(resolved.ChannelID, circuitResource)
		if !allowed {
			obs.ErrorStage = observability.StageAccountSelect
			emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
			return ExecuteResult{}, newServiceError(
				http.StatusServiceUnavailable,
				ErrCodeCircuitOpen,
				ErrTypeServer,
				fmt.Sprintf("channel %q circuit breaker is open due to consecutive upstream transport failures", resolved.ChannelID),
			)
		}
		circuitPermit = permit
		probeChecked = true
	}
	releaseCircuitOnAbort := func() {
		if !circuitSettled && probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		circuitSettled = true
	}
	defer func() {
		if !circuitSettled {
			releaseCircuitOnAbort()
		}
	}()

	// 3.5 线路级请求速率预算预检（Web 与 Codex 独立预算，且本地冷却拦截不消耗预算）
	var rateLease policy.RateLease
	if s.budget != nil {
		lease, ok := s.budget.TryAcquire(resolved.ChannelID, circuitResource)
		if !ok {
			releaseCircuitOnAbort()
			obs.ErrorStage = observability.StageAccountSelect
			emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusFailed)
			return ExecuteResult{}, &ServiceError{
				HTTPStatus:     http.StatusTooManyRequests,
				Code:           ErrCodeRateLimitExceeded,
				Type:           ErrTypeRateLimit,
				Message:        "local rate budget exceeded; please retry shortly",
				RetryAfterSecs: 1,
			}
		}
		rateLease = lease
		defer rateLease.Release()
	}
	emitObserveMeta(req.OnMetaResolved, resolved.ChannelID, string(norm.Operation), resolved.ID)
	emitObserveStage(req.OnStage, observability.StageAccountSelect, observability.StageStatusOK)

	// 3.6 强制代理出口解析、并发租约申请与校验（必须代理时不可静默直连，节点并发满载或不可用立即释放账号租约并返回 429/503）
	emitObserveStage(req.OnStage, observability.StageProxyResolve, observability.StageStatusStarted)
	proxyURL, requireProxy, proxySource, skipSSLVerify, releaseProxyLease, proxyErr := s.resolveOutboundProxy(ctx, resolved, accountSnap)
	obs.ProxySource = sanitizeProxySourceLabel(proxySource)
	if proxyErr != nil {
		releaseAccount()
		releaseCircuitOnAbort()
		obs.ErrorStage = observability.StageProxyResolve
		emitObserveStage(req.OnStage, observability.StageProxyResolve, observability.StageStatusFailed)
		s.appendFailureCallLog(ctx, norm, "", res.AccountID, proxySource, 0, startedAt, proxyErr)
		return ExecuteResult{}, proxyErr
	}
	defer releaseProxyLease()
	emitObserveStage(req.OnStage, observability.StageProxyResolve, observability.StageStatusOK)

	// 步骤 4：出站前持久化提交意图 `submitting`，调用渠道执行器，校验输出图片并执行唯一 CAS 记账。
	taskID := s.allocateTaskID()
	traceID := firstNonEmpty(norm.TraceID, norm.RequestID, taskID)
	nowUnix := s.clockNow().Unix()

	// 在 SaveSubmitting 前即登记进程内活跃任务表，并在 Execute 返回前卸载；
	// 卸载后再按需触发本地修复唤醒，确保恢复工作器绝不抢占活跃请求、也不因竞态误跳过。
	releaseInFlight := s.markTaskInFlight(taskID)
	needLocalRepair := false
	defer func() {
		releaseInFlight()
		if needLocalRepair {
			s.notifyLocalRepair(taskID)
		}
	}()

	submittingRec := ExecutionRecord{
		TaskID:         taskID,
		ScopeKey:       PublicScopeKey(norm.CallerKind, norm.CallerID, norm.IdempotencyKey),
		CallerKind:     norm.CallerKind,
		CallerID:       norm.CallerID,
		CallerName:     norm.CallerName,
		IdempotencyKey: norm.IdempotencyKey,
		Fingerprint:    fp,
		RequestID:      norm.RequestID,
		TraceID:        traceID,
		Operation:      norm.Operation,
		ChannelID:      resolved.ChannelID,
		LineID:         resolved.LineID,
		Model:          resolved.ID,
		ResponseFormat: norm.ResponseFormat,
		AccountID:      safeOpaqueAccountID(res.AccountID),
		ProxySource:    proxySource,
		RequestedCount: norm.N,
		OutboundCount:  norm.N,
		Status:         ExecStatusSubmitting,
		CreatedAt:      nowUnix,
		UpdatedAt:      nowUnix,
	}
	if err := s.store.SaveSubmitting(ctx, submittingRec); err != nil {
		releaseProxyLease()
		releaseAccount()
		releaseCircuitOnAbort()
		obs.ErrorStage = observability.StageIngress
		var scopeConflict *ExecutionScopeConflictError
		if errors.As(err, &scopeConflict) {
			if scopeConflict.FingerprintMismatch {
				obs.IdempotencyOutcome = "conflict"
				return ExecuteResult{}, newServiceError(
					http.StatusConflict,
					ErrCodeIdempotencyConflict,
					ErrTypeInvalidRequest,
					"idempotency key was already used with different request parameters or reference images",
				)
			}
			obs.IdempotencyOutcome = "in_progress"
			return ExecuteResult{}, newServiceError(
				http.StatusConflict,
				ErrCodeRequestInProgress,
				ErrTypeInvalidRequest,
				"an identical request with this idempotency key is currently in progress",
			)
		}
		return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to persist submission intent before outbound request")
	}
	obs.TaskID = taskID
	if norm.IdempotencyKey != "" {
		obs.IdempotencyOutcome = "created"
	}

	// 受理检查点同步回调：一旦渠道解析到可信上游受理号立即落盘；
	// 即使写库短暂失败，也记录 acceptedByUpstream=true 保证后续任何异常绝不标 failed 或释放防重。
	var (
		acceptedMu         sync.Mutex
		acceptedByUpstream bool
		lastAcceptedMeta   *RecoveryMetadata
	)
	accountSubjectHash := ComputeAccountSubjectHash(resolved.ChannelID, res.AccountID, accountSubjectView(accountSnap))
	onAccepted := func(cbCtx context.Context, report AcceptanceReport) error {
		mode := strings.TrimSpace(report.Mode)
		if mode == "" {
			mode = RecoveryModeLocalOnly
		}
		taskIDs := make([]string, 0, len(report.TaskIDs))
		for _, tid := range report.TaskIDs {
			if trimmed := strings.TrimSpace(tid); trimmed != "" {
				taskIDs = append(taskIDs, trimmed)
			}
		}
		expectedCnt := report.ExpectedCount
		if expectedCnt <= 0 {
			expectedCnt = norm.N
		}
		capability := RecoveryCapabilityNone
		if mode == RecoveryModeVivifyTask || mode == RecoveryModeIglyQueued {
			capability = RecoveryCapabilityPollTask
		}
		meta := RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                mode,
			Capability:          capability,
			Source:              RecoverySourceCheckpoint,
			ProviderBaseURLHash: ComputeProviderBaseURLHash(report.ProviderBaseURL),
			AccountSubjectHash:  accountSubjectHash,
			RequireProxy:        requireProxy,
			ExpectedCount:       expectedCnt,
			TaskIDs:             taskIDs,
			Complete:            report.Complete,
			MaxExternalAttempts: s.maxExternalAttempts,
			MaxLocalAttempts:    s.maxLocalAttempts,
		}
		if meta.Complete && (mode == RecoveryModeVivifyTask || mode == RecoveryModeIglyQueued) && !meta.CanAutoPollUpstream() {
			meta.Complete = false
			meta.ReasonCode = "acceptance_checkpoint_incomplete"
		}
		if strings.TrimSpace(meta.AccountSubjectHash) == "" {
			meta.ExternalDisabled = true
			meta.Capability = RecoveryCapabilityNone
			if meta.ReasonCode == "" {
				meta.ReasonCode = "account_subject_unverifiable"
			}
		}

		acceptedMu.Lock()
		acceptedByUpstream = true
		lastAcceptedMeta = meta.Clone()
		acceptedMu.Unlock()

		saveCtx := cbCtx
		var cancelSave context.CancelFunc
		if saveCtx == nil || saveCtx.Err() != nil {
			saveCtx, cancelSave = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelSave()
		}
		return s.store.SaveAcceptanceCheckpoint(saveCtx, taskID, meta, s.clockNow().Unix())
	}

	providerReq := buildProviderRequest(taskID, traceID, norm, res.AccountID, accountSnap, proxyURL, requireProxy, skipSSLVerify, onAccepted, req.OnSubStage)
	emitObserveStage(req.OnStage, observability.StageUpstreamExecute, observability.StageStatusStarted)
	output, execErr := s.executor.Execute(ctx, providerReq)
	releaseProxyLease()
	elapsedMS := elapsedMillis(startedAt, s.clockNow())

	acceptedMu.Lock()
	wasAccepted := acceptedByUpstream
	acceptedMetaSnap := lastAcceptedMeta.Clone()
	acceptedMu.Unlock()

	if execErr != nil {
		releaseAccount()
		obs.ErrorStage = observability.StageUpstreamExecute
		emitObserveStage(req.OnStage, observability.StageUpstreamExecute, observability.StageStatusFailed)
		svcErr, triggerRepair, outboundAttempted := s.handleProviderExecutionError(
			ctx,
			norm,
			taskID,
			res.AccountID,
			proxySource,
			circuitResource,
			circuitPermit,
			probeChecked,
			startedAt,
			elapsedMS,
			wasAccepted,
			acceptedMetaSnap,
			execErr,
		)
		obs.OutboundAttempts = outboundAttempted
		if triggerRepair {
			needLocalRepair = true
		}
		circuitSettled = true
		return ExecuteResult{}, svcErr
	}

	outboundCount := output.OutboundCount
	if outboundCount <= 0 {
		outboundCount = norm.N
	}
	obs.OutboundAttempts = outboundCount

	// 4.1 严格核验输出张数与真实图像载荷（绝不截断或补张；一旦上游返回结果，任何张数/验图故障一律转 pending_verification）。
	var (
		validatedOutputs []ValidatedImage
		outValErr        *ServiceError
		outFailReason    string
	)
	switch {
	case len(output.Images) == 0:
		outValErr = newServiceError(
			http.StatusBadGateway,
			ErrCodeUpstreamError,
			ErrTypeServer,
			"upstream provider returned zero output images",
		)
		outFailReason = "output_empty"
	case len(output.Images) != norm.N:
		outValErr = newServiceError(
			http.StatusBadGateway,
			ErrCodeUpstreamError,
			ErrTypeServer,
			fmt.Sprintf("upstream provider returned %d output images, expected %d", len(output.Images), norm.N),
		)
		outFailReason = "output_count_mismatch"
	default:
		validatedOutputs, outValErr = s.validateOutputImages(output.Images)
		if outValErr != nil {
			outFailReason = "output_validation_failed"
		}
	}

	// 一旦上游执行返回，后续图库落盘、终态推进与去重记账一律使用受控独立上下文收尾，
	// 防止客户端中途断连（请求 ctx 取消）导致已扣费图片被回滚、用量漏记或任务卡在 submitting。
	// 启用副本管理器时按输出张数动态伸缩超时（下限 30s），确保多图（如 n=4）遇 WebDAV 超时回落暂存时不会因总超时耗尽而误回滚。
	commitTimeout := 15 * time.Second
	if s.replicaManager != nil {
		commitTimeout = 15*time.Second + time.Duration(len(validatedOutputs))*15*time.Second
		if commitTimeout < 30*time.Second {
			commitTimeout = 30 * time.Second
		}
	}
	commitCtx, cancelCommit := context.WithTimeout(context.Background(), commitTimeout)
	defer cancelCommit()

	if outValErr != nil {
		releaseAccount()
		obs.ErrorStage = observability.StageUpstreamExecute
		emitObserveStage(req.OnStage, observability.StageUpstreamExecute, observability.StageStatusFailed)
		if probeChecked && s.circuit != nil {
			s.circuit.RecordFailureWithPermit(circuitPermit)
		}
		circuitSettled = true
		if s.transitionPostAcceptToPending(
			commitCtx,
			taskID,
			output.UpstreamID,
			outValErr.Message,
			outboundCount,
			elapsedMS,
			s.clockNow().Unix(),
			acceptedMetaSnap,
			outFailReason,
			s.recoveryInitialBackoff,
		) {
			needLocalRepair = true
		}
		s.appendFailureCallLog(commitCtx, norm, taskID, res.AccountID, proxySource, outboundCount, startedAt, outValErr)
		return ExecuteResult{}, outValErr
	}
	emitObserveStage(req.OnStage, observability.StageUpstreamExecute, observability.StageStatusOK)

	// 释放账号并发槽位并推进健康/熔断成功观测（严格遵守未到期冷却与人工验证门禁）。
	releaseAccount()
	poolOp := accounts.OperationImage
	if norm.Operation == OpEdit {
		poolOp = accounts.OperationEdit
	}
	s.pool.RecordAttemptSuccess(res.AccountID, poolOp, startedAt)
	s.pool.RecordDailyImageUsage(res.AccountID, len(validatedOutputs), s.clockNow())
	s.cooldown.RecordSuccessAt(resolved.ChannelID, res.AccountID, accountCooldownScope, startedAt)
	if probeChecked && s.circuit != nil {
		s.circuit.RecordSuccessWithPermit(circuitPermit)
	}
	circuitSettled = true

	// 4.2 + 4.3 将有效图片写入图库并推进 `result_saved` 检查点：
	// WebDAV 远端网络上传在获取 SnapshotCoordinator 读锁前完成，仅在本地文件写入与短事务 DB 提交窗口持锁，
	// 既避免在线备份读到中间状态，又确保慢速远端网络绝不阻塞在线备份 LockSnapshot()。
	emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusStarted)
	now := s.clockNow()
	savedRefs, unlockPersist, saveErr := s.persistImagesToGallery(
		commitCtx,
		taskID,
		norm.CallerKind,
		norm.CallerID,
		resolved.ChannelID,
		resolved.LineID,
		resolved.ID,
		norm.Operation,
		traceID,
		output.UpstreamID,
		validatedOutputs,
		output.Images,
		output.RevisedPrompt,
		false,
		now,
	)
	if saveErr != nil {
		unlockPersist()
		obs.ErrorStage = observability.StageResultSave
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
		// 上游已返回有效结果但图库保存失败：一律转入 pending_verification（绝不标 failed 释放防重！）。
		if s.transitionPostAcceptToPending(
			commitCtx,
			taskID,
			output.UpstreamID,
			saveErr.Message,
			outboundCount,
			elapsedMS,
			now.Unix(),
			acceptedMetaSnap,
			"gallery_save_failed",
			s.recoveryInitialBackoff,
		) {
			needLocalRepair = true
		}
		s.appendFailureCallLog(commitCtx, norm, taskID, res.AccountID, proxySource, outboundCount, startedAt, saveErr)
		return ExecuteResult{}, saveErr
	}

	// 4.3 持久化 `result_saved` 检查点（先确保图库结果可读，再进入终态记账）。
	// 若检查点写入发生短暂磁盘/DB故障，执行有限次短退避重试；重试仍失败时严禁删除已落盘的图库图片或将任务标为 failed，
	// 而是保留图库文件与索引并唤醒本地修复工作器自动完成结算。
	_, transitioned, trErr := s.transitionToResultSavedWithRetry(
		commitCtx,
		taskID,
		savedRefs,
		output.UpstreamID,
		outboundCount,
		elapsedMS,
		now.Unix(),
	)
	unlockPersist()
	if trErr != nil {
		needLocalRepair = true
		obs.ErrorStage = observability.StageResultSave
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
		svcErr := newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to persist result_saved checkpoint; generated images were preserved in gallery for recovery")
		s.appendFailureCallLog(commitCtx, norm, taskID, res.AccountID, proxySource, outboundCount, startedAt, svcErr)
		return ExecuteResult{}, svcErr
	}
	if !transitioned {
		if latest, ok := s.store.Get(taskID); ok && (latest.Status == ExecStatusResultSaved || latest.Status == ExecStatusSucceeded) {
			if latest.Status == ExecStatusResultSaved {
				won, err := s.settleResultSavedRecord(commitCtx, taskID, false)
				if err != nil {
					needLocalRepair = true
					obs.ErrorStage = observability.StageResultSave
					emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
					return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to finalize usage settlement")
				}
				if refreshed, ok2 := s.store.Get(taskID); ok2 {
					latest = refreshed
				}
				if !won && latest.Status != ExecStatusSucceeded {
					obs.ErrorStage = observability.StageResultSave
					emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
					return ExecuteResult{}, newServiceError(
						http.StatusConflict,
						ErrCodeRequestInProgress,
						ErrTypeInvalidRequest,
						"an identical request with this idempotency key is currently finalizing",
					)
				}
			}
			execRes, buildErr := s.buildExecuteResultFromSaved(norm.ResponseFormat, norm.BaseURL, latest, validatedOutputs, false)
			if buildErr != nil {
				obs.ErrorStage = observability.StageResultSave
				emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
			} else {
				obs.SucceededCount = len(execRes.Data)
				emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusOK)
			}
			return execRes, buildErr
		}
		needLocalRepair = true
		obs.ErrorStage = observability.StageResultSave
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
		svcErr := newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to persist result_saved checkpoint; task state changed concurrently")
		s.appendFailureCallLog(commitCtx, norm, taskID, res.AccountID, proxySource, outboundCount, startedAt, svcErr)
		return ExecuteResult{}, svcErr
	}

	if s.afterResultSavedHook != nil {
		if hookErr := s.afterResultSavedHook(taskID); hookErr != nil {
			needLocalRepair = true
			obs.ErrorStage = observability.StageResultSave
			emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
			return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, hookErr.Error())
		}
	}

	// 4.4 CAS 推进至 `succeeded`：唯一获胜方执行幂等去重用量记账与脱敏成功调用日志写入。
	won, err := s.settleResultSavedRecord(commitCtx, taskID, false)
	if err != nil {
		needLocalRepair = true
		obs.ErrorStage = observability.StageResultSave
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
		return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to finalize usage settlement")
	}

	finalRec, _ := s.store.Get(taskID)
	if !won && finalRec.Status != ExecStatusSucceeded {
		obs.ErrorStage = observability.StageResultSave
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
		return ExecuteResult{}, newServiceError(
			http.StatusConflict,
			ErrCodeRequestInProgress,
			ErrTypeInvalidRequest,
			"an identical request with this idempotency key is currently finalizing",
		)
	}
	execRes, buildErr := s.buildExecuteResultFromSaved(norm.ResponseFormat, norm.BaseURL, finalRec, validatedOutputs, false)
	if buildErr != nil {
		obs.ErrorStage = observability.StageResultSave
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusFailed)
	} else {
		obs.SucceededCount = len(execRes.Data)
		emitObserveStage(req.OnStage, observability.StageResultSave, observability.StageStatusOK)
	}
	return execRes, buildErr
}

func (s *ImageService) handleExistingExecution(ctx context.Context, norm normalizedExecuteRequest, existing ExecutionRecord) (ExecuteResult, error) {
	switch existing.Status {
	case ExecStatusSubmitting:
		// 若原协程已退出（非当前活跃执行期）但因检查点短暂写失败留在 submitting，
		// 在任务级临界区内检查图库是否已保留完整图片，若存在则推进为 result_saved 并幂等结算重放返回。
		if !s.IsTaskInFlight(existing.TaskID) {
			unlockTask := s.lockTask(existing.TaskID)
			recovered := false
			if latest, ok := s.store.Get(existing.TaskID); ok {
				existing = latest
				if latest.Status == ExecStatusSubmitting {
					if recOK, recErr := s.tryRecoverTaskFromGalleryWithSource(ctx, latest, s.clockNow(), RecoverySourceGalleryLocal); recErr == nil && recOK {
						recovered = true
					}
				} else if latest.Status == ExecStatusResultSaved || latest.Status == ExecStatusSucceeded {
					recovered = true
				}
			}
			unlockTask()
			if recovered {
				if latest, ok := s.store.Get(existing.TaskID); ok {
					existing = latest
				}
				if existing.Status == ExecStatusResultSaved {
					won, settleErr := s.settleResultSavedRecordWithSource(ctx, existing.TaskID, false, RecoverySourceGalleryLocal)
					if settleErr != nil {
						return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to finalize preserved image execution")
					}
					if refreshed, ok := s.store.Get(existing.TaskID); ok {
						existing = refreshed
					}
					if !won && existing.Status != ExecStatusSucceeded {
						return ExecuteResult{}, newServiceError(
							http.StatusConflict,
							ErrCodeRequestInProgress,
							ErrTypeInvalidRequest,
							"an identical request with this idempotency key is currently finalizing",
						)
					}
				}
				if existing.Status == ExecStatusSucceeded {
					return s.buildExecuteResultFromSaved(norm.ResponseFormat, norm.BaseURL, existing, nil, true)
				}
			}
		}
		return ExecuteResult{}, newServiceError(
			http.StatusConflict,
			ErrCodeRequestInProgress,
			ErrTypeInvalidRequest,
			"an identical request with this idempotency key is currently in progress",
		)

	case ExecStatusPendingVerification:
		return ExecuteResult{}, newServiceError(
			http.StatusConflict,
			ErrCodeVerificationPending,
			ErrTypeInvalidRequest,
			"previous submission disconnected with uncertain upstream status; manual verification is required before retry",
		)

	case ExecStatusResultSaved:
		if s.store.IsSettling(existing.TaskID) {
			return ExecuteResult{}, newServiceError(
				http.StatusConflict,
				ErrCodeRequestInProgress,
				ErrTypeInvalidRequest,
				"an identical request with this idempotency key is currently finalizing",
			)
		}
		won, err := s.settleResultSavedRecord(ctx, existing.TaskID, true)
		if err != nil {
			return ExecuteResult{}, newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "failed to finalize saved image execution")
		}
		refreshed, ok := s.store.Get(existing.TaskID)
		if ok {
			existing = refreshed
		}
		if !won && existing.Status != ExecStatusSucceeded {
			return ExecuteResult{}, newServiceError(
				http.StatusConflict,
				ErrCodeRequestInProgress,
				ErrTypeInvalidRequest,
				"an identical request with this idempotency key is currently finalizing",
			)
		}
		return s.buildExecuteResultFromSaved(norm.ResponseFormat, norm.BaseURL, existing, nil, true)

	case ExecStatusSucceeded:
		return s.buildExecuteResultFromSaved(norm.ResponseFormat, norm.BaseURL, existing, nil, true)

	case ExecStatusFailed:
		status := existing.ErrorHTTPStatus
		if status < 400 {
			status = http.StatusBadGateway
		}
		return ExecuteResult{}, &ServiceError{
			HTTPStatus:     status,
			Code:           firstNonEmpty(existing.ErrorCode, ErrCodeUpstreamError),
			Type:           firstNonEmpty(existing.ErrorType, ErrTypeServer),
			Message:        firstNonEmpty(existing.ErrorMessage, "previous execution with this idempotency key failed"),
			RetryAfterSecs: existing.RetryAfterSecs,
		}

	default:
		return ExecuteResult{}, newServiceError(
			http.StatusConflict,
			ErrCodeRequestInProgress,
			ErrTypeInvalidRequest,
			"execution record is in an intermediate state",
		)
	}
}

func (s *ImageService) effectiveDailyLimit(channelID string) int {
	if s == nil || s.dailyLimitProvider == nil || !strings.EqualFold(strings.TrimSpace(channelID), "chatgpt") {
		return 0
	}
	if limit := s.dailyLimitProvider(); limit > 0 {
		return limit
	}
	return 0
}

func (s *ImageService) selectAccountForModel(
	ctx context.Context,
	resolved ResolvedModel,
	op Operation,
	allowedRoutes []string,
) (accounts.Reservation, accounts.AccountSnapshot, string, *ServiceError) {
	poolOp := accounts.OperationImage
	requireUpload := false
	if op == OpEdit {
		poolOp = accounts.OperationEdit
		requireUpload = true
	}

	dailyLimit := s.effectiveDailyLimit(resolved.ChannelID)
	// 通过 Filter.LineID 与 AllowedRoutes 在号池互斥锁内原子执行线路白名单、双轨冷却与每日软上限过滤。
	lineFilter := accounts.Filter{
		ChannelID:     resolved.ChannelID,
		LineID:        resolved.LineID,
		AllowedRoutes: allowedRoutes,
		DailyLimit:    dailyLimit,
		RequireSlot:   true,
		Mode:          accounts.SelectModeImage,
		Operation:     poolOp,
		RequireUpload: requireUpload,
	}

	res, err := s.pool.Select(ctx, accounts.SelectOptions{
		Filter:           lineFilter,
		Wait:             false,
		AllowUnconfirmed: true,
		RejectKnownZero:  true,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return accounts.Reservation{}, accounts.AccountSnapshot{}, "", classifyContextError(err)
		}
		if errors.Is(err, accounts.ErrQuotaExhausted) {
			return accounts.Reservation{}, accounts.AccountSnapshot{}, "", newServiceError(
				http.StatusTooManyRequests,
				ErrCodeInsufficientQuota,
				ErrTypeRateLimit,
				fmt.Sprintf("confirmed upstream image quota exhausted for channel %q", resolved.ChannelID),
			)
		}
		if errors.Is(err, accounts.ErrDailyLimitReached) {
			return accounts.Reservation{}, accounts.AccountSnapshot{}, "", &ServiceError{
				HTTPStatus: http.StatusTooManyRequests,
				Code:       ErrCodeRateLimitExceeded,
				Type:       ErrTypeRateLimit,
				Message:    fmt.Sprintf("all selectable accounts reached daily image soft limit for channel %q", resolved.ChannelID),
			}
		}
		lineCandidates := s.pool.Snapshot(accounts.Filter{
			ChannelID:     resolved.ChannelID,
			LineID:        resolved.LineID,
			AllowedRoutes: allowedRoutes,
			Mode:          accounts.SelectModeImage,
		})
		// 若该线路存在正常未禁用的候选账号，但当前全部因待人工验证暂停或限流冷却不可选，
		// 精确返回 403 verification_required 或 429 rate_limit_exceeded（附 Retry-After），遵守 R7 风控语义。
		if blockedErr := s.diagnoseBlockedLineCandidates(resolved, op, requireUpload, allowedRoutes, dailyLimit, lineCandidates); blockedErr != nil {
			return accounts.Reservation{}, accounts.AccountSnapshot{}, "", blockedErr
		}
		return accounts.Reservation{}, accounts.AccountSnapshot{}, "", newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeNoAvailableAccount,
			ErrTypeServer,
			fmt.Sprintf("no selectable upstream account available for channel %q", resolved.ChannelID),
		)
	}

	snap, ok := s.pool.GetAccount(res.AccountID)
	effectiveLine := resolved.LineID
	if ok && strings.EqualFold(resolved.ChannelID, "chatgpt") && (effectiveLine == "" || strings.EqualFold(effectiveLine, "auto")) {
		effectiveLine = accounts.ResolveEffectiveLine(snap, allowedRoutes)
	}
	if !ok || !accountMatchesChannelLine(snap, resolved.ChannelID, effectiveLine) {
		s.pool.Release(res)
		return accounts.Reservation{}, accounts.AccountSnapshot{}, "", newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeNoAvailableAccount,
			ErrTypeServer,
			"selected account is no longer available",
		)
	}
	// 防御校验：当密钥显式限定 ChatGPT 线路白名单时，强制核验最终 effectiveLine 属于 allowedRoutes，
	// 绝不允许越权跨线扣费。
	if len(allowedRoutes) > 0 && strings.EqualFold(resolved.ChannelID, "chatgpt") && !routeAllowed(allowedRoutes, effectiveLine) {
		s.pool.Release(res)
		return accounts.Reservation{}, accounts.AccountSnapshot{}, "", newServiceError(
			http.StatusForbidden,
			ErrCodePermissionDenied,
			ErrTypePermission,
			fmt.Sprintf("API key is not authorized for chatgpt %q line", effectiveLine),
		)
	}
	return res, snap, effectiveLine, nil
}

func routeAllowed(allowedRoutes []string, targetLine string) bool {
	target := strings.ToLower(strings.TrimSpace(targetLine))
	if target == "" {
		return false
	}
	for _, raw := range allowedRoutes {
		if strings.ToLower(strings.TrimSpace(raw)) == target {
			return true
		}
	}
	return false
}

// accountMatchesChannelLine 严格校验账号是否获准在目标渠道的指定线路上执行（R12 / AC12）。
// 对 chatgpt 双线路：
//   - 若账号 Fields["line"] 显式指定了线路（如 "web" 或 "codex"），必须严格匹配目标 LineID；
//   - 若目标为 "codex"，允许 IsCodex == true、SourceType == "codex" 或 SourceType == "chatgpt" 的账号；
//   - 若目标为 "web"，允许非显式限定为 "codex" 的 ChatGPT 账号（含 "web"、"chatgpt" 及同时兼容网页的 Codex 账号）。
func accountMatchesChannelLine(snap accounts.AccountSnapshot, channelID, lineID string) bool {
	ch := strings.ToLower(strings.TrimSpace(channelID))
	line := strings.ToLower(strings.TrimSpace(lineID))
	if ch != "chatgpt" || line == "" || line == "auto" {
		return true
	}

	if snap.Fields != nil {
		if explicitLine := strings.ToLower(strings.TrimSpace(asString(snap.Fields["line"]))); explicitLine != "" {
			if explicitLine == "both" || explicitLine == "all" || explicitLine == "auto" {
				return true
			}
			return explicitLine == line
		}
	}

	src := strings.ToLower(strings.TrimSpace(snap.SourceType))
	switch line {
	case "codex":
		return snap.IsCodex || src == "codex" || src == "chatgpt"
	case "web":
		return src == "web" || src == "chatgpt" || src == "" || src == "codex" || snap.IsCodex
	default:
		return false
	}
}

func (s *ImageService) diagnoseBlockedLineCandidates(
	resolved ResolvedModel,
	op Operation,
	requireUpload bool,
	allowedRoutes []string,
	dailyLimit int,
	candidates []accounts.AccountSnapshot,
) *ServiceError {
	if len(candidates) == 0 {
		return nil
	}
	now := s.clockNow()
	scope := operationCooldownScope(op)

	activeCandidates := 0
	verificationCount := 0
	var verificationReason string
	cooldownCount := 0
	dailyLimitedCount := 0
	var minRetryAfter time.Duration

	for _, acc := range candidates {
		if accounts.IsDisabledAccount(acc) ||
			accounts.IsDeadStatus(acc.Status) ||
			accounts.IsLimitedStatus(acc.Status) ||
			s.pool.IsFreshKnownZero(acc, now) {
			continue
		}
		activeCandidates++
		effectiveScope := scope
		effectiveRequireUpload := requireUpload
		if strings.EqualFold(resolved.ChannelID, "chatgpt") {
			effLine := resolved.LineID
			if effLine == "" || strings.EqualFold(effLine, "auto") {
				effLine = accounts.ResolveEffectiveLine(acc, allowedRoutes)
			}
			if op == OpEdit && strings.EqualFold(effLine, "codex") {
				effectiveScope = "image"
				effectiveRequireUpload = false
			}
		}

		gate := s.cooldown.Check(resolved.ChannelID, acc.Identity(), effectiveScope)
		if acc.IsVerificationPaused() || gate.Paused {
			verificationCount++
			if verificationReason == "" {
				verificationReason = firstNonEmpty(acc.VerificationReason, gate.Reason)
			}
			continue
		}

		var wait time.Duration
		if acc.InImageCooldown(now) {
			wait = acc.ImageCooldownUntil.Sub(now)
		}
		if effectiveRequireUpload && acc.InUploadCooldown(now) {
			upWait := acc.UploadCooldownUntil.Sub(now)
			if upWait > wait {
				wait = upWait
			}
		}
		if !gate.Allowed && gate.Kind == policy.FeedbackRateLimited && gate.RetryAfter > wait {
			wait = gate.RetryAfter
		}
		if wait > 0 {
			cooldownCount++
			if minRetryAfter == 0 || wait < minRetryAfter {
				minRetryAfter = wait
			}
			continue
		}
		if dailyLimit > 0 && acc.ReachedDailyLimit(dailyLimit, now) {
			dailyLimitedCount++
		}
	}

	if activeCandidates == 0 {
		return nil
	}
	if verificationCount == activeCandidates {
		return newServiceError(
			http.StatusForbidden,
			ErrCodeVerificationRequired,
			ErrTypePermission,
			firstNonEmpty(verificationReason, "upstream human verification required; paused until manual resolution"),
		)
	}
	if verificationCount+cooldownCount == activeCandidates && cooldownCount > 0 {
		secs := ceilSeconds(minRetryAfter)
		return &ServiceError{
			HTTPStatus:     http.StatusTooManyRequests,
			Code:           ErrCodeRateLimitExceeded,
			Type:           ErrTypeRateLimit,
			Message:        "upstream rate limit cooldown active; respect retry-after window",
			RetryAfterSecs: secs,
		}
	}
	if verificationCount+cooldownCount+dailyLimitedCount == activeCandidates && dailyLimitedCount > 0 {
		return &ServiceError{
			HTTPStatus: http.StatusTooManyRequests,
			Code:       ErrCodeRateLimitExceeded,
			Type:       ErrTypeRateLimit,
			Message:    fmt.Sprintf("all selectable accounts reached daily image soft limit for channel %q", resolved.ChannelID),
		}
	}
	return nil
}

func (s *ImageService) resolveOutboundProxy(
	ctx context.Context,
	resolved ResolvedModel,
	accountSnap accounts.AccountSnapshot,
) (proxyURL string, requireProxy bool, proxySource string, skipSSLVerify bool, releaseLease func(), svcErr *ServiceError) {
	noop := func() {}
	explicitRequire := false
	if accountSnap.Fields != nil {
		explicitRequire = asBool(accountSnap.Fields["require_proxy"]) || asBool(accountSnap.Fields["requireProxy"])
	}
	if s.proxyResolver == nil {
		// 即使未装配 Resolver，若账号自身显式绑定了非 direct 代理配置或标记 require_proxy=true，也不允许静默吞掉直连。
		rawAccProxy := ""
		if accountSnap.Fields != nil {
			rawAccProxy = strings.TrimSpace(asString(accountSnap.Fields["proxy"]))
		}
		if rawAccProxy != "" && !strings.EqualFold(rawAccProxy, "direct") && !strings.EqualFold(rawAccProxy, "global") {
			tmpResolver := proxy.NewResolver(nil, nil)
			profile := tmpResolver.Resolve(proxy.ResolveOptions{
				Account:  proxy.AccountRef{Proxy: rawAccProxy},
				Upstream: true,
			})
			pURL, reqP, err := profile.TransportProxy()
			if err != nil {
				return "", true, sanitizeProxySourceLabel(profile.ProxySource), false, noop, newServiceError(
					http.StatusServiceUnavailable,
					ErrCodeProxyUnavailable,
					ErrTypeServer,
					err.Error(),
				)
			}
			if explicitRequire && strings.TrimSpace(pURL) == "" {
				return "", true, sanitizeProxySourceLabel(profile.ProxySource), false, noop, newServiceError(
					http.StatusServiceUnavailable,
					ErrCodeProxyUnavailable,
					ErrTypeServer,
					"account requires an outbound proxy, but no valid proxy address was resolved",
				)
			}
			return pURL, reqP || explicitRequire, sanitizeProxySourceLabel(profile.ProxySource), profile.SkipSSLVerify, noop, nil
		}
		if explicitRequire {
			return "", true, proxy.SourceDirect, false, noop, newServiceError(
				http.StatusServiceUnavailable,
				ErrCodeProxyUnavailable,
				ErrTypeServer,
				"account requires an outbound proxy, but no proxy is configured",
			)
		}
		return "", false, proxy.SourceDirect, false, noop, nil
	}

	var accProxy, accGroupID string
	if accountSnap.Fields != nil {
		accProxy = strings.TrimSpace(asString(accountSnap.Fields["proxy"]))
		accGroupID = firstNonEmpty(
			strings.TrimSpace(asString(accountSnap.Fields["group_id"])),
			strings.TrimSpace(asString(accountSnap.Fields["account_group_id"])),
			strings.TrimSpace(asString(accountSnap.Fields["group"])),
		)
	}

	resolveOpts := proxy.ResolveOptions{
		Account: proxy.AccountRef{
			Proxy:   accProxy,
			GroupID: accGroupID,
		},
		Upstream: true,
		Isolation: proxy.Isolation{
			Channel:  resolved.ChannelID,
			Resource: "image",
		},
	}

	if s.proxyLease != nil {
		acquireCtx := ctx
		var cancelAcquire context.CancelFunc
		if s.proxyLeaseWaitTimeout > 0 {
			acquireCtx, cancelAcquire = context.WithTimeout(ctx, s.proxyLeaseWaitTimeout)
			defer cancelAcquire()
		}
		lease, leaseErr := s.proxyLease.Acquire(acquireCtx, proxy.AcquireOptions{
			Resolve:   resolveOpts,
			Isolation: resolveOpts.Isolation,
		})
		if leaseErr != nil {
			if errors.Is(leaseErr, proxy.ErrLeaseTimeout) {
				return "", true, "proxy_group", false, noop, &ServiceError{
					HTTPStatus:     http.StatusTooManyRequests,
					Code:           ErrCodeProxyUnavailable,
					Type:           ErrTypeRateLimit,
					Message:        "all selectable proxy nodes are at concurrency limit; please retry shortly",
					RetryAfterSecs: 1,
				}
			}
			if errors.Is(leaseErr, proxy.ErrAcquireCanceled) {
				if ctx != nil && ctx.Err() != nil {
					return "", true, "proxy_group", false, noop, classifyContextError(ctx.Err())
				}
				return "", true, "proxy_group", false, noop, &ServiceError{
					HTTPStatus:     http.StatusTooManyRequests,
					Code:           ErrCodeProxyUnavailable,
					Type:           ErrTypeRateLimit,
					Message:        "proxy lease acquisition canceled while waiting for available node slot",
					RetryAfterSecs: 1,
				}
			}
			// 节点配置失效、代理组不可用或管理器已关闭时，回查一次精确的 ProxySource 与脱敏原因，严禁静默直连。
			diagProfile := s.proxyResolver.Resolve(resolveOpts)
			source := sanitizeProxySourceLabel(diagProfile.ProxySource)
			reason := leaseErr.Error()
			if err := diagProfile.ValidateEgress(); err != nil {
				reason = err.Error()
			}
			return "", true, source, false, noop, newServiceError(
				http.StatusServiceUnavailable,
				ErrCodeProxyUnavailable,
				ErrTypeServer,
				reason,
			)
		}

		profile := lease.Profile
		source := sanitizeProxySourceLabel(profile.ProxySource)
		pURL, reqP, err := profile.TransportProxy()
		if err != nil {
			lease.Release()
			return "", true, source, false, noop, newServiceError(
				http.StatusServiceUnavailable,
				ErrCodeProxyUnavailable,
				ErrTypeServer,
				err.Error(),
			)
		}
		if explicitRequire && strings.TrimSpace(pURL) == "" {
			lease.Release()
			return "", true, source, false, noop, newServiceError(
				http.StatusServiceUnavailable,
				ErrCodeProxyUnavailable,
				ErrTypeServer,
				"account requires an outbound proxy, but resolved egress is direct",
			)
		}
		return pURL, reqP || explicitRequire, source, profile.SkipSSLVerify, lease.Release, nil
	}

	profile := s.proxyResolver.Resolve(resolveOpts)
	source := sanitizeProxySourceLabel(profile.ProxySource)
	pURL, reqP, err := profile.TransportProxy()
	if err != nil {
		return "", true, source, false, noop, newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeProxyUnavailable,
			ErrTypeServer,
			err.Error(),
		)
	}
	if explicitRequire && strings.TrimSpace(pURL) == "" {
		return "", true, source, false, noop, newServiceError(
			http.StatusServiceUnavailable,
			ErrCodeProxyUnavailable,
			ErrTypeServer,
			"account requires an outbound proxy, but resolved egress is direct",
		)
	}
	return pURL, reqP || explicitRequire, source, profile.SkipSSLVerify, noop, nil
}

// transitionPostAcceptToPending 将已受理或上游已返回输出但后续异常的任务转入 pending_verification；
// 返回 true 表示写库失败或状态未成功切换，调用方必须保留现状并唤醒本地修复工作器（绝不转 failed）。
func (s *ImageService) transitionPostAcceptToPending(
	ctx context.Context,
	taskID string,
	upstreamID string,
	reason string,
	outboundCount int,
	elapsedMS int64,
	nowUnix int64,
	acceptedMeta *RecoveryMetadata,
	reasonCode string,
	initialDelay time.Duration,
) (needLocalRepair bool) {
	var pendingMeta *RecoveryMetadata
	var nextAtS int64
	if acceptedMeta != nil {
		pendingMeta = acceptedMeta.Clone()
		if strings.TrimSpace(reasonCode) != "" {
			pendingMeta.ReasonCode = strings.TrimSpace(reasonCode)
		}
		if pendingMeta.CanAutoPollUpstream() {
			if pendingMeta.MaxExternalAttempts <= 0 {
				pendingMeta.MaxExternalAttempts = s.maxExternalAttempts
			}
			if pendingMeta.MaxLocalAttempts <= 0 {
				pendingMeta.MaxLocalAttempts = s.maxLocalAttempts
			}
			if pendingMeta.DeadlineAtS <= 0 && nowUnix > 0 {
				pendingMeta.DeadlineAtS = nowUnix + int64(s.maxRecoveryWindow.Seconds())
			}
			nextAtS = nowUnix
			if initialDelay > 0 {
				nextAtS = nowUnix + int64(ceilSeconds(initialDelay))
			}
		}
	} else {
		pendingMeta = &RecoveryMetadata{
			Version:          RecoverySchemaVersion,
			Mode:             RecoveryModeLocalOnly,
			Capability:       RecoveryCapabilityNone,
			Source:           RecoverySourceCheckpoint,
			ExternalDisabled: true,
			MaxLocalAttempts: s.maxLocalAttempts,
			ReasonCode:       firstNonEmpty(strings.TrimSpace(reasonCode), "uncertain_acceptance"),
		}
	}

	_, changed, err := s.store.TransitionToPendingWithRecovery(
		ctx,
		taskID,
		upstreamID,
		reason,
		outboundCount,
		elapsedMS,
		nowUnix,
		pendingMeta,
		nextAtS,
	)
	if err != nil || !changed {
		return true
	}
	return false
}

func (s *ImageService) handleProviderExecutionError(
	ctx context.Context,
	norm normalizedExecuteRequest,
	taskID string,
	accountID string,
	proxySource string,
	circuitResource string,
	circuitPermit policy.CircuitPermit,
	probeChecked bool,
	startedAt time.Time,
	elapsedMS int64,
	acceptedByUpstream bool,
	acceptedMeta *RecoveryMetadata,
	execErr error,
) (*ServiceError, bool, int) {
	now := s.clockNow()
	resolved := norm.Model

	var pe *ProviderError
	hasPE := errors.As(execErr, &pe)
	upstreamID := ""
	if hasPE {
		upstreamID = strings.TrimSpace(pe.UpstreamID)
	}
	isAccepted := acceptedByUpstream || (hasPE && pe.Accepted)

	// 1. 断连/超时且上游受理结果未知 → 进入 pending_verification，绝不自动重试、绝不记成功用量！
	if errors.Is(execErr, ErrUncertainUpstreamAcceptance) || (hasPE && pe.UncertainAcceptance) {
		if probeChecked && s.circuit != nil {
			s.circuit.RecordFailureWithPermit(circuitPermit)
		}
		httpStatus := http.StatusBadGateway
		if errors.Is(execErr, context.DeadlineExceeded) || (hasPE && pe.StatusCode == http.StatusGatewayTimeout) {
			httpStatus = http.StatusGatewayTimeout
		}
		reason := firstNonEmpty(
			sanitizePublicErrorMessage(execErr.Error()),
			"connection interrupted after submission; upstream acceptance requires verification",
		)
		var delay time.Duration
		if hasPE && pe.RetryAfter > 0 {
			delay = pe.RetryAfter
		}
		needRepair := s.transitionPostAcceptToPending(
			context.Background(),
			taskID,
			upstreamID,
			reason,
			norm.N,
			elapsedMS,
			now.Unix(),
			acceptedMeta,
			"uncertain_acceptance",
			delay,
		)
		svcErr := &ServiceError{
			HTTPStatus: httpStatus,
			Code:       ErrCodeVerificationPending,
			Type:       ErrTypeServer,
			Message:    reason,
		}
		s.appendFailureCallLog(context.Background(), norm, taskID, accountID, proxySource, norm.N, startedAt, svcErr)
		return svcErr, needRepair, norm.N
	}

	// 2. 客户端主动取消（仅明确未受理时才标为 failed；若上游已受理必须转 pending_verification 保留原受理检查点）
	if errors.Is(execErr, context.Canceled) && !(hasPE && pe.StatusCode > 0) && !isAccepted {
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		svcErr := classifyContextError(execErr)
		_, _, _ = s.store.TransitionToFailed(context.Background(), taskID, svcErr, upstreamID, 0, elapsedMS, now.Unix())
		s.appendFailureCallLog(context.Background(), norm, taskID, accountID, proxySource, 0, startedAt, svcErr)
		return svcErr, false, 0
	}
	if errors.Is(execErr, context.Canceled) && isAccepted {
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		reason := "client canceled after upstream accepted generation; verification required"
		needRepair := s.transitionPostAcceptToPending(
			context.Background(),
			taskID,
			upstreamID,
			reason,
			norm.N,
			elapsedMS,
			now.Unix(),
			acceptedMeta,
			"client_canceled_after_accept",
			0,
		)
		svcErr := &ServiceError{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       ErrCodeVerificationPending,
			Type:       ErrTypeServer,
			Message:    reason,
		}
		s.appendFailureCallLog(context.Background(), norm, taskID, accountID, proxySource, norm.N, startedAt, svcErr)
		return svcErr, needRepair, norm.N
	}

	// 2.5 渠道适配器尚未接线（本地配置态而非上游网络故障）：不污染传输熔断器，保持原 channel_unavailable 错误码。
	var preSvcErr *ServiceError
	if errors.As(execErr, &preSvcErr) && preSvcErr != nil && preSvcErr.Code == ErrCodeChannelUnavailable && !isAccepted {
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		_, _, _ = s.store.TransitionToFailed(context.Background(), taskID, preSvcErr, upstreamID, 0, elapsedMS, now.Unix())
		s.appendFailureCallLog(context.Background(), norm, taskID, accountID, proxySource, 0, startedAt, preSvcErr)
		return preSvcErr, false, 0
	}

	// 3. 归类 5 类上游风控反馈并严格执行对应状态回写
	kind, retryAfter, statusCode, errCode, rawReason, stage := classifyProviderError(execErr, pe, now)
	safeReason := sanitizePublicErrorMessage(rawReason)
	// 消除游离第三轨 "edit"：
	//   - 人工验证暂停写入整号级 scope=""；
	//   - 上传阶段写入 "upload" 轨；
	//   - 其余非上传阶段（含纯文生图、Web OpEdit 的 StageSubmit 与 Codex OpEdit）统一写入 "image" 轨。
	var cooldownScope string
	switch {
	case kind == policy.FeedbackVerificationRequired:
		cooldownScope = ""
	case stage == StageUpload:
		cooldownScope = "upload"
	default:
		cooldownScope = "image"
	}

	decision := s.cooldown.Record(policy.UpstreamFeedback{
		Kind:       kind,
		Channel:    resolved.ChannelID,
		AccountID:  accountID,
		Scope:      cooldownScope,
		StatusCode: statusCode,
		Code:       errCode,
		RetryAfter: retryAfter,
		Reason:     safeReason,
	})

	var svcErr *ServiceError
	switch decision.Kind {
	case policy.FeedbackRateLimited:
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		if stage == StageUpload {
			s.pool.RecordUploadCooldown(accountID, decision.RetryAfter, decision.Reason)
		} else {
			s.pool.RecordImageCooldown(accountID, decision.RetryAfter, decision.Reason)
		}
		svcErr = &ServiceError{
			HTTPStatus:     http.StatusTooManyRequests,
			Code:           ErrCodeRateLimitExceeded,
			Type:           ErrTypeRateLimit,
			Message:        decision.Reason,
			RetryAfterSecs: ceilSeconds(decision.RetryAfter),
		}

	case policy.FeedbackQuotaExhausted:
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		zero := 0
		s.pool.RecordQuotaObservation(accountID, &zero, false)
		svcErr = newServiceError(
			http.StatusTooManyRequests,
			ErrCodeInsufficientQuota,
			ErrTypeRateLimit,
			decision.Reason,
		)

	case policy.FeedbackVerificationRequired:
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		s.pool.RecordVerificationRequired(accountID, decision.Reason)
		svcErr = newServiceError(
			http.StatusForbidden,
			ErrCodeVerificationRequired,
			ErrTypePermission,
			decision.Reason,
		)

	case policy.FeedbackExplicitReject:
		if probeChecked && s.circuit != nil {
			s.circuit.ReleaseProbeWithPermit(circuitPermit)
		}
		if statusCode == http.StatusUnauthorized {
			zero := 0
			reasonCopy := decision.Reason
			s.pool.ApplyProbeResult(accountID, accounts.Transition{
				Status:        accounts.StatusAbnormal,
				Quota:         &zero,
				MarkChecked:   true,
				MarkAttempted: true,
				LastEvent:     "image",
				LastResult:    "invalid",
				LastError:     &reasonCopy,
			})
			svcErr = newServiceError(
				http.StatusBadGateway,
				"upstream_auth_failed",
				ErrTypeServer,
				decision.Reason,
			)
		} else {
			errType := ErrTypeInvalidRequest
			if decision.HTTPStatus == http.StatusForbidden {
				errType = ErrTypePermission
			}
			svcErr = newServiceError(
				decision.HTTPStatus,
				decision.ErrorCode,
				errType,
				decision.Reason,
			)
		}

	default:
		if errCode == ErrCodeProxyUnavailable {
			if probeChecked && s.circuit != nil {
				s.circuit.ReleaseProbeWithPermit(circuitPermit)
			}
			svcErr = newServiceError(
				http.StatusServiceUnavailable,
				ErrCodeProxyUnavailable,
				ErrTypeServer,
				decision.Reason,
			)
		} else {
			if probeChecked && s.circuit != nil {
				s.circuit.RecordFailureWithPermit(circuitPermit)
			}
			httpStatus := http.StatusBadGateway
			if statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout {
				httpStatus = statusCode
			}
			svcErr = newServiceError(
				httpStatus,
				ErrCodeUpstreamError,
				ErrTypeServer,
				decision.Reason,
			)
		}
	}

	outbound := norm.N
	if stage == StageConnect || stage == StageUpload {
		outbound = 0
	}
	// 当上游明确确认已受理任务整单终态失败（0 输出且非不确定受理）且本地图库无该任务已存产物时，
	// 走既有明确失败分支 TransitionToFailed（清零 recovery_next_at_s 并保留原 HTTP 状态码与错误码），不再覆写为 pending_verification。
	isConfirmedTerminalFailed := hasPE && pe.TerminalFailed && !pe.UncertainAcceptance && !errors.Is(execErr, ErrUncertainUpstreamAcceptance)
	if isAccepted && isConfirmedTerminalFailed {
		taskRec, hasTask, getErr := s.store.GetStrict(context.Background(), taskID)
		if getErr != nil || !hasTask {
			isConfirmedTerminalFailed = false
		} else if insp, inspErr := s.inspectTaskGallery(context.Background(), taskRec); inspErr != nil || insp.State != galleryInspectEmpty {
			isConfirmedTerminalFailed = false
		}
	}
	// 上游已明确受理生成（含 OnAccepted 已触发或 ProviderError.Accepted=true）且非明确整单终态失败时，绝不得标为确定性 failed，
	// 在照常完成风控冷却/验证/账号状态更新后，强制转入 pending_verification 并保留原受理检查点。
	if isAccepted && !isConfirmedTerminalFailed {
		reason := firstNonEmpty(
			svcErr.Message,
			"upstream accepted generation before downstream failure; manual verification is required",
		)
		pendingStatus := svcErr.HTTPStatus
		if pendingStatus < 400 {
			pendingStatus = http.StatusBadGateway
		}
		pendingErr := &ServiceError{
			HTTPStatus:     pendingStatus,
			Code:           ErrCodeVerificationPending,
			Type:           firstNonEmpty(svcErr.Type, ErrTypeServer),
			Message:        reason,
			RetryAfterSecs: svcErr.RetryAfterSecs,
		}
		var delay time.Duration
		if decision.RetryAfter > 0 {
			delay = decision.RetryAfter
		}
		needRepair := s.transitionPostAcceptToPending(
			context.Background(),
			taskID,
			upstreamID,
			reason,
			norm.N,
			elapsedMS,
			now.Unix(),
			acceptedMeta,
			"downstream_error_after_accept",
			delay,
		)
		s.appendFailureCallLog(context.Background(), norm, taskID, accountID, proxySource, norm.N, startedAt, pendingErr)
		return pendingErr, needRepair, norm.N
	}
	_, changed, trErr := s.store.TransitionToFailed(context.Background(), taskID, svcErr, upstreamID, outbound, elapsedMS, now.Unix())
	s.appendFailureCallLog(context.Background(), norm, taskID, accountID, proxySource, outbound, startedAt, svcErr)
	if isAccepted && (trErr != nil || !changed) {
		return svcErr, true, outbound
	}
	return svcErr, false, outbound
}

func classifyProviderError(
	err error,
	pe *ProviderError,
	now time.Time,
) (kind policy.FeedbackKind, retryAfter time.Duration, statusCode int, code string, reason string, stage ProviderStage) {
	if pe != nil {
		stage = pe.Stage
		statusCode = pe.StatusCode
		code = strings.TrimSpace(pe.Code)
		retryAfter = pe.RetryAfter
		reason = firstNonEmpty(strings.TrimSpace(pe.Message), strings.TrimSpace(pe.Body))
		if reason == "" && pe.Err != nil {
			reason = pe.Err.Error()
		}
		if pe.FeedbackKind != "" {
			kind = pe.FeedbackKind
			if retryAfter <= 0 && len(pe.Headers) > 0 {
				if parsed, ok := policy.ParseRetryAfter(lookupHeaderCaseInsensitive(pe.Headers, "retry-after", "x-ratelimit-reset-after"), now); ok {
					retryAfter = parsed
				}
			}
			return kind, retryAfter, statusCode, code, reason, stage
		}
		classified, parsedWait := policy.ClassifyHTTPFeedback(pe.StatusCode, pe.Headers, firstNonEmpty(pe.Body, reason), now)
		if retryAfter <= 0 {
			retryAfter = parsedWait
		}
		return classified, retryAfter, statusCode, code, reason, stage
	}

	var existingSvcErr *ServiceError
	if errors.As(err, &existingSvcErr) {
		statusCode = existingSvcErr.HTTPStatus
		code = existingSvcErr.Code
		reason = existingSvcErr.Message
		if existingSvcErr.RetryAfterSecs > 0 {
			retryAfter = time.Duration(existingSvcErr.RetryAfterSecs) * time.Second
		}
		switch existingSvcErr.Code {
		case ErrCodeRateLimitExceeded:
			return policy.FeedbackRateLimited, retryAfter, statusCode, code, reason, StageSubmit
		case ErrCodeInsufficientQuota:
			return policy.FeedbackQuotaExhausted, 0, statusCode, code, reason, StageSubmit
		case ErrCodeVerificationRequired:
			return policy.FeedbackVerificationRequired, 0, statusCode, code, reason, StageSubmit
		default:
			if statusCode >= 400 && statusCode < 500 && statusCode != http.StatusRequestTimeout {
				return policy.FeedbackExplicitReject, 0, statusCode, code, reason, StageSubmit
			}
			return policy.FeedbackNetworkTemporary, retryAfter, statusCode, code, reason, StageSubmit
		}
	}

	rawText := err.Error()
	classified, parsedWait := policy.ClassifyHTTPFeedback(0, nil, rawText, now)
	return classified, parsedWait, 0, "", rawText, StageSubmit
}

func (s *ImageService) validateOutputImages(outputs []ProviderImageOutput) ([]ValidatedImage, *ServiceError) {
	if len(outputs) == 0 {
		return nil, newServiceError(
			http.StatusBadGateway,
			ErrCodeUpstreamError,
			ErrTypeServer,
			"upstream provider returned zero output images",
		)
	}
	validated := make([]ValidatedImage, 0, len(outputs))
	for idx, out := range outputs {
		if len(out.Bytes) == 0 {
			return nil, newServiceError(
				http.StatusBadGateway,
				ErrCodeUpstreamError,
				ErrTypeServer,
				fmt.Sprintf("upstream provider returned empty image bytes at index %d", idx),
			)
		}
		valid, err := ValidateImageBytes(
			out.Bytes,
			s.limits.MaxOutputSingleImageBytes,
			s.limits.MaxImageDimension,
			s.limits.MaxImagePixels,
		)
		if err != nil {
			return nil, newServiceError(
				http.StatusBadGateway,
				ErrCodeUpstreamError,
				ErrTypeServer,
				fmt.Sprintf("upstream provider returned invalid image payload at index %d: %s", idx, err.Error()),
			)
		}
		validated = append(validated, valid)
	}
	return validated, nil
}

func (s *ImageService) persistImagesToGallery(
	ctx context.Context,
	taskID string,
	callerKind CallerKind,
	callerID string,
	channelID string,
	lineID string,
	modelID string,
	op Operation,
	traceID string,
	upstreamID string,
	validated []ValidatedImage,
	rawOutputs []ProviderImageOutput,
	fallbackRevisedPrompt string,
	uniqueSuffix bool,
	now time.Time,
) ([]SavedImageRef, func(), *ServiceError) {
	noopUnlock := func() {}
	local := now.In(beijing)
	datePrefix := path.Join(local.Format("2006"), local.Format("01"), local.Format("02"))

	type pendingGalleryItem struct {
		rel     string
		revised string
		meta    MediaMetadata
		prep    preparedReplicaSave
	}

	// 第一阶段（不持有 SnapshotCoordinator 读锁）：分配唯一相对路径，并在 webdav 模式下完成远端上传与核验，
	// 确保慢速远端网络 I/O（10-40s）期间绝不阻塞在线备份 LockSnapshot()。
	items := make([]pendingGalleryItem, 0, len(validated))
	cleanupPreparedRemotes := func(upto []pendingGalleryItem) {
		if s.replicaManager == nil {
			return
		}
		for _, it := range upto {
			s.replicaManager.cleanupPreparedRemoteUpload(it.prep)
		}
	}
	reservedRels := make(map[string]struct{}, len(validated))
	for idx, valid := range validated {
		if err := ctx.Err(); err != nil {
			cleanupPreparedRemotes(items)
			return nil, noopUnlock, classifyContextError(err)
		}
		rel, err := s.allocateUniqueGalleryRelWithReserved(datePrefix, taskID, idx, valid.Ext, uniqueSuffix, reservedRels)
		if err != nil {
			cleanupPreparedRemotes(items)
			return nil, noopUnlock, newServiceError(http.StatusInternalServerError, ErrCodeUpstreamError, ErrTypeServer, "failed to allocate safe media path")
		}
		reservedRels[rel] = struct{}{}

		revised := strings.TrimSpace(fallbackRevisedPrompt)
		if idx < len(rawOutputs) && strings.TrimSpace(rawOutputs[idx].RevisedPrompt) != "" {
			revised = strings.TrimSpace(rawOutputs[idx].RevisedPrompt)
		}
		meta := buildGalleryMediaMetadata(rel, valid, callerKind, callerID, channelID, lineID, modelID, op, traceID, taskID, upstreamID, idx, revised, now)

		entry := pendingGalleryItem{
			rel:     rel,
			revised: revised,
			meta:    meta,
		}
		if s.replicaManager != nil {
			prep, prepErr := s.replicaManager.prepareReplicaSave(ctx, SaveReplicaInput{
				Meta:        meta,
				Payload:     valid.Bytes,
				ContentType: valid.MIMEType,
				SHA256:      valid.SHA256,
			})
			if prepErr != nil {
				cleanupPreparedRemotes(items)
				return nil, noopUnlock, newServiceError(
					http.StatusInternalServerError,
					ErrCodeUpstreamError,
					ErrTypeServer,
					safeReplicaSaveErrorMessage(prepErr),
				)
			}
			entry.prep = prep
		}
		items = append(items, entry)
	}

	if err := ctx.Err(); err != nil {
		cleanupPreparedRemotes(items)
		return nil, noopUnlock, classifyContextError(err)
	}

	// 第二阶段（仅在本地文件写入与短事务 DB 提交窗口持有 SnapshotCoordinator 读锁）：
	unlockPersist := s.snapshotCoord.BeginMutation()
	saved := make([]SavedImageRef, 0, len(validated))
	rollbackAll := func() {
		// 先释放 SnapshotCoordinator 读锁再执行回滚与远端孤儿对象尽力清理，避免回滚网络 I/O 占锁。
		unlockPersist()
		s.cleanupSavedGalleryItemsForTask(taskID, saved)
		if len(saved) < len(items) {
			cleanupPreparedRemotes(items[len(saved):])
		}
	}

	for idx, valid := range validated {
		entry := items[idx]
		rel := entry.rel
		if s.replicaManager != nil {
			saveRes, repErr := s.replicaManager.commitPreparedReplicaSave(ctx, entry.prep)
			if repErr != nil {
				rollbackAll()
				return nil, noopUnlock, newServiceError(
					http.StatusInternalServerError,
					ErrCodeUpstreamError,
					ErrTypeServer,
					safeReplicaSaveErrorMessage(repErr),
				)
			}
			rel = saveRes.Meta.Rel
		} else {
			if err := ctx.Err(); err != nil {
				rollbackAll()
				return nil, noopUnlock, classifyContextError(err)
			}
			if err := s.gallery.Blobs.Save(rel, valid.Bytes); err != nil {
				rollbackAll()
				return nil, noopUnlock, newServiceError(http.StatusInternalServerError, ErrCodeUpstreamError, ErrTypeServer, "failed to save output image blob")
			}
			if err := s.gallery.Catalog.Upsert(entry.meta); err != nil {
				_ = s.gallery.Blobs.Delete(rel)
				rollbackAll()
				return nil, noopUnlock, newServiceError(http.StatusInternalServerError, ErrCodeUpstreamError, ErrTypeServer, "failed to update media catalog")
			}
		}

		saved = append(saved, SavedImageRef{
			Rel:           rel,
			MIMEType:      valid.MIMEType,
			Size:          int64(len(valid.Bytes)),
			Width:         valid.Width,
			Height:        valid.Height,
			SHA256:        valid.SHA256,
			RevisedPrompt: entry.revised,
		})
	}
	return saved, unlockPersist, nil
}

// safeReplicaSaveErrorMessage 将副本持久化错误映射为不含本地绝对路径与数据库内部细节的安全外部文案。
func safeReplicaSaveErrorMessage(err error) string {
	switch {
	case err == nil:
		return "failed to persist output image replica"
	case errors.Is(err, ErrRemoteNodeNotConfigured):
		return "failed to persist output image replica: 默认 WebDAV 节点未配置"
	case errors.Is(err, ErrRemoteNodeDisabled):
		return "failed to persist output image replica: 默认 WebDAV 节点已禁用"
	case errors.Is(err, ErrRemoteNodeNotFound):
		return "failed to persist output image replica: 默认 WebDAV 节点不存在"
	case errors.Is(err, ErrBlobVerifyFailed):
		return "failed to persist output image replica: 本地暂存文件校验失败"
	case errors.Is(err, context.DeadlineExceeded):
		return "failed to persist output image replica: 存储写入超时"
	case errors.Is(err, context.Canceled):
		return "failed to persist output image replica: 存储写入已取消"
	default:
		return "failed to persist output image replica: 本地暂存文件写入失败"
	}
}

// allocateUniqueGalleryRel 为单张落盘图片分配安全且不覆盖已有胜出图库对象的相对路径。
// 当 uniqueSuffix 为 true（例如人工裁决恢复写图库）时始终附带唯一随机后缀，彻底杜绝并发写入同路径碰撞。
func (s *ImageService) allocateUniqueGalleryRel(datePrefix, taskID string, idx int, ext string, uniqueSuffix bool) (string, error) {
	return s.allocateUniqueGalleryRelWithReserved(datePrefix, taskID, idx, ext, uniqueSuffix, nil)
}

func (s *ImageService) allocateUniqueGalleryRelWithReserved(
	datePrefix, taskID string,
	idx int,
	ext string,
	uniqueSuffix bool,
	reserved map[string]struct{},
) (string, error) {
	isTaken := func(cand string) bool {
		if reserved != nil {
			if _, ok := reserved[cand]; ok {
				return true
			}
		}
		return s.galleryRelExists(cand)
	}
	baseName := fmt.Sprintf("%s-%d%s", taskID, idx, ext)
	rel, err := NormalizeRelativePath(path.Join(datePrefix, baseName))
	if err != nil {
		return "", err
	}
	if !uniqueSuffix && !isTaken(rel) {
		return rel, nil
	}
	for attempt := 0; attempt < 8; attempt++ {
		var nonce [6]byte
		_, _ = rand.Read(nonce[:])
		altName := fmt.Sprintf("%s-%d-%s%s", taskID, idx, hex.EncodeToString(nonce[:]), ext)
		altRel, altErr := NormalizeRelativePath(path.Join(datePrefix, altName))
		if altErr != nil {
			return "", altErr
		}
		if !isTaken(altRel) {
			return altRel, nil
		}
	}
	return rel, nil
}

func (s *ImageService) galleryRelExists(rel string) bool {
	if s.gallery.Catalog != nil {
		if _, ok := s.gallery.Catalog.Get(rel); ok {
			return true
		}
	}
	if s.gallery.Blobs != nil {
		if _, err := s.gallery.Blobs.Get(rel); err == nil {
			return true
		}
	}
	if s.replicaManager != nil && s.replicaManager.Staging() != nil {
		if s.replicaManager.Staging().Exists(rel) {
			return true
		}
	}
	return false
}

func buildGalleryMediaMetadata(
	rel string,
	valid ValidatedImage,
	callerKind CallerKind,
	callerID string,
	channelID string,
	lineID string,
	modelID string,
	op Operation,
	traceID string,
	taskID string,
	upstreamID string,
	imageIndex int,
	revisedPrompt string,
	now time.Time,
) MediaMetadata {
	extra := map[string]any{
		"caller_kind": string(callerKind),
		"channel":     channelID,
		"line":        lineID,
		"model":       modelID,
		"task_id":     taskID,
		"mime_type":   valid.MIMEType,
		"image_index": imageIndex,
	}
	if strings.TrimSpace(valid.SHA256) != "" {
		extra["sha256"] = strings.TrimSpace(valid.SHA256)
	}
	if strings.TrimSpace(revisedPrompt) != "" {
		extra["revised_prompt"] = strings.TrimSpace(revisedPrompt)
	}
	if strings.TrimSpace(upstreamID) != "" {
		extra["upstream_id"] = strings.TrimSpace(upstreamID)
	}
	if callerKind == CallerAPIKey && strings.TrimSpace(callerID) != "" {
		extra["api_key_id"] = strings.TrimSpace(callerID)
	}
	w, h := valid.Width, valid.Height
	return MediaMetadata{
		Rel:       rel,
		Path:      rel,
		Name:      path.Base(rel),
		Filename:  path.Base(rel),
		Size:      int64(len(valid.Bytes)),
		CreatedAt: FormatCreatedAt(now),
		MTime:     now.Unix(),
		Date:      FormatDate(now),
		Type:      TypeImage,
		Storage:   "local",
		Local:     true,
		Width:     &w,
		Height:    &h,
		ChannelID: channelID,
		Model:     modelID,
		Operation: string(op),
		TraceID:   traceID,
		TaskID:    taskID,
		Extra:     extra,
	}
}

func (s *ImageService) transitionToResultSavedWithRetry(
	ctx context.Context,
	taskID string,
	saved []SavedImageRef,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	return s.transitionToResultSavedConditionalWithRetry(ctx, taskID, nil, saved, upstreamID, outboundCount, elapsedMS, updatedAt, "")
}

func (s *ImageService) transitionToResultSavedConditionalWithRetry(
	ctx context.Context,
	taskID string,
	cond *ResolutionCondition,
	saved []SavedImageRef,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
	recoveredVia string,
) (ExecutionRecord, bool, error) {
	retries := s.resultSavedRetries
	if retries < 0 {
		retries = 0
	}
	delay := s.resultSavedRetryDelay
	if delay <= 0 {
		delay = 25 * time.Millisecond
	}

	var (
		rec          ExecutionRecord
		transitioned bool
		err          error
	)
	for attempt := 0; attempt <= retries; attempt++ {
		rec, transitioned, err = s.store.TransitionToResultSavedConditional(ctx, taskID, cond, saved, upstreamID, outboundCount, elapsedMS, updatedAt, recoveredVia)
		if err == nil {
			return rec, transitioned, nil
		}
		if attempt == retries {
			break
		}
		wait := delay * time.Duration(attempt+1)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ExecutionRecord{}, false, err
		case <-timer.C:
		}
	}
	return ExecutionRecord{}, false, err
}

type galleryInspectionState int

const (
	galleryInspectEmpty    galleryInspectionState = iota // 确认无任何与该任务关联的图库条目
	galleryInspectComplete                               // 存在严格覆盖 0..expectedCount-1 且归属/渠道/SHA-256/像素全部合法的图片
	galleryInspectPartial                                // 存在部分图片或索引完整但部分文件缺失（绝不可当无图覆盖写库）
	galleryInspectConflict                               // 存在归属冲突、渠道冲突、重复序号冲突、越界序号或损坏/摘要不符
)

type galleryInspection struct {
	State      galleryInspectionState
	Refs       []SavedImageRef
	UpstreamID string
	ReasonCode string
}

// galleryReplicaReadError 标记非数据库致命的底层副本/本地块/远端 WebDAV 临时读错，
// 供 RecoverOnStartup 降级告警并交后台恢复工作器继续处理，同时维持 verifySafeForNegativeResolution 的 fail-closed 语义。
type galleryReplicaReadError struct {
	err error
}

func (e *galleryReplicaReadError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *galleryReplicaReadError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func isSQLCatalogDBError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sql.ErrConnDone) || errors.Is(err, sql.ErrTxDone) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sql catalog")
}

// inspectTaskGallery 严格校验图库中属于 rec.TaskID 的图片证据：
//   - 校验 task_id、调用方归属（api_key 须 owner_key_id == rec.CallerID，admin_diagnostic 须无其他 key 归属）、channel_id；
//   - 校验序号严格覆盖 0 .. expectedCount-1（无缺口、无越界、无重复序号冲突）；
//   - 校验 SHA-256（如有）与真实图像字节；
//   - 显式区分底层图库/存储读取错误（返回 err）与空/部分/冲突/完整状态。
func (s *ImageService) inspectTaskGallery(ctx context.Context, rec ExecutionRecord) (galleryInspection, error) {
	if s == nil || s.gallery.Catalog == nil || (s.gallery.Blobs == nil && s.replicaManager == nil) || strings.TrimSpace(rec.TaskID) == "" {
		return galleryInspection{State: galleryInspectEmpty}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var candidates []MediaMetadata
	if taskCatalog, ok := s.gallery.Catalog.(TaskCatalog); ok {
		listed, err := taskCatalog.ListByTaskID(rec.TaskID)
		if err != nil {
			return galleryInspection{}, err
		}
		candidates = listed
	} else {
		candidates = s.gallery.Catalog.All()
	}

	var matched []MediaMetadata
	for _, item := range candidates {
		itemTaskID := firstNonEmpty(strings.TrimSpace(item.TaskID), strings.TrimSpace(asString(item.Extra["task_id"])))
		if itemTaskID == rec.TaskID {
			matched = append(matched, item)
		}
	}
	if len(matched) == 0 {
		return galleryInspection{State: galleryInspectEmpty}, nil
	}

	expectedCount := rec.RequestedCount
	if expectedCount <= 0 {
		expectedCount = 1
	}

	byIndex := make(map[int][]MediaMetadata, len(matched))
	for _, item := range matched {
		// 1. 严格调用方归属核验
		ownerKeyID := strings.TrimSpace(firstNonEmpty(asString(item.Extra["api_key_id"]), asString(item.Extra["owner_id"])))
		itemCallerKind := strings.TrimSpace(asString(item.Extra["caller_kind"]))
		switch rec.CallerKind {
		case CallerAPIKey:
			if ownerKeyID == "" || ownerKeyID != strings.TrimSpace(rec.CallerID) {
				return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_owner_mismatch"}, nil
			}
			if itemCallerKind != "" && itemCallerKind != string(CallerAPIKey) {
				return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_owner_mismatch"}, nil
			}
		case CallerAdminDiagnostic:
			if ownerKeyID != "" {
				return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_owner_mismatch"}, nil
			}
			if itemCallerKind != "" && itemCallerKind != string(CallerAdminDiagnostic) {
				return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_owner_mismatch"}, nil
			}
		}

		// 2. 严格渠道核验
		itemChannel := strings.ToLower(strings.TrimSpace(firstNonEmpty(item.ChannelID, asString(item.Extra["channel"]))))
		recChannel := strings.ToLower(strings.TrimSpace(rec.ChannelID))
		if recChannel != "" && itemChannel != recChannel {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_channel_mismatch"}, nil
		}

		// 3. 严格序号核验（0 .. expectedCount-1，禁止缺序号、越界与重复序号冲突）
		rawIdx, hasIdx := item.Extra["image_index"]
		if !hasIdx || rawIdx == nil {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_missing_image_index"}, nil
		}
		idx := int(asInt64(rawIdx))
		if idx < 0 || idx >= expectedCount {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_index_out_of_range"}, nil
		}
		byIndex[idx] = append(byIndex[idx], item)
	}

	for idx := 0; idx < expectedCount; idx++ {
		if len(byIndex[idx]) > 1 {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_duplicate_index_conflict"}, nil
		}
	}
	for idx := 0; idx < expectedCount; idx++ {
		if len(byIndex[idx]) == 0 {
			return galleryInspection{State: galleryInspectPartial, ReasonCode: "gallery_partial_images"}, nil
		}
	}

	refs := make([]SavedImageRef, 0, expectedCount)
	var recoveredUpstreamID string
	for idx := 0; idx < expectedCount; idx++ {
		item := byIndex[idx][0]
		var (
			raw     []byte
			readErr error
		)
		if s.replicaManager != nil {
			readRes, err := s.replicaManager.ReadAuthorizedOriginal(ctx, item.Rel)
			raw, readErr = readRes.Bytes, err
		} else {
			raw, readErr = s.gallery.Blobs.Get(item.Rel)
		}
		if readErr != nil {
			if errors.Is(readErr, ErrImageUnavailable) || errors.Is(readErr, ErrNotFound) || errors.Is(readErr, os.ErrNotExist) {
				return galleryInspection{State: galleryInspectPartial, ReasonCode: "gallery_blob_missing"}, nil
			}
			if isSQLCatalogDBError(readErr) || ctx.Err() != nil {
				return galleryInspection{}, readErr
			}
			return galleryInspection{}, &galleryReplicaReadError{err: readErr}
		}
		if len(raw) == 0 {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_corrupt_image"}, nil
		}
		valid, valErr := ValidateImageBytes(
			raw,
			s.limits.MaxOutputSingleImageBytes,
			s.limits.MaxImageDimension,
			s.limits.MaxImagePixels,
		)
		if valErr != nil {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_corrupt_image"}, nil
		}
		expectedSHA := strings.TrimSpace(firstNonEmpty(item.SHA256, asString(item.Extra["sha256"])))
		if expectedSHA != "" && !strings.EqualFold(expectedSHA, valid.SHA256) {
			return galleryInspection{State: galleryInspectConflict, ReasonCode: "gallery_sha256_mismatch"}, nil
		}
		if recoveredUpstreamID == "" {
			recoveredUpstreamID = strings.TrimSpace(asString(item.Extra["upstream_id"]))
		}
		refs = append(refs, SavedImageRef{
			Rel:           item.Rel,
			MIMEType:      valid.MIMEType,
			Size:          int64(len(valid.Bytes)),
			Width:         valid.Width,
			Height:        valid.Height,
			SHA256:        valid.SHA256,
			RevisedPrompt: strings.TrimSpace(asString(item.Extra["revised_prompt"])),
		})
	}

	return galleryInspection{
		State:      galleryInspectComplete,
		Refs:       refs,
		UpstreamID: recoveredUpstreamID,
	}, nil
}

// tryRecoverTaskFromGallery 在检查点写入失败后保留图库文件的场景下，
// 严格核验该 task_id 对应的完整归属一致图片，仅完整无冲突时推进为 result_saved。
func (s *ImageService) tryRecoverTaskFromGallery(ctx context.Context, rec ExecutionRecord, now time.Time) (bool, error) {
	return s.tryRecoverTaskFromGalleryWithSource(ctx, rec, now, RecoverySourceGalleryLocal)
}

func (s *ImageService) tryRecoverTaskFromGalleryWithSource(ctx context.Context, rec ExecutionRecord, now time.Time, recoveredVia string) (bool, error) {
	insp, err := s.inspectTaskGallery(ctx, rec)
	if err != nil {
		return false, err
	}
	if insp.State != galleryInspectComplete {
		return false, nil
	}
	upstreamID := firstNonEmpty(rec.UpstreamID, insp.UpstreamID)
	outbound := rec.OutboundCount
	if outbound <= 0 {
		outbound = len(insp.Refs)
	}
	_, transitioned, trErr := s.store.TransitionToResultSavedConditional(
		ctx,
		rec.TaskID,
		nil,
		insp.Refs,
		upstreamID,
		outbound,
		rec.ElapsedMS,
		now.Unix(),
		recoveredVia,
	)
	if trErr != nil {
		return false, trErr
	}
	return transitioned, nil
}

func (s *ImageService) discoverPreservedGalleryRefs(rec ExecutionRecord) ([]SavedImageRef, string) {
	type matchedItem struct {
		meta  MediaMetadata
		index int
	}
	var candidates []MediaMetadata
	if taskCatalog, ok := s.gallery.Catalog.(TaskCatalog); ok {
		if listed, err := taskCatalog.ListByTaskID(rec.TaskID); err == nil {
			candidates = listed
		}
	} else {
		candidates = s.gallery.Catalog.All()
	}
	var matched []matchedItem
	for _, item := range candidates {
		itemTaskID := firstNonEmpty(strings.TrimSpace(item.TaskID), strings.TrimSpace(asString(item.Extra["task_id"])))
		if itemTaskID != rec.TaskID {
			continue
		}
		idx := -1
		if rawIdx, ok := item.Extra["image_index"]; ok && rawIdx != nil {
			idx = int(asInt64(rawIdx))
		}
		matched = append(matched, matchedItem{meta: item, index: idx})
	}
	if len(matched) == 0 {
		return nil, ""
	}
	// 按 image_index 升序；同一 image_index 下按最新条目优先（MTime 降序 -> CreatedAt 降序 -> Rel 降序），
	// 随后验证可读性并按 image_index 去重，确保同一 index 仅保留最新合法可读条目，防止重复统计。
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].index >= 0 && matched[j].index >= 0 && matched[i].index != matched[j].index {
			return matched[i].index < matched[j].index
		}
		if matched[i].index >= 0 && matched[j].index < 0 {
			return true
		}
		if matched[i].index < 0 && matched[j].index >= 0 {
			return false
		}
		if matched[i].index >= 0 && matched[i].index == matched[j].index {
			if matched[i].meta.MTime != matched[j].meta.MTime {
				return matched[i].meta.MTime > matched[j].meta.MTime
			}
			if matched[i].meta.CreatedAt != matched[j].meta.CreatedAt {
				return matched[i].meta.CreatedAt > matched[j].meta.CreatedAt
			}
			return matched[i].meta.Rel > matched[j].meta.Rel
		}
		return matched[i].meta.Rel < matched[j].meta.Rel
	})

	refs := make([]SavedImageRef, 0, len(matched))
	seenIndex := make(map[int]bool)
	var recoveredUpstreamID string
	for _, m := range matched {
		if m.index >= 0 && seenIndex[m.index] {
			continue
		}
		var (
			raw []byte
			err error
		)
		if s.replicaManager != nil {
			readRes, readErr := s.replicaManager.ReadAuthorizedOriginal(context.Background(), m.meta.Rel)
			raw, err = readRes.Bytes, readErr
		} else {
			raw, err = s.gallery.Blobs.Get(m.meta.Rel)
		}
		if err != nil || len(raw) == 0 {
			continue
		}
		valid, valErr := ValidateImageBytes(
			raw,
			s.limits.MaxOutputSingleImageBytes,
			s.limits.MaxImageDimension,
			s.limits.MaxImagePixels,
		)
		if valErr != nil {
			continue
		}
		if m.index >= 0 {
			seenIndex[m.index] = true
		}
		if recoveredUpstreamID == "" {
			recoveredUpstreamID = strings.TrimSpace(asString(m.meta.Extra["upstream_id"]))
		}
		refs = append(refs, SavedImageRef{
			Rel:           m.meta.Rel,
			MIMEType:      valid.MIMEType,
			Size:          int64(len(valid.Bytes)),
			Width:         valid.Width,
			Height:        valid.Height,
			SHA256:        valid.SHA256,
			RevisedPrompt: strings.TrimSpace(asString(m.meta.Extra["revised_prompt"])),
		})
	}
	return refs, recoveredUpstreamID
}

func (s *ImageService) ensureCatalogEntriesForSaved(rec ExecutionRecord, now time.Time) error {
	for idx, ref := range rec.SavedImages {
		if s.replicaManager != nil {
			if meta, exists := s.gallery.Catalog.Get(ref.Rel); exists {
				// P4 副本感知恢复：本地、暂存或已核验远端任一已落盘即满足结算条件，不再强求仅本地磁盘文件存在。
				if meta.Local && s.gallery.Blobs != nil && s.gallery.Blobs.Exists(ref.Rel) {
					continue
				}
				if meta.StagingAvailable && s.replicaManager.Staging() != nil && s.replicaManager.Staging().Exists(firstNonEmpty(meta.StagingPath, ref.Rel)) {
					continue
				}
				if meta.WebDAV && !meta.RemoteExpired && strings.TrimSpace(meta.WebDAVNodeID) != "" {
					continue
				}
				return fmt.Errorf("media recovery: saved image %q has no readable replica", ref.Rel)
			}
			var (
				raw []byte
				err error
			)
			if s.gallery.Blobs != nil {
				raw, err = s.gallery.Blobs.Get(ref.Rel)
			}
			if (err != nil || len(raw) == 0) && s.replicaManager.Staging() != nil {
				raw, err = s.replicaManager.Staging().Get(ref.Rel)
			}
			if err != nil || len(raw) == 0 {
				return fmt.Errorf("media recovery: missing saved blob %q: %w", ref.Rel, err)
			}
			valid := ValidatedImage{
				Bytes:    raw,
				MIMEType: firstNonEmpty(ref.MIMEType, "image/png"),
				Width:    ref.Width,
				Height:   ref.Height,
				SHA256:   ref.SHA256,
			}
			meta := buildGalleryMediaMetadata(
				ref.Rel,
				valid,
				rec.CallerKind,
				rec.CallerID,
				rec.ChannelID,
				rec.LineID,
				rec.Model,
				rec.Operation,
				rec.TraceID,
				rec.TaskID,
				rec.UpstreamID,
				idx,
				ref.RevisedPrompt,
				now,
			)
			if err := s.gallery.Catalog.Upsert(meta); err != nil {
				return fmt.Errorf("media recovery: catalog upsert %q: %w", ref.Rel, err)
			}
			continue
		}

		raw, err := s.gallery.Blobs.Get(ref.Rel)
		if err != nil {
			return fmt.Errorf("media recovery: missing saved blob %q: %w", ref.Rel, err)
		}
		if _, exists := s.gallery.Catalog.Get(ref.Rel); exists {
			continue
		}
		valid := ValidatedImage{
			Bytes:    raw,
			MIMEType: firstNonEmpty(ref.MIMEType, "image/png"),
			Width:    ref.Width,
			Height:   ref.Height,
			SHA256:   ref.SHA256,
		}
		meta := buildGalleryMediaMetadata(
			ref.Rel,
			valid,
			rec.CallerKind,
			rec.CallerID,
			rec.ChannelID,
			rec.LineID,
			rec.Model,
			rec.Operation,
			rec.TraceID,
			rec.TaskID,
			rec.UpstreamID,
			idx,
			ref.RevisedPrompt,
			now,
		)
		if err := s.gallery.Catalog.Upsert(meta); err != nil {
			return fmt.Errorf("media recovery: catalog upsert %q: %w", ref.Rel, err)
		}
	}
	return nil
}

// cleanupSavedGalleryItemsForTask 仅清理不属于当前任务已持久化胜出记录的图库条目，防止并发竞争失败方误删获胜方图片。
func (s *ImageService) cleanupSavedGalleryItemsForTask(taskID string, saved []SavedImageRef) {
	protected := make(map[string]bool)
	if s.store != nil && strings.TrimSpace(taskID) != "" {
		if current, ok := s.store.Get(taskID); ok {
			for _, ref := range current.SavedImages {
				if strings.TrimSpace(ref.Rel) != "" {
					protected[ref.Rel] = true
				}
			}
		}
	}
	for _, item := range saved {
		if protected[item.Rel] {
			continue
		}
		if s.replicaManager != nil {
			s.replicaManager.RollbackSavedReplica(item.Rel)
			continue
		}
		if s.gallery.Catalog != nil {
			_ = s.gallery.Catalog.Delete(item.Rel)
		}
		if s.gallery.Blobs != nil {
			_ = s.gallery.Blobs.Delete(item.Rel)
		}
	}
}

type sqlSettlementLedger interface {
	CompleteSettlementWithHook(ctx context.Context, taskID string, updatedAt int64, onTx func(tx *gorm.DB) error) (ExecutionRecord, bool, error)
}

type sqlTxUsageAppender interface {
	AppendInTx(tx *gorm.DB, raw usage.Entry) (inserted bool, item map[string]any, err error)
}

// settleResultSavedRecord 执行唯一终态 CAS 推进与去重记账：
//  1. 通过 TryClaimSettlement 抢占该 taskID 的唯一结算权（并发第二方直接跳过）；
//  2. SQL 模式下在单次 SQLStore.WithTx 短事务内原子完成：
//     result_saved -> succeeded CAS + jm_dedup_facts.usage_settled 标记 + jm_channel_usage 唯一用量写入；
//  3. JSON/内存模式下保持既有先 Append 后 CompleteSettlementCAS 语义；
//  4. 向 CallLogs.AppendCall 追加脱敏成功调用日志（不阻塞事务）。
func (s *ImageService) settleResultSavedRecord(ctx context.Context, taskID string, fromRecovery bool) (bool, error) {
	return s.settleResultSavedRecordWithSource(ctx, taskID, fromRecovery, "")
}

func (s *ImageService) settleResultSavedRecordWithSource(ctx context.Context, taskID string, fromStartupRecovery bool, recoveredVia string) (bool, error) {
	// 跨文件结算期间持有快照协调共享读锁，确保 channel_usage.json 与 image_tasks.json
	// 对在线备份呈原子可见，彻底杜绝「1 条成功任务、0 条用量」的撕裂快照。
	unlockSnap := s.snapshotCoord.BeginMutation()
	defer unlockSnap()

	rec, releaseClaim, claimed := s.store.TryClaimSettlement(taskID)
	if !claimed {
		return false, nil
	}
	defer releaseClaim()

	if ctx == nil {
		ctx = context.Background()
	}

	effectiveRecoveredVia := strings.TrimSpace(recoveredVia)
	if effectiveRecoveredVia == "" && !fromStartupRecovery && rec.Recovery != nil {
		effectiveRecoveredVia = strings.TrimSpace(rec.Recovery.RecoveredVia)
	}

	now := s.clockNow()
	var (
		hasUsageEntry bool
		usageEntry    usage.Entry
		usageActor    usage.Actor
	)
	if s.usageRepo != nil {
		action := usage.ActionImage
		if rec.Operation == OpEdit {
			action = usage.ActionEdit
		}
		extra := map[string]any{
			"task_id":         rec.TaskID,
			"caller_kind":     string(rec.CallerKind),
			"line":            rec.LineID,
			"operation":       string(rec.Operation),
			"requested_count": rec.RequestedCount,
			"outbound_count":  rec.OutboundCount,
			"succeeded_count": rec.SucceededCount,
			"proxy_source":    rec.ProxySource,
		}
		if rec.CallerKind == CallerAPIKey && strings.TrimSpace(rec.CallerID) != "" {
			extra["api_key_id"] = strings.TrimSpace(rec.CallerID)
		}
		if fromStartupRecovery {
			extra["recovered_on_startup"] = true
		}
		if effectiveRecoveredVia != "" {
			extra["recovered_via"] = effectiveRecoveredVia
		}

		elapsedInt := int(rec.ElapsedMS)
		ts := float64(rec.CreatedAt)
		if ts <= 0 {
			ts = float64(now.Unix())
		}
		usageEntry = usage.Entry{
			ID:         "img-" + rec.TaskID,
			TS:         ts,
			TraceID:    firstNonEmpty(rec.TraceID, rec.TaskID),
			Channel:    rec.ChannelID,
			AccountID:  firstNonEmpty(rec.AccountID, "system"),
			Action:     action,
			Model:      rec.Model,
			Cost: usage.Cost{
				Quota: float64(rec.SucceededCount),
				Kind:  "image",
			},
			Result:     usage.ResultSuccess,
			UpstreamID: rec.UpstreamID,
			ElapsedMS:  &elapsedInt,
			Extra:      extra,
		}
		usageActor = usage.Actor{
			ID:        firstNonEmpty(rec.CallerID, string(rec.CallerKind)),
			RequestID: rec.RequestID,
			TraceID:   rec.TraceID,
		}
		hasUsageEntry = true
	}

	var (
		settledRec ExecutionRecord
		won        bool
		err        error
	)
	if sqlLedger, okL := s.store.(sqlSettlementLedger); okL && (!hasUsageEntry || func() bool { _, ok := s.usageRepo.(sqlTxUsageAppender); return ok }()) {
		var hook func(tx *gorm.DB) error
		if hasUsageEntry {
			txUsage := s.usageRepo.(sqlTxUsageAppender)
			hook = func(tx *gorm.DB) error {
				_, _, appendErr := txUsage.AppendInTx(tx, usageEntry)
				return appendErr
			}
		}
		settledRec, won, err = sqlLedger.CompleteSettlementWithHook(ctx, taskID, now.Unix(), hook)
	} else {
		if hasUsageEntry {
			if _, appendErr := s.usageRepo.Append(ctx, usageEntry, usage.WriteMeta{}, usageActor); appendErr != nil {
				return false, appendErr
			}
		}
		settledRec, won, err = s.store.CompleteSettlementCAS(ctx, taskID, now.Unix())
	}
	if err != nil {
		return false, err
	}
	if !won {
		return false, nil
	}

	s.appendSuccessCallLog(ctx, settledRec, fromStartupRecovery, effectiveRecoveredVia)
	return true, nil
}

func (s *ImageService) buildExecuteResultFromSaved(
	responseFormat string,
	baseURL string,
	rec ExecutionRecord,
	inMemoryImages []ValidatedImage,
	replayed bool,
) (ExecuteResult, error) {
	rf := strings.ToLower(strings.TrimSpace(responseFormat))
	if rf == "" {
		rf = strings.ToLower(strings.TrimSpace(rec.ResponseFormat))
	}
	if rf != "url" {
		rf = "b64_json"
	}

	items := make([]OpenAIImageItem, 0, len(rec.SavedImages))
	rels := make([]string, 0, len(rec.SavedImages))

	if rec.FromDedupFact && len(rec.SavedImages) == 0 {
		return ExecuteResult{}, newServiceError(
			http.StatusGone,
			ErrCodeImageUnavailable,
			ErrTypeInvalidRequest,
			"previous request already completed, but saved image artifact is unavailable after restore",
		)
	}

	for idx, ref := range rec.SavedImages {
		if rec.FromDedupFact {
			if err := s.verifyDedupReplayAccess(rec, ref, rf); err != nil {
				return ExecuteResult{}, err
			}
		}
		rels = append(rels, ref.Rel)
		item := OpenAIImageItem{
			RevisedPrompt: ref.RevisedPrompt,
		}
		if rf == "url" {
			item.URL = joinURL(baseURL, "/images/"+ref.Rel)
		} else {
			var imgBytes []byte
			if idx < len(inMemoryImages) && len(inMemoryImages[idx].Bytes) > 0 {
				imgBytes = inMemoryImages[idx].Bytes
			} else if s.replicaManager != nil {
				readRes, err := s.replicaManager.ReadAuthorizedOriginal(context.Background(), ref.Rel)
				if err != nil && rec.FromDedupFact && errors.Is(err, ErrNotFound) {
					// Q5 覆盖恢复后图库索引已回退但磁盘/暂存原图仍在：允许按 ref.SHA256 严格核验后重放。
					if s.gallery.Blobs != nil {
						if b, bErr := s.gallery.Blobs.Get(ref.Rel); bErr == nil && len(b) > 0 {
							readRes.Bytes = b
							err = nil
						}
					}
					if err != nil && s.replicaManager.Staging() != nil {
						if b, sErr := s.replicaManager.Staging().Get(ref.Rel); sErr == nil && len(b) > 0 {
							readRes.Bytes = b
							err = nil
						}
					}
				}
				if err != nil {
					if rec.FromDedupFact {
						return ExecuteResult{}, newServiceError(
							http.StatusGone,
							ErrCodeImageUnavailable,
							ErrTypeInvalidRequest,
							"previous request already completed, but saved image artifact is unavailable after restore",
						)
					}
					return ExecuteResult{}, newServiceError(
						http.StatusServiceUnavailable,
						ErrCodeImageUnavailable,
						ErrTypeServer,
						"saved image replica is currently unavailable",
					)
				}
				if rec.FromDedupFact && strings.TrimSpace(ref.SHA256) != "" {
					sum := sha256.Sum256(readRes.Bytes)
					if !strings.EqualFold(hex.EncodeToString(sum[:]), strings.TrimSpace(ref.SHA256)) {
						return ExecuteResult{}, newServiceError(
							http.StatusGone,
							ErrCodeImageUnavailable,
							ErrTypeInvalidRequest,
							"previous request already completed, but saved image artifact failed integrity check after restore",
						)
					}
				}
				imgBytes = readRes.Bytes
			} else {
				loaded, err := s.gallery.Blobs.Get(ref.Rel)
				if err != nil {
					if rec.FromDedupFact {
						return ExecuteResult{}, newServiceError(
							http.StatusGone,
							ErrCodeImageUnavailable,
							ErrTypeInvalidRequest,
							"previous request already completed, but saved image artifact is unavailable after restore",
						)
					}
					return ExecuteResult{}, newServiceError(
						http.StatusInternalServerError,
						ErrCodeUpstreamError,
						ErrTypeServer,
						"saved image blob is missing from gallery storage",
					)
				}
				if rec.FromDedupFact && strings.TrimSpace(ref.SHA256) != "" {
					sum := sha256.Sum256(loaded)
					if !strings.EqualFold(hex.EncodeToString(sum[:]), strings.TrimSpace(ref.SHA256)) {
						return ExecuteResult{}, newServiceError(
							http.StatusGone,
							ErrCodeImageUnavailable,
							ErrTypeInvalidRequest,
							"previous request already completed, but saved image artifact failed integrity check after restore",
						)
					}
				}
				imgBytes = loaded
			}
			item.B64JSON = base64.StdEncoding.EncodeToString(imgBytes)
		}
		items = append(items, item)
	}

	created := rec.CreatedAt
	if created <= 0 {
		created = s.clockNow().Unix()
	}

	return ExecuteResult{
		TaskID:      rec.TaskID,
		Created:     created,
		ChannelID:   rec.ChannelID,
		LineID:      rec.LineID,
		Model:       rec.Model,
		ElapsedMS:   rec.ElapsedMS,
		Replayed:    replayed,
		SavedRels:   rels,
		AccountID:   rec.AccountID,
		ProxySource: rec.ProxySource,
		Data:        items,
	}, nil
}

// verifyDedupReplayAccess 在 Q5 覆盖恢复后命中独立防重账本（jm_dedup_facts）重放时，
// 强制校验图库归属与副本可用性：绝不回传其他调用方数据，缺图或无权访问时明确返回不可用。
func (s *ImageService) verifyDedupReplayAccess(rec ExecutionRecord, ref SavedImageRef, responseFormat string) *ServiceError {
	rel := strings.TrimSpace(ref.Rel)
	if rel == "" {
		return newServiceError(
			http.StatusGone,
			ErrCodeImageUnavailable,
			ErrTypeInvalidRequest,
			"previous request already completed, but saved image artifact is unavailable after restore",
		)
	}
	var (
		meta  MediaMetadata
		found bool
	)
	if s.gallery.Catalog != nil {
		meta, found = s.gallery.Catalog.Get(rel)
	}
	if found {
		if rec.CallerKind == CallerAPIKey {
			owner := firstNonEmpty(asString(meta.Extra["api_key_id"]), asString(meta.Extra["owner_id"]))
			if owner == "" || owner != strings.TrimSpace(rec.CallerID) {
				return newServiceError(
					http.StatusGone,
					ErrCodeImageUnavailable,
					ErrTypeInvalidRequest,
					"previous request already completed, but saved image artifact is not accessible to this caller after restore",
				)
			}
		}
		if responseFormat == "url" {
			if s.replicaManager != nil {
				if !s.replicaManager.HasReadableReplica(meta) {
					return newServiceError(
						http.StatusGone,
						ErrCodeImageUnavailable,
						ErrTypeInvalidRequest,
						"previous request already completed, but saved image artifact is unavailable after restore",
					)
				}
			} else if (!meta.Local && !meta.WebDAV) || s.gallery.Blobs == nil || !s.gallery.Blobs.Exists(rel) {
				return newServiceError(
					http.StatusGone,
					ErrCodeImageUnavailable,
					ErrTypeInvalidRequest,
					"previous request already completed, but saved image artifact is unavailable after restore",
				)
			}
		}
		return nil
	}
	// 图库索引因覆盖恢复回退后不再包含该 rel：
	// - url 模式下 `/images/<rel>` 无法通过归属鉴权读取，明确返回不可用；
	// - b64_json 模式下须要求本地或暂存原图存在且在后续读取阶段通过 SHA-256 完整性校验，
	//   若无摘要可核验则拒绝盲目读取，防止误回传未知文件。
	hasLocalOrStaging := (s.gallery.Blobs != nil && s.gallery.Blobs.Exists(rel)) ||
		(s.replicaManager != nil && s.replicaManager.Staging() != nil && s.replicaManager.Staging().Exists(rel))
	if responseFormat == "url" || !hasLocalOrStaging || strings.TrimSpace(ref.SHA256) == "" {
		return newServiceError(
			http.StatusGone,
			ErrCodeImageUnavailable,
			ErrTypeInvalidRequest,
			"previous request already completed, but saved image artifact is unavailable after restore",
		)
	}
	return nil
}

func (s *ImageService) appendSuccessCallLog(ctx context.Context, rec ExecutionRecord, recoveredOnStartup bool, recoveredVia string) {
	if s.callLogs == nil {
		return
	}
	endpoint := endpointForCallLog(rec.CallerKind, rec.Operation)
	detail := map[string]any{
		"endpoint":        endpoint,
		"status":          "success",
		"http_status":     http.StatusOK,
		"task_id":         rec.TaskID,
		"request_id":      rec.RequestID,
		"trace_id":        rec.TraceID,
		"caller_kind":     string(rec.CallerKind),
		"channel":         rec.ChannelID,
		"line":            rec.LineID,
		"model":           rec.Model,
		"operation":       string(rec.Operation),
		"account_id":      safeOpaqueAccountID(rec.AccountID),
		"proxy_source":    sanitizeProxySourceLabel(rec.ProxySource),
		"requested_count": rec.RequestedCount,
		"outbound_count":  rec.OutboundCount,
		"succeeded_count": rec.SucceededCount,
		"duration_ms":     rec.ElapsedMS,
	}
	if rec.CallerKind == CallerAPIKey {
		detail["api_key_id"] = rec.CallerID
		detail["key_id"] = rec.CallerID
		if rec.CallerName != "" {
			detail["key_name"] = rec.CallerName
		}
	}
	if rec.UpstreamID != "" {
		detail["upstream_id"] = rec.UpstreamID
	}
	if recoveredOnStartup {
		detail["recovered_on_startup"] = true
	}
	if strings.TrimSpace(recoveredVia) != "" {
		detail["recovered_via"] = strings.TrimSpace(recoveredVia)
	}

	now := s.clockNow()
	_ = s.callLogs.AppendCall(ctx, map[string]any{
		"id":      "call-" + rec.TaskID,
		"time":    FormatCreatedAt(now),
		"type":    "call",
		"summary": fmt.Sprintf("POST %s [%s] success (%d images)", endpoint, rec.Model, rec.SucceededCount),
		"detail":  detail,
	})
}

func (s *ImageService) appendFailureCallLog(
	ctx context.Context,
	norm normalizedExecuteRequest,
	taskID string,
	accountID string,
	proxySource string,
	outboundCount int,
	startedAt time.Time,
	svcErr *ServiceError,
) {
	if s.callLogs == nil || svcErr == nil {
		return
	}
	now := s.clockNow()
	endpoint := endpointForCallLog(norm.CallerKind, norm.Operation)
	logStatus := "failed"
	if svcErr.HTTPStatus == http.StatusTooManyRequests || svcErr.Code == ErrCodeRateLimitExceeded || svcErr.Code == ErrCodeInsufficientQuota {
		logStatus = "limited"
	}
	detail := map[string]any{
		"endpoint":        endpoint,
		"status":          logStatus,
		"http_status":     svcErr.HTTPStatus,
		"error_code":      svcErr.Code,
		"error":           sanitizePublicErrorMessage(svcErr.Message),
		"caller_kind":     string(norm.CallerKind),
		"channel":         norm.Model.ChannelID,
		"line":            norm.Model.LineID,
		"model":           norm.Model.ID,
		"operation":       string(norm.Operation),
		"account_id":      safeOpaqueAccountID(accountID),
		"proxy_source":    sanitizeProxySourceLabel(proxySource),
		"requested_count": norm.N,
		"outbound_count":  outboundCount,
		"succeeded_count": 0,
		"duration_ms":     elapsedMillis(startedAt, now),
	}
	if taskID != "" {
		detail["task_id"] = taskID
	}
	if norm.RequestID != "" {
		detail["request_id"] = norm.RequestID
	}
	if norm.TraceID != "" {
		detail["trace_id"] = norm.TraceID
	}
	if norm.CallerKind == CallerAPIKey {
		detail["api_key_id"] = norm.CallerID
		detail["key_id"] = norm.CallerID
		if norm.CallerName != "" {
			detail["key_name"] = norm.CallerName
		}
	}
	if svcErr.RetryAfterSecs > 0 {
		detail["retry_after_secs"] = svcErr.RetryAfterSecs
	}

	_ = s.callLogs.AppendCall(ctx, map[string]any{
		"time":    FormatCreatedAt(now),
		"type":    "call",
		"summary": fmt.Sprintf("POST %s [%s] %s (%s)", endpoint, norm.Model.ID, logStatus, svcErr.Code),
		"detail":  detail,
	})
}

func endpointForCallLog(callerKind CallerKind, op Operation) string {
	if callerKind == CallerAdminDiagnostic {
		return "/api/diagnostics/images"
	}
	if op == OpEdit {
		return "/v1/images/edits"
	}
	return "/v1/images/generations"
}

func computeExecutionFingerprint(norm normalizedExecuteRequest) string {
	imgHashes := make([]string, len(norm.Images))
	for i, img := range norm.Images {
		imgHashes[i] = img.SHA256
	}
	maskHash := ""
	if norm.Mask != nil {
		maskHash = norm.Mask.SHA256
	}
	payload := map[string]any{
		"operation":       string(norm.Operation),
		"channel_id":      norm.Model.ChannelID,
		"line_id":         norm.Model.LineID,
		"model":           norm.Model.ID,
		"prompt":          norm.Prompt,
		"n":               norm.N,
		"size":            norm.Size,
		"quality":         norm.Quality,
		"response_format": norm.ResponseFormat,
		"images_sha256":   imgHashes,
		"mask_sha256":     maskHash,
	}
	sum, err := jsonio.Checksum(payload)
	if err != nil {
		raw := fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s|%s|%v|%s",
			norm.Operation, norm.Model.ChannelID, norm.Model.LineID, norm.Model.ID,
			norm.N, norm.Size, norm.Quality, norm.ResponseFormat, imgHashes, maskHash)
		digest := sha256.Sum256([]byte(raw))
		return hex.EncodeToString(digest[:])
	}
	return sum
}

func buildProviderRequest(
	taskID string,
	traceID string,
	norm normalizedExecuteRequest,
	accountID string,
	accountSnap accounts.AccountSnapshot,
	proxyURL string,
	requireProxy bool,
	skipSSLVerify bool,
	onAccepted AcceptanceCallback,
	onSubStage func(subStage, status, reason string),
) ProviderRequest {
	imgs := make([]ProviderImage, len(norm.Images))
	for i, v := range norm.Images {
		name := fmt.Sprintf("image-%d%s", i, v.Ext)
		if i < len(norm.ImageNames) && norm.ImageNames[i] != "" {
			name = norm.ImageNames[i]
		}
		imgs[i] = ProviderImage{
			Bytes:       v.Bytes,
			ContentType: v.MIMEType,
			FileName:    name,
			Width:       v.Width,
			Height:      v.Height,
		}
	}
	var mask *ProviderImage
	if norm.Mask != nil {
		mask = &ProviderImage{
			Bytes:       norm.Mask.Bytes,
			ContentType: norm.Mask.MIMEType,
			FileName:    firstNonEmpty(norm.MaskName, "mask"+norm.Mask.Ext),
			Width:       norm.Mask.Width,
			Height:      norm.Mask.Height,
		}
	}
	return ProviderRequest{
		TaskID:              taskID,
		RequestID:           norm.RequestID,
		TraceID:             traceID,
		Operation:           norm.Operation,
		Model:               norm.Model,
		AccountID:           safeOpaqueAccountID(accountID),
		AccountSourceType:   accountSnap.SourceType,
		AccountProviderView: accountSnap.ProviderView(),
		ProxyURL:            proxyURL,
		RequireProxy:        requireProxy,
		SkipSSLVerify:       skipSSLVerify,
		Prompt:              norm.Prompt,
		Size:                norm.Size,
		Quality:             norm.Quality,
		N:                   norm.N,
		Images:              imgs,
		Mask:                mask,
		OnAccepted:          onAccepted,
		OnSubStage:          onSubStage,
	}
}

func operationCooldownScope(op Operation) string {
	if op == OpEdit {
		return "edit"
	}
	return "image"
}

func circuitResourceKey(lineID string) string {
	line := strings.ToLower(strings.TrimSpace(lineID))
	if line != "" {
		return "image:" + line
	}
	return "image"
}

// accountSubjectView 合并账号的 ProviderView 与稳定主体字段（user_id / account_id / email），
// 供 ComputeAccountSubjectHash 在不向渠道 ProviderView 透传额外用户字段的前提下完成稳定主体校验。
func accountSubjectView(snap accounts.AccountSnapshot) map[string]any {
	view := snap.ProviderView()
	if view == nil {
		view = map[string]any{}
	}
	if snap.Fields != nil {
		for _, key := range []string{"user_id", "account_id", "email"} {
			if cur, ok := view[key].(string); !ok || strings.TrimSpace(cur) == "" {
				if raw, ok2 := snap.Fields[key].(string); ok2 && strings.TrimSpace(raw) != "" {
					view[key] = strings.TrimSpace(raw)
				}
			}
		}
	}
	return view
}

func serviceErrorFromGate(gate policy.GateStatus) *ServiceError {
	if gate.Paused || gate.Kind == policy.FeedbackVerificationRequired {
		return newServiceError(
			http.StatusForbidden,
			ErrCodeVerificationRequired,
			ErrTypePermission,
			firstNonEmpty(gate.Reason, "upstream human verification required; paused until manual resolution"),
		)
	}
	secs := ceilSeconds(gate.RetryAfter)
	return &ServiceError{
		HTTPStatus:     http.StatusTooManyRequests,
		Code:           ErrCodeRateLimitExceeded,
		Type:           ErrTypeRateLimit,
		Message:        firstNonEmpty(gate.Reason, "upstream rate limit cooldown active; respect retry-after window"),
		RetryAfterSecs: secs,
	}
}

func classifyContextError(err error) *ServiceError {
	if errors.Is(err, context.DeadlineExceeded) {
		return newServiceError(http.StatusGatewayTimeout, ErrCodeUpstreamError, ErrTypeServer, "request timed out")
	}
	return newServiceError(http.StatusServiceUnavailable, ErrCodeUpstreamError, ErrTypeServer, "request canceled")
}

func ceilSeconds(d time.Duration) int {
	if d <= 0 {
		return 1
	}
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		return 1
	}
	return secs
}

func elapsedMillis(start, end time.Time) int64 {
	if start.IsZero() || end.IsZero() {
		return 0
	}
	ms := end.Sub(start).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

var (
	spaceSeparatedSecretPattern = regexp.MustCompile(`(?i)\b(access_token|refresh_token|session_token|id_token|api_key|apikey|client_secret|password|passwd|cookie|token)\s+([^\s,;"'}\]]*[0-9!@#$%^&*_-][^\s,;"'}\]]{5,})`)
	errorInlineDataImagePattern = regexp.MustCompile(`(?i)data:image/[a-z0-9.+-]+(?:;base64,[A-Za-z0-9+/=_-]+|,[^\s"',)}\]]*)`)
	errorInlineJSONB64Pattern   = regexp.MustCompile(`(?i)("b64_json"\s*:\s*")([^"]*)("?)`)
	errorLongOpaqueBlobPattern  = regexp.MustCompile(`[A-Za-z0-9+/=_-]{128,}`)
)

func sanitizePublicErrorMessage(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// 先对完整未截断原文完成图片 base64 / data URL 与凭据清洗，最后一步再按 500 字节截断，
	// 防止先截断破坏闭合引号导致截断前的数百字节图片 base64 落入错误或账本。
	masked := errorInlineDataImagePattern.ReplaceAllString(trimmed, "data:image/[REDACTED]")
	masked = errorInlineJSONB64Pattern.ReplaceAllString(masked, `${1}[REDACTED_IMAGE]"`)
	masked = proxy.MaskProxyCredentials(masked)
	masked = spaceSeparatedSecretPattern.ReplaceAllString(masked, "${1} [REDACTED]")
	masked = observability.RedactAuth(masked, 8192)
	masked = errorLongOpaqueBlobPattern.ReplaceAllString(masked, "[REDACTED_BASE64]")
	if sanitized, ok := observability.SanitizeValue(masked).(string); ok && strings.TrimSpace(sanitized) != "" {
		return observability.DiagnosticExcerpt(sanitized, 500)
	}
	return observability.DiagnosticExcerpt(masked, 500)
}

func safeOpaqueAccountID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return ""
	}
	if isStandardOpaqueTokenID(id) {
		return id
	}
	lower := strings.ToLower(id)
	if strings.HasPrefix(id, "eyJ") ||
		strings.HasPrefix(lower, "sk-") ||
		strings.HasPrefix(lower, "bearer ") ||
		strings.HasPrefix(lower, "token:") ||
		(strings.Contains(id, "=") && strings.Contains(id, ";")) ||
		len(id) > 64 {
		sum := sha256.Sum256([]byte(id))
		return "token:" + hex.EncodeToString(sum[:])[:10]
	}
	return sanitizePublicErrorMessage(id)
}

func isStandardOpaqueTokenID(id string) bool {
	if len(id) != len("token:")+10 || !strings.HasPrefix(id, "token:") {
		return false
	}
	hexPart := id[len("token:"):]
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func sanitizeProxySourceLabel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return proxy.SourceDirect
	}
	if strings.Contains(trimmed, "://") || strings.Contains(trimmed, "@") {
		return "custom_proxy"
	}
	return sanitizePublicErrorMessage(trimmed)
}

func lookupHeaderCaseInsensitive(headers map[string]string, names ...string) string {
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		for _, want := range names {
			if lk == strings.ToLower(strings.TrimSpace(want)) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func (s *ImageService) allocateTaskID() string {
	if s != nil && s.newID != nil {
		if id := strings.TrimSpace(s.newID()); id != "" {
			return id
		}
	}
	return defaultExecutionTaskID()
}

func defaultExecutionTaskID() string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "imgtask_" + strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return "imgtask_" + hex.EncodeToString(buf[:])
}
