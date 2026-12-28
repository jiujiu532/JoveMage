package testkit

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// UpstreamRecord 保存本地模拟上游收到的一次请求摘要，用于校验路径、负载、参考图及零出站负例。
// 为防止调试输出泄露测试凭据，不直接保存 Authorization 或 Cookie 原文，仅记录存在性与长度。
type UpstreamRecord struct {
	Method           string
	Path             string
	RawQuery         string
	ContentType      string
	HasAuthorization bool
	HasCookie        bool
	Body             []byte
}

// MockUpstream 是绑定在 127.0.0.1 的本地模拟渠道上游服务器。
type MockUpstream struct {
	server *httptest.Server

	mu       sync.RWMutex
	handlers map[string]http.HandlerFunc
	fallback http.HandlerFunc
	records  []UpstreamRecord
}

// NewMockUpstream 启动本地 HTTP 模拟上游，并在测试结束时自动关闭。
func NewMockUpstream(tb testing.TB) *MockUpstream {
	tb.Helper()
	u := &MockUpstream{
		handlers: make(map[string]http.HandlerFunc),
	}
	u.server = httptest.NewServer(http.HandlerFunc(u.serveHTTP))
	tb.Cleanup(func() {
		u.Close()
	})
	return u
}

// BaseURL 返回本地模拟上游的根地址（例如 http://127.0.0.1:xxxxx）。
func (u *MockUpstream) BaseURL() string {
	return u.server.URL
}

// Handle 为特定 HTTP 方法与路径注册响应处理函数（method 为 "*" 时匹配任意方法）。
func (u *MockUpstream) Handle(method, path string, fn http.HandlerFunc) {
	u.mu.Lock()
	defer u.mu.Unlock()
	key := strings.ToUpper(strings.TrimSpace(method)) + " " + path
	u.handlers[key] = fn
}

// SetFallback 设置未命中精确路由时的默认响应处理函数。
func (u *MockUpstream) SetFallback(fn http.HandlerFunc) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.fallback = fn
}

// Count 返回模拟上游累计收到的请求总数（负例测试通常断言 Count() == 0）。
func (u *MockUpstream) Count() int {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return len(u.records)
}

// Records 返回所有已捕获的上游请求副本。
func (u *MockUpstream) Records() []UpstreamRecord {
	u.mu.RLock()
	defer u.mu.RUnlock()
	out := make([]UpstreamRecord, len(u.records))
	for i, rec := range u.records {
		cloned := rec
		if rec.Body != nil {
			cloned.Body = append([]byte(nil), rec.Body...)
		}
		out[i] = cloned
	}
	return out
}

// Reset 清空已记录的上游请求。
func (u *MockUpstream) Reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.records = nil
}

// Close 关闭本地模拟上游服务器。
func (u *MockUpstream) Close() {
	if u.server != nil {
		u.server.Close()
	}
}

func (u *MockUpstream) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	rec := UpstreamRecord{
		Method:           r.Method,
		Path:             r.URL.Path,
		RawQuery:         r.URL.RawQuery,
		ContentType:      r.Header.Get("Content-Type"),
		HasAuthorization: strings.TrimSpace(r.Header.Get("Authorization")) != "",
		HasCookie:        strings.TrimSpace(r.Header.Get("Cookie")) != "",
		Body:             body,
	}

	u.mu.Lock()
	u.records = append(u.records, rec)
	exact := u.handlers[strings.ToUpper(r.Method)+" "+r.URL.Path]
	anyMethod := u.handlers["* "+r.URL.Path]
	fallback := u.fallback
	u.mu.Unlock()

	if exact != nil {
		exact(w, r)
		return
	}
	if anyMethod != nil {
		anyMethod(w, r)
		return
	}
	if fallback != nil {
		fallback(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"unhandled mock upstream route"}`))
}
