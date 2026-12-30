package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	info.Operation = sanitizeCallMetaField(info.Operation, maxCallOperationBytes)
	info.IdentityID = sanitizeCallMetaField(info.IdentityID, maxCallIdentityBytes)
	info.Error = sanitizeCallMetaField(info.Error, maxCallErrorBytes)
	info.CurrentStage = normalizeStageName(info.CurrentStage)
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
	Active       bool         `json:"active,omitempty"`
	CurrentStage string       `json:"current_stage,omitempty"`
	Slow         bool         `json:"slow,omitempty"`
	Endpoint     string       `json:"endpoint"`
	Model        string       `json:"model"`
	ChannelID    string       `json:"channel_id,omitempty"`
	Operation    string       `json:"operation,omitempty"`
	IdentityID   string       `json:"identity_id,omitempty"`
	Status       int          `json:"status,omitempty"`
	Error        string       `json:"error,omitempty"`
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
	activeEntry    *activeCallEntry
	trackedActive  bool
	nowFn          func() time.Time
	done           func(CallInfo)
}

type activeCallEntry struct {
	info CallInfo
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
	if v := sanitizeCallMetaField(channelID, maxCallChannelBytes); v != "" && c.info.ChannelID != v {
		c.info.ChannelID = v
		changed = true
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

// RecordStage 记录真实经过的受控阶段事件；未知阶段或已终结调用直接忽略。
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
		CallID:    sanitizeCallMetaField(c.info.CallID, maxCallIDBytes),
		TraceID:   sanitizeCallMetaField(c.info.TraceID, maxCallTraceIDBytes),
		ChannelID: sanitizeCallMetaField(c.info.ChannelID, maxCallChannelBytes),
		Model:     sanitizeCallMetaField(c.info.Model, maxCallModelBytes),
		Stage:     normStage,
		Status:    normStatus,
		At:        at,
		ElapsedMs: elapsedPtr,
	}

	c.info.CurrentStage = normStage
	c.info.Stages = appendBoundedStageEvent(c.info.Stages, ev, c.perCallStageLimit())

	if c.recorder != nil {
		c.recorder.recordStage(c.recorderEpoch, c.activeEntry, cloneCallInfo(c.info), cloneStageEvent(ev))
	}
}

func (c *StartedCall) perCallStageLimit() int {
	if c != nil && c.recorder != nil && c.recorder.perCallStageLimit > 0 {
		return c.recorder.perCallStageLimit
	}
	return DefaultPerCallStagesLimit
}

func (c *StartedCall) Complete(status int, err error) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.completed {
		return
	}
	c.completed = true
	c.info.Active = false
	c.info.Status = status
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

	c.info = sanitizeCallInfoMeta(c.info)
	c.info.Slow = c.info.DurationMs != nil && *c.info.DurationMs >= DefaultSlowDurationThresholdMs
	if err != nil {
		c.info.Error = sanitizeCallMetaField(err.Error(), maxCallErrorBytes)
	}

	snap := cloneCallInfo(c.info)
	if c.recorder != nil {
		c.recorder.completeCall(c.recorderEpoch, c.activeEntry, c.trackedActive, snap)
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
	epoch             uint64
	completedCapacity int
	activeCapacity    int
	eventsCapacity    int
	perCallStageLimit int
	nowFn             func() time.Time

	items       []CallInfo
	activeOrder []string
	activeByID  map[string]*activeCallEntry
	activeTotal int
	events      []StageEvent
}

func NewCallRecorder() *CallRecorder {
	return &CallRecorder{
		completedCapacity: DefaultCallCompletedCapacity,
		activeCapacity:    DefaultCallActiveCapacity,
		eventsCapacity:    DefaultStageEventCapacity,
		perCallStageLimit: DefaultPerCallStagesLimit,
		activeByID:        make(map[string]*activeCallEntry),
	}
}

// SetClock 仅用于测试注入可控时钟；传入 nil 恢复默认单调时钟。
func (r *CallRecorder) SetClock(fn func() time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nowFn = fn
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

	var nowFn func() time.Time
	if r != nil {
		r.mu.Lock()
		nowFn = r.nowFn
		r.mu.Unlock()
	}
	startedMono := time.Now()
	if nowFn != nil {
		startedMono = nowFn()
	}
	wallNow := startedMono.In(beijing).Format("2006-01-02 15:04:05")
	if info.Time == "" && info.StartedAt != "" {
		info.Time = info.StartedAt
	}
	if info.Time == "" {
		info.Time = wallNow
	}
	if info.StartedAt == "" {
		info.StartedAt = info.Time
	}
	info.CompletedAt = ""
	info.Active = true
	info.Slow = false
	info.CurrentStage = normalizeStageName(info.CurrentStage)
	limit := r.stageLimit()
	if len(info.Stages) > limit {
		info.Stages = cloneStageEvents(info.Stages[len(info.Stages)-limit:])
	} else if len(info.Stages) > 0 {
		info.Stages = cloneStageEvents(info.Stages)
	}

	handle := &StartedCall{
		info:           cloneCallInfo(info),
		hasStartMono:   true,
		startedMono:    startedMono,
		presetDuration: presetDuration,
		recorder:       r,
		nowFn:          nowFn,
	}

	if r != nil {
		r.mu.Lock()
		handle.recorderEpoch = r.epoch
		handle.trackedActive = true
		r.activeTotal++
		if r.activeByID == nil {
			r.activeByID = make(map[string]*activeCallEntry)
		}
		if len(r.activeByID) < r.activeCap() {
			if _, exists := r.activeByID[info.CallID]; !exists {
				entry := &activeCallEntry{info: cloneCallInfo(info)}
				r.activeByID[info.CallID] = entry
				r.activeOrder = append(r.activeOrder, info.CallID)
				handle.activeEntry = entry
			}
		}
		r.mu.Unlock()
	}

	return handle, ctx
}

// RecordCompleted 直接写入一条已完成调用记录（不启动单调计时器，未提供 DurationMs 时保持 nil 绝不伪造 0）。
func (r *CallRecorder) RecordCompleted(info CallInfo) CallInfo {
	info = sanitizeCallInfoMeta(info)
	if info.CallID == "" {
		info.CallID = NewID()
	}
	if info.TraceID == "" {
		info.TraceID = info.CallID
	}
	now := time.Now()
	if r != nil {
		r.mu.Lock()
		if r.nowFn != nil {
			now = r.nowFn()
		}
		r.mu.Unlock()
	}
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
	info.Active = false
	info.CurrentStage = normalizeStageName(info.CurrentStage)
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
	clean := cloneCallInfo(info)
	if r == nil {
		return clean
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendCompletedLocked(clean)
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

func (r *CallRecorder) recordStage(epoch uint64, entry *activeCallEntry, info CallInfo, ev StageEvent) {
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
			cur.info = info
		}
	}
	capLimit := r.eventsCap()
	r.events = appendBoundedStageEvent(r.events, ev, capLimit)
}

func (r *CallRecorder) completeCall(epoch uint64, entry *activeCallEntry, trackedActive bool, info CallInfo) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch != r.epoch {
		return
	}
	if trackedActive && r.activeTotal > 0 {
		r.activeTotal--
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
	r.appendCompletedLocked(info)
}

func (r *CallRecorder) appendCompletedLocked(info CallInfo) {
	capLimit := r.completedCap()
	r.items = append(r.items, info)
	if len(r.items) > capLimit {
		trimmed := make([]CallInfo, capLimit)
		copy(trimmed, r.items[len(r.items)-capLimit:])
		r.items = trimmed
	}
}

// Reset 清空全部在途、已完成调用与阶段事件并递增代次，确保维护/恢复后零旧快照残留。
func (r *CallRecorder) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	r.items = nil
	r.activeOrder = nil
	r.activeByID = make(map[string]*activeCallEntry)
	r.activeTotal = 0
	r.events = nil
}

// Snapshot 返回已完成调用记录副本（旧→新），保持既有调用方兼容。
func (r *CallRecorder) Snapshot() []CallInfo {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]CallInfo, len(r.items))
	for i, item := range r.items {
		out[i] = cloneCallInfo(item)
	}
	return out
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

	active := make([]CallInfo, 0, len(r.activeOrder))
	for _, id := range r.activeOrder {
		if entry, ok := r.activeByID[id]; ok && entry != nil {
			active = append(active, cloneCallInfo(entry.info))
		}
	}
	completed := make([]CallInfo, len(r.items))
	for i, item := range r.items {
		completed[i] = cloneCallInfo(item)
	}
	events := cloneStageEvents(r.events)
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
		return cloneCallInfo(entry.info), true
	}
	for i := len(r.items) - 1; i >= 0; i-- {
		if r.items[i].CallID == id {
			return cloneCallInfo(r.items[i]), true
		}
	}
	return CallInfo{}, false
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
