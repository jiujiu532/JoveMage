package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// DefaultCallRecordsQueueCapacity 是 C04 有界异步调用记录内存队列默认容量。
	DefaultCallRecordsQueueCapacity = 8192
	// DefaultCallRecordsBatchSize 是单批写入 jm_call_records 的最大行数（32 列×100 行 = 3200 参数，远低于三库上限）。
	DefaultCallRecordsBatchSize = 100
	// DefaultCallRecordsFlushInterval 是最老未刷调用记录的最大等待时间。
	DefaultCallRecordsFlushInterval = 500 * time.Millisecond
	// DefaultCallRecordsWriteTimeout 是后台单批写库的独立超时时间（绝不复用 HTTP 请求上下文）。
	DefaultCallRecordsWriteTimeout = 5 * time.Second
	// DefaultCallRecordsMaxRetries 是单批写库失败后的有限指数退避重试次数。
	DefaultCallRecordsMaxRetries = 3
	// DefaultCallRecordsBaseRetryBackoff 是指数退避初始等待时间。
	DefaultCallRecordsBaseRetryBackoff = 100 * time.Millisecond
	// DefaultCallRecordsMaxDetailBytes 是单条 detail_json 快照体积硬上限（16 KiB）。
	DefaultCallRecordsMaxDetailBytes = 16 * 1024
	// DefaultCallRecordsAlertInterval 是降级告警限频周期。
	DefaultCallRecordsAlertInterval = 30 * time.Second

	// DefaultCallRecordsPageSize / MaxCallRecordsPageSize 控制 /api/calls 列表分页边界。
	DefaultCallRecordsPageSize = 50
	MaxCallRecordsPageSize     = 500
	// MaxCallRecordsDeleteIDs 限制单次按 call_ids 删除的最大条数。
	MaxCallRecordsDeleteIDs = 500
	// MaxRelatedCallIDs 限制单笔调用详情返回的同任务关联调用数上限。
	MaxRelatedCallIDs = 20

	callRecordsDeleteChunkSize = 500
)

var (
	// ErrCallRecordsUnavailable 表示调用记录仓库未初始化或已关闭。
	ErrCallRecordsUnavailable = errors.New("logs: call records domain is unavailable")
	// ErrCallRecordsValidation 表示调用记录查询或删除输入参数校验失败。
	ErrCallRecordsValidation = errors.New("logs: call records validation error")
)

// CallRecordsUntouchedDomains 明确声明 /api/calls/delete 绝不触碰的业务与审计域。
var CallRecordsUntouchedDomains = []string{
	"image_tasks",
	"dedup_facts",
	"channel_usage",
	"gallery_items",
	"admin_operations",
	"call_logs",
}

// CallCaptureHealth 对齐 OpenAPI CallCaptureHealth，如实上报异步队列水位与降级时间窗。
type CallCaptureHealth struct {
	Enqueued           int64 `json:"enqueued"`
	Flushed            int64 `json:"flushed"`
	DroppedFull        int64 `json:"dropped_full"`
	DroppedWriteFailed int64 `json:"dropped_write_failed"`
	DroppedPaused      int64 `json:"dropped_paused"`
	QueueDepth         int   `json:"queue_depth"`
	QueueCapacity      int   `json:"queue_capacity"`
	Degraded           bool  `json:"degraded"`
	FirstDegradedAtMs  int64 `json:"first_degraded_at_ms,omitempty"`
	LastDegradedAtMs   int64 `json:"last_degraded_at_ms,omitempty"`
}

// CallRecordSummary 对齐 OpenAPI CallRecordSummary，仅承载列表轻量摘要列（零 detail_json 读取）。
type CallRecordSummary struct {
	SeqID              uint64 `json:"seq_id"`
	CallID             string `json:"call_id"`
	InstanceGeneration uint64 `json:"instance_generation"`
	RequestID          string `json:"request_id"`
	TraceID            string `json:"trace_id"`
	Endpoint           string `json:"endpoint"`
	Method             string `json:"method"`
	Operation          string `json:"operation"`
	CallerKind         string `json:"caller_kind"`
	APIKeyID           string `json:"api_key_id"`
	APIKeyName         string `json:"api_key_name"`
	ChannelID          string `json:"channel_id"`
	LineID             string `json:"line_id"`
	Model              string `json:"model"`
	AccountID          string `json:"account_id"`
	AccountLabel       string `json:"account_label"`
	TaskID             string `json:"task_id"`
	IdempotencyOutcome string `json:"idempotency_outcome"`
	HTTPStatus         int    `json:"http_status"`
	FinalStatus        string `json:"final_status"`
	TaskFinalStatus    string `json:"task_final_status,omitempty"`
	ErrorCode          string `json:"error_code"`
	ErrorStage         string `json:"error_stage"`
	Summary            string `json:"summary"`
	StartedAtMs        int64  `json:"started_at_ms"`
	EndedAtMs          int64  `json:"ended_at_ms"`
	DurationMs         int64  `json:"duration_ms"`
	RequestedCount     int    `json:"requested_count"`
	SucceededCount     int    `json:"succeeded_count"`
	OutboundAttempts   int    `json:"outbound_attempts"`
	HasImages          bool   `json:"has_images"`
	StagesTruncated    bool   `json:"stages_truncated"`
	SnapshotTruncated  bool   `json:"snapshot_truncated"`
}

// CallRecordsSummary 对齐 OpenAPI CallRecordsSummary，统计同筛选条件下的 8 项结果分桶计数。
type CallRecordsSummary struct {
	Total               int64 `json:"total"`
	Succeeded           int64 `json:"succeeded"`
	Partial             int64 `json:"partial"`
	PendingVerification int64 `json:"pending_verification"`
	RateLimited         int64 `json:"rate_limited"`
	Failed              int64 `json:"failed"`
	Cancelled           int64 `json:"cancelled"`
	Unknown             int64 `json:"unknown"`
}

// CallRecordsListResponse 对齐 OpenAPI CallRecordsListResponse。
type CallRecordsListResponse struct {
	Items             []CallRecordSummary `json:"items"`
	Total             int64               `json:"total"`
	Page              int                 `json:"page"`
	PageSize          int                 `json:"page_size"`
	Summary           CallRecordsSummary  `json:"summary"`
	CaptureHealth     CallCaptureHealth   `json:"capture_health"`
	ConsoleGeneration uint64              `json:"console_generation"`
	AsOf              int64               `json:"as_of"`
}

// CallRequestParams 对齐 OpenAPI CallRequestSnapshot.params，仅保留安全枚举字段，严禁保存 prompt 或图片正文。
type CallRequestParams struct {
	Model           string `json:"model,omitempty"`
	Operation       string `json:"operation,omitempty"`
	Size            string `json:"size,omitempty"`
	Quality         string `json:"quality,omitempty"`
	ResponseFormat  string `json:"response_format,omitempty"`
	N               int    `json:"n,omitempty"`
	InputImageCount int    `json:"input_image_count,omitempty"`
	HasMask         bool   `json:"has_mask,omitempty"`
}

// CallRequestSnapshot 对齐 OpenAPI CallRequestSnapshot。
type CallRequestSnapshot struct {
	Headers               map[string]string `json:"headers"`
	ClientCategory        string            `json:"client_category"`
	IdempotencyKeyPresent bool              `json:"idempotency_key_present"`
	Params                CallRequestParams `json:"params"`
}

// CallResponseSnapshot 对齐 OpenAPI CallResponseSnapshot。
type CallResponseSnapshot struct {
	HTTPStatus   int               `json:"http_status"`
	Headers      map[string]string `json:"headers"`
	ErrorCode    string            `json:"error_code,omitempty"`
	ErrorType    string            `json:"error_type,omitempty"`
	ErrorMessage string            `json:"error_message,omitempty"`
}

// CallTraceStageSpan 对齐 OpenAPI CallTraceStageSpan。
type CallTraceStageSpan struct {
	Stage         string `json:"stage"`
	Status        string `json:"status"`
	StartOffsetMs *int64 `json:"start_offset_ms,omitempty"`
	EndOffsetMs   *int64 `json:"end_offset_ms,omitempty"`
	DurationMs    *int64 `json:"duration_ms,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Incomplete    bool   `json:"incomplete,omitempty"`
	InProgress    bool   `json:"in_progress,omitempty"`
}

// CallTraceSnapshot 对齐 OpenAPI CallTraceSnapshot。
type CallTraceSnapshot struct {
	Spans           []CallTraceStageSpan          `json:"spans"`
	SubEvents       []observability.SubStageEvent `json:"sub_events"`
	StagesTruncated bool                          `json:"stages_truncated"`
}

// CallDetailMeta 对齐 OpenAPI CallRecordDetailResponse.meta。
type CallDetailMeta struct {
	ProxySource       string `json:"proxy_source,omitempty"`
	Source            string `json:"source"`
	SnapshotTruncated bool   `json:"snapshot_truncated"`
	StagesTruncated   bool   `json:"stages_truncated"`
}

// CallRecordDetailPayload 是持久化在 jm_call_records.detail_json 中的有界脱敏结构（<= 16 KiB）。
type CallRecordDetailPayload struct {
	Request  CallRequestSnapshot  `json:"request"`
	Response CallResponseSnapshot `json:"response"`
	Trace    CallTraceSnapshot    `json:"trace"`
	Meta     CallDetailMeta       `json:"meta"`
}

// CallLinkedTaskImage 对齐 OpenAPI CallLinkedTaskImage。
type CallLinkedTaskImage struct {
	Rel            string `json:"rel"`
	URL            string `json:"url"`
	ThumbnailURL   string `json:"thumbnail_url"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	MimeType       string `json:"mime_type,omitempty"`
	ReplicaStatus  string `json:"replica_status,omitempty"`
	LocalAvailable bool   `json:"local_available,omitempty"`
	RemoteSynced   bool   `json:"remote_synced,omitempty"`
}

// CallLinkedTaskRecoveryEvent 对齐 OpenAPI CallLinkedTaskRecoveryEvent。
type CallLinkedTaskRecoveryEvent struct {
	TS      string `json:"ts"`
	Source  string `json:"source"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
}

// CallLinkedTaskSummary 对齐 OpenAPI CallLinkedTaskSummary。
type CallLinkedTaskSummary struct {
	TaskID              string                        `json:"task_id"`
	Status              string                        `json:"status"`
	ChannelID           string                        `json:"channel_id"`
	LineID              string                        `json:"line_id"`
	Operation           string                        `json:"operation"`
	Model               string                        `json:"model"`
	ExecutionDurationMs *int64                        `json:"execution_duration_ms,omitempty"`
	RequestedCount      int                           `json:"requested_count"`
	SucceededCount      int                           `json:"succeeded_count"`
	CreatedAt           string                        `json:"created_at,omitempty"`
	FinishedAt          string                        `json:"finished_at,omitempty"`
	ErrorCode           string                        `json:"error_code,omitempty"`
	ErrorMessage        string                        `json:"error_message,omitempty"`
	RecoverySource      string                        `json:"recovery_source,omitempty"`
	SettlementStatus    string                        `json:"settlement_status,omitempty"`
	PendingVerification bool                          `json:"pending_verification"`
	Images              []CallLinkedTaskImage         `json:"images"`
	RecoveryEvents      []CallLinkedTaskRecoveryEvent `json:"recovery_events"`
}

// CallRecordDetailResponse 对齐 OpenAPI CallRecordDetailResponse。
type CallRecordDetailResponse struct {
	Call                  CallRecordSummary      `json:"call"`
	Request               CallRequestSnapshot    `json:"request"`
	Response              CallResponseSnapshot   `json:"response"`
	Trace                 CallTraceSnapshot      `json:"trace"`
	Meta                  CallDetailMeta         `json:"meta"`
	TaskCorrelationStatus string                 `json:"task_correlation_status"`
	RelatedCallIDs        []string               `json:"related_call_ids"`
	Task                  *CallLinkedTaskSummary `json:"task"`
}

// CallRecordsFilter 对应 OpenAPI GET/HEAD /api/calls 全部 19 个查询参数。
type CallRecordsFilter struct {
	StartMs                    *int64
	EndMs                      *int64
	CallID                     string
	RequestID                  string
	TraceID                    string
	TaskID                     string
	APIKeyID                   string
	AccountID                  string
	Model                      string
	Channel                    string
	Line                       string
	Operation                  string
	Status                     string
	HTTPStatus                 *int
	MinDurationMs              *int64
	Query                      string
	IncludePreviousGenerations bool
	Page                       int
	PageSize                   int
}

// CallRecordsDeleteInput 对应 OpenAPI POST /api/calls/delete 请求体。
type CallRecordsDeleteInput struct {
	CallIDs            []string `json:"call_ids,omitempty"`
	BeforeMs           *int64   `json:"before_ms,omitempty"`
	IdempotencyKey     string   `json:"idempotency_key,omitempty"`
	ActorID            string   `json:"-"` // 内部管理操作者标识（由 HTTP 层注入，仅用于对齐 jm_admin_operations 持久化幂等键）
	RequestFingerprint string   `json:"-"` // 内部规范请求指纹（由 HTTP 层注入，留空时按同口径自动计算）
}

// CallRecordsDeleteResponse 对应 OpenAPI CallRecordsDeleteResponse。
type CallRecordsDeleteResponse struct {
	Removed          int64    `json:"removed"`
	Scope            string   `json:"scope"`
	UntouchedDomains []string `json:"untouched_domains"`
}

// CallRecordAlert 是调用记录异步队列满队、暂停丢弃或写库失败时的限频运维告警。
type CallRecordAlert struct {
	Time               time.Time
	Reason             string // "queue_full" | "paused" | "write_failed"
	DroppedDelta       int64
	QueueDepth         int
	QueueCapacity      int
	DroppedFull        int64
	DroppedWriteFailed int64
	DroppedPaused      int64
	FirstDegradedAtMs  int64
	LastDegradedAtMs   int64
	LastError          string
}

// CallRecordsBatchWriteFunc 允许单元测试注入可控批量写库钩子（模拟慢盘、写失败与重试）。
type CallRecordsBatchWriteFunc func(ctx context.Context, rows []storage.CallRecordRow) error

// SQLCallRecordsConfig 控制 C04 有界异步调用记录批写仓库的容量、超时、退避与告警钩子。
type SQLCallRecordsConfig struct {
	QueueCapacity    int
	BatchSize        int
	FlushInterval    time.Duration
	WriteTimeout     time.Duration
	MaxRetries       int
	BaseRetryBackoff time.Duration
	MaxDetailBytes   int
	AlertInterval    time.Duration
	OnAlert          func(CallRecordAlert)
	Clock            func() time.Time
	BatchWriter      CallRecordsBatchWriteFunc
}

type queuedCallRecord struct {
	row        storage.CallRecordRow
	enqueuedAt time.Time
}

type callRecordsIdemEntry struct {
	fingerprint string
	response    CallRecordsDeleteResponse
}

var ErrCallRecordsIdempotencyConflict = errors.New("logs: call records delete idempotency conflict")

// SQLCallRecordsDomain 管理 Schema v6 `jm_call_records` 的有界非阻塞异步批写、索引查询、
// 结构化任务关联读取与隔离清理（绝不触碰任务账本、防重、用量、图库与审计）。
type SQLCallRecordsDomain struct {
	store *storage.SQLStore
	cfg   SQLCallRecordsConfig

	qMu          sync.Mutex
	state        queueLifecycleState
	queue        []queuedCallRecord
	enqueueSeq   uint64
	processedSeq uint64
	forceFlush   bool
	flushWaiters []flushWaiter
	notifyCh     chan struct{}
	workerDone   chan struct{}
	stopSleepCh  chan struct{}

	deleteMu sync.Mutex

	idemMu    sync.Mutex
	idem      map[string]callRecordsIdemEntry
	idemOrder []string

	alertMu           sync.Mutex
	lastAlertAt       time.Time
	pendingAlertDrops int64

	consoleGen         atomic.Uint64
	enqueued           atomic.Int64
	flushed            atomic.Int64
	droppedFull        atomic.Int64
	droppedWriteFailed atomic.Int64
	droppedPaused      atomic.Int64
	firstDegradedAtMs  atomic.Int64
	lastDegradedAtMs   atomic.Int64
}

// NewSQLCallRecordsDomain 初始化并启动 jm_call_records 后台单工作协程。
func NewSQLCallRecordsDomain(ctx context.Context, store *storage.SQLStore, cfg SQLCallRecordsConfig) (*SQLCallRecordsDomain, error) {
	if (store == nil || store.DB() == nil) && cfg.BatchWriter == nil {
		return nil, ErrCallRecordsUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := normalizeSQLCallRecordsConfig(cfg)

	var initGen uint64 = 1
	if store != nil && store.DB() != nil {
		gen, err := store.CurrentConsoleGeneration(ctx)
		if err != nil {
			return nil, fmt.Errorf("logs call records init: %w", err)
		}
		if gen > 0 {
			initGen = gen
		}
	}

	d := &SQLCallRecordsDomain{
		store:    store,
		cfg:      normalized,
		queue:    make([]queuedCallRecord, 0, minInt(normalized.QueueCapacity, normalized.BatchSize*2)),
		notifyCh: make(chan struct{}, 1),
		idem:     make(map[string]callRecordsIdemEntry),
	}
	d.consoleGen.Store(initGen)

	d.qMu.Lock()
	d.startWorkerLocked()
	d.qMu.Unlock()

	return d, nil
}

func normalizeSQLCallRecordsConfig(cfg SQLCallRecordsConfig) SQLCallRecordsConfig {
	out := cfg
	if out.QueueCapacity <= 0 {
		out.QueueCapacity = DefaultCallRecordsQueueCapacity
	}
	if out.BatchSize <= 0 {
		out.BatchSize = DefaultCallRecordsBatchSize
	}
	if out.BatchSize > DefaultCallRecordsBatchSize {
		out.BatchSize = DefaultCallRecordsBatchSize
	}
	if out.BatchSize > out.QueueCapacity {
		out.BatchSize = out.QueueCapacity
	}
	if out.FlushInterval <= 0 {
		out.FlushInterval = DefaultCallRecordsFlushInterval
	}
	if out.WriteTimeout <= 0 {
		out.WriteTimeout = DefaultCallRecordsWriteTimeout
	}
	if out.MaxRetries == 0 {
		out.MaxRetries = DefaultCallRecordsMaxRetries
	} else if out.MaxRetries < 0 {
		out.MaxRetries = 0
	}
	if out.BaseRetryBackoff == 0 {
		out.BaseRetryBackoff = DefaultCallRecordsBaseRetryBackoff
	} else if out.BaseRetryBackoff < 0 {
		out.BaseRetryBackoff = 0
	}
	if out.MaxDetailBytes <= 0 {
		out.MaxDetailBytes = DefaultCallRecordsMaxDetailBytes
	}
	if out.AlertInterval == 0 {
		out.AlertInterval = DefaultCallRecordsAlertInterval
	} else if out.AlertInterval < 0 {
		out.AlertInterval = 0
	}
	if out.Clock == nil {
		out.Clock = time.Now
	}
	return out
}

func (d *SQLCallRecordsDomain) now() time.Time {
	if d != nil && d.cfg.Clock != nil {
		return d.cfg.Clock()
	}
	return time.Now()
}

// CurrentGeneration 返回内存缓存的实例控制台代次（与 jm_restore_state.console_generation 同步）。
func (d *SQLCallRecordsDomain) CurrentGeneration() uint64 {
	if d == nil {
		return 1
	}
	gen := d.consoleGen.Load()
	if gen == 0 {
		return 1
	}
	return gen
}

// ReloadGeneration 从数据库重新加载当前 console_generation，用于原地覆盖恢复完成后隔离旧代次。
func (d *SQLCallRecordsDomain) ReloadGeneration(ctx context.Context) error {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return ErrCallRecordsUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gen, err := d.store.CurrentConsoleGeneration(ctx)
	if err != nil {
		return fmt.Errorf("logs call records reload generation: %w", err)
	}
	if gen == 0 {
		gen = 1
	}
	d.consoleGen.Store(gen)
	d.idemMu.Lock()
	d.idem = make(map[string]callRecordsIdemEntry)
	d.idemOrder = nil
	d.idemMu.Unlock()
	return nil
}

// CaptureHealth 返回当前有界异步队列水位与降级时间窗快照。
func (d *SQLCallRecordsDomain) CaptureHealth() CallCaptureHealth {
	if d == nil {
		return CallCaptureHealth{}
	}
	d.qMu.Lock()
	depth := len(d.queue)
	capacity := d.cfg.QueueCapacity
	d.qMu.Unlock()

	droppedFull := d.droppedFull.Load()
	droppedWrite := d.droppedWriteFailed.Load()
	droppedPaused := d.droppedPaused.Load()
	degraded := (droppedFull + droppedWrite + droppedPaused) > 0

	return CallCaptureHealth{
		Enqueued:           d.enqueued.Load(),
		Flushed:            d.flushed.Load(),
		DroppedFull:        droppedFull,
		DroppedWriteFailed: droppedWrite,
		DroppedPaused:      droppedPaused,
		QueueDepth:         depth,
		QueueCapacity:      capacity,
		Degraded:           degraded,
		FirstDegradedAtMs:  d.firstDegradedAtMs.Load(),
		LastDegradedAtMs:   d.lastDegradedAtMs.Load(),
	}
}

func (d *SQLCallRecordsDomain) recordDegradedWindow() int64 {
	nowMs := d.now().UTC().UnixMilli()
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	d.firstDegradedAtMs.CompareAndSwap(0, nowMs)
	for {
		prev := d.lastDegradedAtMs.Load()
		if nowMs <= prev {
			break
		}
		if d.lastDegradedAtMs.CompareAndSwap(prev, nowMs) {
			break
		}
	}
	return nowMs
}

// Enqueue 严格以非阻塞方式将一条外部 `/v1` 调用记录送入有界内存队列；
// 队列满、代次失配或处于维护暂停/关闭态时立即丢弃并先更新降级时间窗再递增对应计数、触发限频告警，绝不阻塞热路径响应。
func (d *SQLCallRecordsDomain) Enqueue(row storage.CallRecordRow) bool {
	if d == nil {
		return false
	}
	prepared := d.normalizeRowForEnqueue(row)

	d.qMu.Lock()
	if d.state != queueStateRunning {
		depth := len(d.queue)
		d.qMu.Unlock()
		d.recordDegradedWindow()
		d.droppedPaused.Add(1)
		d.maybeEmitAlert("paused", 1, depth, "call records queue is paused or closed")
		return false
	}
	// 在队列锁内读取并校验实例代次，彻底封堵恢复切换期旧代次在途请求串写新库或错标新代次的 TOCTOU 竞态。
	curGen := d.CurrentGeneration()
	if prepared.InstanceGeneration == 0 {
		prepared.InstanceGeneration = curGen
	} else if prepared.InstanceGeneration != curGen {
		depth := len(d.queue)
		d.qMu.Unlock()
		d.recordDegradedWindow()
		d.droppedPaused.Add(1)
		d.maybeEmitAlert("paused", 1, depth, fmt.Sprintf("call record generation %d mismatches current generation %d", prepared.InstanceGeneration, curGen))
		return false
	}
	if len(d.queue) >= d.cfg.QueueCapacity {
		depth := len(d.queue)
		d.qMu.Unlock()
		d.recordDegradedWindow()
		d.droppedFull.Add(1)
		d.maybeEmitAlert("queue_full", 1, depth, "call records queue capacity reached")
		return false
	}
	d.queue = append(d.queue, queuedCallRecord{
		row:        prepared,
		enqueuedAt: time.Now(),
	})
	d.enqueueSeq++
	d.enqueued.Add(1)
	d.signalWorkerLocked()
	d.qMu.Unlock()
	return true
}

func (d *SQLCallRecordsDomain) normalizeRowForEnqueue(row storage.CallRecordRow) storage.CallRecordRow {
	if strings.TrimSpace(row.CallID) == "" {
		row.CallID = "call_" + observability.NewID()
	}
	row.CallID = truncateUTF8Log(strings.TrimSpace(row.CallID), 64)
	row.RequestID = truncateUTF8Log(SanitizeCallRecordText(row.RequestID, 128), 128)
	row.TraceID = truncateUTF8Log(SanitizeCallRecordText(row.TraceID, 128), 128)
	row.Endpoint = truncateUTF8Log(strings.TrimSpace(row.Endpoint), 64)
	row.Method = truncateUTF8Log(strings.ToUpper(strings.TrimSpace(row.Method)), 16)
	row.Operation = truncateUTF8Log(strings.ToLower(strings.TrimSpace(row.Operation)), 32)
	row.CallerKind = normalizeCallRecordCallerKind(row.CallerKind)
	row.APIKeyID = truncateUTF8Log(strings.TrimSpace(row.APIKeyID), 128)
	row.APIKeyName = truncateUTF8Log(SanitizeCallRecordText(row.APIKeyName, 255), 255)
	row.ChannelID = truncateUTF8Log(strings.ToLower(strings.TrimSpace(row.ChannelID)), 32)
	row.LineID = truncateUTF8Log(strings.ToLower(strings.TrimSpace(row.LineID)), 32)
	row.Model = truncateUTF8Log(SanitizeCallRecordText(row.Model, 128), 128)
	row.AccountID = truncateUTF8Log(strings.TrimSpace(row.AccountID), 128)
	row.AccountLabel = truncateUTF8Log(SanitizeCallRecordText(row.AccountLabel, 255), 255)
	row.TaskID = truncateUTF8Log(strings.TrimSpace(row.TaskID), 128)
	row.IdempotencyOutcome = normalizeCallIdempotencyOutcome(row.IdempotencyOutcome)
	if row.HTTPStatus < 0 {
		row.HTTPStatus = 0
	}
	row.FinalStatus = normalizeCallFinalStatus(row.FinalStatus)
	row.ErrorCode = truncateUTF8Log(SanitizeCallRecordText(row.ErrorCode, 64), 64)
	row.ErrorStage = truncateUTF8Log(strings.ToLower(strings.TrimSpace(row.ErrorStage)), 32)
	row.Summary = truncateUTF8Log(SanitizeCallRecordText(row.Summary, 512), 512)
	if row.StartedAtMs < 0 {
		row.StartedAtMs = 0
	}
	if row.EndedAtMs < 0 {
		row.EndedAtMs = 0
	}
	if row.DurationMs < 0 {
		row.DurationMs = 0
	}
	if row.RequestedCount < 0 {
		row.RequestedCount = 0
	}
	if row.SucceededCount < 0 {
		row.SucceededCount = 0
	}
	if row.OutboundAttempts < 0 {
		row.OutboundAttempts = 0
	}

	rawDetail := strings.TrimSpace(string(row.DetailJSON))
	if rawDetail == "" {
		row.DetailJSON = storage.JSONText(`{"request":{"headers":{},"client_category":"other","idempotency_key_present":false,"params":{}},"response":{"http_status":0,"headers":{}},"trace":{"spans":[],"sub_events":[],"stages_truncated":false},"meta":{"source":"v1_capture","snapshot_truncated":false,"stages_truncated":false}}`)
	} else if len(rawDetail) > d.cfg.MaxDetailBytes {
		var parsed CallRecordDetailPayload
		if err := json.Unmarshal([]byte(rawDetail), &parsed); err == nil {
			bounded, snapTrunc, stgTrunc := BoundCallDetailJSON(parsed, d.cfg.MaxDetailBytes)
			row.DetailJSON = storage.JSONText(bounded)
			if snapTrunc {
				row.SnapshotTruncated = true
			}
			if stgTrunc {
				row.StagesTruncated = true
			}
		} else {
			bounded, _, _ := BoundCallDetailJSON(CallRecordDetailPayload{
				Request:  CallRequestSnapshot{Headers: map[string]string{}, ClientCategory: "other"},
				Response: CallResponseSnapshot{HTTPStatus: row.HTTPStatus, Headers: map[string]string{}},
				Trace:    CallTraceSnapshot{Spans: []CallTraceStageSpan{}, SubEvents: []observability.SubStageEvent{}, StagesTruncated: row.StagesTruncated},
				Meta:     CallDetailMeta{Source: "v1_capture", SnapshotTruncated: true, StagesTruncated: row.StagesTruncated},
			}, d.cfg.MaxDetailBytes)
			row.DetailJSON = storage.JSONText(bounded)
			row.SnapshotTruncated = true
		}
	}
	return row
}

// Flush 主动触发刷盘并等待当前已入队批次全部处理完毕（或直至 ctx 结束）。
func (d *SQLCallRecordsDomain) Flush(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	d.qMu.Lock()
	target := d.enqueueSeq
	if d.processedSeq >= target {
		d.qMu.Unlock()
		return nil
	}
	doneCh := d.workerDone
	if d.state == queueStatePaused || doneCh == nil {
		d.qMu.Unlock()
		return nil
	}
	waiter := flushWaiter{
		target: target,
		ch:     make(chan struct{}),
	}
	d.flushWaiters = append(d.flushWaiters, waiter)
	d.forceFlush = true
	d.signalWorkerLocked()
	d.qMu.Unlock()

	select {
	case <-waiter.ch:
		return nil
	case <-doneCh:
		return nil
	case <-ctx.Done():
		d.removeFlushWaiter(waiter.ch)
		return ctx.Err()
	}
}

// PauseAndDrain 在原地覆盖恢复前停止接收入队并排空所有积压批次，直至后台写协程退出。
func (d *SQLCallRecordsDomain) PauseAndDrain(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	d.qMu.Lock()
	var doneCh chan struct{}
	switch d.state {
	case queueStatePaused, queueStateClosed:
		doneCh = d.workerDone
	case queueStateRunning:
		d.state = queueStateDraining
		d.forceFlush = true
		doneCh = d.workerDone
		d.signalWorkerLocked()
	case queueStateDraining:
		d.forceFlush = true
		doneCh = d.workerDone
		d.signalWorkerLocked()
	}
	d.qMu.Unlock()

	if doneCh == nil {
		return nil
	}
	select {
	case <-doneCh:
		return nil
	default:
	}
	select {
	case <-doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Resume 在恢复结束或中止后重新加载 console_generation 并恢复异步入队。
func (d *SQLCallRecordsDomain) Resume() {
	if d == nil {
		return
	}

	d.qMu.Lock()
	if d.state == queueStateClosed || d.state == queueStateRunning {
		d.qMu.Unlock()
		return
	}
	prevDone := d.workerDone
	d.qMu.Unlock()

	if prevDone != nil {
		<-prevDone
	}

	if d.store != nil && d.store.DB() != nil {
		_ = d.ReloadGeneration(context.Background())
	}

	d.qMu.Lock()
	defer d.qMu.Unlock()
	if d.state != queueStatePaused {
		return
	}
	d.startWorkerLocked()
}

// Close 幂等关闭调用记录仓库并在有界 ctx 内排空积压队列（须先于 SQLStore.Close 调用）。
func (d *SQLCallRecordsDomain) Close(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	d.qMu.Lock()
	prevState := d.state
	d.state = queueStateClosed
	d.forceFlush = true
	doneCh := d.workerDone
	stopSleepCh := d.stopSleepCh
	if prevState != queueStatePaused {
		d.signalWorkerLocked()
	}
	d.qMu.Unlock()

	if doneCh == nil {
		return nil
	}
	select {
	case <-doneCh:
		return nil
	default:
	}
	select {
	case <-doneCh:
		return nil
	case <-ctx.Done():
		d.closeStopSleep(stopSleepCh)
		return ctx.Err()
	}
}

func (d *SQLCallRecordsDomain) closeStopSleep(ch chan struct{}) {
	if ch == nil {
		return
	}
	d.qMu.Lock()
	if d.stopSleepCh == ch {
		close(ch)
		d.stopSleepCh = nil
	}
	d.qMu.Unlock()
}

func (d *SQLCallRecordsDomain) startWorkerLocked() {
	doneCh := make(chan struct{})
	stopSleepCh := make(chan struct{})
	d.workerDone = doneCh
	d.stopSleepCh = stopSleepCh
	d.state = queueStateRunning
	d.forceFlush = false
	go d.runWorker(doneCh, stopSleepCh)
}

func (d *SQLCallRecordsDomain) signalWorkerLocked() {
	select {
	case d.notifyCh <- struct{}{}:
	default:
	}
}

func (d *SQLCallRecordsDomain) removeFlushWaiter(ch chan struct{}) {
	d.qMu.Lock()
	for i := range d.flushWaiters {
		if d.flushWaiters[i].ch == ch {
			d.flushWaiters = append(d.flushWaiters[:i], d.flushWaiters[i+1:]...)
			break
		}
	}
	d.qMu.Unlock()
}

func (d *SQLCallRecordsDomain) closeWaitersLocked(upTo uint64) {
	if len(d.flushWaiters) == 0 {
		return
	}
	kept := d.flushWaiters[:0]
	for _, w := range d.flushWaiters {
		if w.target <= upTo {
			close(w.ch)
			continue
		}
		kept = append(kept, w)
	}
	d.flushWaiters = kept
}

func (d *SQLCallRecordsDomain) runWorker(doneCh chan struct{}, stopSleepCh chan struct{}) {
	defer func() {
		d.qMu.Lock()
		if d.state == queueStateDraining {
			d.state = queueStatePaused
		}
		d.forceFlush = false
		d.processedSeq = d.enqueueSeq
		d.closeWaitersLocked(d.processedSeq)
		d.qMu.Unlock()
		close(doneCh)
	}()

	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
	}
	defer stopTimer()

	timerFired := false
	for {
		if isClosedSignalCh(stopSleepCh) {
			d.drainRemainingAsWriteFailed(context.DeadlineExceeded)
			return
		}
		batch, waitFor, shouldExit := d.popOrPlan(timerFired)
		timerFired = false
		if shouldExit {
			return
		}
		if len(batch) > 0 {
			stopTimer()
			d.flushBatch(batch, stopSleepCh)
			d.markBatchProcessed(uint64(len(batch)))
			if isClosedSignalCh(stopSleepCh) {
				d.drainRemainingAsWriteFailed(context.DeadlineExceeded)
				return
			}
			continue
		}
		stopTimer()
		if waitFor > 0 {
			timer = time.NewTimer(waitFor)
			timerCh = timer.C
		}
		select {
		case <-stopSleepCh:
			d.drainRemainingAsWriteFailed(context.DeadlineExceeded)
			return
		case <-d.notifyCh:
		case <-timerCh:
			timerFired = true
		}
	}
}

func isClosedSignalCh(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (d *SQLCallRecordsDomain) drainRemainingAsWriteFailed(reasonErr error) {
	d.qMu.Lock()
	remaining := len(d.queue)
	if remaining > 0 {
		clear(d.queue)
		d.queue = d.queue[:0]
	}
	d.forceFlush = false
	d.qMu.Unlock()

	if remaining > 0 {
		delta := int64(remaining)
		d.recordDegradedWindow()
		d.droppedWriteFailed.Add(delta)
		errMsg := ""
		if reasonErr != nil {
			errMsg = SanitizeCallRecordText(reasonErr.Error(), 300)
		}
		d.maybeEmitAlert("write_failed", delta, 0, errMsg)
	}
}

func (d *SQLCallRecordsDomain) popOrPlan(timerFired bool) (batch []storage.CallRecordRow, waitFor time.Duration, shouldExit bool) {
	d.qMu.Lock()
	defer d.qMu.Unlock()

	if len(d.queue) == 0 {
		d.forceFlush = false
		if d.state == queueStateDraining || d.state == queueStateClosed {
			return nil, 0, true
		}
		return nil, 0, false
	}

	draining := d.state == queueStateDraining || d.state == queueStateClosed
	shouldFlushNow := draining || d.forceFlush || timerFired || len(d.queue) >= d.cfg.BatchSize
	if !shouldFlushNow {
		elapsed := time.Since(d.queue[0].enqueuedAt)
		if elapsed >= d.cfg.FlushInterval {
			shouldFlushNow = true
		} else {
			return nil, d.cfg.FlushInterval - elapsed, false
		}
	}

	n := len(d.queue)
	if n > d.cfg.BatchSize {
		n = d.cfg.BatchSize
	}
	batch = make([]storage.CallRecordRow, n)
	for i := 0; i < n; i++ {
		batch[i] = d.queue[i].row
	}
	clear(d.queue[:n])
	remaining := len(d.queue) - n
	if remaining == 0 {
		d.queue = d.queue[:0]
		d.forceFlush = false
	} else {
		copy(d.queue, d.queue[n:])
		clear(d.queue[remaining:])
		d.queue = d.queue[:remaining]
	}
	return batch, 0, false
}

func (d *SQLCallRecordsDomain) markBatchProcessed(count uint64) {
	d.qMu.Lock()
	d.processedSeq += count
	d.closeWaitersLocked(d.processedSeq)
	d.qMu.Unlock()
}

func (d *SQLCallRecordsDomain) flushBatch(batch []storage.CallRecordRow, stopSleepCh chan struct{}) {
	for start := 0; start < len(batch); start += DefaultCallRecordsBatchSize {
		end := start + DefaultCallRecordsBatchSize
		if end > len(batch) {
			end = len(batch)
		}
		d.writeChunkWithRetry(batch[start:end], stopSleepCh)
	}
}

func (d *SQLCallRecordsDomain) writeChunkWithRetry(chunk []storage.CallRecordRow, stopSleepCh chan struct{}) {
	maxAttempts := 1 + d.cfg.MaxRetries
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		// 在首次写入与每次重试前均检测停机硬超时信号，避免 Close(ctx) 超时后继续向已关闭 SQLStore 逐批重试。
		if isClosedSignalCh(stopSleepCh) {
			if lastErr == nil {
				lastErr = context.DeadlineExceeded
			}
			d.recordWriteDrop(chunk, lastErr)
			return
		}
		if attempt > 0 {
			backoff := retryBackoffDuration(d.cfg.BaseRetryBackoff, attempt-1)
			if backoff > 0 {
				t := time.NewTimer(backoff)
				select {
				case <-t.C:
				case <-stopSleepCh:
					if !t.Stop() {
						select {
						case <-t.C:
						default:
						}
					}
					d.recordWriteDrop(chunk, lastErr)
					return
				}
			}
		}

		writeCtx, cancel := context.WithTimeout(context.Background(), d.cfg.WriteTimeout)
		err := d.writeBatch(writeCtx, chunk)
		cancel()

		if err == nil {
			d.flushed.Add(int64(len(chunk)))
			return
		}
		lastErr = err
	}

	d.recordWriteDrop(chunk, lastErr)
}

func (d *SQLCallRecordsDomain) recordWriteDrop(chunk []storage.CallRecordRow, lastErr error) {
	delta := int64(len(chunk))
	d.recordDegradedWindow()
	d.droppedWriteFailed.Add(delta)

	d.qMu.Lock()
	depth := len(d.queue)
	d.qMu.Unlock()

	errMsg := ""
	if lastErr != nil {
		errMsg = SanitizeCallRecordText(lastErr.Error(), 300)
	}
	d.maybeEmitAlert("write_failed", delta, depth, errMsg)
}

func (d *SQLCallRecordsDomain) writeBatch(ctx context.Context, rows []storage.CallRecordRow) error {
	if d.cfg.BatchWriter != nil {
		return d.cfg.BatchWriter(ctx, rows)
	}
	if d.store == nil || d.store.DB() == nil {
		return ErrCallRecordsUnavailable
	}
	if len(rows) == 0 {
		return nil
	}
	return d.store.WithTx(ctx, func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "call_id"}},
			DoNothing: true,
		}).Create(&rows).Error
	})
}

func (d *SQLCallRecordsDomain) maybeEmitAlert(reason string, droppedDelta int64, queueDepth int, lastErr string) {
	if d.cfg.OnAlert == nil {
		return
	}
	now := d.now()

	d.alertMu.Lock()
	d.pendingAlertDrops += droppedDelta
	if !d.lastAlertAt.IsZero() && d.cfg.AlertInterval > 0 && now.Sub(d.lastAlertAt) < d.cfg.AlertInterval {
		d.alertMu.Unlock()
		return
	}
	d.lastAlertAt = now
	reportDelta := d.pendingAlertDrops
	d.pendingAlertDrops = 0
	d.alertMu.Unlock()

	alert := CallRecordAlert{
		Time:               now,
		Reason:             reason,
		DroppedDelta:       reportDelta,
		QueueDepth:         queueDepth,
		QueueCapacity:      d.cfg.QueueCapacity,
		DroppedFull:        d.droppedFull.Load(),
		DroppedWriteFailed: d.droppedWriteFailed.Load(),
		DroppedPaused:      d.droppedPaused.Load(),
		FirstDegradedAtMs:  d.firstDegradedAtMs.Load(),
		LastDegradedAtMs:   d.lastDegradedAtMs.Load(),
		LastError:          lastErr,
	}
	d.cfg.OnAlert(alert)
}

// ============================================================================
// 列表与详情查询（显式排除 detail_json、代次隔离、结构化防串联任务校验）
// ============================================================================

// callRecordSummaryColumns 显式列出除 detail_json 外的 32 列，杜绝列表查询读取大快照。
var callRecordSummaryColumns = []string{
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
}

type callRecordSummaryRow struct {
	SeqID              uint64 `gorm:"column:seq_id"`
	CallID             string `gorm:"column:call_id"`
	InstanceGeneration uint64 `gorm:"column:instance_generation"`
	RequestID          string `gorm:"column:request_id"`
	TraceID            string `gorm:"column:trace_id"`
	Endpoint           string `gorm:"column:endpoint"`
	Method             string `gorm:"column:method"`
	Operation          string `gorm:"column:operation"`
	CallerKind         string `gorm:"column:caller_kind"`
	APIKeyID           string `gorm:"column:api_key_id"`
	APIKeyName         string `gorm:"column:api_key_name"`
	ChannelID          string `gorm:"column:channel_id"`
	LineID             string `gorm:"column:line_id"`
	Model              string `gorm:"column:model"`
	AccountID          string `gorm:"column:account_id"`
	AccountLabel       string `gorm:"column:account_label"`
	TaskID             string `gorm:"column:task_id"`
	IdempotencyOutcome string `gorm:"column:idempotency_outcome"`
	HTTPStatus         int    `gorm:"column:http_status"`
	FinalStatus        string `gorm:"column:final_status"`
	ErrorCode          string `gorm:"column:error_code"`
	ErrorStage         string `gorm:"column:error_stage"`
	Summary            string `gorm:"column:summary"`
	StartedAtMs        int64  `gorm:"column:started_at_ms"`
	EndedAtMs          int64  `gorm:"column:ended_at_ms"`
	DurationMs         int64  `gorm:"column:duration_ms"`
	RequestedCount     int    `gorm:"column:requested_count"`
	SucceededCount     int    `gorm:"column:succeeded_count"`
	OutboundAttempts   int    `gorm:"column:outbound_attempts"`
	HasImages          bool   `gorm:"column:has_images"`
	StagesTruncated    bool   `gorm:"column:stages_truncated"`
	SnapshotTruncated  bool   `gorm:"column:snapshot_truncated"`
}

func (r callRecordSummaryRow) toSummary() CallRecordSummary {
	return CallRecordSummary{
		SeqID:              r.SeqID,
		CallID:             r.CallID,
		InstanceGeneration: r.InstanceGeneration,
		RequestID:          r.RequestID,
		TraceID:            r.TraceID,
		Endpoint:           r.Endpoint,
		Method:             r.Method,
		Operation:          r.Operation,
		CallerKind:         normalizeCallRecordCallerKind(r.CallerKind),
		APIKeyID:           r.APIKeyID,
		APIKeyName:         r.APIKeyName,
		ChannelID:          r.ChannelID,
		LineID:             r.LineID,
		Model:              r.Model,
		AccountID:          r.AccountID,
		AccountLabel:       r.AccountLabel,
		TaskID:             r.TaskID,
		IdempotencyOutcome: normalizeCallIdempotencyOutcome(r.IdempotencyOutcome),
		HTTPStatus:         r.HTTPStatus,
		FinalStatus:        normalizeCallFinalStatus(r.FinalStatus),
		ErrorCode:          r.ErrorCode,
		ErrorStage:         r.ErrorStage,
		Summary:            r.Summary,
		StartedAtMs:        r.StartedAtMs,
		EndedAtMs:          r.EndedAtMs,
		DurationMs:         r.DurationMs,
		RequestedCount:     r.RequestedCount,
		SucceededCount:     r.SucceededCount,
		OutboundAttempts:   r.OutboundAttempts,
		HasImages:          r.HasImages,
		StagesTruncated:    r.StagesTruncated,
		SnapshotTruncated:  r.SnapshotTruncated,
	}
}

func callRecordRowToSummary(row storage.CallRecordRow) CallRecordSummary {
	return CallRecordSummary{
		SeqID:              row.SeqID,
		CallID:             row.CallID,
		InstanceGeneration: row.InstanceGeneration,
		RequestID:          row.RequestID,
		TraceID:            row.TraceID,
		Endpoint:           row.Endpoint,
		Method:             row.Method,
		Operation:          row.Operation,
		CallerKind:         normalizeCallRecordCallerKind(row.CallerKind),
		APIKeyID:           row.APIKeyID,
		APIKeyName:         row.APIKeyName,
		ChannelID:          row.ChannelID,
		LineID:             row.LineID,
		Model:              row.Model,
		AccountID:          row.AccountID,
		AccountLabel:       row.AccountLabel,
		TaskID:             row.TaskID,
		IdempotencyOutcome: normalizeCallIdempotencyOutcome(row.IdempotencyOutcome),
		HTTPStatus:         row.HTTPStatus,
		FinalStatus:        normalizeCallFinalStatus(row.FinalStatus),
		ErrorCode:          row.ErrorCode,
		ErrorStage:         row.ErrorStage,
		Summary:            row.Summary,
		StartedAtMs:        row.StartedAtMs,
		EndedAtMs:          row.EndedAtMs,
		DurationMs:         row.DurationMs,
		RequestedCount:     row.RequestedCount,
		SucceededCount:     row.SucceededCount,
		OutboundAttempts:   row.OutboundAttempts,
		HasImages:          row.HasImages,
		StagesTruncated:    row.StagesTruncated,
		SnapshotTruncated:  row.SnapshotTruncated,
	}
}

type taskStatusProjectionRow struct {
	TaskID         string `gorm:"column:task_id"`
	ChannelID      string `gorm:"column:channel_id"`
	CallerKind     string `gorm:"column:caller_kind"`
	CallerID       string `gorm:"column:caller_id"`
	Status         string `gorm:"column:status"`
	SucceededCount int    `gorm:"column:succeeded_count"`
}

// List 按索引条件分页查询 jm_call_records 轻量摘要（显式 Select 排除 detail_json），
// 并同条件统计 CallRecordsSummary 与当前页任务终态补充（绝不修改原 http_status）。
func (d *SQLCallRecordsDomain) List(ctx context.Context, filter CallRecordsFilter) (CallRecordsListResponse, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return CallRecordsListResponse{}, ErrCallRecordsUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CallRecordsListResponse{}, err
	}

	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = DefaultCallRecordsPageSize
	}
	if pageSize > MaxCallRecordsPageSize {
		pageSize = MaxCallRecordsPageSize
	}

	curGen, err := d.store.CurrentConsoleGeneration(ctx)
	if err != nil {
		return CallRecordsListResponse{}, fmt.Errorf("logs call records list generation: %w", err)
	}
	if curGen == 0 {
		curGen = 1
	}
	d.consoleGen.Store(curGen)

	db := d.store.DB().WithContext(ctx)
	baseQuery := func() *gorm.DB {
		return applyCallRecordsFilter(db.Session(&gorm.Session{}).Table(storage.TableCallRecords), filter, curGen)
	}

	type bucketRow struct {
		Status string `gorm:"column:final_status"`
		Cnt    int64  `gorm:"column:cnt"`
	}
	var buckets []bucketRow
	if err := baseQuery().
		Select("final_status, COUNT(*) AS cnt").
		Group("final_status").
		Scan(&buckets).Error; err != nil {
		return CallRecordsListResponse{}, fmt.Errorf("logs call records summary: %w", err)
	}

	var summary CallRecordsSummary
	for _, b := range buckets {
		summary.Total += b.Cnt
		switch normalizeCallFinalStatus(b.Status) {
		case "succeeded":
			summary.Succeeded += b.Cnt
		case "partial":
			summary.Partial += b.Cnt
		case "pending_verification":
			summary.PendingVerification += b.Cnt
		case "rate_limited":
			summary.RateLimited += b.Cnt
		case "failed":
			summary.Failed += b.Cnt
		case "cancelled":
			summary.Cancelled += b.Cnt
		default:
			summary.Unknown += b.Cnt
		}
	}

	items := make([]CallRecordSummary, 0)
	// 采用无溢出除法边界判断，避免超大 page 导致 (page-1)*pageSize 负溢出。
	if summary.Total > 0 && int64(page-1) <= (summary.Total-1)/int64(pageSize) {
		offset := int(int64(page-1) * int64(pageSize))
		var rows []callRecordSummaryRow
		if err := baseQuery().
			Select(callRecordSummaryColumns).
			Order("started_at_ms DESC, seq_id DESC").
			Limit(pageSize).
			Offset(offset).
			Scan(&rows).Error; err != nil {
			return CallRecordsListResponse{}, fmt.Errorf("logs call records page: %w", err)
		}

		items = make([]CallRecordSummary, 0, len(rows))
		taskIDs := make([]string, 0, len(rows))
		seenTaskIDs := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			item := r.toSummary()
			items = append(items, item)
			if item.TaskID != "" {
				if _, dup := seenTaskIDs[item.TaskID]; !dup {
					seenTaskIDs[item.TaskID] = struct{}{}
					taskIDs = append(taskIDs, item.TaskID)
				}
			}
		}

		// 当前页 O(1) 批量补查关联图片任务终态（严格核对代次、渠道与归属防串联，绝不修改原 http_status）。
		if len(taskIDs) > 0 {
			taskMap, taskErr := d.batchLoadTaskStatusProjection(ctx, taskIDs)
			if taskErr != nil {
				return CallRecordsListResponse{}, taskErr
			}
			for i := range items {
				if items[i].TaskID == "" || items[i].InstanceGeneration != curGen {
					continue
				}
				if tRow, ok := taskMap[items[i].TaskID]; ok {
					if verifyCallTaskCorrelationFields(items[i].TaskID, items[i].ChannelID, items[i].CallerKind, items[i].APIKeyID, tRow.TaskID, tRow.ChannelID, tRow.CallerKind, tRow.CallerID) {
						items[i].TaskFinalStatus = strings.TrimSpace(tRow.Status)
						if tRow.SucceededCount > 0 && (items[i].Operation == "generate" || items[i].Operation == "edit") {
							items[i].HasImages = true
						}
					}
				}
			}
		}
	}

	return CallRecordsListResponse{
		Items:             items,
		Total:             summary.Total,
		Page:              page,
		PageSize:          pageSize,
		Summary:           summary,
		CaptureHealth:     d.CaptureHealth(),
		ConsoleGeneration: curGen,
		AsOf:              d.now().UTC().UnixMilli(),
	}, nil
}

func (d *SQLCallRecordsDomain) batchLoadTaskStatusProjection(ctx context.Context, taskIDs []string) (map[string]taskStatusProjectionRow, error) {
	out := make(map[string]taskStatusProjectionRow, len(taskIDs))
	db := d.store.DB().WithContext(ctx)
	for start := 0; start < len(taskIDs); start += 200 {
		end := start + 200
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		var rows []taskStatusProjectionRow
		if err := db.Session(&gorm.Session{}).
			Table(storage.TableImageTasks).
			Select("task_id, channel_id, caller_kind, caller_id, status, succeeded_count").
			Where("task_id IN ?", taskIDs[start:end]).
			Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("logs call records batch task projection: %w", err)
		}
		for _, r := range rows {
			out[r.TaskID] = r
		}
	}
	return out, nil
}

func applyCallRecordsFilter(tx *gorm.DB, f CallRecordsFilter, curGen uint64) *gorm.DB {
	if !f.IncludePreviousGenerations {
		tx = tx.Where("instance_generation = ?", curGen)
	}
	if f.StartMs != nil {
		tx = tx.Where("started_at_ms >= ?", *f.StartMs)
	}
	if f.EndMs != nil {
		tx = tx.Where("started_at_ms <= ?", *f.EndMs)
	}
	if v := strings.TrimSpace(f.CallID); v != "" {
		tx = tx.Where("call_id = ?", v)
	}
	if v := strings.TrimSpace(f.RequestID); v != "" {
		tx = tx.Where("request_id = ?", v)
	}
	if v := strings.TrimSpace(f.TraceID); v != "" {
		tx = tx.Where("trace_id = ?", v)
	}
	if v := strings.TrimSpace(f.TaskID); v != "" {
		tx = tx.Where("task_id = ?", v)
	}
	if v := strings.TrimSpace(f.APIKeyID); v != "" {
		tx = tx.Where("api_key_id = ?", v)
	}
	if v := strings.TrimSpace(f.AccountID); v != "" {
		tx = tx.Where("account_id = ?", v)
	}
	if v := strings.TrimSpace(f.Model); v != "" {
		tx = tx.Where("model = ?", v)
	}
	if v := strings.ToLower(strings.TrimSpace(f.Channel)); v != "" {
		tx = tx.Where("channel_id = ?", v)
	}
	if v := strings.ToLower(strings.TrimSpace(f.Line)); v != "" {
		switch v {
		case "chatgpt_web", "chatgpt:web":
			tx = tx.Where("channel_id = ? AND line_id = ?", "chatgpt", "web")
		case "chatgpt_codex", "chatgpt:codex":
			tx = tx.Where("channel_id = ? AND line_id = ?", "chatgpt", "codex")
		default:
			tx = tx.Where("line_id = ?", v)
		}
	}
	if v := strings.ToLower(strings.TrimSpace(f.Operation)); v != "" {
		if v == "image" {
			tx = tx.Where("operation IN ?", []string{"generate", "edit"})
		} else {
			tx = tx.Where("operation = ?", v)
		}
	}
	if v := strings.ToLower(strings.TrimSpace(f.Status)); v != "" {
		tx = tx.Where("final_status = ?", v)
	}
	if f.HTTPStatus != nil {
		tx = tx.Where("http_status = ?", *f.HTTPStatus)
	}
	if f.MinDurationMs != nil {
		tx = tx.Where("duration_ms >= ?", *f.MinDurationMs)
	}
	if v := strings.ToLower(strings.TrimSpace(f.Query)); v != "" {
		like := "%" + escapeSQLLike(v) + "%"
		tx = tx.Where(
			"(LOWER(call_id) LIKE ? ESCAPE '!' OR LOWER(request_id) LIKE ? ESCAPE '!' OR LOWER(trace_id) LIKE ? ESCAPE '!' OR LOWER(task_id) LIKE ? ESCAPE '!' OR LOWER(api_key_name) LIKE ? ESCAPE '!' OR LOWER(account_label) LIKE ? ESCAPE '!' OR LOWER(model) LIKE ? ESCAPE '!' OR LOWER(summary) LIKE ? ESCAPE '!')",
			like, like, like, like, like, like, like, like,
		)
	}
	return tx
}

// GetByCallID 按唯一 call_id 读取单笔调用完整脱敏快照（含 detail_json）、防串联校验后的关联图片任务详情及同任务关联 call_id。
func (d *SQLCallRecordsDomain) GetByCallID(ctx context.Context, callID string) (CallRecordDetailResponse, bool, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return CallRecordDetailResponse{}, false, ErrCallRecordsUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CallRecordDetailResponse{}, false, err
	}
	trimmedID := strings.TrimSpace(callID)
	if trimmedID == "" {
		return CallRecordDetailResponse{}, false, nil
	}

	db := d.store.DB().WithContext(ctx)
	var rows []storage.CallRecordRow
	if err := db.Session(&gorm.Session{}).
		Where("call_id = ?", trimmedID).
		Limit(2).
		Find(&rows).Error; err != nil {
		return CallRecordDetailResponse{}, false, fmt.Errorf("logs call records get by id: %w", err)
	}

	var (
		row   storage.CallRecordRow
		found bool
	)
	for _, cand := range rows {
		if cand.CallID == trimmedID {
			row = cand
			found = true
			break
		}
	}
	if !found {
		return CallRecordDetailResponse{}, false, nil
	}

	detail := decodeCallRecordDetailPayload(row)
	summary := callRecordRowToSummary(row)
	summary.StagesTruncated = row.StagesTruncated || detail.Trace.StagesTruncated || detail.Meta.StagesTruncated
	summary.SnapshotTruncated = row.SnapshotTruncated || detail.Meta.SnapshotTruncated
	detail.Trace.StagesTruncated = summary.StagesTruncated
	detail.Meta.StagesTruncated = summary.StagesTruncated
	detail.Meta.SnapshotTruncated = summary.SnapshotTruncated

	resp := CallRecordDetailResponse{
		Call:                  summary,
		Request:               detail.Request,
		Response:              detail.Response,
		Trace:                 detail.Trace,
		Meta:                  detail.Meta,
		TaskCorrelationStatus: "none",
		RelatedCallIDs:        []string{},
		Task:                  nil,
	}

	if row.TaskID == "" {
		return resp, true, nil
	}

	// D4.2 代次隔离：恢复前旧代次的调用记录绝不得关联当前恢复后库中的同 ID 图片任务。
	curGen, genErr := d.store.CurrentConsoleGeneration(ctx)
	if genErr != nil {
		return CallRecordDetailResponse{}, false, fmt.Errorf("logs call records detail generation: %w", genErr)
	}
	if curGen == 0 {
		curGen = 1
	}
	if row.InstanceGeneration != curGen {
		resp.TaskCorrelationStatus = "conflict_rejected"
		resp.Task = nil
		resp.RelatedCallIDs = []string{}
		return resp, true, nil
	}

	// 关联查询 jm_image_tasks 并强制执行结构化防串联校验（channel_id + caller_kind + api_key_id）。
	var taskRows []storage.ImageTaskRow
	if err := db.Session(&gorm.Session{}).
		Select("task_id, caller_kind, caller_id, operation, channel_id, line_id, model, requested_count, succeeded_count, status, saved_images_json, usage_recorded, error_code, error_message, elapsed_ms, recovery_json, created_at_s, updated_at_s").
		Where("task_id = ?", row.TaskID).
		Limit(2).
		Find(&taskRows).Error; err != nil {
		return CallRecordDetailResponse{}, false, fmt.Errorf("logs call records load linked task: %w", err)
	}

	var (
		taskRow   storage.ImageTaskRow
		taskFound bool
	)
	for _, cand := range taskRows {
		if cand.TaskID == row.TaskID {
			taskRow = cand
			taskFound = true
			break
		}
	}

	if !taskFound {
		resp.TaskCorrelationStatus = "not_found"
		related, relErr := d.loadRelatedCallIDs(ctx, row)
		if relErr != nil {
			return CallRecordDetailResponse{}, false, relErr
		}
		resp.RelatedCallIDs = related
		return resp, true, nil
	}

	if !verifyCallTaskCorrelationFields(row.TaskID, row.ChannelID, row.CallerKind, row.APIKeyID, taskRow.TaskID, taskRow.ChannelID, taskRow.CallerKind, taskRow.CallerID) {
		resp.TaskCorrelationStatus = "conflict_rejected"
		resp.Task = nil
		resp.RelatedCallIDs = []string{}
		return resp, true, nil
	}

	resp.TaskCorrelationStatus = "linked"
	resp.Call.TaskFinalStatus = strings.TrimSpace(taskRow.Status)
	if taskRow.SucceededCount > 0 && (resp.Call.Operation == "generate" || resp.Call.Operation == "edit") {
		resp.Call.HasImages = true
	}

	linkedTask, err := d.buildLinkedTaskSummary(ctx, row, taskRow)
	if err != nil {
		return CallRecordDetailResponse{}, false, err
	}
	resp.Task = linkedTask

	related, relErr := d.loadRelatedCallIDs(ctx, row)
	if relErr != nil {
		return CallRecordDetailResponse{}, false, relErr
	}
	resp.RelatedCallIDs = related

	return resp, true, nil
}

// verifyCallTaskCorrelationFields 严格校验调用记录与图片任务的结构化关联证据：
// 必须 task_id 精确相等、caller_kind 一致、api_key 调用方 api_key_id == caller_id 且非空、渠道一致，任一冲突均拒绝关联。
func verifyCallTaskCorrelationFields(
	callTaskID, callChannel, callCallerKind, callAPIKeyID string,
	taskID, taskChannel, taskCallerKind, taskCallerID string,
) bool {
	if strings.TrimSpace(callTaskID) == "" || callTaskID != taskID {
		return false
	}
	cKind := strings.ToLower(strings.TrimSpace(callCallerKind))
	tKind := strings.ToLower(strings.TrimSpace(taskCallerKind))
	if cKind == "" || tKind == "" || cKind != tKind {
		return false
	}
	// 仅允许 api_key 外部请求关联 api_key 任务；匿名请求绝不允许挂靠任何任务。
	if cKind != "api_key" {
		return false
	}
	if strings.TrimSpace(callAPIKeyID) == "" || strings.TrimSpace(taskCallerID) == "" || strings.TrimSpace(callAPIKeyID) != strings.TrimSpace(taskCallerID) {
		return false
	}
	cCh := strings.ToLower(strings.TrimSpace(callChannel))
	tCh := strings.ToLower(strings.TrimSpace(taskChannel))
	if cCh == "" || tCh == "" || cCh != tCh {
		return false
	}
	return true
}

func (d *SQLCallRecordsDomain) loadRelatedCallIDs(ctx context.Context, row storage.CallRecordRow) ([]string, error) {
	if strings.TrimSpace(row.TaskID) == "" {
		return []string{}, nil
	}
	db := d.store.DB().WithContext(ctx)
	var ids []string
	q := db.Session(&gorm.Session{}).
		Table(storage.TableCallRecords).
		Select("call_id").
		Where("task_id = ? AND instance_generation = ? AND call_id <> ? AND caller_kind = ? AND api_key_id = ?",
			row.TaskID, row.InstanceGeneration, row.CallID, row.CallerKind, row.APIKeyID)
	if ch := strings.ToLower(strings.TrimSpace(row.ChannelID)); ch != "" {
		q = q.Where("channel_id = ?", ch)
	}
	if err := q.Order("started_at_ms DESC, seq_id DESC").Limit(MaxRelatedCallIDs).Pluck("call_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("logs call records related call ids: %w", err)
	}
	if ids == nil {
		return []string{}, nil
	}
	return ids, nil
}

type taskRecoveryEventWire struct {
	TS      string `json:"ts"`
	Source  string `json:"source"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail"`
}

type taskRecoveryMetaWire struct {
	Mode             string                  `json:"mode"`
	Source           string                  `json:"source"`
	ExternalAttempts int                     `json:"external_attempts"`
	LocalAttempts    int                     `json:"local_attempts"`
	ExternalDisabled bool                    `json:"external_disabled"`
	ReasonCode       string                  `json:"reason_code"`
	RecoveredVia     string                  `json:"recovered_via"`
	Events           []taskRecoveryEventWire `json:"events"`
}

type taskSavedImageWire struct {
	Rel      string `json:"rel"`
	MIMEType string `json:"mime_type"`
	Size     int64  `json:"size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

func (d *SQLCallRecordsDomain) buildLinkedTaskSummary(ctx context.Context, callRow storage.CallRecordRow, taskRow storage.ImageTaskRow) (*CallLinkedTaskSummary, error) {
	db := d.store.DB().WithContext(ctx)

	// 1. 加载并核验归属的图库产物（仅返回属于同一任务、同一 API Key 与同一渠道的安全路径）。
	var galleryRows []storage.GalleryItemRow
	if err := db.Session(&gorm.Session{}).
		Select("rel, size_bytes, width, height, owner_key_id, task_id, image_index, channel_id, local_available, staging_available, webdav_available, local_expired, remote_expired, replica_status").
		Where("task_id = ?", taskRow.TaskID).
		Order("image_index ASC, seq_id ASC").
		Find(&galleryRows).Error; err != nil {
		return nil, fmt.Errorf("logs call records load task gallery items: %w", err)
	}

	images := make([]CallLinkedTaskImage, 0, len(galleryRows))
	for _, g := range galleryRows {
		if g.TaskID != taskRow.TaskID {
			continue
		}
		if callRow.APIKeyID != "" && strings.TrimSpace(g.OwnerKeyID) != "" && strings.TrimSpace(g.OwnerKeyID) != callRow.APIKeyID {
			continue
		}
		if taskRow.ChannelID != "" && strings.TrimSpace(g.ChannelID) != "" && !strings.EqualFold(g.ChannelID, taskRow.ChannelID) {
			continue
		}
		normRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(g.Rel), "\\", "/")), "/")
		if normRel == "" || normRel == "." || strings.HasPrefix(normRel, "..") {
			continue
		}
		img := CallLinkedTaskImage{
			Rel:            normRel,
			URL:            buildCallProtectedMediaURL("/images/", normRel),
			ThumbnailURL:   buildCallProtectedMediaURL("/image-thumbnails/", normRel),
			SizeBytes:      g.SizeBytes,
			MimeType:       mimeTypeFromCallRel(normRel),
			ReplicaStatus:  g.ReplicaStatus,
			LocalAvailable: g.LocalAvailable && !g.LocalExpired,
			RemoteSynced:   g.WebDAVAvailable && !g.RemoteExpired,
		}
		if g.Width != nil && *g.Width > 0 {
			img.Width = *g.Width
		}
		if g.Height != nil && *g.Height > 0 {
			img.Height = *g.Height
		}
		images = append(images, img)
	}

	// 若图库索引尚未查到行但 saved_images_json 已有安全路径，兜底映射展示。
	if len(images) == 0 && strings.TrimSpace(string(taskRow.SavedImagesJSON)) != "" {
		var saved []taskSavedImageWire
		if json.Unmarshal([]byte(taskRow.SavedImagesJSON), &saved) == nil {
			for _, ref := range saved {
				normRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(ref.Rel), "\\", "/")), "/")
				if normRel == "" || normRel == "." || strings.HasPrefix(normRel, "..") {
					continue
				}
				mimeType := strings.TrimSpace(ref.MIMEType)
				if mimeType == "" {
					mimeType = mimeTypeFromCallRel(normRel)
				}
				images = append(images, CallLinkedTaskImage{
					Rel:          normRel,
					URL:          buildCallProtectedMediaURL("/images/", normRel),
					ThumbnailURL: buildCallProtectedMediaURL("/image-thumbnails/", normRel),
					Width:        max(0, ref.Width),
					Height:       max(0, ref.Height),
					SizeBytes:    max(int64(0), ref.Size),
					MimeType:     mimeType,
				})
			}
		}
	}

	// 2. 查防重账本结算状态（独立于 HTTP 状态，绝不合并虚造）。
	var dedupRow storage.DedupFactRow
	dedupSettled := false
	if err := db.Session(&gorm.Session{}).
		Select("task_id, usage_settled").
		Where("task_id = ?", taskRow.TaskID).
		First(&dedupRow).Error; err == nil && dedupRow.TaskID == taskRow.TaskID {
		dedupSettled = dedupRow.UsageSettled
	}
	settlementStatus := "not_settled"
	switch {
	case taskRow.UsageRecorded || dedupSettled:
		settlementStatus = "settled"
	case taskRow.Status == "succeeded" || taskRow.Status == "result_saved":
		settlementStatus = "pending_settlement"
	}

	// 3. 解析恢复元数据与结构化恢复事件列表。
	recoverySource := ""
	recoveryEvents := []CallLinkedTaskRecoveryEvent{}
	if rawRec := strings.TrimSpace(string(taskRow.RecoveryJSON)); rawRec != "" {
		var meta taskRecoveryMetaWire
		if json.Unmarshal([]byte(rawRec), &meta) == nil {
			recoverySource = SanitizeCallRecordText(firstNonEmptyString(strings.TrimSpace(meta.RecoveredVia), strings.TrimSpace(meta.Source)), 64)
			tsStr := ""
			if taskRow.UpdatedAtS > 0 {
				tsStr = time.Unix(taskRow.UpdatedAtS, 0).UTC().Format(time.RFC3339)
			} else if taskRow.CreatedAtS > 0 {
				tsStr = time.Unix(taskRow.CreatedAtS, 0).UTC().Format(time.RFC3339)
			}
			if len(meta.Events) > 0 {
				limit := len(meta.Events)
				if limit > 32 {
					limit = 32
				}
				for _, ev := range meta.Events[:limit] {
					recoveryEvents = append(recoveryEvents, CallLinkedTaskRecoveryEvent{
						TS:      firstNonEmptyString(SanitizeCallRecordText(ev.TS, 64), tsStr),
						Source:  firstNonEmptyString(SanitizeCallRecordText(ev.Source, 64), recoverySource, "recovery"),
						Outcome: firstNonEmptyString(SanitizeCallRecordText(ev.Outcome, 64), strings.TrimSpace(taskRow.Status)),
						Detail:  SanitizeCallRecordText(ev.Detail, 128),
					})
				}
			} else if meta.RecoveredVia != "" {
				recoveryEvents = append(recoveryEvents, CallLinkedTaskRecoveryEvent{
					TS:      tsStr,
					Source:  firstNonEmptyString(SanitizeCallRecordText(meta.RecoveredVia, 64), "recovery"),
					Outcome: strings.TrimSpace(taskRow.Status),
					Detail:  SanitizeCallRecordText(meta.ReasonCode, 128),
				})
			} else if meta.ExternalAttempts > 0 || meta.LocalAttempts > 0 || meta.ReasonCode != "" {
				src := firstNonEmptyString(SanitizeCallRecordText(meta.Source, 64), SanitizeCallRecordText(meta.Mode, 64), "recovery")
				detailMsg := SanitizeCallRecordText(meta.ReasonCode, 128)
				if meta.ExternalAttempts > 0 || meta.LocalAttempts > 0 {
					detailMsg = strings.TrimSpace(fmt.Sprintf("%s (external=%d, local=%d)", detailMsg, meta.ExternalAttempts, meta.LocalAttempts))
				}
				recoveryEvents = append(recoveryEvents, CallLinkedTaskRecoveryEvent{
					TS:      tsStr,
					Source:  src,
					Outcome: strings.TrimSpace(taskRow.Status),
					Detail:  detailMsg,
				})
			}
		}
	}

	isTerminalTask := taskRow.Status == "succeeded" || taskRow.Status == "failed"
	var execDurPtr *int64
	if taskRow.ElapsedMs > 0 || (isTerminalTask && taskRow.ElapsedMs >= 0) {
		v := taskRow.ElapsedMs
		execDurPtr = &v
	}
	createdAtStr := ""
	if taskRow.CreatedAtS > 0 {
		createdAtStr = time.Unix(taskRow.CreatedAtS, 0).UTC().Format(time.RFC3339)
	}
	finishedAtStr := ""
	if taskRow.UpdatedAtS > 0 && isTerminalTask {
		finishedAtStr = time.Unix(taskRow.UpdatedAtS, 0).UTC().Format(time.RFC3339)
	}

	return &CallLinkedTaskSummary{
		TaskID:              taskRow.TaskID,
		Status:              strings.TrimSpace(taskRow.Status),
		ChannelID:           strings.ToLower(strings.TrimSpace(taskRow.ChannelID)),
		LineID:              strings.ToLower(strings.TrimSpace(taskRow.LineID)),
		Operation:           strings.ToLower(strings.TrimSpace(taskRow.Operation)),
		Model:               taskRow.Model,
		ExecutionDurationMs: execDurPtr,
		RequestedCount:      max(0, taskRow.RequestedCount),
		SucceededCount:      max(0, taskRow.SucceededCount),
		CreatedAt:           createdAtStr,
		FinishedAt:          finishedAtStr,
		ErrorCode:           SanitizeCallRecordText(taskRow.ErrorCode, 64),
		ErrorMessage:        SanitizeCallRecordText(string(taskRow.ErrorMessage), 300),
		RecoverySource:      recoverySource,
		SettlementStatus:    settlementStatus,
		PendingVerification: taskRow.Status == "pending_verification",
		Images:              images,
		RecoveryEvents:      recoveryEvents,
	}, nil
}

// Delete 严格按指定范围清理 jm_call_records 并在同一事务内触发 C03 审计（storage.RunTxAudit）。
// 禁止空条件全删，且绝对不触碰 jm_image_tasks、jm_dedup_facts、jm_channel_usage、jm_gallery_items、jm_admin_operations 与 jm_call_logs。
func (d *SQLCallRecordsDomain) Delete(ctx context.Context, input CallRecordsDeleteInput) (CallRecordsDeleteResponse, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return CallRecordsDeleteResponse{}, ErrCallRecordsUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CallRecordsDeleteResponse{}, err
	}

	// 严格校验删除范围：必须提供非空 call_ids（1..500）或 before_ms > 0。
	cleanIDs := make([]string, 0, len(input.CallIDs))
	seen := make(map[string]struct{}, len(input.CallIDs))
	for _, raw := range input.CallIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return CallRecordsDeleteResponse{}, fmt.Errorf("%w: call_ids must not contain empty values", ErrCallRecordsValidation)
		}
		if utf8.RuneCountInString(id) > 64 {
			return CallRecordsDeleteResponse{}, fmt.Errorf("%w: call_id exceeds max length 64", ErrCallRecordsValidation)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) > MaxCallRecordsDeleteIDs {
		return CallRecordsDeleteResponse{}, fmt.Errorf("%w: call_ids exceeds maximum %d items", ErrCallRecordsValidation, MaxCallRecordsDeleteIDs)
	}
	var beforeMs int64
	hasBefore := false
	if input.BeforeMs != nil {
		if *input.BeforeMs <= 0 {
			return CallRecordsDeleteResponse{}, fmt.Errorf("%w: before_ms must be greater than 0", ErrCallRecordsValidation)
		}
		beforeMs = *input.BeforeMs
		hasBefore = true
	}
	if len(cleanIDs) == 0 && !hasBefore {
		return CallRecordsDeleteResponse{}, fmt.Errorf("%w: at least one of call_ids or before_ms is required", ErrCallRecordsValidation)
	}
	sort.Strings(cleanIDs)

	// 删除前先排空当前已入队批次，防止“先删后刷”竞态。
	if err := d.Flush(ctx); err != nil {
		return CallRecordsDeleteResponse{}, err
	}

	d.deleteMu.Lock()
	defer d.deleteMu.Unlock()

	scopeDesc := "call_ids"
	scopeKind := "ids"
	if len(cleanIDs) > 0 && hasBefore {
		scopeDesc = "call_ids_and_before_ms"
		scopeKind = "filter"
	} else if hasBefore {
		scopeDesc = "before_ms"
		scopeKind = "filter"
	}
	untouched := append([]string(nil), CallRecordsUntouchedDomains...)

	actorID := strings.TrimSpace(input.ActorID)
	if actorID == "" {
		actorID = "admin"
	}
	idemKey := strings.TrimSpace(input.IdempotencyKey)
	idemFP := strings.TrimSpace(input.RequestFingerprint)
	if idemFP == "" {
		idemFP = computeCallRecordsDeleteFingerprint(cleanIDs, hasBefore, beforeMs)
	}
	idemMemKey := ""
	if idemKey != "" {
		curGen, genErr := d.store.CurrentConsoleGeneration(ctx)
		if genErr != nil {
			return CallRecordsDeleteResponse{}, fmt.Errorf("logs call records delete generation: %w", genErr)
		}
		if curGen == 0 {
			curGen = 1
		}
		d.consoleGen.Store(curGen)
		idemMemKey = fmt.Sprintf("%d|%s|%s", curGen, actorID, idemKey)

		d.idemMu.Lock()
		if entry, exists := d.idem[idemMemKey]; exists {
			d.idemMu.Unlock()
			if entry.fingerprint != idemFP {
				return CallRecordsDeleteResponse{}, ErrCallRecordsIdempotencyConflict
			}
			out := entry.response
			out.UntouchedDomains = append([]string(nil), entry.response.UntouchedDomains...)
			return out, nil
		}
		d.idemMu.Unlock()

		// 进入事务执行 DELETE 之前先核查持久化审计表 jm_admin_operations，
		// 杜绝重启清空内存缓存后同键重放触发无审计二次删除，或异参且命中 0 行时借 SkipIdempotencyKey 绕过 409 冲突检测。
		if idemHash := ops.ComputeSyncIdempotencyHash(curGen, actorID, "logs", idemKey); idemHash != nil {
			var existing storage.AdminOperationRow
			lookupErr := d.store.DB().WithContext(ctx).
				Select("action, request_fingerprint, diff_json").
				Where("idempotency_key_hash = ?", *idemHash).
				First(&existing).Error
			if lookupErr == nil {
				if existing.Action != "call_records_delete" || existing.RequestFingerprint != idemFP {
					return CallRecordsDeleteResponse{}, ErrCallRecordsIdempotencyConflict
				}
				replayedResp := decodePersistedCallRecordsDeleteResponse(existing.DiffJSON, scopeDesc, untouched)
				d.cacheDeleteIdemResponse(idemMemKey, idemFP, replayedResp)
				return replayedResp, nil
			}
			if !errors.Is(lookupErr, gorm.ErrRecordNotFound) {
				return CallRecordsDeleteResponse{}, fmt.Errorf("logs call records delete idempotency lookup: %w", lookupErr)
			}
		}
	}

	var removed int64

	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		switch {
		case len(cleanIDs) > 0 && hasBefore:
			for start := 0; start < len(cleanIDs); start += callRecordsDeleteChunkSize {
				end := start + callRecordsDeleteChunkSize
				if end > len(cleanIDs) {
					end = len(cleanIDs)
				}
				res := tx.Where("call_id IN ? AND started_at_ms < ?", cleanIDs[start:end], beforeMs).
					Delete(&storage.CallRecordRow{})
				if res.Error != nil {
					return res.Error
				}
				removed += res.RowsAffected
			}
		case len(cleanIDs) > 0:
			for start := 0; start < len(cleanIDs); start += callRecordsDeleteChunkSize {
				end := start + callRecordsDeleteChunkSize
				if end > len(cleanIDs) {
					end = len(cleanIDs)
				}
				res := tx.Where("call_id IN ?", cleanIDs[start:end]).
					Delete(&storage.CallRecordRow{})
				if res.Error != nil {
					return res.Error
				}
				removed += res.RowsAffected
			}
		default:
			res := tx.Where("started_at_ms < ?", beforeMs).
				Delete(&storage.CallRecordRow{})
			if res.Error != nil {
				return res.Error
			}
			removed += res.RowsAffected
		}

		scopeMap := map[string]any{
			"scope":             scopeDesc,
			"requested_ids":     len(cleanIDs),
			"removed_count":     removed,
			"untouched_domains": untouched,
		}
		if hasBefore {
			scopeMap["before_ms"] = beforeMs
		}

		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "call_records",
			TargetLabel: fmt.Sprintf("清理外部调用日志 %d 条", removed),
			ScopeKind:   scopeKind,
			Scope:       scopeMap,
			Diff: map[string]any{
				"removed":           removed,
				"scope":             scopeDesc,
				"untouched_domains": untouched,
			},
			Summary:            fmt.Sprintf("主动清理外部调用日志（%s）：实际删除 %d 条", scopeDesc, removed),
			SkipIdempotencyKey: removed == 0,
		})
	})
	if txErr != nil {
		return CallRecordsDeleteResponse{}, txErr
	}

	resp := CallRecordsDeleteResponse{
		Removed:          removed,
		Scope:            scopeDesc,
		UntouchedDomains: untouched,
	}
	if idemMemKey != "" && removed > 0 {
		d.cacheDeleteIdemResponse(idemMemKey, idemFP, resp)
	}

	return resp, nil
}

func (d *SQLCallRecordsDomain) cacheDeleteIdemResponse(idemMemKey, idemFP string, resp CallRecordsDeleteResponse) {
	if d == nil || idemMemKey == "" {
		return
	}
	d.idemMu.Lock()
	if d.idem == nil {
		d.idem = make(map[string]callRecordsIdemEntry)
	}
	if _, exists := d.idem[idemMemKey]; !exists {
		d.idemOrder = append(d.idemOrder, idemMemKey)
	}
	d.idem[idemMemKey] = callRecordsIdemEntry{
		fingerprint: idemFP,
		response: CallRecordsDeleteResponse{
			Removed:          resp.Removed,
			Scope:            resp.Scope,
			UntouchedDomains: append([]string(nil), resp.UntouchedDomains...),
		},
	}
	for len(d.idem) > logsIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
	d.idemMu.Unlock()
}

func decodePersistedCallRecordsDeleteResponse(diffJSON storage.JSONText, fallbackScope string, untouched []string) CallRecordsDeleteResponse {
	resp := CallRecordsDeleteResponse{
		Removed:          0,
		Scope:            fallbackScope,
		UntouchedDomains: append([]string(nil), untouched...),
	}
	raw := strings.TrimSpace(string(diffJSON))
	if raw == "" {
		return resp
	}
	var parsed struct {
		Removed          *int64   `json:"removed"`
		Scope            string   `json:"scope"`
		UntouchedDomains []string `json:"untouched_domains"`
	}
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		if parsed.Removed != nil && *parsed.Removed >= 0 {
			resp.Removed = *parsed.Removed
		}
		if s := strings.TrimSpace(parsed.Scope); s != "" {
			resp.Scope = s
		}
		if len(parsed.UntouchedDomains) > 0 {
			resp.UntouchedDomains = append([]string(nil), parsed.UntouchedDomains...)
		}
	}
	return resp
}

func computeCallRecordsDeleteFingerprint(sortedIDs []string, hasBefore bool, beforeMs int64) string {
	ids := sortedIDs
	if ids == nil {
		ids = []string{}
	}
	var beforeVal any
	if hasBefore {
		beforeVal = beforeMs
	}
	raw, _ := json.Marshal(map[string]any{
		"module": "logs",
		"action": "call_records_delete",
		"payload": map[string]any{
			"call_ids":  ids,
			"before_ms": beforeVal,
		},
	})
	return storage.HashKeySHA256(string(raw))
}

// ============================================================================
// 严格脱敏与 16 KiB 有界 detail_json 编码
// ============================================================================

var (
	callRecordURLQueryPattern      = regexp.MustCompile(`(?i)(https?://[^\s"'<>?#]+)\?[^\s"'<>#]+`)
	callRecordJWTPattern           = regexp.MustCompile(`(?i)(^|[^a-z0-9])eyj[a-z0-9_-]{6,}(?:\.[a-z0-9_-]+)*`)
	callRecordPrefixedTokenPattern = regexp.MustCompile(`\b(?:rt_|jm_|sk-)[A-Za-z0-9_-]{8,}\b`)
	callRecordDataImagePattern     = regexp.MustCompile(`(?i)data:image/[a-z0-9.+-]+(?:;base64,[A-Za-z0-9+/=_-]+|,[^\s"',)}\]]*)`)
	callRecordJSONB64Pattern       = regexp.MustCompile(`(?i)("b64_json"\s*:\s*")([^"]*)("?)`)
	callRecordLongBlobPattern      = regexp.MustCompile(`[A-Za-z0-9+/=_-]{96,}`)
)

// mayNeedCallRecordSanitize 以 O(n) 单次扫描判断是否可能命中 SanitizeCallRecordText 及
// observability.RedactAuth 的全部 19 条正则（长度 >=96、':'/'='、大小写不敏感 'eyj'/'bearer'、
// 前缀 'rt_'/'jm_'/'sk-'）。不含任何触发特征的短安全字段直接走无正则快路径，与全量正则严格等价。
func mayNeedCallRecordSanitize(s string) bool {
	if len(s) >= 96 {
		return true
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ':', '=':
			return true
		case 'e', 'E':
			if i+2 < len(s) && (s[i+1] == 'y' || s[i+1] == 'Y') && (s[i+2] == 'j' || s[i+2] == 'J') {
				return true
			}
		case 'r':
			if i+2 < len(s) && s[i+1] == 't' && s[i+2] == '_' {
				return true
			}
		case 'j':
			if i+2 < len(s) && s[i+1] == 'm' && s[i+2] == '_' {
				return true
			}
		case 's':
			if i+2 < len(s) && s[i+1] == 'k' && s[i+2] == '-' {
				return true
			}
		case 'b', 'B':
			if i+5 < len(s) && strings.EqualFold(s[i:i+6], "bearer") {
				return true
			}
		}
	}
	return false
}

// SanitizeCallRecordText 对落入 jm_call_records 的任意诊断文本执行全链路脱敏：
//   - 剥离 URL 签名查询串与代理口令；
//   - 清洗 Cookie / Authorization / Bearer / JWT / sk-* / rt_* / jm_* / password / base64 图片数据；
//   - 清除全部 ASCII 控制字符（含 \r \n \t \x00）；
//   - 执行 UTF-8 安全字节截断。
func SanitizeCallRecordText(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || maxBytes <= 0 {
		return ""
	}
	// 先限制输入扫描窗，避免超大异常头或正文导致正则耗时膨胀。
	scan := trimmed
	if len(scan) > 16384 {
		scan = truncateCallRecordUTF8Bytes(scan, 16384)
	}
	if !mayNeedCallRecordSanitize(scan) {
		return truncateCallRecordUTF8Bytes(stripCallRecordControlChars(scan), maxBytes)
	}
	cleaned := callRecordDataImagePattern.ReplaceAllString(scan, "[REDACTED_IMAGE]")
	cleaned = callRecordJSONB64Pattern.ReplaceAllString(cleaned, `${1}[REDACTED_IMAGE]"`)
	cleaned = callRecordURLQueryPattern.ReplaceAllString(cleaned, "${1}?[REDACTED]")
	cleaned = observability.RedactAuth(cleaned, len(cleaned)+128)
	cleaned = callRecordJWTPattern.ReplaceAllString(cleaned, "${1}[REDACTED]")
	cleaned = callRecordPrefixedTokenPattern.ReplaceAllString(cleaned, "[REDACTED]")
	cleaned = callRecordLongBlobPattern.ReplaceAllString(cleaned, "[REDACTED]")
	cleaned = stripCallRecordControlChars(cleaned)
	return truncateCallRecordUTF8Bytes(cleaned, maxBytes)
}

func stripCallRecordControlChars(s string) string {
	hasCtrl := false
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			hasCtrl = true
			break
		}
	}
	if !hasCtrl {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = c == ' '
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}

func truncateCallRecordUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// BoundCallDetailJSON 将 CallRecordDetailPayload 编码为合法 JSON 并严格封顶至 maxBytes（默认 16 KiB），
// 超限时安全裁剪并同步返回 snapshotTruncated 与 stagesTruncated 标记，绝不损坏 JSON 语法或引入敏感字段。
func BoundCallDetailJSON(payload CallRecordDetailPayload, maxBytes int) (string, bool, bool) {
	if maxBytes <= 0 {
		maxBytes = DefaultCallRecordsMaxDetailBytes
	}
	p := normalizeDetailPayload(payload)

	if raw, err := json.Marshal(p); err == nil && len(raw) <= maxBytes {
		return string(raw), p.Meta.SnapshotTruncated, p.Trace.StagesTruncated || p.Meta.StagesTruncated
	}

	p.Meta.SnapshotTruncated = true

	// 先防御性拷贝切片，避免降级裁剪原地修改调用方传入的底层 Spans/SubEvents 切片。
	if len(p.Trace.SubEvents) > 0 {
		subsCopy := make([]observability.SubStageEvent, len(p.Trace.SubEvents))
		copy(subsCopy, p.Trace.SubEvents)
		p.Trace.SubEvents = subsCopy
	}
	if len(p.Trace.Spans) > 0 {
		spansCopy := make([]CallTraceStageSpan, len(p.Trace.Spans))
		copy(spansCopy, p.Trace.Spans)
		p.Trace.Spans = spansCopy
	}

	// 降级步骤 1：压缩错误文案、请求/响应头值与子事件原因。
	p.Response.ErrorMessage = SanitizeCallRecordText(p.Response.ErrorMessage, 128)
	p.Request.Headers = trimHeaderValues(p.Request.Headers, 96)
	p.Response.Headers = trimHeaderValues(p.Response.Headers, 96)
	for i := range p.Trace.SubEvents {
		p.Trace.SubEvents[i].Reason = SanitizeCallRecordText(p.Trace.SubEvents[i].Reason, 32)
	}
	for i := range p.Trace.Spans {
		p.Trace.Spans[i].Reason = SanitizeCallRecordText(p.Trace.Spans[i].Reason, 32)
	}
	if raw, err := json.Marshal(p); err == nil && len(raw) <= maxBytes {
		return string(raw), true, p.Trace.StagesTruncated || p.Meta.StagesTruncated
	}

	// 降级步骤 2：截断子事件与主阶段数组并同步标记 stages_truncated=true。
	if len(p.Trace.SubEvents) > 16 {
		p.Trace.SubEvents = p.Trace.SubEvents[:16]
		p.Trace.StagesTruncated = true
		p.Meta.StagesTruncated = true
	}
	if len(p.Trace.Spans) > 16 {
		p.Trace.Spans = p.Trace.Spans[:16]
		p.Trace.StagesTruncated = true
		p.Meta.StagesTruncated = true
	}
	if raw, err := json.Marshal(p); err == nil && len(raw) <= maxBytes {
		return string(raw), true, p.Trace.StagesTruncated || p.Meta.StagesTruncated
	}

	// 降级步骤 3：清空子事件并进一步收紧头与错误信息。
	if len(p.Trace.SubEvents) > 0 {
		p.Trace.SubEvents = []observability.SubStageEvent{}
		p.Trace.StagesTruncated = true
		p.Meta.StagesTruncated = true
	}
	p.Response.ErrorMessage = SanitizeCallRecordText(p.Response.ErrorMessage, 64)
	p.Request.Headers = trimHeaderValues(p.Request.Headers, 48)
	p.Response.Headers = trimHeaderValues(p.Response.Headers, 48)
	if raw, err := json.Marshal(p); err == nil && len(raw) <= maxBytes {
		return string(raw), true, p.Trace.StagesTruncated || p.Meta.StagesTruncated
	}

	// 降级步骤 4：最小合法快照兜底。
	minimal := CallRecordDetailPayload{
		Request: CallRequestSnapshot{
			Headers:               map[string]string{},
			ClientCategory:        p.Request.ClientCategory,
			IdempotencyKeyPresent: p.Request.IdempotencyKeyPresent,
			Params:                CallRequestParams{Operation: p.Request.Params.Operation, Model: SanitizeCallRecordText(p.Request.Params.Model, 64)},
		},
		Response: CallResponseSnapshot{
			HTTPStatus: p.Response.HTTPStatus,
			Headers:    map[string]string{},
			ErrorCode:  p.Response.ErrorCode,
		},
		Trace: CallTraceSnapshot{
			Spans:           []CallTraceStageSpan{},
			SubEvents:       []observability.SubStageEvent{},
			StagesTruncated: true,
		},
		Meta: CallDetailMeta{
			Source:            firstNonEmptyString(p.Meta.Source, "v1_capture"),
			SnapshotTruncated: true,
			StagesTruncated:   true,
		},
	}
	if raw, err := json.Marshal(minimal); err == nil && len(raw) <= maxBytes {
		return string(raw), true, true
	}
	return `{"request":{"headers":{},"client_category":"other","idempotency_key_present":false,"params":{}},"response":{"http_status":0,"headers":{}},"trace":{"spans":[],"sub_events":[],"stages_truncated":true},"meta":{"source":"v1_capture","snapshot_truncated":true,"stages_truncated":true}}`, true, true
}

func normalizeDetailPayload(p CallRecordDetailPayload) CallRecordDetailPayload {
	if p.Request.Headers == nil {
		p.Request.Headers = map[string]string{}
	}
	if strings.TrimSpace(p.Request.ClientCategory) == "" {
		p.Request.ClientCategory = "other"
	}
	if p.Response.Headers == nil {
		p.Response.Headers = map[string]string{}
	}
	if p.Trace.Spans == nil {
		p.Trace.Spans = []CallTraceStageSpan{}
	}
	if p.Trace.SubEvents == nil {
		p.Trace.SubEvents = []observability.SubStageEvent{}
	}
	if strings.TrimSpace(p.Meta.Source) == "" {
		p.Meta.Source = "v1_capture"
	}
	return p
}

func trimHeaderValues(src map[string]string, maxBytes int) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = SanitizeCallRecordText(v, maxBytes)
	}
	return out
}

func decodeCallRecordDetailPayload(row storage.CallRecordRow) CallRecordDetailPayload {
	var parsed CallRecordDetailPayload
	if raw := strings.TrimSpace(string(row.DetailJSON)); raw != "" {
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			parsed = CallRecordDetailPayload{
				Meta: CallDetailMeta{Source: "historical_unparsed"},
			}
		}
	}
	parsed = normalizeDetailPayload(parsed)
	if parsed.Response.HTTPStatus == 0 && row.HTTPStatus > 0 {
		parsed.Response.HTTPStatus = row.HTTPStatus
	}
	if parsed.Response.ErrorCode == "" && row.ErrorCode != "" {
		parsed.Response.ErrorCode = row.ErrorCode
	}
	return parsed
}

func normalizeCallRecordCallerKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "api_key":
		return "api_key"
	default:
		return "anonymous"
	}
}

func normalizeCallIdempotencyOutcome(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "none", "created", "replayed", "conflict", "in_progress", "pending_verification":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "none"
	}
}

func normalizeCallFinalStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "succeeded", "partial", "pending_verification", "rate_limited", "failed", "cancelled", "unknown":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "unknown"
	}
}

func buildCallProtectedMediaURL(prefix, rel string) string {
	parts := strings.Split(rel, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.Join(parts, "/")
}

func mimeTypeFromCallRel(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	default:
		return ""
	}
}
