package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

// Kind 区分纯 Go 标准库传输实现与离线测试 fake。
type Kind string

const (
	KindFake  Kind = "fake"
	KindGoTLS Kind = "go_tls"
)

var (
	// ErrProxyRequired 表示请求显式要求必须走代理出口，但未提供代理地址。
	ErrProxyRequired = errors.New("outbound proxy is required")
	// ErrProxyUnavailable 表示配置的出口代理语法非法、不可达、握手失败或鉴权被拒（严禁回退直连）。
	ErrProxyUnavailable = errors.New("outbound proxy is unavailable")
	// ErrInvalidTargetURL 表示上游目标 URL 缺失或协议非法。
	ErrInvalidTargetURL = errors.New("target URL is invalid")
	// ErrResponseTooLarge 表示非流式响应体超过允许的最大字节限制。
	ErrResponseTooLarge = errors.New("upstream response body exceeds limit")
	// ErrStreamChunkTooLarge 表示单帧流式 SSE 事件超过允许的最大字节限制。
	ErrStreamChunkTooLarge = errors.New("upstream stream chunk exceeds limit")
	// ErrTooManyRedirects 表示上游重定向次数超过安全上限。
	ErrTooManyRedirects = errors.New("too many redirects")
)

// StatusError 保留上游非 2xx HTTP 状态码、脱敏后的非敏感响应头与 Retry-After 等待时长，
// 供渠道层精确区分 401/403/429/5xx 与限流等待窗口，且在 Error() 输出时自动执行凭据脱敏。
type StatusError struct {
	Status     int
	Message    string
	Headers    map[string]string
	RetryAfter time.Duration
}

func (e *StatusError) Error() string {
	if e == nil {
		return ""
	}
	message := strings.TrimSpace(e.Message)
	if message == "" {
		return fmt.Sprintf("upstream status %d", e.Status)
	}
	return fmt.Sprintf("upstream status %d: %s", e.Status, sanitizeErrorText(message))
}

func (e *StatusError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Status
}

// RetryAfterDuration 返回上游指示的等待时长（优先使用已解析字段，必要时回退解析 Headers）。
func (e *StatusError) RetryAfterDuration() time.Duration {
	if e == nil {
		return 0
	}
	if e.RetryAfter > 0 {
		return e.RetryAfter
	}
	return parseRetryAfterFromHeaders(e.Headers, time.Now())
}

// RetryAfterSeconds 返回向上取整后的上游等待秒数（无有效值返回 0）。
func (e *StatusError) RetryAfterSeconds() int {
	return ceilSeconds(e.RetryAfterDuration())
}

// ProxyError 表示出口代理配置非法、连接/握手失败或代理返回 407/502。
// PreUpstream 为 true 表示请求在到达上游之前已在本地代理解析、拨号、CONNECT/SOCKS5 握手或 407 鉴权处失败（0 字节送达上游）；
// PreUpstream 为 false 表示代理隧道已建立或代理已尝试向上游转发，上游连接随后中断。
// 通过 errors.Is(err, ErrProxyUnavailable) 可统一判定代理相关错误。
type ProxyError struct {
	Op          string
	Status      int
	Reason      string
	PreUpstream bool
}

func (e *ProxyError) Error() string {
	if e == nil {
		return ""
	}
	op := strings.TrimSpace(e.Op)
	reason := sanitizeErrorText(e.Reason)
	switch {
	case e.Status > 0 && reason != "":
		return fmt.Sprintf("proxy error (%s status %d): %s", defaultOp(op), e.Status, reason)
	case e.Status > 0:
		return fmt.Sprintf("proxy error (%s status %d)", defaultOp(op), e.Status)
	case reason != "":
		return fmt.Sprintf("proxy error (%s): %s", defaultOp(op), reason)
	default:
		return fmt.Sprintf("proxy error (%s)", defaultOp(op))
	}
}

func (e *ProxyError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Status
}

func (e *ProxyError) Is(target error) bool {
	return target == ErrProxyUnavailable
}

func defaultOp(op string) string {
	if op == "" {
		return "egress"
	}
	return op
}

// BoolPtr 构造布尔指针，便于显式控制 Request.FollowRedirects。
func BoolPtr(v bool) *bool {
	return &v
}

// Request 是渠道无关的上游传输请求。
type Request struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
	Form    url.Values
	Proxy   string
	// RequireProxy 为 true 时强制要求经由非空且可用的 Proxy 出站，缺失或故障时严禁直连。
	RequireProxy bool
	// SkipSSLVerify 为 true 时对本次出站请求的 TLS 连接跳过服务端证书校验（支持运行期配置热更新）。
	SkipSSLVerify bool
	// FollowRedirects 为 nil 或 *true 时最多跟随 MaxRedirects（默认 5）次重定向并在跨域时剥离凭据；
	// 为 *false 时不自动跟随 30x 重定向，直接返回原始响应。
	FollowRedirects *bool
	// MaxRedirects 自定义最大重定向次数；<=0 时使用传输器默认值（5）。
	MaxRedirects int
	Timeout      time.Duration
	Stream       bool
}

// Response 是一次非流式或流式起始响应。
type Response struct {
	Status     int
	Headers    map[string]string
	Body       []byte
	Stream     Stream
	RetryAfter time.Duration
}

// RetryAfterDuration 返回上游响应头指示的等待时长（优先使用已解析字段，必要时回退解析 Headers）。
func (r Response) RetryAfterDuration() time.Duration {
	if r.RetryAfter > 0 {
		return r.RetryAfter
	}
	return parseRetryAfterFromHeaders(r.Headers, time.Now())
}

// RetryAfterSeconds 返回向上取整后的上游等待秒数（无有效值返回 0）。
func (r Response) RetryAfterSeconds() int {
	return ceilSeconds(r.RetryAfterDuration())
}

func (r Response) JSON(dest any) error {
	if len(bytes.TrimSpace(r.Body)) == 0 {
		return json.Unmarshal([]byte("{}"), dest)
	}
	return json.Unmarshal(r.Body, dest)
}

func (r Response) Text() string {
	return string(r.Body)
}

// Stream 是可取消的上游字节/SSE 流。Recv 返回一块 SSE data payload。
type Stream interface {
	Recv(ctx context.Context) (string, error)
	Close() error
}

// Transport 是统一纯 Go 上游传输端口。
type Transport interface {
	Kind() Kind
	Do(ctx context.Context, req Request) (Response, error)
	Stream(ctx context.Context, req Request) (Stream, error)
	Upload(ctx context.Context, req Request) (Response, error)
	Download(ctx context.Context, req Request) (Response, error)
}

type RoundTripFunc func(ctx context.Context, req Request) (Response, error)

func (f RoundTripFunc) Kind() Kind { return KindFake }

func (f RoundTripFunc) Do(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

func (f RoundTripFunc) Stream(ctx context.Context, req Request) (Stream, error) {
	req.Stream = true
	resp, err := f(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Stream != nil {
		return resp.Stream, nil
	}
	return NewSSEStream(string(resp.Body)), nil
}

func (f RoundTripFunc) Upload(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = "POST"
	}
	return f(ctx, req)
}

func (f RoundTripFunc) Download(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = "GET"
	}
	return f(ctx, req)
}

func JSONBody(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func HeaderGet(headers map[string]string, names ...string) string {
	if headers == nil {
		return ""
	}
	lookup := map[string]string{}
	for key, value := range headers {
		lookup[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	for _, name := range names {
		if value := lookup[strings.ToLower(strings.TrimSpace(name))]; value != "" {
			return value
		}
	}
	return ""
}

func ReadAll(r io.Reader) []byte {
	if r == nil {
		return nil
	}
	raw, _ := io.ReadAll(r)
	return raw
}

// maxRetryAfterDuration 限制单个 Retry-After 值的安全上限，防止恶意超大数值导致 int64 溢出。
const maxRetryAfterDuration = 365 * 24 * time.Hour

// ParseRetryAfter 解析 HTTP Retry-After 值（支持纯数字秒数与 RFC1123/RFC850/ANSIC HTTP-date）。
// 负数、零、NaN/Inf、已过期时间及非法格式均安全忽略并返回 (0, false)。
func ParseRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, false
	}
	if secs, err := strconv.ParseFloat(text, 64); err == nil {
		if math.IsNaN(secs) || math.IsInf(secs, 0) || secs <= 0 {
			return 0, false
		}
		maxSecs := maxRetryAfterDuration.Seconds()
		if secs >= maxSecs {
			return maxRetryAfterDuration, true
		}
		return time.Duration(secs * float64(time.Second)), true
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if parsed, err := http.ParseTime(text); err == nil {
		diff := parsed.UTC().Sub(now.UTC())
		if diff <= 0 {
			return 0, false
		}
		if diff > maxRetryAfterDuration {
			return maxRetryAfterDuration, true
		}
		return diff, true
	}
	return 0, false
}

func parseRetryAfterFromHeaders(headers map[string]string, now time.Time) time.Duration {
	if len(headers) == 0 {
		return 0
	}
	for _, name := range []string{"Retry-After", "X-RateLimit-Reset-After"} {
		if raw := HeaderGet(headers, name); raw != "" {
			if d, ok := ParseRetryAfter(raw, now); ok && d > 0 {
				return d
			}
		}
	}
	return 0
}

func parseRetryAfterHTTPHeader(h http.Header, now time.Time) time.Duration {
	if len(h) == 0 {
		return 0
	}
	for _, name := range []string{"Retry-After", "X-RateLimit-Reset-After"} {
		if raw := strings.TrimSpace(h.Get(name)); raw != "" {
			if d, ok := ParseRetryAfter(raw, now); ok && d > 0 {
				return d
			}
		}
	}
	return 0
}

func ceilSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	secs := d / time.Second
	if d%time.Second != 0 {
		secs++
	}
	return int(secs)
}

// sanitizeErrorText 同时执行代理 URL userinfo 屏蔽与通用鉴权敏感信息脱敏。
func sanitizeErrorText(raw string, extraSecrets ...string) string {
	masked := maskProxyCredentials(strings.TrimSpace(raw))
	for _, secret := range extraSecrets {
		s := strings.TrimSpace(secret)
		if s != "" {
			masked = strings.ReplaceAll(masked, s, "[REDACTED]")
		}
	}
	return observability.RedactAuth(masked, 300)
}
