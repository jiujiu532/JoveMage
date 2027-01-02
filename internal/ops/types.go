package ops

import (
	"errors"
	"strings"
)

// 管理操作头状态常量（D2 统一协议，覆盖同步操作与异步并行批次）。
const (
	OpStatusQueued          = "queued"
	OpStatusRunning         = "running"
	OpStatusCancelRequested = "cancel_requested"
	OpStatusSucceeded       = "succeeded"
	OpStatusPartial         = "partial"
	OpStatusFailed          = "failed"
	OpStatusCancelled       = "cancelled"
	OpStatusInterrupted     = "interrupted"
	OpStatusRejected        = "rejected"
	OpStatusUncertain       = "uncertain"
)

// 管理操作逐项状态常量。
const (
	ItemStatusQueued    = "queued"
	ItemStatusRunning   = "running"
	ItemStatusSucceeded = "succeeded"
	ItemStatusSkipped   = "skipped"
	ItemStatusFailed    = "failed"
	ItemStatusCancelled = "cancelled"
	ItemStatusUnknown   = "unknown"
)

// 管理操作类别常量。
const (
	OpKindSync          = "sync"
	OpKindBatchJob      = "batch_job"
	OpKindSecurityEvent = "security_event"
)

// 操作作用域类型常量（filter / ids / single 严格互斥）。
const (
	ScopeKindSingle = "single"
	ScopeKindIDs    = "ids"
	ScopeKindFilter = "filter"
	ScopeKindGlobal = "global"
)

// 账号批次六项动作常量。
const (
	AccountActionProbe   = "probe"
	AccountActionRefresh = "refresh"
	AccountActionEnable  = "enable"
	AccountActionDisable = "disable"
	AccountActionGroup   = "group"
	AccountActionDelete  = "delete"
)

// 有界分页、事件与批量写入默认常量。
const (
	DefaultPageSize         = 50
	MaxPageSize             = 500
	MaxEventsPerOperation   = 200
	BatchInsertChunkSize    = 500
	MaxPreviewSampleTargets = 20
	DefaultMaxWorkers       = 8
	DefaultMaxQueueOps      = 64
)

// 领域错误哨兵，便于上层按语义精确映射 HTTP 状态码与公开错误码。
var (
	ErrStoreUnavailable     = errors.New("ops: store unavailable")
	ErrOperationNotFound    = errors.New("ops: operation not found")
	ErrIdempotencyConflict  = errors.New("ops: idempotency key conflict")
	ErrNotCancellable       = errors.New("ops: operation is not cancellable")
	ErrInvalidInput         = errors.New("ops: invalid input")
	ErrScopeChanged         = errors.New("ops: target scope changed since preview")
	ErrConfirmationRequired = errors.New("ops: explicit confirmation required")
	ErrQueueSaturated       = errors.New("ops: job queue saturated")
	ErrEnginePaused         = errors.New("ops: job engine paused")
	ErrEmptyScope           = errors.New("ops: scope matched zero accounts")
	ErrInvalidGroup         = errors.New("ops: invalid target group")
)

// IsTerminalOpStatus 报告操作头状态是否已进入不可逆终态。
func IsTerminalOpStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case OpStatusSucceeded, OpStatusPartial, OpStatusFailed,
		OpStatusCancelled, OpStatusInterrupted, OpStatusRejected, OpStatusUncertain:
		return true
	default:
		return false
	}
}

// IsActiveOpStatus 报告操作头状态是否仍处于活跃执行/等待取消态。
func IsActiveOpStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case OpStatusQueued, OpStatusRunning, OpStatusCancelRequested:
		return true
	default:
		return false
	}
}

// IsTerminalItemStatus 报告逐项结果槽是否已进入不可逆终态。
func IsTerminalItemStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case ItemStatusSucceeded, ItemStatusSkipped, ItemStatusFailed, ItemStatusCancelled, ItemStatusUnknown:
		return true
	default:
		return false
	}
}

// IsAbnormalItemStatus 报告逐项结果是否属于异常/未正常成功桶（用于 only_abnormal 筛选）。
func IsAbnormalItemStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case ItemStatusFailed, ItemStatusSkipped, ItemStatusCancelled, ItemStatusUnknown:
		return true
	default:
		return false
	}
}

// IsValidAccountAction 报告动作名是否属于账号工作台六项允许动作之一。
func IsValidAccountAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case AccountActionProbe, AccountActionRefresh, AccountActionEnable,
		AccountActionDisable, AccountActionGroup, AccountActionDelete:
		return true
	default:
		return false
	}
}

// OperationCounts 描述批作业守恒的分项计数：
// Total == Queued + Running + Succeeded + Skipped + Failed + Cancelled + Unknown。
type OperationCounts struct {
	Total     int `json:"total"`
	Queued    int `json:"queued"`
	Running   int `json:"running"`
	Succeeded int `json:"succeeded"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
	Unknown   int `json:"unknown"`
}

// Conserved 校验分项计数守恒不变量。
func (c OperationCounts) Conserved() bool {
	return c.Total >= 0 &&
		c.Queued >= 0 &&
		c.Running >= 0 &&
		c.Succeeded >= 0 &&
		c.Skipped >= 0 &&
		c.Failed >= 0 &&
		c.Cancelled >= 0 &&
		c.Unknown >= 0 &&
		c.Total == c.Queued+c.Running+c.Succeeded+c.Skipped+c.Failed+c.Cancelled+c.Unknown
}

// OperationHeader 是脱敏后的管理操作头只读投影。
type OperationHeader struct {
	SeqID              uint64          `json:"seq_id"`
	OperationID        string          `json:"operation_id"`
	InstanceGeneration uint64          `json:"instance_generation"`
	Module             string          `json:"module"`
	Action             string          `json:"action"`
	Kind               string          `json:"kind"`
	Status             string          `json:"status"`
	ActorType          string          `json:"actor_type"`
	ActorID            string          `json:"actor_id"`
	SourceIP           string          `json:"source_ip"`
	TargetType         string          `json:"target_type"`
	TargetID           string          `json:"target_id"`
	TargetLabel        string          `json:"target_label"`
	ScopeKind          string          `json:"scope_kind"`
	ScopeDigest        string          `json:"scope_digest"`
	Scope              map[string]any  `json:"scope,omitempty"`
	Revision           uint64          `json:"revision"`
	CanCancel          bool            `json:"can_cancel"`
	CancelRequested    bool            `json:"cancel_requested"`
	Counts             OperationCounts `json:"counts"`
	ReasonCode         string          `json:"reason_code,omitempty"`
	Summary            string          `json:"summary"`
	Diff               map[string]any  `json:"diff,omitempty"`
	CreatedAtMs        int64           `json:"created_at_ms"`
	StartedAtMs        int64           `json:"started_at_ms,omitempty"`
	UpdatedAtMs        int64           `json:"updated_at_ms"`
	FinishedAtMs       int64           `json:"finished_at_ms,omitempty"`
}

// OperationItem 是异步批次单个冻结目标的结果槽投影。
type OperationItem struct {
	SeqID        uint64         `json:"seq_id"`
	OperationID  string         `json:"operation_id"`
	TargetIndex  int            `json:"target_index"`
	TargetType   string         `json:"target_type"`
	TargetID     string         `json:"target_id"`
	TargetIDHash string         `json:"-"`
	TargetLabel  string         `json:"target_label"`
	Status       string         `json:"status"`
	ReasonCode   string         `json:"reason_code,omitempty"`
	ErrorMessage string         `json:"error_message,omitempty"`
	AttemptCount int            `json:"attempt_count"`
	Result       map[string]any `json:"result,omitempty"`
	StartedAtMs  int64          `json:"started_at_ms,omitempty"`
	FinishedAtMs int64          `json:"finished_at_ms,omitempty"`
	UpdatedAtMs  int64          `json:"updated_at_ms"`
}

// OperationEvent 是管理操作的有界阶段事件投影。
type OperationEvent struct {
	SeqID       uint64         `json:"seq_id"`
	OperationID string         `json:"operation_id"`
	Level       string         `json:"level"`
	EventType   string         `json:"event_type"`
	Message     string         `json:"message"`
	Meta        map[string]any `json:"meta,omitempty"`
	CreatedAtMs int64          `json:"created_at_ms"`
}

// SyncOperationInput 描述一次同步管理操作或安全事件的写入载荷。
type SyncOperationInput struct {
	OperationID        string
	Module             string
	Action             string
	Kind               string
	Status             string
	ActorType          string
	ActorID            string
	SourceIP           string
	TargetType         string
	TargetID           string
	TargetLabel        string
	ScopeKind          string
	ScopeDigest        string
	Scope              map[string]any
	IdempotencyKey     string
	RequestFingerprint string
	ReasonCode         string
	Summary            string
	Diff               map[string]any
	EventLevel         string
	EventType          string
	EventMessage       string
	EventMeta          map[string]any
	CreatedAtMs        int64
	FinishedAtMs       int64
}

// FinalizeSyncInput 描述两阶段同步管理操作（BeginSyncOperation -> FinalizeSyncOperation）的终态收敛载荷。
type FinalizeSyncInput struct {
	Status                string
	TargetType            string
	TargetID              string
	TargetLabel           string
	ScopeKind             string
	ScopeDigest           string
	Scope                 map[string]any
	Diff                  map[string]any
	ReasonCode            string
	Summary               string
	EventLevel            string
	EventType             string
	EventMessage          string
	EventMeta             map[string]any
	FinishedAtMs          int64
	ReleaseIdempotencyKey bool
}

// BatchItemInput 描述创建批次时冻结的单个目标项。
type BatchItemInput struct {
	TargetType    string
	TargetID      string
	TargetLabel   string
	InitialStatus string
	ReasonCode    string
	ErrorMessage  string
	Result        map[string]any
}

// BatchCreateInput 描述创建一个异步批量管理操作的原子冻结载荷。
type BatchCreateInput struct {
	OperationID        string
	Module             string
	Action             string
	ActorType          string
	ActorID            string
	SourceIP           string
	TargetType         string
	TargetID           string
	TargetLabel        string
	ScopeKind          string
	ScopeDigest        string
	Scope              map[string]any
	IdempotencyKey     string
	RequestFingerprint string
	CanCancel          bool
	Summary            string
	Diff               map[string]any
	Items              []BatchItemInput
	InitialEventMsg    string
	InitialEventMeta   map[string]any
}

// ListOperationsFilter 控制管理操作头列表的筛选与分页条件。
type ListOperationsFilter struct {
	Module                     string
	Action                     string
	Status                     string
	Kind                       string
	ActorType                  string
	ActorID                    string
	OperationID                string
	IdempotencyKey             string
	TargetType                 string
	TargetID                   string
	Query                      string
	StartMs                    *int64
	EndMs                      *int64
	IncludePreviousGenerations bool
	Page                       int
	PageSize                   int
}

// OperationsSummary 是与当前筛选列表同条件聚合的各状态汇总计数。
type OperationsSummary struct {
	Total           int64 `json:"total"`
	Active          int64 `json:"active"`
	Queued          int64 `json:"queued"`
	Running         int64 `json:"running"`
	CancelRequested int64 `json:"cancel_requested"`
	Succeeded       int64 `json:"succeeded"`
	Partial         int64 `json:"partial"`
	Failed          int64 `json:"failed"`
	Cancelled       int64 `json:"cancelled"`
	Interrupted     int64 `json:"interrupted"`
	Rejected        int64 `json:"rejected"`
	Uncertain       int64 `json:"uncertain"`
}

// ListOperationsResult 是管理操作列表分页查询返回结构。
type ListOperationsResult struct {
	Items             []OperationHeader `json:"items"`
	Total             int64             `json:"total"`
	Page              int               `json:"page"`
	PageSize          int               `json:"page_size"`
	Summary           OperationsSummary `json:"summary"`
	GlobalActive      int64             `json:"global_active"`
	ConsoleGeneration uint64            `json:"console_generation"`
	AsOf              int64             `json:"as_of"`
}

// ListItemsFilter 控制批次逐项明细的筛选与分页条件。
type ListItemsFilter struct {
	Status       string
	OnlyAbnormal bool
	Page         int
	PageSize     int
}

// ListItemsResult 是批次逐项明细分页查询返回结构。
type ListItemsResult struct {
	OperationID string          `json:"operation_id"`
	Revision    uint64          `json:"revision"`
	Counts      OperationCounts `json:"counts"`
	Items       []OperationItem `json:"items"`
	Total       int64           `json:"total"`
	Page        int             `json:"page"`
	PageSize    int             `json:"page_size"`
}
