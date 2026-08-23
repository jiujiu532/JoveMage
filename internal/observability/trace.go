package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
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

func IDsFromRequest(r *http.Request) (requestID, traceID string) {
	requestID = strings.TrimSpace(r.Header.Get(RequestIDHeader))
	if requestID == "" {
		requestID = NewID()
	}
	traceID = strings.TrimSpace(r.Header.Get(TraceIDHeader))
	if traceID == "" {
		traceID = requestID
	}
	return requestID, traceID
}

type CallInfo struct {
	CallID     string `json:"call_id"`
	TraceID    string `json:"trace_id"`
	RequestID  string `json:"request_id"`
	Endpoint   string `json:"endpoint"`
	Model      string `json:"model"`
	ChannelID  string `json:"channel_id,omitempty"`
	Operation  string `json:"operation,omitempty"`
	IdentityID string `json:"identity_id,omitempty"`
	Status     int    `json:"status,omitempty"`
	Error      string `json:"error,omitempty"`
}

type StartedCall struct {
	mu        sync.Mutex
	info      CallInfo
	completed bool
	done      func(CallInfo)
}

func (c *StartedCall) Info() CallInfo {
	if c == nil {
		return CallInfo{}
	}
	return c.info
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
	c.info.Status = status
	if err != nil {
		c.info.Error = RedactAuth(err.Error(), 1000)
	}
	if c.done != nil {
		c.done(c.info)
	}
}

type CallRecorder struct {
	mu    sync.Mutex
	items []CallInfo
}

func NewCallRecorder() *CallRecorder {
	return &CallRecorder{}
}

func (r *CallRecorder) Start(ctx context.Context, info CallInfo) (*StartedCall, context.Context) {
	if info.CallID == "" {
		info.CallID = NewID()
	}
	if info.TraceID == "" {
		info.TraceID = TraceIDFrom(ctx)
	}
	if info.RequestID == "" {
		info.RequestID = RequestIDFrom(ctx)
	}
	if info.TraceID == "" {
		info.TraceID = info.CallID
	}
	return &StartedCall{
		info: info,
		done: r.complete,
	}, ctx
}

func (r *CallRecorder) complete(info CallInfo) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, info)
	if len(r.items) > 1000 {
		r.items = append([]CallInfo(nil), r.items[len(r.items)-1000:]...)
	}
}

func (r *CallRecorder) Snapshot() []CallInfo {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]CallInfo, len(r.items))
	copy(out, r.items)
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
