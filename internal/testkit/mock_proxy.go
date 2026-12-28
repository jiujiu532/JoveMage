package testkit

import (
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ProxyRecord 记录一笔流经本地模拟代理的脱敏请求元数据（不含任何密码或完整凭据）。
type ProxyRecord struct {
	Method       string
	TargetHost   string
	TargetPath   string
	HasProxyAuth bool
	AuthAccepted bool
	Timestamp    time.Time
}

// MockProxy 是纯 Go 标准库实现的本地 HTTP 正向与 CONNECT 隧道模拟代理。
// 用于离线验证所有出站阶段均走指定出口，且代理不可用时绝不静默直连（AC6）。
type MockProxy struct {
	listener net.Listener
	server   *http.Server

	username string
	password string

	available atomic.Bool

	mu      sync.Mutex
	records []ProxyRecord
}

// NewMockProxy 启动绑定在 127.0.0.1 随机端口的模拟代理服务器，并在测试结束时自动关闭。
// username/password 为空时表示无鉴权代理；非空时强制校验 Proxy-Authorization Basic 头。
func NewMockProxy(tb testing.TB, username, password string) *MockProxy {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("testkit start mock proxy listener: %v", err)
	}
	p := &MockProxy{
		listener: ln,
		username: username,
		password: password,
	}
	p.available.Store(true)
	p.server = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = p.server.Serve(ln)
	}()
	tb.Cleanup(func() {
		p.Close()
	})
	return p
}

// ProxyURL 返回供被测客户端配置的完整代理地址（若配置了鉴权则包含 user:pass）。
func (p *MockProxy) ProxyURL() string {
	u := &url.URL{
		Scheme: "http",
		Host:   p.listener.Addr().String(),
	}
	if p.username != "" || p.password != "" {
		u.User = url.UserPassword(p.username, p.password)
	}
	return u.String()
}

// RedactedURL 返回脱敏后的代理地址（不含用户名与密码），适合断言或日志核对。
func (p *MockProxy) RedactedURL() string {
	return fmt.Sprintf("http://%s", p.listener.Addr().String())
}

// SetAvailable 动态切换模拟代理的可用性：设为 false 时所有经过代理的请求返回 502 或拒绝隧道，
// 用于验证调用方遇到代理故障时返回可诊断错误而非回退直连。
func (p *MockProxy) SetAvailable(ok bool) {
	p.available.Store(ok)
}

// Records 返回当前已观测到的脱敏代理流量副本。
func (p *MockProxy) Records() []ProxyRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ProxyRecord, len(p.records))
	copy(out, p.records)
	return out
}

// Reset 清空已记录的代理请求列表。
func (p *MockProxy) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = nil
}

// Close 立即停止模拟代理监听。
func (p *MockProxy) Close() {
	p.available.Store(false)
	if p.server != nil {
		_ = p.server.Close()
	}
	if p.listener != nil {
		_ = p.listener.Close()
	}
}

func (p *MockProxy) checkAuth(r *http.Request) (hasHeader bool, ok bool) {
	raw := strings.TrimSpace(r.Header.Get("Proxy-Authorization"))
	hasHeader = raw != ""
	if p.username == "" && p.password == "" {
		return hasHeader, true
	}
	const prefix = "Basic "
	if len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
		return hasHeader, false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw[len(prefix):]))
	if err != nil {
		return hasHeader, false
	}
	want := p.username + ":" + p.password
	return hasHeader, string(decoded) == want
}

func (p *MockProxy) record(rec ProxyRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = append(p.records, rec)
}

func (p *MockProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	hasAuth, authOK := p.checkAuth(r)
	targetHost := r.Host
	targetPath := r.URL.Path
	if r.URL.Host != "" {
		targetHost = r.URL.Host
	}
	if r.Method == http.MethodConnect {
		targetPath = ""
	}
	p.record(ProxyRecord{
		Method:       r.Method,
		TargetHost:   targetHost,
		TargetPath:   targetPath,
		HasProxyAuth: hasAuth,
		AuthAccepted: authOK,
		Timestamp:    time.Now().UTC(),
	})

	if !p.available.Load() {
		http.Error(w, "mock proxy unavailable", http.StatusBadGateway)
		return
	}
	if !authOK {
		w.Header().Set("Proxy-Authenticate", `Basic realm="testkit"`)
		http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
		return
	}

	if r.Method == http.MethodConnect {
		p.handleConnect(w, targetHost)
		return
	}
	p.handleForwardHTTP(w, r)
}

func (p *MockProxy) handleConnect(w http.ResponseWriter, targetAddr string) {
	upstreamConn, err := net.DialTimeout("tcp", targetAddr, 3*time.Second)
	if err != nil {
		http.Error(w, "proxy dial failed", http.StatusBadGateway)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = upstreamConn.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		_ = upstreamConn.Close()
		return
	}
	_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	go func() {
		defer upstreamConn.Close()
		defer clientConn.Close()
		if clientBuf != nil && clientBuf.Reader.Buffered() > 0 {
			_, _ = io.CopyN(upstreamConn, clientBuf, int64(clientBuf.Reader.Buffered()))
		}
		_, _ = io.Copy(upstreamConn, clientConn)
	}()
	go func() {
		defer upstreamConn.Close()
		defer clientConn.Close()
		_, _ = io.Copy(clientConn, upstreamConn)
	}()
}

func (p *MockProxy) handleForwardHTTP(w http.ResponseWriter, r *http.Request) {
	targetURL := *r.URL
	if targetURL.Scheme == "" {
		targetURL.Scheme = "http"
	}
	if targetURL.Host == "" {
		targetURL.Host = r.Host
	}
	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), r.Body)
	if err != nil {
		http.Error(w, "invalid proxy request", http.StatusBadRequest)
		return
	}
	for k, vv := range r.Header {
		if strings.EqualFold(k, "Proxy-Authorization") || strings.EqualFold(k, "Proxy-Connection") {
			continue
		}
		for _, v := range vv {
			outReq.Header.Add(k, v)
		}
	}
	transport := &http.Transport{
		Proxy: nil, // 模拟代理自身直连本地模拟上游，禁止递归读取系统代理环境变量
	}
	defer transport.CloseIdleConnections()

	resp, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(outReq)
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
