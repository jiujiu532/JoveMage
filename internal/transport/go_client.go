package transport

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxResponseBytes 是非流式响应体的默认最大读取字节数（64 MiB，覆盖多图 Base64/JSON 响应并防 OOM）。
	DefaultMaxResponseBytes int64 = 64 << 20
	// DefaultMaxStreamErrorBytes 是流式非 2xx 错误摘要的最大读取字节数（64 KiB）。
	DefaultMaxStreamErrorBytes int64 = 64 << 10
	// DefaultMaxChunkBytes 是单帧 SSE 事件块的最大字节数（32 MiB，覆盖大图 Base64 编码单帧并防 OOM）。
	DefaultMaxChunkBytes = 32 << 20
	// DefaultMaxRedirects 是默认允许的最大 30x 重定向次数。
	DefaultMaxRedirects = 5
	// DefaultDialTimeout 是连接上游或代理的默认拨号超时。
	DefaultDialTimeout = 15 * time.Second
	// DefaultTLSHandshakeTimeout 是 TLS 握手默认超时。
	DefaultTLSHandshakeTimeout = 15 * time.Second
	// DefaultIdleConnTimeout 是连接池空闲连接默认保留时间。
	DefaultIdleConnTimeout = 90 * time.Second
)

// proxyURLUserinfoPattern 匹配任意合法 URL scheme 下的 userinfo（含单字段 token@、token:@、:pass@ 与 user:pass@）。
var proxyURLUserinfoPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@`)

// GoTransportOptions 配置纯 Go 生产传输器。
type GoTransportOptions struct {
	MaxResponseBytes int64
	MaxChunkBytes    int
	MaxRedirects     int
	SkipSSLVerify    bool
	DialTimeout      time.Duration
	TLSConfig        *tls.Config
}

// GoTransport 是基于纯 Go 标准库实现的生产级上游传输器（零外部进程与桥接依赖）。
// 支持直连、HTTP/HTTPS 正向与 CONNECT 隧道代理、RFC 1928/1929 SOCKS5/SOCKS5H 代理，
// 按规范化出口隔离连接池，并在强制代理模式下严格禁止任何静默回退直连。
type GoTransport struct {
	maxResponseBytes int64
	maxChunkBytes    int
	maxRedirects     int
	skipSSLVerify    bool
	dialTimeout      time.Duration
	baseTLSConfig    *tls.Config

	mu         sync.Mutex
	transports map[string]*http.Transport
}

// NewGoTransport 创建纯 Go 传输器实例。
func NewGoTransport(opts ...GoTransportOptions) *GoTransport {
	var opt GoTransportOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	maxResp := opt.MaxResponseBytes
	if maxResp <= 0 {
		maxResp = DefaultMaxResponseBytes
	}
	maxChunk := opt.MaxChunkBytes
	if maxChunk <= 0 {
		maxChunk = DefaultMaxChunkBytes
	}
	maxRedir := opt.MaxRedirects
	if maxRedir <= 0 {
		maxRedir = DefaultMaxRedirects
	}
	dialTimeout := opt.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = DefaultDialTimeout
	}
	var tlsCfg *tls.Config
	if opt.TLSConfig != nil {
		tlsCfg = opt.TLSConfig.Clone()
	}
	return &GoTransport{
		maxResponseBytes: maxResp,
		maxChunkBytes:    maxChunk,
		maxRedirects:     maxRedir,
		skipSSLVerify:    opt.SkipSSLVerify,
		dialTimeout:      dialTimeout,
		baseTLSConfig:    tlsCfg,
		transports:       make(map[string]*http.Transport),
	}
}

func (g *GoTransport) Kind() Kind { return KindGoTLS }

// Close 释放所有缓存的空闲 HTTP/代理连接池。
func (g *GoTransport) Close() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	cached := g.transports
	g.transports = make(map[string]*http.Transport)
	g.mu.Unlock()
	for _, tr := range cached {
		if tr != nil {
			tr.CloseIdleConnections()
		}
	}
	return nil
}

// CloseIdleConnections 与 Close 等价，供连接池回收调用。
func (g *GoTransport) CloseIdleConnections() {
	_ = g.Close()
}

func (g *GoTransport) Do(ctx context.Context, req Request) (Response, error) {
	if g == nil {
		g = NewGoTransport()
	}
	reqCtx, cancel := withOptionalTimeout(ctx, req.Timeout)
	defer cancel()

	spec, err := parseEgressProxy(req.Proxy, req.RequireProxy)
	if err != nil {
		return Response{}, err
	}
	reqSecrets := collectRequestSecrets(req, spec)
	httpReq, err := buildHTTPRequest(reqCtx, req)
	if err != nil {
		return Response{}, err
	}
	client, err := g.clientFor(spec, req)
	if err != nil {
		return Response{}, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return Response{}, classifyRoundTripError(reqCtx, err, spec, reqSecrets)
	}
	defer resp.Body.Close()

	if spec.hasProxy && (resp.StatusCode == http.StatusProxyAuthRequired || resp.StatusCode == http.StatusBadGateway) {
		raw, _ := readBodyLimited(resp.Body, DefaultMaxStreamErrorBytes, reqSecrets...)
		reason := sanitizeErrorText(string(raw), reqSecrets...)
		return Response{}, &ProxyError{
			Op:          "proxy_http",
			Status:      resp.StatusCode,
			Reason:      reason,
			PreUpstream: isPreUpstreamProxyHTTPResponse(resp.StatusCode, reason),
		}
	}

	body, err := readBodyLimited(resp.Body, g.maxResponseBytes, reqSecrets...)
	if err != nil {
		if reqCtx.Err() != nil {
			return Response{}, reqCtx.Err()
		}
		return Response{}, err
	}
	return Response{
		Status:     resp.StatusCode,
		Headers:    flattenHeaders(resp.Header),
		Body:       body,
		RetryAfter: parseRetryAfterHTTPHeader(resp.Header, time.Now()),
	}, nil
}

func (g *GoTransport) Stream(ctx context.Context, req Request) (Stream, error) {
	if g == nil {
		g = NewGoTransport()
	}
	req.Stream = true
	spec, err := parseEgressProxy(req.Proxy, req.RequireProxy)
	if err != nil {
		return nil, err
	}
	reqSecrets := collectRequestSecrets(req, spec)
	reqCtx, cancel := withOptionalTimeout(ctx, req.Timeout)
	httpReq, err := buildHTTPRequest(reqCtx, req)
	if err != nil {
		cancel()
		return nil, err
	}
	if httpReq.Header.Get("Accept") == "" {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	client, err := g.clientFor(spec, req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		defer cancel()
		return nil, classifyRoundTripError(reqCtx, err, spec, reqSecrets)
	}

	if spec.hasProxy && (resp.StatusCode == http.StatusProxyAuthRequired || resp.StatusCode == http.StatusBadGateway) {
		raw, _ := readBodyLimited(resp.Body, DefaultMaxStreamErrorBytes, reqSecrets...)
		_ = resp.Body.Close()
		cancel()
		reason := sanitizeErrorText(string(raw), reqSecrets...)
		return nil, &ProxyError{
			Op:          "proxy_http",
			Status:      resp.StatusCode,
			Reason:      reason,
			PreUpstream: isPreUpstreamProxyHTTPResponse(resp.StatusCode, reason),
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := readBodyLimited(resp.Body, DefaultMaxStreamErrorBytes, reqSecrets...)
		_ = resp.Body.Close()
		cancel()
		return nil, &StatusError{
			Status:     resp.StatusCode,
			Message:    sanitizeErrorText(string(raw), reqSecrets...),
			Headers:    flattenSafeErrorHeaders(resp.Header),
			RetryAfter: parseRetryAfterHTTPHeader(resp.Header, time.Now()),
		}
	}

	stream := newGoSSEStream(reqCtx, resp.Body, cancel, g.maxChunkBytes, reqSecrets)
	return stream, nil
}

func (g *GoTransport) Upload(ctx context.Context, req Request) (Response, error) {
	if strings.TrimSpace(req.Method) == "" {
		req.Method = http.MethodPost
	}
	return g.Do(ctx, req)
}

func (g *GoTransport) Download(ctx context.Context, req Request) (Response, error) {
	if strings.TrimSpace(req.Method) == "" {
		req.Method = http.MethodGet
	}
	return g.Do(ctx, req)
}

type egressProxySpec struct {
	hasProxy  bool
	cacheKey  string
	parsed    *url.URL
	scheme    string
	hostPort  string
	remoteDNS bool
	secrets   []string
}

func extractRawProxySecrets(candidates ...string) []string {
	var secrets []string
	for _, c := range candidates {
		text := strings.TrimSpace(c)
		if text == "" {
			continue
		}
		if sub := proxyURLUserinfoPattern.FindStringSubmatch(text); len(sub) >= 3 {
			rawUserinfo := strings.TrimSpace(sub[2])
			if rawUserinfo != "" {
				secrets = appendUniqueSecret(secrets, rawUserinfo)
				for _, part := range strings.SplitN(rawUserinfo, ":", 2) {
					if decoded, err := url.QueryUnescape(part); err == nil && strings.TrimSpace(decoded) != "" {
						secrets = appendUniqueSecret(secrets, decoded)
					}
					if strings.TrimSpace(part) != "" {
						secrets = appendUniqueSecret(secrets, part)
					}
				}
			}
		}
	}
	return secrets
}

func appendUniqueSecret(list []string, candidate string) []string {
	s := strings.TrimSpace(candidate)
	if s == "" {
		return list
	}
	for _, existing := range list {
		if existing == s {
			return list
		}
	}
	return append(list, s)
}

// collectRequestSecrets 提取本次请求在代理、Headers 与 Form 中携带的敏感凭据原值，
// 防止上游错误体以非标准裸格式回显凭据时漏脱敏。
func collectRequestSecrets(req Request, spec egressProxySpec) []string {
	secrets := append([]string(nil), spec.secrets...)

	for rawKey, rawVal := range req.Headers {
		val := strings.TrimSpace(rawVal)
		if val == "" {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(rawKey))
		if !isSensitiveHeaderName(lk) {
			continue
		}
		secrets = appendUniqueSecret(secrets, val)

		// 提取 Authorization: Bearer/Basic/Token <secret> 的裸 token 部分
		for _, prefix := range []string{"bearer ", "basic ", "token "} {
			if len(val) > len(prefix) && strings.EqualFold(val[:len(prefix)], prefix) {
				bare := strings.TrimSpace(val[len(prefix):])
				if bare != "" {
					secrets = appendUniqueSecret(secrets, bare)
				}
			}
		}

		// 提取 Cookie 中的单个键值，防止上游只回显某个 session 值
		if lk == "cookie" || strings.Contains(lk, "cookie") {
			for _, pair := range strings.Split(val, ";") {
				pair = strings.TrimSpace(pair)
				if pair == "" {
					continue
				}
				if _, cookieVal, ok := strings.Cut(pair, "="); ok {
					cv := strings.TrimSpace(cookieVal)
					if len(cv) >= 4 {
						secrets = appendUniqueSecret(secrets, cv)
					}
				} else if len(pair) >= 4 {
					secrets = appendUniqueSecret(secrets, pair)
				}
			}
		}
	}

	for rawKey, values := range req.Form {
		lk := strings.ToLower(strings.TrimSpace(rawKey))
		if !isSensitiveFormField(lk) {
			continue
		}
		for _, v := range values {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				secrets = appendUniqueSecret(secrets, trimmed)
			}
		}
	}

	return secrets
}

func isSensitiveHeaderName(lowerKey string) bool {
	switch lowerKey {
	case "authorization", "proxy-authorization", "cookie", "set-cookie",
		"x-api-key", "api-key", "apikey", "x-session-token", "session-token",
		"x-auth-token", "x-access-token", "x-refresh-token", "x-csrf-token",
		"cf-clearance":
		return true
	}
	if strings.HasPrefix(lowerKey, "x-auth-") || strings.HasPrefix(lowerKey, "openai-sentinel-") {
		return true
	}
	for _, token := range []string{
		"secret", "password", "cookie", "bearer", "passphrase",
		"session_token", "session-token", "access_token", "access-token",
		"refresh_token", "refresh-token", "api_key", "api-key", "apikey",
		"auth-token", "auth_token", "clearance",
	} {
		if strings.Contains(lowerKey, token) {
			return true
		}
	}
	return false
}

func isSensitiveFormField(lowerKey string) bool {
	switch lowerKey {
	case "refresh_token", "access_token", "id_token", "client_secret",
		"password", "token", "session_token", "api_key", "apikey",
		"secret", "code", "code_verifier", "passphrase", "cookie":
		return true
	}
	for _, token := range []string{"token", "secret", "password", "cookie", "apikey", "api_key", "api-key", "passphrase"} {
		if strings.Contains(lowerKey, token) {
			return true
		}
	}
	return false
}

func parseEgressProxy(rawProxy string, requireProxy bool) (egressProxySpec, error) {
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" {
		if requireProxy {
			return egressProxySpec{}, ErrProxyRequired
		}
		return egressProxySpec{hasProxy: false, cacheKey: "direct"}, nil
	}

	normalized := normalizeTransportProxyURL(trimmed)
	rawSecrets := extractRawProxySecrets(trimmed, normalized)

	parsed, err := url.Parse(normalized)
	if err != nil || parsed == nil || strings.TrimSpace(parsed.Host) == "" {
		return egressProxySpec{}, &ProxyError{
			Op:          "parse_proxy",
			Reason:      sanitizeErrorText("invalid proxy address", rawSecrets...),
			PreUpstream: true,
		}
	}

	if parsed.User != nil {
		if u := parsed.User.Username(); u != "" {
			rawSecrets = appendUniqueSecret(rawSecrets, u)
		}
		if p, ok := parsed.User.Password(); ok && p != "" {
			rawSecrets = appendUniqueSecret(rawSecrets, p)
		}
	}

	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return egressProxySpec{}, &ProxyError{
			Op:          "parse_proxy",
			Reason:      sanitizeErrorText(fmt.Sprintf("unsupported proxy scheme %q", scheme), rawSecrets...),
			PreUpstream: true,
		}
	}

	host := strings.TrimSpace(parsed.Hostname())
	if host == "" {
		return egressProxySpec{}, &ProxyError{
			Op:          "parse_proxy",
			Reason:      "proxy host is empty",
			PreUpstream: true,
		}
	}
	portStr := parsed.Port()
	if portStr != "" {
		portNum, convErr := strconv.Atoi(portStr)
		if convErr != nil || portNum < 1 || portNum > 65535 {
			return egressProxySpec{}, &ProxyError{
				Op:          "parse_proxy",
				Reason:      "invalid proxy port",
				PreUpstream: true,
			}
		}
	} else {
		switch scheme {
		case "socks5", "socks5h":
			portStr = "1080"
		case "https":
			portStr = "443"
		default:
			portStr = "8080"
		}
	}

	return egressProxySpec{
		hasProxy:  true,
		cacheKey:  "proxy:" + parsed.String(),
		parsed:    parsed,
		scheme:    scheme,
		hostPort:  net.JoinHostPort(host, portStr),
		remoteDNS: scheme == "socks5h",
		secrets:   rawSecrets,
	}, nil
}

func (g *GoTransport) clientFor(spec egressProxySpec, req Request) (*http.Client, error) {
	tr, err := g.transportFor(spec, req.SkipSSLVerify)
	if err != nil {
		return nil, err
	}
	follow := true
	if req.FollowRedirects != nil {
		follow = *req.FollowRedirects
	}
	maxRedir := g.maxRedirects
	if req.MaxRedirects > 0 {
		maxRedir = req.MaxRedirects
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if !follow {
				return http.ErrUseLastResponse
			}
			if len(via) > maxRedir {
				return ErrTooManyRedirects
			}
			if next.URL == nil || next.URL.Host == "" || (next.URL.Scheme != "http" && next.URL.Scheme != "https") {
				return ErrInvalidTargetURL
			}
			if redirectChainCrossedOrigin(via, next.URL) {
				stripSensitiveRedirectHeaders(next.Header)
			}
			return nil
		},
	}, nil
}

// redirectChainCrossedOrigin 报告重定向链路中是否曾发生过任意跨源跳转（含 A -> B -> A 回跳）。
func redirectChainCrossedOrigin(via []*http.Request, next *url.URL) bool {
	for _, prev := range via {
		if prev == nil || !sameOriginURL(prev.URL, next) {
			return true
		}
	}
	return false
}

// stripSensitiveRedirectHeaders 在跨源重定向时彻底剥离所有鉴权、会话、账号与反爬令牌请求头。
func stripSensitiveRedirectHeaders(h http.Header) {
	if h == nil {
		return
	}
	for _, exact := range []string{
		"Authorization", "Cookie", "Proxy-Authorization",
		"X-API-Key", "Api-Key", "Apikey",
		"X-Session-Token", "Session-Token",
		"ChatGPT-Account-Id",
		"X-Auth-Token", "X-Access-Token", "X-Refresh-Token",
	} {
		h.Del(exact)
	}
	for key := range h {
		lk := strings.ToLower(strings.TrimSpace(key))
		if strings.HasPrefix(lk, "openai-sentinel-") ||
			strings.HasPrefix(lk, "x-auth-") ||
			isSensitiveHeaderName(lk) {
			h.Del(key)
		}
	}
}

func (g *GoTransport) transportFor(spec egressProxySpec, reqSkipSSLVerify bool) (*http.Transport, error) {
	skipVerify := g.skipSSLVerify || reqSkipSSLVerify
	cacheKey := spec.cacheKey
	if skipVerify {
		cacheKey += ":skipssl"
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if g.transports == nil {
		g.transports = make(map[string]*http.Transport)
	}
	if existing, ok := g.transports[cacheKey]; ok && existing != nil {
		return existing, nil
	}

	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: skipVerify,
	}
	if g.baseTLSConfig != nil {
		tlsCfg = g.baseTLSConfig.Clone()
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
		if skipVerify {
			tlsCfg.InsecureSkipVerify = true
		}
	}

	dialer := &net.Dialer{
		Timeout:   g.dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       tlsCfg,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       DefaultIdleConnTimeout,
		TLSHandshakeTimeout:   DefaultTLSHandshakeTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}

	if spec.hasProxy {
		switch spec.scheme {
		case "http", "https":
			proxyCopy := *spec.parsed
			tr.Proxy = http.ProxyURL(&proxyCopy)
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, dialErr := dialer.DialContext(ctx, network, addr)
				if dialErr != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, &ProxyError{
						Op:          "proxy_dial",
						Reason:      dialErr.Error(),
						PreUpstream: true,
					}
				}
				return conn, nil
			}
			tr.OnProxyConnectResponse = func(ctx context.Context, _ *url.URL, _ *http.Request, connectRes *http.Response) error {
				if connectRes != nil && connectRes.StatusCode != http.StatusOK {
					return &ProxyError{
						Op:          "proxy_connect",
						Status:      connectRes.StatusCode,
						Reason:      connectRes.Status,
						PreUpstream: true,
					}
				}
				return nil
			}
		case "socks5", "socks5h":
			var userinfo *url.Userinfo
			if spec.parsed.User != nil {
				userinfo = spec.parsed.User
			}
			proxyAddr := spec.hostPort
			remoteDNS := spec.remoteDNS
			dialTimeout := g.dialTimeout
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialSOCKS5(ctx, network, proxyAddr, addr, userinfo, remoteDNS, dialTimeout)
			}
		default:
			return nil, &ProxyError{Op: "parse_proxy", Reason: "unsupported proxy scheme", PreUpstream: true}
		}
	}

	g.transports[cacheKey] = tr
	return tr, nil
}

func buildHTTPRequest(ctx context.Context, req Request) (*http.Request, error) {
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		return nil, ErrInvalidTargetURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed == nil || strings.TrimSpace(parsed.Host) == "" {
		return nil, ErrInvalidTargetURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, ErrInvalidTargetURL
	}

	bodyBytes := req.Body
	hasForm := false
	if len(bodyBytes) == 0 && len(req.Form) > 0 {
		bodyBytes = []byte(req.Form.Encode())
		hasForm = true
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		if len(bodyBytes) > 0 || req.Stream {
			method = http.MethodPost
		} else {
			method = http.MethodGet
		}
	}

	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, parsed.String(), bodyReader)
	if err != nil {
		return nil, ErrInvalidTargetURL
	}
	for k, v := range req.Headers {
		key := strings.TrimSpace(k)
		if key != "" {
			httpReq.Header.Set(key, v)
		}
	}
	if hasForm && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return httpReq, nil
}

func classifyRoundTripError(ctx context.Context, err error, spec egressProxySpec, secrets []string) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	var proxyErr *ProxyError
	if errors.As(err, &proxyErr) {
		return &ProxyError{
			Op:          proxyErr.Op,
			Status:      proxyErr.Status,
			Reason:      sanitizeErrorText(proxyErr.Reason, secrets...),
			PreUpstream: proxyErr.PreUpstream,
		}
	}
	if errors.Is(err, ErrTooManyRedirects) {
		return fmt.Errorf("%w", ErrTooManyRedirects)
	}
	if errors.Is(err, ErrInvalidTargetURL) {
		return ErrInvalidTargetURL
	}
	cleaned := sanitizeErrorText(err.Error(), secrets...)
	if spec.hasProxy {
		status := extractProxyStatusFromError(cleaned)
		return &ProxyError{
			Op:          "round_trip",
			Status:      status,
			Reason:      cleaned,
			PreUpstream: status == http.StatusProxyAuthRequired || strings.Contains(strings.ToLower(cleaned), "proxyconnect tcp:"),
		}
	}
	return errors.New(cleaned)
}

func isPreUpstreamProxyHTTPResponse(status int, reason string) bool {
	if status == http.StatusProxyAuthRequired {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(reason))
	// 明文 HTTP 正向代理自身离线/拒绝服务时明确尚未转发至上游；若为转发后上游掐断（如 upstream unreachable）则不能视作未出站。
	return strings.Contains(lower, "mock proxy unavailable") || strings.Contains(lower, "proxy refused")
}

func extractProxyStatusFromError(msg string) int {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "proxy authentication required") || strings.Contains(lower, "407"):
		return http.StatusProxyAuthRequired
	case strings.Contains(lower, "bad gateway") || strings.Contains(lower, "502"):
		return http.StatusBadGateway
	default:
		return 0
	}
}

func readBodyLimited(r io.Reader, maxBytes int64, secrets ...string) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxResponseBytes
	}
	limited := io.LimitReader(r, maxBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New(sanitizeErrorText(err.Error(), secrets...))
	}
	if int64(len(raw)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return raw, nil
}

func flattenHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vv := range h {
		if len(vv) == 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "set-cookie") && len(vv) > 1 {
			// 保留全部 Set-Cookie 头，防止 Cloudflare __cf_bm 等前置 cookie 挤掉业务会话令牌。
			out[k] = strings.Join(vv, ", ")
			continue
		}
		out[k] = vv[0]
	}
	return out
}

// flattenSafeErrorHeaders 提取非敏感响应头用于错误分类（如 Retry-After、CF-Mitigated），
// 自动过滤 Cookie/Set-Cookie/Authorization 等敏感头防止凭据随错误对象泄露。
func flattenSafeErrorHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vv := range h {
		if len(vv) == 0 {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		if isSensitiveHeaderName(lk) {
			continue
		}
		out[k] = vv[0]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sameOriginURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	return strings.EqualFold(canonicalHostPort(a), canonicalHostPort(b))
}

func canonicalHostPort(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func withOptionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

func normalizeTransportProxyURL(raw string) string {
	candidate := strings.TrimSpace(raw)
	if candidate == "" {
		return ""
	}
	if !strings.Contains(candidate, "://") {
		candidate = colonProxyFormatToURL(candidate)
	}
	lower := strings.ToLower(candidate)
	if strings.HasPrefix(lower, "socks://") {
		return "socks5h://" + candidate[len("socks://"):]
	}
	return candidate
}

func colonProxyFormatToURL(raw string) string {
	parts := strings.SplitN(raw, ":", 4)
	if len(parts) == 4 {
		if _, err := strconv.Atoi(parts[1]); err == nil && strings.TrimSpace(parts[0]) != "" {
			user := url.UserPassword(parts[2], parts[3])
			return "http://" + user.String() + "@" + parts[0] + ":" + parts[1]
		}
	}
	if len(parts) == 2 {
		if _, err := strconv.Atoi(parts[1]); err == nil && strings.TrimSpace(parts[0]) != "" {
			return "http://" + raw
		}
	}
	return raw
}

func maskProxyCredentials(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	if masked := proxyURLUserinfoPattern.ReplaceAllString(text, "${1}[REDACTED]@"); masked != text {
		return masked
	}
	if !strings.Contains(text, "://") {
		if normalized := colonProxyFormatToURL(text); normalized != text {
			if masked := proxyURLUserinfoPattern.ReplaceAllString(normalized, "${1}[REDACTED]@"); masked != normalized {
				return masked
			}
		}
	}
	return text
}

// ---------------------------------------------------------------------------
// 纯标准库 SOCKS5 / SOCKS5H (RFC 1928 + RFC 1929) 拨号器
// ---------------------------------------------------------------------------

func dialSOCKS5(ctx context.Context, network, proxyAddr, targetAddr string, auth *url.Userinfo, remoteDNS bool, dialTimeout time.Duration) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6", "":
	default:
		return nil, &ProxyError{Op: "socks5_dial", Reason: "unsupported network " + network, PreUpstream: true}
	}

	targetHost, targetPortStr, err := net.SplitHostPort(targetAddr)
	if err != nil || strings.TrimSpace(targetHost) == "" {
		return nil, &ProxyError{Op: "socks5_target", Reason: "invalid target host:port", PreUpstream: true}
	}
	targetPort, err := strconv.Atoi(targetPortStr)
	if err != nil || targetPort < 1 || targetPort > 65535 {
		return nil, &ProxyError{Op: "socks5_target", Reason: "invalid target port", PreUpstream: true}
	}

	resolvedIP := net.ParseIP(targetHost)
	if resolvedIP == nil && !remoteDNS {
		ips, lookupErr := net.DefaultResolver.LookupIPAddr(ctx, targetHost)
		if lookupErr != nil || len(ips) == 0 {
			return nil, &ProxyError{Op: "socks5_dns", Reason: "failed to resolve target host", PreUpstream: true}
		}
		resolvedIP = ips[0].IP
	}

	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, &ProxyError{Op: "socks5_connect", Reason: err.Error(), PreUpstream: true}
	}

	handshakeDone := make(chan struct{})
	defer close(handshakeDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-handshakeDone:
		}
	}()

	deadline := time.Now().Add(dialTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	if err := socks5Handshake(conn, targetHost, resolvedIP, uint16(targetPort), auth); err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var pe *ProxyError
		if errors.As(err, &pe) && pe != nil {
			pe.PreUpstream = true
		}
		return nil, err
	}

	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func socks5Handshake(conn net.Conn, targetHost string, resolvedIP net.IP, targetPort uint16, auth *url.Userinfo) error {
	var greet []byte
	if auth != nil {
		greet = []byte{0x05, 0x02, 0x00, 0x02}
	} else {
		greet = []byte{0x05, 0x01, 0x00}
	}
	if _, err := conn.Write(greet); err != nil {
		return &ProxyError{Op: "socks5_greet", Reason: err.Error()}
	}

	var methodReply [2]byte
	if _, err := io.ReadFull(conn, methodReply[:]); err != nil {
		return &ProxyError{Op: "socks5_greet", Reason: err.Error()}
	}
	if methodReply[0] != 0x05 {
		return &ProxyError{Op: "socks5_greet", Reason: "unexpected SOCKS version"}
	}
	switch methodReply[1] {
	case 0x00:
	case 0x02:
		if auth == nil {
			return &ProxyError{Op: "socks5_auth", Status: http.StatusProxyAuthRequired, Reason: "proxy authentication required"}
		}
		username := auth.Username()
		password, _ := auth.Password()
		if len(username) > 255 || len(password) > 255 {
			return &ProxyError{Op: "socks5_auth", Reason: "proxy credentials exceed maximum length"}
		}
		authReq := make([]byte, 0, 3+len(username)+len(password))
		authReq = append(authReq, 0x01, byte(len(username)))
		authReq = append(authReq, username...)
		authReq = append(authReq, byte(len(password)))
		authReq = append(authReq, password...)
		if _, err := conn.Write(authReq); err != nil {
			return &ProxyError{Op: "socks5_auth", Reason: err.Error()}
		}
		var authReply [2]byte
		if _, err := io.ReadFull(conn, authReply[:]); err != nil {
			return &ProxyError{Op: "socks5_auth", Reason: err.Error()}
		}
		if authReply[0] != 0x01 || authReply[1] != 0x00 {
			return &ProxyError{Op: "socks5_auth", Status: http.StatusProxyAuthRequired, Reason: "proxy authentication rejected"}
		}
	case 0xFF:
		return &ProxyError{Op: "socks5_auth", Status: http.StatusProxyAuthRequired, Reason: "no acceptable SOCKS5 authentication method"}
	default:
		return &ProxyError{Op: "socks5_auth", Reason: "unsupported SOCKS5 authentication method"}
	}

	reqBuf := make([]byte, 0, 7+len(targetHost))
	reqBuf = append(reqBuf, 0x05, 0x01, 0x00)
	if ip4 := resolvedIP.To4(); ip4 != nil {
		reqBuf = append(reqBuf, 0x01)
		reqBuf = append(reqBuf, ip4...)
	} else if resolvedIP != nil {
		ip6 := resolvedIP.To16()
		reqBuf = append(reqBuf, 0x04)
		reqBuf = append(reqBuf, ip6...)
	} else {
		if len(targetHost) == 0 || len(targetHost) > 255 {
			return &ProxyError{Op: "socks5_connect", Reason: "invalid domain length"}
		}
		reqBuf = append(reqBuf, 0x03, byte(len(targetHost)))
		reqBuf = append(reqBuf, targetHost...)
	}
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], targetPort)
	reqBuf = append(reqBuf, portBytes[:]...)

	if _, err := conn.Write(reqBuf); err != nil {
		return &ProxyError{Op: "socks5_connect", Reason: err.Error()}
	}

	var head [4]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return &ProxyError{Op: "socks5_connect", Reason: err.Error()}
	}
	if head[0] != 0x05 {
		return &ProxyError{Op: "socks5_connect", Reason: "invalid SOCKS5 reply version"}
	}
	if head[1] != 0x00 {
		return &ProxyError{
			Op:     "socks5_connect",
			Status: http.StatusBadGateway,
			Reason: fmt.Sprintf("SOCKS5 connect rejected (code %d)", head[1]),
		}
	}

	var discardLen int
	switch head[3] {
	case 0x01:
		discardLen = 4 + 2
	case 0x04:
		discardLen = 16 + 2
	case 0x03:
		var domLen [1]byte
		if _, err := io.ReadFull(conn, domLen[:]); err != nil {
			return &ProxyError{Op: "socks5_connect", Reason: err.Error()}
		}
		discardLen = int(domLen[0]) + 2
	default:
		return &ProxyError{Op: "socks5_connect", Reason: "unknown SOCKS5 address type"}
	}
	if _, err := io.CopyN(io.Discard, conn, int64(discardLen)); err != nil {
		return &ProxyError{Op: "socks5_connect", Reason: err.Error()}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 实时逐帧 SSE 读取器（通过 reqCtx 取消安全打断阻塞读，互斥串行关闭 body 零数据竞争）
// ---------------------------------------------------------------------------

type goSSEStream struct {
	reqCtx        context.Context
	cancel        context.CancelFunc
	maxChunkBytes int
	secrets       []string
	done          chan struct{}
	interruptOnce sync.Once

	mu            sync.Mutex
	body          io.ReadCloser
	reader        *bufio.Reader
	bodyCloseOnce sync.Once
	eof           bool
}

func newGoSSEStream(reqCtx context.Context, body io.ReadCloser, cancel context.CancelFunc, maxChunkBytes int, secrets []string) *goSSEStream {
	if maxChunkBytes <= 0 {
		maxChunkBytes = DefaultMaxChunkBytes
	}
	s := &goSSEStream{
		reqCtx:        reqCtx,
		cancel:        cancel,
		maxChunkBytes: maxChunkBytes,
		secrets:       append([]string(nil), secrets...),
		done:          make(chan struct{}),
		body:          body,
		reader:        bufio.NewReaderSize(body, 32<<10),
	}
	go func() {
		select {
		case <-reqCtx.Done():
			s.interrupt()
		case <-s.done:
		}
	}()
	return s
}

// interrupt 并发安全地触发请求 context 取消与监听协程退出信号，
// 由 net/http 底层传输安全中断正在阻塞的 Read，避免并发调用 body.Close 产生数据竞争。
func (s *goSSEStream) interrupt() {
	if s == nil {
		return
	}
	s.interruptOnce.Do(func() {
		close(s.done)
		if s.cancel != nil {
			s.cancel()
		}
	})
}

// shutdownLocked 在已持有 s.mu 的前提下完成信号停止与底层 body 释放。
func (s *goSSEStream) shutdownLocked() {
	s.interrupt()
	s.bodyCloseOnce.Do(func() {
		if s.body != nil {
			_ = s.body.Close()
		}
	})
}

func (s *goSSEStream) Recv(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		_ = s.Close()
		return "", err
	}

	var stopCallWatch chan struct{}
	if ctx.Done() != nil && (s.reqCtx == nil || ctx.Done() != s.reqCtx.Done()) {
		stopCallWatch = make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				s.interrupt()
			case <-s.done:
			case <-stopCallWatch:
			}
		}()
		defer close(stopCallWatch)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.eof {
		s.shutdownLocked()
		return "", io.EOF
	}
	if s.reqCtx != nil {
		if err := s.reqCtx.Err(); err != nil {
			s.eof = true
			s.shutdownLocked()
			return "", err
		}
	}

	var dataLines []string
	accumulatedBytes := 0

	for {
		line, isEOF, err := s.readLineLimitedLocked(s.maxChunkBytes - accumulatedBytes)
		if err != nil {
			// 在 shutdownLocked() 主动取消 reqCtx 之前先采样上下文状态，
			// 避免把 ErrStreamChunkTooLarge 或底层流错误误吞成 context.Canceled。
			var reqCtxErr error
			if s.reqCtx != nil {
				reqCtxErr = s.reqCtx.Err()
			}
			s.eof = true
			s.shutdownLocked()
			if errors.Is(err, ErrStreamChunkTooLarge) {
				return "", ErrStreamChunkTooLarge
			}
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if reqCtxErr != nil {
				return "", reqCtxErr
			}
			return "", errors.New(sanitizeErrorText(err.Error(), s.secrets...))
		}

		if line != "" || !isEOF {
			accumulatedBytes += len(line)
			if accumulatedBytes > s.maxChunkBytes {
				s.eof = true
				s.shutdownLocked()
				return "", ErrStreamChunkTooLarge
			}
		}

		trimmed := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if trimmed == "" {
			if len(dataLines) > 0 {
				if isEOF {
					s.eof = true
					s.shutdownLocked()
				}
				return strings.Join(dataLines, "\n"), nil
			}
			if isEOF {
				s.eof = true
				s.shutdownLocked()
				return "", io.EOF
			}
			// 纯注释或空事件块结束后重置本帧累计字节，防止长连接心跳侵占后续大图单帧配额。
			accumulatedBytes = 0
			continue
		}

		if !strings.HasPrefix(trimmed, ":") {
			if rest, ok := strings.CutPrefix(trimmed, "data:"); ok {
				dataLines = append(dataLines, strings.TrimPrefix(rest, " "))
			}
		}

		if isEOF {
			s.eof = true
			s.shutdownLocked()
			if len(dataLines) > 0 {
				return strings.Join(dataLines, "\n"), nil
			}
			return "", io.EOF
		}
	}
}

func (s *goSSEStream) readLineLimitedLocked(limit int) (string, bool, error) {
	if limit <= 0 {
		return "", false, ErrStreamChunkTooLarge
	}
	var buf bytes.Buffer
	for {
		frag, err := s.reader.ReadSlice('\n')
		buf.Write(frag)
		if buf.Len() > limit {
			return "", false, ErrStreamChunkTooLarge
		}
		if err == nil {
			return buf.String(), false, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return buf.String(), true, nil
		}
		return "", false, err
	}
}

func (s *goSSEStream) Close() error {
	if s == nil {
		return nil
	}
	s.interrupt()
	s.mu.Lock()
	s.eof = true
	s.shutdownLocked()
	s.mu.Unlock()
	return nil
}

var (
	_ Transport = (*GoTransport)(nil)
	_ Stream    = (*goSSEStream)(nil)
)
