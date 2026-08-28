package transport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	DefaultBridgeMaxBodyBytes     int64 = 16 << 20
	DefaultBridgeMaxChunkBytes          = 2 << 20
	DefaultBridgeMaxEnvelopeBytes int64 = 32 << 20
	bridgeTokenHeader                   = "X-JoveMage-Bridge-Token"
)

var (
	ErrBridgeEndpointRequired = errors.New("curl_cffi bridge endpoint is required")
	ErrBridgeInvalidEndpoint  = errors.New("curl_cffi bridge endpoint must use http or https")
	ErrBridgeRequestTooLarge  = errors.New("curl_cffi bridge request is too large")
	ErrBridgeEnvelopeTooLarge = errors.New("curl_cffi bridge response is too large")
	ErrBridgeChunkTooLarge    = errors.New("curl_cffi bridge stream chunk is too large")
	ErrBridgeInvalidTargetURL = errors.New("curl_cffi bridge target URL is invalid")
	ErrBridgeTargetNotAllowed = errors.New("curl_cffi bridge target is not allowed by allowlist")
	ErrBridgeTargetBlocked    = errors.New("curl_cffi bridge target is blocked")
	ErrBridgeInvalidProxy     = errors.New("curl_cffi bridge proxy is invalid")
	ErrBridgeProxyBlocked     = errors.New("curl_cffi bridge proxy target is blocked")
)

// StatusError 保留上游 HTTP 状态，使迁移期 bridge 不会把 429/401/5xx 压扁成
// 单一 503。非流式路径 HTTPBridge.Do 已通过 Response.Status 保留上游状态；
// 流式路径的 NDJSON header frame 也携带上游 status，这里用类型化错误把状态
// 传给渠道 Classify，从而区分额度耗尽（429）与暂时不可用（5xx）。
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	if e == nil {
		return ""
	}
	message := strings.TrimSpace(e.Message)
	if message == "" {
		return fmt.Sprintf("upstream status %d", e.Status)
	}
	return fmt.Sprintf("upstream status %d: %s", e.Status, observability.RedactAuth(message, 300))
}

func (e *StatusError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Status
}

// HTTPBridge 只负责调用独立的 curl_cffi helper，不包含任何渠道业务。
// Helper 的协议是本地/内网边界；上游 Authorization 仍放在 JSON request.headers 中，
// 不进入 Go 日志或错误文本。
type HTTPBridge struct {
	endpoint         string
	client           *http.Client
	maxBodyBytes     int64
	maxEnvelopeBytes int64
	maxChunkBytes    int
	authToken        string
	allowlist        map[string]struct{}
}

type HTTPBridgeOptions struct {
	Endpoint         string
	Client           *http.Client
	MaxBodyBytes     int64
	MaxEnvelopeBytes int64
	MaxChunkBytes    int
	AuthToken        string
	// AllowedTargets 是显式目标主机 allowlist（hostname，忽略端口与大小写）。
	// 为空时 bridge 使用默认拒绝规则（metadata/link-local/unspecified/multicast/loopback/私网 IP 字面量）。
	// 非空时仅允许匹配的主机，且 allowlist 内主机可显式放行 loopback/私网 fixture。
	AllowedTargets []string
}

func NewHTTPBridge(opts HTTPBridgeOptions) *HTTPBridge {
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultBridgeMaxBodyBytes
	}
	maxChunk := opts.MaxChunkBytes
	if maxChunk <= 0 {
		maxChunk = DefaultBridgeMaxChunkBytes
	}
	maxEnvelope := opts.MaxEnvelopeBytes
	if maxEnvelope <= 0 {
		maxEnvelope = DefaultBridgeMaxEnvelopeBytes
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{}
	}
	return &HTTPBridge{
		endpoint:         strings.TrimSpace(opts.Endpoint),
		client:           client,
		maxBodyBytes:     maxBody,
		maxEnvelopeBytes: maxEnvelope,
		maxChunkBytes:    maxChunk,
		authToken:        strings.TrimSpace(opts.AuthToken),
		allowlist:        buildAllowlist(opts.AllowedTargets),
	}
}

func (b *HTTPBridge) Kind() Kind { return KindCurlCFFI }

func (b *HTTPBridge) Do(ctx context.Context, req Request) (Response, error) {
	if err := b.validate(); err != nil {
		return Response{}, err
	}
	if err := b.validateTarget(req); err != nil {
		return Response{}, err
	}
	if int64(len(req.Body)) > b.maxBodyBytes {
		return Response{}, ErrBridgeRequestTooLarge
	}
	ctx, cancel := withRequestTimeout(ctx, req.Timeout)
	defer cancel()
	payload, err := json.Marshal(bridgeRequestFrom(req, false))
	if err != nil {
		return Response{}, fmt.Errorf("curl_cffi bridge request: %w", err)
	}
	httpReq, err := b.newHTTPRequest(ctx, payload)
	if err != nil {
		return Response{}, err
	}
	resp, err := b.client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, redactBridgeError(err)
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body, b.maxEnvelopeBytes)
	if err != nil {
		return Response{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, bridgeHTTPError(resp.StatusCode, raw)
	}
	var envelope bridgeResponse
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Response{}, fmt.Errorf("curl_cffi bridge response: invalid JSON")
	}
	if envelope.Error != "" {
		return Response{}, redactBridgeError(errors.New(envelope.Error))
	}
	body, err := decodeBody(envelope.BodyB64, b.maxBodyBytes)
	if err != nil {
		return Response{}, err
	}
	status := envelope.Status
	if status == 0 {
		status = http.StatusBadGateway
	}
	return Response{Status: status, Headers: envelope.Headers, Body: body}, nil
}

func (b *HTTPBridge) Stream(ctx context.Context, req Request) (Stream, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}
	if err := b.validateTarget(req); err != nil {
		return nil, err
	}
	if int64(len(req.Body)) > b.maxBodyBytes {
		return nil, ErrBridgeRequestTooLarge
	}
	ctx, cancel := withRequestTimeout(ctx, req.Timeout)
	payload, err := json.Marshal(bridgeRequestFrom(req, true))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("curl_cffi bridge request: %w", err)
	}
	httpReq, err := b.newHTTPRequest(ctx, payload)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := b.client.Do(httpReq)
	if err != nil {
		defer cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, redactBridgeError(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := readLimited(resp.Body, b.maxEnvelopeBytes)
		cancel()
		return nil, bridgeHTTPError(resp.StatusCode, raw)
	}
	stream := &bridgeStream{
		body:          resp.Body,
		cancel:        cancel,
		maxChunkBytes: b.maxChunkBytes,
		done:          make(chan struct{}),
	}
	stream.scanner = bufio.NewScanner(resp.Body)
	stream.scanner.Buffer(make([]byte, 64<<10), encodedFrameLimit(b.maxChunkBytes))
	if err := stream.readHeader(); err != nil {
		stream.Close()
		return nil, err
	}
	go stream.watchContext(ctx)
	return stream, nil
}

func (b *HTTPBridge) Upload(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = http.MethodPost
	}
	return b.Do(ctx, req)
}

func (b *HTTPBridge) Download(ctx context.Context, req Request) (Response, error) {
	if req.Method == "" {
		req.Method = http.MethodGet
	}
	return b.Do(ctx, req)
}

func (b *HTTPBridge) validate() error {
	if b == nil || strings.TrimSpace(b.endpoint) == "" {
		return ErrBridgeEndpointRequired
	}
	parsed, err := url.Parse(b.endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ErrBridgeInvalidEndpoint
	}
	return nil
}

// validateTarget 在请求发出前收紧本地安全边界：
//   - 目标必须是 http/https 且带 host；
//   - 显式 allowlist 非空时目标主机必须命中；
//   - 目标 IP 字面量默认拒绝 metadata/link-local/unspecified/multicast/loopback/私网，
//     allowlist 内主机可显式放行（本地 fixture）；
//   - 主机名不做 DNS 解析（无网络依赖），由 Python helper 再做一次同规则校验；
//   - proxy 仅做格式与危险地址校验（本地/私网 proxy 合法）。
func (b *HTTPBridge) validateTarget(req Request) error {
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		return ErrBridgeInvalidTargetURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return ErrBridgeInvalidTargetURL
	}
	host := normalizeHost(parsed.Hostname())
	allowed := false
	if len(b.allowlist) > 0 {
		_, allowed = b.allowlist[host]
		if !allowed {
			return fmt.Errorf("%w: %q", ErrBridgeTargetNotAllowed, host)
		}
	}
	if isBlockedTargetHost(host, allowed) {
		return fmt.Errorf("%w: %q", ErrBridgeTargetBlocked, host)
	}
	if err := validateBridgeProxy(req.Proxy); err != nil {
		return err
	}
	return nil
}

func buildAllowlist(entries []string) map[string]struct{} {
	out := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		host := normalizeHost(entry)
		if host != "" {
			out[host] = struct{}{}
		}
	}
	return out
}

// normalizeHost 归一化主机：小写、去尾点、剥离端口。IPv6 保持原样。
func normalizeHost(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.TrimSuffix(value, ".")
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	return value
}

// isBlockedTargetHost 判断目标主机是否在默认拒绝清单内。
// allowed=true 表示该主机被显式 allowlist 放行，可覆盖 loopback/私网字面量。
func isBlockedTargetHost(host string, allowed bool) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	switch host {
	case "metadata.google.internal", "metadata", "instance-data.ec2.internal":
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// 主机名：不在此处解析 DNS，由 helper 侧再做一次 IP 校验。
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsPrivate() {
		return !allowed
	}
	return false
}

// validateBridgeProxy 只校验 proxy 格式和危险地址；loopback/私网 proxy 是合法本地代理。
func validateBridgeProxy(proxy string) error {
	proxy = strings.TrimSpace(proxy)
	if proxy == "" {
		return nil
	}
	parsed, err := url.Parse(proxy)
	if err != nil || parsed.Host == "" {
		return ErrBridgeInvalidProxy
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h", "socks4", "socks4a":
	default:
		return ErrBridgeInvalidProxy
	}
	host := normalizeHost(parsed.Hostname())
	switch host {
	case "metadata.google.internal", "metadata", "instance-data.ec2.internal":
		return ErrBridgeProxyBlocked
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return ErrBridgeProxyBlocked
		}
	}
	return nil
}

func (b *HTTPBridge) newHTTPRequest(ctx context.Context, payload []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("curl_cffi bridge endpoint: invalid URL")
	}
	req.Header.Set("Content-Type", "application/json")
	if b.authToken != "" {
		req.Header.Set(bridgeTokenHeader, b.authToken)
	}
	return req, nil
}

type bridgeRequest struct {
	Method    string              `json:"method"`
	URL       string              `json:"url"`
	Headers   map[string]string   `json:"headers,omitempty"`
	BodyB64   string              `json:"body_b64,omitempty"`
	Form      map[string][]string `json:"form,omitempty"`
	Proxy     string              `json:"proxy,omitempty"`
	TimeoutMS int64               `json:"timeout_ms,omitempty"`
	Stream    bool                `json:"stream,omitempty"`
}

type bridgeResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	BodyB64 string            `json:"body_b64,omitempty"`
	Error   string            `json:"error,omitempty"`
}

type bridgeStreamFrame struct {
	Status   int               `json:"status,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	ChunkB64 string            `json:"chunk_b64,omitempty"`
	Done     bool              `json:"done,omitempty"`
	Error    string            `json:"error,omitempty"`
}

func bridgeRequestFrom(req Request, stream bool) bridgeRequest {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodPost
	}
	form := map[string][]string(nil)
	if req.Form != nil {
		form = make(map[string][]string, len(req.Form))
		for key, values := range req.Form {
			form[key] = append([]string(nil), values...)
		}
	}
	return bridgeRequest{
		Method:    method,
		URL:       req.URL,
		Headers:   cloneStringMap(req.Headers),
		BodyB64:   encodeBody(req.Body),
		Form:      form,
		Proxy:     req.Proxy,
		TimeoutMS: durationMS(req.Timeout),
		Stream:    stream || req.Stream,
	}
}

func (s *bridgeStream) readHeader() error {
	frame, err := s.readFrame()
	if err != nil {
		return err
	}
	if frame.Error != "" {
		return redactBridgeError(errors.New(frame.Error))
	}
	if frame.Status == 0 {
		return errors.New("curl_cffi bridge stream header missing status")
	}
	if frame.Status < 200 || frame.Status >= 300 {
		// 保留上游 HTTP 状态：429 额度耗尽 / 401 token 失效 / 5xx 暂时不可用
		// 需要由渠道 Classify 区分，不能压扁成通用 TemporaryError。
		return &StatusError{Status: frame.Status, Message: strings.TrimSpace(frame.Error)}
	}
	if frame.ChunkB64 != "" {
		s.pending = append(s.pending, frame.ChunkB64)
	}
	return nil
}

type bridgeStream struct {
	body          io.ReadCloser
	scanner       *bufio.Scanner
	cancel        context.CancelFunc
	maxChunkBytes int
	done          chan struct{}
	closeOnce     sync.Once
	pending       []string
}

func (s *bridgeStream) Recv(ctx context.Context) (string, error) {
	for {
		if ctx != nil {
			select {
			case <-ctx.Done():
				_ = s.Close()
				return "", ctx.Err()
			default:
			}
		}
		if len(s.pending) > 0 {
			encoded := s.pending[0]
			s.pending = s.pending[1:]
			return decodeChunk(encoded, s.maxChunkBytes)
		}
		frame, err := s.readFrame()
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", err
		}
		if frame.Error != "" {
			return "", redactBridgeError(errors.New(frame.Error))
		}
		if frame.Done {
			return "", io.EOF
		}
		if frame.ChunkB64 == "" {
			continue
		}
		return decodeChunk(frame.ChunkB64, s.maxChunkBytes)
	}
}

func (s *bridgeStream) readFrame() (bridgeStreamFrame, error) {
	for s.scanner.Scan() {
		line := bytes.TrimSpace(s.scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var frame bridgeStreamFrame
		if err := json.Unmarshal(line, &frame); err != nil {
			return bridgeStreamFrame{}, errors.New("curl_cffi bridge stream frame is invalid JSON")
		}
		return frame, nil
	}
	if err := s.scanner.Err(); err != nil {
		if strings.Contains(err.Error(), "token too long") {
			return bridgeStreamFrame{}, ErrBridgeChunkTooLarge
		}
		return bridgeStreamFrame{}, redactBridgeError(err)
	}
	return bridgeStreamFrame{Done: true}, nil
}

func (s *bridgeStream) watchContext(ctx context.Context) {
	select {
	case <-ctx.Done():
		_ = s.Close()
	case <-s.done:
	}
}

func (s *bridgeStream) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		close(s.done)
		if s.cancel != nil {
			s.cancel()
		}
		if s.body != nil {
			_ = s.body.Close()
		}
	})
	return nil
}

func encodeBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(body)
}

func decodeBody(encoded string, max int64) ([]byte, error) {
	if encoded == "" {
		return nil, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("curl_cffi bridge body is invalid base64")
	}
	if int64(len(decoded)) > max {
		return nil, ErrBridgeEnvelopeTooLarge
	}
	return decoded, nil
}

func decodeChunk(encoded string, max int) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("curl_cffi bridge chunk is invalid base64")
	}
	if len(decoded) > max {
		return "", ErrBridgeChunkTooLarge
	}
	return string(decoded), nil
}

func readLimited(reader io.Reader, max int64) ([]byte, error) {
	if max <= 0 {
		max = DefaultBridgeMaxBodyBytes
	}
	limited := io.LimitReader(reader, max+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, redactBridgeError(err)
	}
	if int64(len(body)) > max {
		return nil, ErrBridgeEnvelopeTooLarge
	}
	return body, nil
}

func bridgeHTTPError(status int, body []byte) error {
	message := fmt.Sprintf("curl_cffi bridge HTTP status %d", status)
	if len(body) > 0 {
		var envelope bridgeResponse
		if json.Unmarshal(body, &envelope) == nil && envelope.Error != "" {
			message += ": " + envelope.Error
		}
	}
	return redactBridgeError(errors.New(message))
}

func redactBridgeError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(observability.RedactAuth(err.Error(), 300))
}

func withRequestTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

func durationMS(value time.Duration) int64 {
	if value <= 0 {
		return 0
	}
	return value.Milliseconds()
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func encodedFrameLimit(maxChunkBytes int) int {
	if maxChunkBytes <= 0 {
		maxChunkBytes = DefaultBridgeMaxChunkBytes
	}
	// base64 最大约为原文的 4/3，再留 JSON 键和值的固定开销。
	return maxChunkBytes*4/3 + 8192
}

var _ Transport = (*HTTPBridge)(nil)
var _ Stream = (*bridgeStream)(nil)
