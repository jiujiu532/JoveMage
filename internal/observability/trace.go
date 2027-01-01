package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

type ctxKey string

const (
	RequestIDHeader = "X-Request-Id"
	TraceIDHeader   = "X-Trace-Id"

	requestIDKey ctxKey = "request_id"
	traceIDKey   ctxKey = "trace_id"
)

func NewID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().UTC().Format("20060102150405.000000000")))
	}
	return hex.EncodeToString(buf[:])
}

func WithRequestIDs(ctx context.Context, requestID, traceID string) context.Context {
	ctx = context.WithValue(ctx, requestIDKey, requestID)
	ctx = context.WithValue(ctx, traceIDKey, traceID)
	return ctx
}

func RequestIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(requestIDKey).(string)
	return value
}

func TraceIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(traceIDKey).(string)
	return value
}

// maxRequestIDLength 限制客户端可注入的 request/trace ID 长度，
// 防止超长 JWT/Bearer 或日志放大。
const maxRequestIDLength = 64

// sanitizeID 只接受短的不透明标识符：字母、数字、连字符、下划线。
// 拒绝 Bearer/JWT/eyJ 前缀、CRLF/空白、非安全字符和超长输入，
// 这些都可能用于日志注入、响应头分裂或把凭据写入 trace。
// 空字符串表示未提供，由调用方生成新 ID。
func sanitizeID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > maxRequestIDLength {
		return ""
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "bearer") || strings.Contains(lower, "eyj") {
		return ""
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '-' && c != '_' {
			return ""
		}
	}
	return value
}

func IDsFromRequest(r *http.Request) (requestID, traceID string) {
	requestID = sanitizeID(r.Header.Get(RequestIDHeader))
	if requestID == "" {
		requestID = NewID()
	}
	traceID = sanitizeID(r.Header.Get(TraceIDHeader))
	if traceID == "" {
		traceID = requestID
	}
	return requestID, traceID
}

const (
	// DefaultCallCompletedCapacity 是进程内已完成调用环形窗口容量上限。
	DefaultCallCompletedCapacity = 1000
	// DefaultCallActiveCapacity 是进程内在途调用明细硬上限（超出仍准确统计 active_total 并标记截断）。
	DefaultCallActiveCapacity = 200
	// DefaultStageEventCapacity 是全局阶段事件环硬上限。
	DefaultStageEventCapacity = 200
	// DefaultPerCallStagesLimit 是单次调用最多保留的最近阶段事件条数。
	DefaultPerCallStagesLimit = 16
	// DefaultSlowDurationThresholdMs 定义慢请求判定阈值（15 秒）。
	DefaultSlowDurationThresholdMs int64 = 15000
	// DefaultVerySlowDurationThresholdMs 定义极慢请求判定阈值（120 秒）。
	DefaultVerySlowDurationThresholdMs int64 = 120000

	// 受控阶段名常量（未知阶段留空，绝不将自由文本或凭据写入监控事件）。
	StageIngress         = "ingress"
	StageAccountSelect   = "account_select"
	StageProxyResolve    = "proxy_resolve"
	StageUpstreamExecute = "upstream_execute"
	StageResultSave      = "result_save"

	// 受控阶段状态常量。
	StageStatusStarted = "started"
	StageStatusOK      = "ok"
	StageStatusFailed  = "failed"
	StageStatusSkipped = "skipped"

	// 进程内实时监控字符串元数据字节上限（防异常超长或误带凭据的入站字段滞留内存窗口与事件环）。
	maxCallIDBytes        = 128
	maxCallTraceIDBytes   = 128
	maxCallRequestIDBytes = 128
	maxCallEndpointBytes  = 128
	maxCallModelBytes     = 128
	maxCallChannelBytes   = 64
	maxCallOperationBytes = 64
	maxCallIdentityBytes  = 128
	maxCallTimeBytes      = 64
	maxCallErrorBytes     = 256
	maxCallMetaScanBytes  = 8192
)

var callMetaJWTLikePattern = regexp.MustCompile(`(?i)(^|[^a-z0-9])eyj[a-z0-9_-]{6,}(?:\.[a-z0-9_-]+)*`)

// sanitizeCallMetaField 对实时监控入站元数据执行凭据脱敏、控制字符清理与 UTF-8 安全字节截断。
func sanitizeCallMetaField(value string, maxBytes int) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || maxBytes <= 0 {
		return ""
	}
	scan := trimmed
	if len(scan) > maxCallMetaScanBytes {
		scan = truncateUTF8Bytes(scan, maxCallMetaScanBytes)
	}
	redactedText := RedactAuth(scan, len(scan)+64)
	redactedText = callMetaJWTLikePattern.ReplaceAllString(redactedText, "${1}"+redacted)
	redactedText = collapseCallMetaControlChars(redactedText)
	return truncateUTF8Bytes(redactedText, maxBytes)
}

func collapseCallMetaControlChars(s string) string {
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
		ch := s[i]
		if ch < 0x20 || ch == 0x7f {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = ch == ' '
		b.WriteByte(ch)
	}
	return strings.TrimSpace(b.String())
}

func sanitizeStageEvent(ev StageEvent) StageEvent {
	out := cloneStageEvent(ev)
	out.CallID = sanitizeCallMetaField(out.CallID, maxCallIDBytes)
	out.TraceID = sanitizeCallMetaField(out.TraceID, maxCallTraceIDBytes)
	out.ChannelID = sanitizeCallMetaField(out.ChannelID, maxCallChannelBytes)
	out.LineID = NormalizeLineID(out.ChannelID, out.LineID)
	out.Model = sanitizeCallMetaField(out.Model, maxCallModelBytes)
	out.Stage = normalizeStageName(out.Stage)
	out.Status = normalizeStageStatus(out.Status)
	out.At = sanitizeCallMetaField(out.At, maxCallTimeBytes)
	return out
}

func sanitizeStageEvents(src []StageEvent) []StageEvent {
	if len(src) == 0 {
		return nil
	}
	out := make([]StageEvent, 0, len(src))
	for _, ev := range src {
		clean := sanitizeStageEvent(ev)
		if clean.Stage == "" {
			continue
		}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeCallInfoMeta(info CallInfo) CallInfo {
	info.CallID = sanitizeCallMetaField(info.CallID, maxCallIDBytes)
	info.TraceID = sanitizeCallMetaField(info.TraceID, maxCallTraceIDBytes)
	info.RequestID = sanitizeCallMetaField(info.RequestID, maxCallRequestIDBytes)
	info.Time = sanitizeCallMetaField(info.Time, maxCallTimeBytes)
	info.StartedAt = sanitizeCallMetaField(info.StartedAt, maxCallTimeBytes)
	info.CompletedAt = sanitizeCallMetaField(info.CompletedAt, maxCallTimeBytes)
	info.Endpoint = sanitizeCallMetaField(info.Endpoint, maxCallEndpointBytes)
	info.Model = sanitizeCallMetaField(info.Model, maxCallModelBytes)
	info.ChannelID = sanitizeCallMetaField(info.ChannelID, maxCallChannelBytes)
	info.LineID = NormalizeLineID(info.ChannelID, info.LineID)
	info.Operation = sanitizeCallMetaField(info.Operation, maxCallOperationBytes)
	info.IdentityID = sanitizeCallMetaField(info.IdentityID, maxCallIdentityBytes)
	info.Error = sanitizeCallMetaField(info.Error, maxCallErrorBytes)
	info.ReasonCode = NormalizeReasonCode(info.ReasonCode)
	info.CurrentStage = normalizeStageName(info.CurrentStage)
	if info.ElapsedMs != nil && *info.ElapsedMs < 0 {
		info.ElapsedMs = nil
	}
	if len(info.Stages) > 0 {
		info.Stages = sanitizeStageEvents(info.Stages)
	}
	return info
}

// StageEvent 描述单次调用在真实执行点经过的受控阶段事件。
type StageEvent struct {
	CallID    string `json:"call_id"`
	TraceID   string `json:"trace_id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	LineID    string `json:"line_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Stage     string `json:"stage"`
	Status    string `json:"status,omitempty"` // started | ok | failed | skipped
	At        string `json:"at"`               // UTC+8 YYYY-MM-DD HH:mm:ss
	ElapsedMs *int64 `json:"elapsed_ms,omitempty"`
}

type CallInfo struct {
	CallID       string       `json:"call_id"`
	TraceID      string       `json:"trace_id"`
	RequestID    string       `json:"request_id"`
	Time         string       `json:"time,omitempty"`
	StartedAt    string       `json:"started_at,omitempty"`
	CompletedAt  string       `json:"completed_at,omitempty"`
	DurationMs   *int64       `json:"duration_ms,omitempty"`
	ElapsedMs    *int64       `json:"elapsed_ms,omitempty"`
	Active       bool         `json:"active,omitempty"`
	CurrentStage string       `json:"current_stage,omitempty"`
	Slow         bool         `json:"slow,omitempty"`
	Endpoint     string       `json:"endpoint"`
	Model        string       `json:"model"`
	ChannelID    string       `json:"channel_id,omitempty"`
	LineID       string       `json:"line_id,omitempty"`
	Operation    string       `json:"operation,omitempty"`
	IdentityID   string       `json:"identity_id,omitempty"`
	Status       int          `json:"status,omitempty"`
	Error        string       `json:"error,omitempty"`
	ReasonCode   string       `json:"reason_code,omitempty"`
	Stages       []StageEvent `json:"stages,omitempty"`
}

// CallHandle 是单次在途调用句柄（与既有 StartedCall 完全等价，保持向后兼容）。
type CallHandle = StartedCall

type StartedCall struct {
	mu             sync.Mutex
	info           CallInfo
	completed      bool
	hasStartMono   bool
	startedMono    time.Time
	presetDuration *int64
	recorder       *CallRecorder
	recorderEpoch  uint64
	routeIdx       int
	activeEntry    *activeCallEntry
	trackedActive  bool
	nowFn          func() time.Time
	done           func(CallInfo)
}

type activeCallEntry struct {
	info         CallInfo
	startedMono  time.Time
	hasStartMono bool
}

func (c *StartedCall) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *StartedCall) sinceStart() time.Duration {
	if c == nil || !c.hasStartMono {
		return 0
	}
	if c.nowFn != nil {
		return c.nowFn().Sub(c.startedMono)
	}
	return time.Since(c.startedMono)
}

func (c *StartedCall) Info() CallInfo {
	if c == nil {
		return CallInfo{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneCallInfo(c.info)
}

// UpdateMeta 在调用完成前增量补充或修正渠道、操作类型与规范模型名（自动执行凭据脱敏与有界截断）。
// 已通过 AssignRoute 完成权威分线后，不再允许用外部猜测渠道覆盖权威 ChannelID。
func (c *StartedCall) UpdateMeta(channelID, operation, model string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.completed {
		return
	}
	changed := false
	if c.routeIdx == RouteUnassigned {
		if v := sanitizeCallMetaField(channelID, maxCallChannelBytes); v != "" && c.info.ChannelID != v {
			c.info.ChannelID = v
			changed = true
		}
	}
	if v := sanitizeCallMetaField(operation, maxCallOperationBytes); v != "" && c.info.Operation != v {
		c.info.Operation = v
		changed = true
	}
	if v := sanitizeCallMetaField(model, maxCallModelBytes); v != "" && c.info.Model != v {
		c.info.Model = v
		changed = true
	}
	if changed && c.recorder != nil && c.activeEntry != nil {
		c.recorder.updateActive(c.recorderEpoch, c.activeEntry, cloneCallInfo(c.info))
	}
}

// AssignRoute 在选号首次成功后将单次调用从 RouteUnassigned 迁移到权威线路并计入分线统计。
// 同一句柄重复调用、非法组合、已终结或 Reset 后旧代句柄一律静默忽略，绝不重复计数。
func (c *StartedCall) AssignRoute(channelID, lineID string) {
	if c == nil {
		return
	}
	routeIdx := ResolveRouteIndex(channelID, lineID)
	if routeIdx == RouteUnassigned {
		return
	}
	meta := routeMetas[routeIdx]

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.completed || c.routeIdx != RouteUnassigned {
		return
	}
	c.routeIdx = routeIdx
	c.info.ChannelID = meta.ChannelID
	c.info.LineID = meta.LineID

	if c.recorder != nil {
		c.recorder.assignRoute(c.recorderEpoch, c.activeEntry, c.trackedActive, routeIdx, meta.ChannelID, meta.LineID)
	}
}

// RecordStage 记录真实经过的受控阶段事件；未知阶段或已终结调用直接忽略。
// LineID 按事件发射时的已知归属填写，绝不回填历史事件。
func (c *StartedCall) RecordStage(stage, status string) {
	if c == nil {
		return
	}
	normStage := normalizeStageName(stage)
	if normStage == "" {
		return
	}
	normStatus := normalizeStageStatus(status)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.completed {
		return
	}

	at := c.now().In(beijing).Format("2006-01-02 15:04:05")
	var elapsedPtr *int64
	if c.hasStartMono {
		ms := c.sinceStart().Milliseconds()
		if ms < 0 {
			ms = 0
		}
		elapsedPtr = &ms
	}
	ev := StageEvent{
		// CallID/TraceID/ChannelID/Model 均已在 Start / UpdateMeta / AssignRoute 入口处完成脱敏与字节截断，
		// 严禁在每次阶段热路径重复运行正则脱敏（万级 RPM 下每请求可省去 40+ 次冗余正则扫描）。
		CallID:    c.info.CallID,
		TraceID:   c.info.TraceID,
		ChannelID: c.info.ChannelID,
		LineID:    c.info.LineID,
		Model:     c.info.Model,
		Stage:     normStage,
		Status:    normStatus,
		At:        at,
		ElapsedMs: elapsedPtr,
	}

	limit := c.perCallStageLimit()
	c.info.CurrentStage = normStage
	c.info.Stages = appendBoundedStageEvent(c.info.Stages, ev, limit)

	if c.recorder != nil {
		c.recorder.recordStage(c.recorderEpoch, c.activeEntry, cloneStageEvent(ev), limit)
	}
}

func (c *StartedCall) perCallStageLimit() int {
	if c != nil && c.recorder != nil && c.recorder.perCallStageLimit > 0 {
		return c.recorder.perCallStageLimit
	}
	return DefaultPerCallStagesLimit
}

func (c *StartedCall) Complete(status int, err error) {
	c.CompleteWithReason(status, err, "")
}

// CompleteWithReason 终结一次调用并可选附带受控原因码（当前仅支持 "timeout"）。
// 当 reasonCode 为空且命中 HTTP 504 或 context.DeadlineExceeded 时自动归类为 "timeout"，
// 绝不把任意 5xx 误标为超时。
func (c *StartedCall) CompleteWithReason(status int, err error, reasonCode string) {
	if c == nil {
		return
	}
	normReason := NormalizeReasonCode(reasonCode)
	if strings.TrimSpace(reasonCode) == "" && (status == http.StatusGatewayTimeout || errors.Is(err, context.DeadlineExceeded)) {
		normReason = ReasonCodeTimeout
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.completed {
		return
	}
	c.completed = true
	c.info.Active = false
	c.info.ElapsedMs = nil
	c.info.Status = status
	c.info.ReasonCode = normReason
	if c.routeIdx != RouteUnassigned {
		meta := RouteMetaByIndex(c.routeIdx)
		c.info.ChannelID = meta.ChannelID
		c.info.LineID = meta.LineID
	} else {
		c.info.LineID = ""
	}
	if c.info.CompletedAt == "" {
		c.info.CompletedAt = c.now().In(beijing).Format("2006-01-02 15:04:05")
	}

	switch {
	case c.presetDuration != nil:
		if *c.presetDuration >= 0 {
			v := *c.presetDuration
			c.info.DurationMs = &v
		} else {
			c.info.DurationMs = nil
		}
	case c.info.DurationMs != nil:
		if *c.info.DurationMs < 0 {
			c.info.DurationMs = nil
		}
	case c.hasStartMono:
		ms := c.sinceStart().Milliseconds()
		if ms < 0 {
			ms = 0
		}
		c.info.DurationMs = &ms
	default:
		c.info.DurationMs = nil
	}

	// 除 err 外的所有元数据字段均已在 Start / UpdateMeta / AssignRoute / RecordStage 入口完成脱敏，
	// 此处仅对新增的 err.Error() 执行脱敏，避免每请求重复扫描全部字段与阶段列表。
	c.info.ElapsedMs = nil
	c.info.Slow = c.info.DurationMs != nil && *c.info.DurationMs >= DefaultSlowDurationThresholdMs
	if err != nil {
		c.info.Error = sanitizeCallMetaField(err.Error(), maxCallErrorBytes)
	}

	snap := cloneCallInfo(c.info)
	if c.recorder != nil {
		c.recorder.completeCall(c.recorderEpoch, c.activeEntry, c.trackedActive, c.routeIdx, snap)
	} else if c.done != nil {
		c.done(snap)
	}
}

// RealtimeSnapshot 是 CallRecorder 在锁内拷贝的轻量只读快照，供锁外筛选、汇总与 P95 计算。
type RealtimeSnapshot struct {
	Active            []CallInfo
	ActiveTotal       int
	ActiveCapacity    int
	ActiveTruncated   bool
	Completed         []CallInfo
	CompletedCapacity int
	Events            []StageEvent
	EventsCapacity    int
}

type CallRecorder struct {
	mu                sync.Mutex
	epochPrefix       string
	epoch             uint64
	completedCapacity int
	activeCapacity    int
	eventsCapacity    int
	perCallStageLimit int
	nowFn             func() time.Time

	completedBuf   []CallInfo
	completedHead  int
	completedCount int

	activeOrder   []string
	activeByID    map[string]*activeCallEntry
	activeTotal   int
	activeByRoute [RouteCount]int

	eventsBuf   []StageEvent
	eventsHead  int
	eventsCount int

	cachedWallSec int64
	cachedWallStr string
	hasCachedWall bool

	metrics *monitorMetrics
}

func NewCallRecorder() *CallRecorder {
	now := time.Now()
	return &CallRecorder{
		epochPrefix:       newEpochPrefix(),
		completedCapacity: DefaultCallCompletedCapacity,
		activeCapacity:    DefaultCallActiveCapacity,
		eventsCapacity:    DefaultStageEventCapacity,
		perCallStageLimit: DefaultPerCallStagesLimit,
		completedBuf:      make([]CallInfo, DefaultCallCompletedCapacity),
		activeByID:        make(map[string]*activeCallEntry),
		eventsBuf:         make([]StageEvent, DefaultStageEventCapacity),
		metrics:           newMonitorMetrics(now),
	}
}

func (r *CallRecorder) nowLocked() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

// formatWallSecLocked 按 UTC 秒缓存 UTC+8 格式化时间戳，避免热路径同秒重复分配。
func (r *CallRecorder) formatWallSecLocked(now time.Time, nowSec int64) string {
	if r.hasCachedWall && r.cachedWallSec == nowSec {
		return r.cachedWallStr
	}
	formatted := now.In(beijing).Format("2006-01-02 15:04:05")
	r.cachedWallSec = nowSec
	r.cachedWallStr = formatted
	r.hasCachedWall = true
	return formatted
}

func (r *CallRecorder) ensureInitLocked(now time.Time) {
	if r.epochPrefix == "" {
		r.epochPrefix = newEpochPrefix()
	}
	if r.activeByID == nil {
		r.activeByID = make(map[string]*activeCallEntry)
	}
	if r.metrics == nil {
		r.metrics = newMonitorMetrics(now)
	}
}

// SetClock 仅用于测试注入可控时钟；传入 nil 恢复默认单调时钟。
// 当记录器尚无写入与在途调用时同步重锚采集起点，确保假时钟覆盖秒数从注入时刻起算。
func (r *CallRecorder) SetClock(fn func() time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nowFn = fn
	now := r.nowLocked()
	r.ensureInitLocked(now)
	if !r.metrics.hasWrites && r.activeTotal == 0 && r.completedCount == 0 {
		r.metrics.resetLocked(now)
	}
}

func (r *CallRecorder) completedCap() int {
	if r != nil && r.completedCapacity > 0 {
		return r.completedCapacity
	}
	return DefaultCallCompletedCapacity
}

func (r *CallRecorder) activeCap() int {
	if r != nil && r.activeCapacity > 0 {
		return r.activeCapacity
	}
	return DefaultCallActiveCapacity
}

func (r *CallRecorder) eventsCap() int {
	if r != nil && r.eventsCapacity > 0 {
		return r.eventsCapacity
	}
	return DefaultStageEventCapacity
}

func (r *CallRecorder) stageLimit() int {
	if r != nil && r.perCallStageLimit > 0 {
		return r.perCallStageLimit
	}
	return DefaultPerCallStagesLimit
}

func (r *CallRecorder) Start(ctx context.Context, info CallInfo) (*StartedCall, context.Context) {
	info = sanitizeCallInfoMeta(info)
	if info.CallID == "" {
		info.CallID = NewID()
	}
	if info.TraceID == "" {
		info.TraceID = sanitizeCallMetaField(TraceIDFrom(ctx), maxCallTraceIDBytes)
	}
	if info.RequestID == "" {
		info.RequestID = sanitizeCallMetaField(RequestIDFrom(ctx), maxCallRequestIDBytes)
	}
	if info.TraceID == "" {
		info.TraceID = info.CallID
	}

	var presetDuration *int64
	if info.DurationMs != nil {
		v := *info.DurationMs
		presetDuration = &v
		info.DurationMs = nil
	}

	// 新启动调用在权威选号前一律归属 RouteUnassigned。
	info.LineID = ""
	info.ElapsedMs = nil
	info.ReasonCode = ""
	info.CompletedAt = ""
	info.Active = true
	info.Slow = false
	info.CurrentStage = normalizeStageName(info.CurrentStage)
	limit := r.stageLimit()
	if len(info.Stages) > limit {
		info.Stages = cloneStageEvents(info.Stages[len(info.Stages)-limit:])
	} else if len(info.Stages) > 0 {
		info.Stages = cloneStageEvents(info.Stages)
	} else {
		info.Stages = nil
	}

	if info.Time == "" && info.StartedAt != "" {
		info.Time = info.StartedAt
	} else if info.Time != "" && info.StartedAt == "" {
		info.StartedAt = info.Time
	}
	needWallNow := info.Time == ""

	if r == nil {
		startedMono := time.Now()
		if needWallNow {
			wallNow := startedMono.In(beijing).Format("2006-01-02 15:04:05")
			info.Time = wallNow
			info.StartedAt = wallNow
		}
		handle := &StartedCall{
			info:           info,
			hasStartMono:   true,
			startedMono:    startedMono,
			presetDuration: presetDuration,
			routeIdx:       RouteUnassigned,
		}
		return handle, ctx
	}

	r.mu.Lock()
	now := r.nowLocked()
	r.ensureInitLocked(now)
	r.metrics.checkClockLocked(now, r.nowFn != nil)

	nowSec := now.UTC().Unix()
	r.activeTotal++
	r.activeByRoute[RouteUnassigned]++
	gb := r.metrics.globalBucket(nowSec)
	gb.starts++
	gb.activeDelta++
	ub := r.metrics.routeBucket(RouteUnassigned, nowSec)
	ub.starts++
	ub.activeDelta++
	r.metrics.hasWrites = true

	var (
		entry   *activeCallEntry
		wallNow string
	)
	if needWallNow && r.hasCachedWall && r.cachedWallSec == nowSec {
		wallNow = r.cachedWallStr
	}
	// 仅在活跃明细表未满且 CallID 未重复时才入表并克隆 entry；超 200 并发时锁内零额外 cloneCallInfo 与时间戳格式化。
	if len(r.activeByID) < r.activeCap() {
		if _, exists := r.activeByID[info.CallID]; !exists {
			if needWallNow {
				if wallNow == "" {
					wallNow = r.formatWallSecLocked(now, nowSec)
				}
				info.Time = wallNow
				info.StartedAt = wallNow
			}
			entry = &activeCallEntry{
				info:         cloneCallInfo(info),
				startedMono:  now,
				hasStartMono: true,
			}
			r.activeByID[info.CallID] = entry
			r.activeOrder = append(r.activeOrder, info.CallID)
		}
	}
	epoch := r.epoch
	nowFn := r.nowFn
	r.mu.Unlock()

	if needWallNow && info.Time == "" {
		if wallNow == "" {
			wallNow = now.In(beijing).Format("2006-01-02 15:04:05")
		}
		info.Time = wallNow
		info.StartedAt = wallNow
	}

	// info 已在本函数内深度拥有（Stages 已拷贝、指针字段已清空），handle 构造移出锁外且免去冗余 cloneCallInfo。
	handle := &StartedCall{
		info:           info,
		hasStartMono:   true,
		startedMono:    now,
		presetDuration: presetDuration,
		recorder:       r,
		recorderEpoch:  epoch,
		routeIdx:       RouteUnassigned,
		activeEntry:    entry,
		trackedActive:  true,
		nowFn:          nowFn,
	}

	return handle, ctx
}

// RecordCompleted 直接写入一条已完成调用记录（不启动单调计时器，未提供 DurationMs 时保持 nil 绝不伪造 0）。
// 同步按 CompletedAt 或当前时钟写入完成桶与直方图，不虚增 starts 或破坏 activeTotal。
func (r *CallRecorder) RecordCompleted(info CallInfo) CallInfo {
	origCompletedAt := strings.TrimSpace(info.CompletedAt)
	info = sanitizeCallInfoMeta(info)
	if info.CallID == "" {
		info.CallID = NewID()
	}
	if info.TraceID == "" {
		info.TraceID = info.CallID
	}
	info.Active = false
	info.ElapsedMs = nil
	info.CurrentStage = normalizeStageName(info.CurrentStage)
	if info.ReasonCode == "" && info.Status == http.StatusGatewayTimeout {
		info.ReasonCode = ReasonCodeTimeout
	}
	if info.DurationMs != nil && *info.DurationMs < 0 {
		info.DurationMs = nil
	}
	info.Slow = info.DurationMs != nil && *info.DurationMs >= DefaultSlowDurationThresholdMs
	limit := r.stageLimit()
	if len(info.Stages) > limit {
		info.Stages = cloneStageEvents(info.Stages[len(info.Stages)-limit:])
	} else {
		info.Stages = cloneStageEvents(info.Stages)
	}

	if r == nil {
		wallNow := time.Now().In(beijing).Format("2006-01-02 15:04:05")
		if info.Time == "" && info.StartedAt != "" {
			info.Time = info.StartedAt
		}
		if info.Time == "" {
			info.Time = wallNow
		}
		if info.StartedAt == "" {
			info.StartedAt = info.Time
		}
		if info.CompletedAt == "" {
			info.CompletedAt = wallNow
		}
		return cloneCallInfo(info)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.nowLocked()
	r.ensureInitLocked(now)
	r.metrics.checkClockLocked(now, r.nowFn != nil)

	wallNow := now.In(beijing).Format("2006-01-02 15:04:05")
	if info.Time == "" && info.StartedAt != "" {
		info.Time = info.StartedAt
	}
	if info.Time == "" {
		info.Time = wallNow
	}
	if info.StartedAt == "" {
		info.StartedAt = info.Time
	}
	if info.CompletedAt == "" {
		info.CompletedAt = wallNow
	}

	clean := cloneCallInfo(info)
	r.appendCompletedLocked(clean)

	// 决定写入完成聚合桶的 UTC 秒：未提供或无法解析 CompletedAt 时使用当前秒；
	// 提供历史 CompletedAt 时仅在不覆盖更新槽且仍在有效窗口内时落桶，避免旧时间戳污染环槽。
	nowSec := now.UTC().Unix()
	bucketSec := nowSec
	if origCompletedAt != "" {
		if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", origCompletedAt, beijing); err == nil {
			bucketSec = parsed.UTC().Unix()
		}
	}
	if bucketSec <= nowSec && bucketSec >= r.metrics.originWallSec {
		routeIdx := ResolveRouteIndex(clean.ChannelID, clean.LineID)
		age := nowSec - bucketSec
		if age < globalBucketSlots {
			gSlot := &r.metrics.global[slotIndex(bucketSec, globalBucketSlots)]
			if !gSlot.valid || gSlot.sec <= bucketSec {
				gb := r.metrics.globalBucket(bucketSec)
				recordGlobalCompletionOnly(gb, clean.Status, clean.ReasonCode, clean.DurationMs)
				r.metrics.hasWrites = true
			}
		}
		if age < routeBucketSlots {
			rSlot := &r.metrics.routes[routeIdx][slotIndex(bucketSec, routeBucketSlots)]
			if !rSlot.valid || rSlot.sec <= bucketSec {
				rb := r.metrics.routeBucket(routeIdx, bucketSec)
				recordRouteCompletionOnly(rb, clean.Status, clean.ReasonCode, clean.DurationMs)
				r.metrics.hasWrites = true
			}
		}
	}

	return cloneCallInfo(clean)
}

func (r *CallRecorder) updateActive(epoch uint64, entry *activeCallEntry, info CallInfo) {
	if r == nil || entry == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch != r.epoch {
		return
	}
	if cur, ok := r.activeByID[entry.info.CallID]; ok && cur == entry {
		cur.info = info
	}
}

func (r *CallRecorder) assignRoute(epoch uint64, entry *activeCallEntry, trackedActive bool, routeIdx int, channelID, lineID string) {
	if r == nil || routeIdx <= RouteUnassigned || routeIdx >= RouteCount {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch != r.epoch {
		return
	}
	now := r.nowLocked()
	r.ensureInitLocked(now)
	r.metrics.checkClockLocked(now, r.nowFn != nil)
	nowSec := now.UTC().Unix()

	if trackedActive {
		if r.activeByRoute[RouteUnassigned] > 0 {
			r.activeByRoute[RouteUnassigned]--
		}
		r.activeByRoute[routeIdx]++
	}
	rb := r.metrics.routeBucket(routeIdx, nowSec)
	rb.assigned++
	if trackedActive {
		rb.activeDelta++
		ub := r.metrics.routeBucket(RouteUnassigned, nowSec)
		ub.activeDelta--
	}
	r.metrics.hasWrites = true

	if entry != nil {
		if cur, ok := r.activeByID[entry.info.CallID]; ok && cur == entry {
			cur.info.ChannelID = channelID
			cur.info.LineID = lineID
		}
	}
}

func (r *CallRecorder) recordStage(epoch uint64, entry *activeCallEntry, ev StageEvent, stageLimit int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch != r.epoch {
		return
	}
	if entry != nil {
		if cur, ok := r.activeByID[entry.info.CallID]; ok && cur == entry {
			cur.info.CurrentStage = ev.Stage
			cur.info.Stages = appendBoundedStageEvent(cur.info.Stages, cloneStageEvent(ev), stageLimit)
		}
	}
	r.appendEventLocked(ev)
}

func (r *CallRecorder) completeCall(epoch uint64, entry *activeCallEntry, trackedActive bool, routeIdx int, info CallInfo) {
	if r == nil {
		return
	}
	if routeIdx < 0 || routeIdx >= RouteCount {
		routeIdx = RouteUnassigned
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch != r.epoch {
		return
	}
	now := r.nowLocked()
	r.ensureInitLocked(now)
	r.metrics.checkClockLocked(now, r.nowFn != nil)
	nowSec := now.UTC().Unix()

	if trackedActive {
		if r.activeTotal > 0 {
			r.activeTotal--
		}
		if r.activeByRoute[routeIdx] > 0 {
			r.activeByRoute[routeIdx]--
		}
	}
	if entry != nil {
		if cur, ok := r.activeByID[entry.info.CallID]; ok && cur == entry {
			delete(r.activeByID, entry.info.CallID)
			for i, id := range r.activeOrder {
				if id == entry.info.CallID {
					copy(r.activeOrder[i:], r.activeOrder[i+1:])
					r.activeOrder[len(r.activeOrder)-1] = ""
					r.activeOrder = r.activeOrder[:len(r.activeOrder)-1]
					break
				}
			}
		}
	}
	r.metrics.recordCompletionLocked(nowSec, routeIdx, info.Status, info.ReasonCode, info.DurationMs, trackedActive)
	r.appendCompletedLocked(info)
}

// appendCompletedLocked 以 O(1) 零分配循环环形缓冲写入已完成调用。
func (r *CallRecorder) appendCompletedLocked(info CallInfo) {
	capLimit := r.completedCap()
	if capLimit <= 0 {
		return
	}
	if len(r.completedBuf) != capLimit {
		next := make([]CallInfo, capLimit)
		if len(r.completedBuf) > 0 && r.completedCount > 0 {
			keep := r.completedCount
			if keep > capLimit {
				keep = capLimit
			}
			startOffset := r.completedCount - keep
			oldLen := len(r.completedBuf)
			for i := 0; i < keep; i++ {
				next[i] = r.completedBuf[(r.completedHead+startOffset+i)%oldLen]
			}
			r.completedCount = keep
		} else {
			r.completedCount = 0
		}
		r.completedBuf = next
		r.completedHead = 0
	}
	if r.completedCount < capLimit {
		r.completedBuf[(r.completedHead+r.completedCount)%capLimit] = info
		r.completedCount++
		return
	}
	r.completedBuf[r.completedHead] = info
	r.completedHead = (r.completedHead + 1) % capLimit
}

// appendEventLocked 以 O(1) 零分配循环环形缓冲写入全局阶段事件。
func (r *CallRecorder) appendEventLocked(ev StageEvent) {
	capLimit := r.eventsCap()
	if capLimit <= 0 {
		return
	}
	if len(r.eventsBuf) != capLimit {
		next := make([]StageEvent, capLimit)
		if len(r.eventsBuf) > 0 && r.eventsCount > 0 {
			keep := r.eventsCount
			if keep > capLimit {
				keep = capLimit
			}
			startOffset := r.eventsCount - keep
			oldLen := len(r.eventsBuf)
			for i := 0; i < keep; i++ {
				next[i] = r.eventsBuf[(r.eventsHead+startOffset+i)%oldLen]
			}
			r.eventsCount = keep
		} else {
			r.eventsCount = 0
		}
		r.eventsBuf = next
		r.eventsHead = 0
	}
	if r.eventsCount < capLimit {
		r.eventsBuf[(r.eventsHead+r.eventsCount)%capLimit] = ev
		r.eventsCount++
		return
	}
	r.eventsBuf[r.eventsHead] = ev
	r.eventsHead = (r.eventsHead + 1) % capLimit
}

func (r *CallRecorder) cloneCompletedLocked() []CallInfo {
	n := r.completedCount
	out := make([]CallInfo, n)
	if n == 0 || len(r.completedBuf) == 0 {
		return out
	}
	capLen := len(r.completedBuf)
	for i := 0; i < n; i++ {
		out[i] = cloneCallInfo(r.completedBuf[(r.completedHead+i)%capLen])
	}
	return out
}

func (r *CallRecorder) cloneEventsLocked() []StageEvent {
	n := r.eventsCount
	if n == 0 || len(r.eventsBuf) == 0 {
		return nil
	}
	out := make([]StageEvent, n)
	capLen := len(r.eventsBuf)
	for i := 0; i < n; i++ {
		out[i] = cloneStageEvent(r.eventsBuf[(r.eventsHead+i)%capLen])
	}
	return out
}

func cloneActiveCallInfo(entry *activeCallEntry, now time.Time) CallInfo {
	out := cloneCallInfo(entry.info)
	if entry.hasStartMono {
		ms := now.Sub(entry.startedMono).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		out.ElapsedMs = &ms
	}
	return out
}

// Reset 清空全部在途、已完成调用、阶段事件与聚合时间桶并递增代次，确保维护/恢复后零旧快照残留。
func (r *CallRecorder) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.nowLocked()
	r.ensureInitLocked(now)
	r.epoch++
	clear(r.completedBuf)
	r.completedHead = 0
	r.completedCount = 0
	clear(r.eventsBuf)
	r.eventsHead = 0
	r.eventsCount = 0
	r.activeOrder = nil
	r.activeByID = make(map[string]*activeCallEntry)
	r.activeTotal = 0
	r.activeByRoute = [RouteCount]int{}
	r.metrics.resetLocked(now)
}

// Snapshot 返回已完成调用记录副本（旧→新），保持既有调用方兼容。
func (r *CallRecorder) Snapshot() []CallInfo {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cloneCompletedLocked()
}

// SnapshotRealtime 在锁内浅/深复制当前在途、已完成调用与阶段事件，供锁外筛选、排序与汇总。
func (r *CallRecorder) SnapshotRealtime() RealtimeSnapshot {
	if r == nil {
		return RealtimeSnapshot{
			ActiveCapacity:    DefaultCallActiveCapacity,
			CompletedCapacity: DefaultCallCompletedCapacity,
			EventsCapacity:    DefaultStageEventCapacity,
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotRealtimeAtLocked(r.nowLocked())
}

func (r *CallRecorder) snapshotRealtimeAtLocked(now time.Time) RealtimeSnapshot {
	active := make([]CallInfo, 0, len(r.activeOrder))
	for _, id := range r.activeOrder {
		if entry, ok := r.activeByID[id]; ok && entry != nil {
			active = append(active, cloneActiveCallInfo(entry, now))
		}
	}
	completed := r.cloneCompletedLocked()
	events := r.cloneEventsLocked()
	return RealtimeSnapshot{
		Active:            active,
		ActiveTotal:       r.activeTotal,
		ActiveCapacity:    r.activeCap(),
		ActiveTruncated:   r.activeTotal > len(active),
		Completed:         completed,
		CompletedCapacity: r.completedCap(),
		Events:            events,
		EventsCapacity:    r.eventsCap(),
	}
}

// FindCall 按 call_id 查找单次调用（先查在途再倒序查已完成），始终返回副本。
func (r *CallRecorder) FindCall(callID string) (CallInfo, bool) {
	if r == nil {
		return CallInfo{}, false
	}
	id := strings.TrimSpace(callID)
	if id == "" {
		return CallInfo{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, ok := r.activeByID[id]; ok && entry != nil {
		return cloneActiveCallInfo(entry, r.nowLocked()), true
	}
	if r.completedCount > 0 && len(r.completedBuf) > 0 {
		capLen := len(r.completedBuf)
		for i := r.completedCount - 1; i >= 0; i-- {
			idx := (r.completedHead + i) % capLen
			if r.completedBuf[idx].CallID == id {
				return cloneCallInfo(r.completedBuf[idx]), true
			}
		}
	}
	return CallInfo{}, false
}

// FindCallWithMeta 在单次加锁中返回单条调用详情、同代不透明代号与快照时刻，
// 并在锁外按真实发射顺序配对计算各阶段耗时区间（在途自动填充 ElapsedMs）。
func (r *CallRecorder) FindCallWithMeta(callID string) (CallInfo, string, string, []StageSpan, bool) {
	if r == nil {
		return CallInfo{}, "", "", nil, false
	}
	id := strings.TrimSpace(callID)
	if id == "" {
		return CallInfo{}, "", "", nil, false
	}

	r.mu.Lock()
	now := r.nowLocked()
	r.ensureInitLocked(now)
	epoch := r.epochStringLocked()
	asOf := now.In(beijing).Format("2006-01-02 15:04:05")

	var (
		found CallInfo
		ok    bool
	)
	if entry, exists := r.activeByID[id]; exists && entry != nil {
		found = cloneActiveCallInfo(entry, now)
		ok = true
	} else if r.completedCount > 0 && len(r.completedBuf) > 0 {
		capLen := len(r.completedBuf)
		for i := r.completedCount - 1; i >= 0; i-- {
			idx := (r.completedHead + i) % capLen
			if r.completedBuf[idx].CallID == id {
				found = cloneCallInfo(r.completedBuf[idx])
				ok = true
				break
			}
		}
	}
	r.mu.Unlock()

	if !ok {
		return CallInfo{}, epoch, asOf, nil, false
	}
	spans := BuildStageSpans(found)
	return found, epoch, asOf, spans, true
}

func normalizeStageName(stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case StageIngress:
		return StageIngress
	case StageAccountSelect:
		return StageAccountSelect
	case StageProxyResolve:
		return StageProxyResolve
	case StageUpstreamExecute:
		return StageUpstreamExecute
	case StageResultSave:
		return StageResultSave
	default:
		return ""
	}
}

func normalizeStageStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StageStatusStarted:
		return StageStatusStarted
	case StageStatusOK:
		return StageStatusOK
	case StageStatusFailed:
		return StageStatusFailed
	case StageStatusSkipped:
		return StageStatusSkipped
	default:
		return ""
	}
}

func appendBoundedStageEvent(slice []StageEvent, ev StageEvent, limit int) []StageEvent {
	if limit <= 0 {
		return nil
	}
	slice = append(slice, ev)
	if len(slice) > limit {
		trimmed := make([]StageEvent, limit)
		copy(trimmed, slice[len(slice)-limit:])
		return trimmed
	}
	return slice
}

func cloneStageEvent(ev StageEvent) StageEvent {
	out := ev
	if ev.ElapsedMs != nil {
		v := *ev.ElapsedMs
		out.ElapsedMs = &v
	}
	return out
}

func cloneStageEvents(src []StageEvent) []StageEvent {
	if len(src) == 0 {
		return nil
	}
	out := make([]StageEvent, len(src))
	for i, ev := range src {
		out[i] = cloneStageEvent(ev)
	}
	return out
}

func cloneCallInfo(info CallInfo) CallInfo {
	out := info
	if info.DurationMs != nil {
		v := *info.DurationMs
		out.DurationMs = &v
	}
	if info.ElapsedMs != nil {
		v := *info.ElapsedMs
		out.ElapsedMs = &v
	}
	out.Stages = cloneStageEvents(info.Stages)
	return out
}

type MonitorSnapshot struct {
	Calls int `json:"calls"`
	Logs  int `json:"logs"`
}

func Monitor(recorder *CallRecorder, logger *Logger) MonitorSnapshot {
	calls := 0
	if recorder != nil {
		calls = len(recorder.Snapshot())
	}
	logs := 0
	if logger != nil {
		logs = len(logger.Records(1000))
	}
	return MonitorSnapshot{Calls: calls, Logs: logs}
}
