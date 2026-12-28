package testkit

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockWebDAVObject struct {
	data         []byte
	contentType  string
	etag         string
	lastModified time.Time
}

// MockWebDAV 是基于 httptest.NewServer 的纯本地模拟 WebDAV 服务，
// 支持多实例双节点隔离、Basic Auth、目录树、按方法计数及全套故障注入控制。
type MockWebDAV struct {
	server    *httptest.Server
	closeOnce sync.Once
	closed    chan struct{}

	mu sync.RWMutex

	// 鉴权配置（均为空时免鉴权）。
	username string
	password string

	// 内存目录树与对象存储。
	strictParentDir bool
	dirs            map[string]struct{}
	objects         map[string]mockWebDAVObject

	// 动态故障注入开关。
	offline                 bool
	putDelay                time.Duration
	blockPut                <-chan struct{}
	failPutStatus           int
	dropResponseAfterWrite  bool
	corruptOnGet            bool
	failDeleteStatus        int
	dropResponseAfterDelete bool
	failGetStatus           int
	failHeadStatus          int
	failOptionsStatus       int
	redirectPutTo           string

	// 按 HTTP 方法统计请求计数。
	requestCount  atomic.Int64
	putCount      atomic.Int64
	getCount      atomic.Int64
	headCount     atomic.Int64
	deleteCount   atomic.Int64
	mkcolCount    atomic.Int64
	optionsCount  atomic.Int64
	propfindCount atomic.Int64
}

// NewMockWebDAV 启动本地模拟 WebDAV 服务器，并在 tb 非空时自动注册测试清理。
func NewMockWebDAV(tb testing.TB) *MockWebDAV {
	if tb != nil {
		tb.Helper()
	}
	m := &MockWebDAV{
		closed:          make(chan struct{}),
		strictParentDir: true,
		dirs: map[string]struct{}{
			"/": {},
		},
		objects: make(map[string]mockWebDAVObject),
	}
	m.server = httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	if tb != nil {
		tb.Cleanup(func() {
			m.Close()
		})
	}
	return m
}

// URL 返回模拟 WebDAV 服务基础地址（例如 http://127.0.0.1:xxxxx）。
func (m *MockWebDAV) URL() string {
	return m.server.URL
}

// Close 停止模拟 WebDAV 服务并解除所有阻塞中的模拟 PUT 请求。
func (m *MockWebDAV) Close() {
	m.closeOnce.Do(func() {
		close(m.closed)
		if m.server != nil {
			m.server.Close()
		}
	})
}

// SeedDir 预置目录及其所有祖先目录，便于测试子路径挂载或目录已存在场景。
func (m *MockWebDAV) SeedDir(dirPath string) {
	norm := normalizeMockPath(dirPath)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureAncestorsLocked(norm)
	m.dirs[norm] = struct{}{}
}

// RemoveDir 删除指定目录及其下级目录（不触碰根 "/"），便于模拟远端目录被外部删除导致缓存 409。
func (m *MockWebDAV) RemoveDir(dirPath string) {
	norm := normalizeMockPath(dirPath)
	if norm == "/" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := norm + "/"
	for d := range m.dirs {
		if d == norm || strings.HasPrefix(d, prefix) {
			delete(m.dirs, d)
		}
	}
}

// SeedObject 向内存对象表预置对象并自动补齐其祖先目录。
func (m *MockWebDAV) SeedObject(objPath string, data []byte, contentType string) {
	norm := normalizeMockPath(objPath)
	ct := strings.TrimSpace(contentType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	copied := append([]byte(nil), data...)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureAncestorsLocked(path.Dir(norm))
	m.objects[norm] = mockWebDAVObject{
		data:         copied,
		contentType:  ct,
		etag:         computeMockETag(copied),
		lastModified: time.Now().UTC().Truncate(time.Second),
	}
}

// HasObject 报告指定路径的对象是否存在于当前模拟节点内存表中。
func (m *MockWebDAV) HasObject(objPath string) bool {
	norm := normalizeMockPath(objPath)
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.objects[norm]
	return ok
}

// ObjectBytes 返回指定路径对象的字节副本与存在标记。
func (m *MockWebDAV) ObjectBytes(objPath string) ([]byte, bool) {
	norm := normalizeMockPath(objPath)
	m.mu.RLock()
	defer m.mu.RUnlock()
	obj, ok := m.objects[norm]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), obj.data...), true
}

// ListObjects 返回按字典序排列的当前所有对象路径列表。
func (m *MockWebDAV) ListObjects() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.objects))
	for k := range m.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ResetCounters 将所有请求方法计数器清零。
func (m *MockWebDAV) ResetCounters() {
	m.requestCount.Store(0)
	m.putCount.Store(0)
	m.getCount.Store(0)
	m.headCount.Store(0)
	m.deleteCount.Store(0)
	m.mkcolCount.Store(0)
	m.optionsCount.Store(0)
	m.propfindCount.Store(0)
}

func (m *MockWebDAV) RequestCount() int  { return int(m.requestCount.Load()) }
func (m *MockWebDAV) PutCount() int      { return int(m.putCount.Load()) }
func (m *MockWebDAV) GetCount() int      { return int(m.getCount.Load()) }
func (m *MockWebDAV) HeadCount() int     { return int(m.headCount.Load()) }
func (m *MockWebDAV) DeleteCount() int   { return int(m.deleteCount.Load()) }
func (m *MockWebDAV) MkcolCount() int    { return int(m.mkcolCount.Load()) }
func (m *MockWebDAV) OptionsCount() int  { return int(m.optionsCount.Load()) }
func (m *MockWebDAV) PropfindCount() int { return int(m.propfindCount.Load()) }

// --- 线程安全故障注入与鉴权控制 ---

func (m *MockWebDAV) SetAuth(username, password string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.username = username
	m.password = password
}

func (m *MockWebDAV) SetPutDelay(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putDelay = d
}

func (m *MockWebDAV) SetBlockPut(ch <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blockPut = ch
}

func (m *MockWebDAV) SetFailPutStatus(code int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failPutStatus = code
}

func (m *MockWebDAV) SetDropResponseAfterWrite(enable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropResponseAfterWrite = enable
}

func (m *MockWebDAV) SetCorruptOnGet(enable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.corruptOnGet = enable
}

func (m *MockWebDAV) SetFailDeleteStatus(code int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failDeleteStatus = code
}

func (m *MockWebDAV) SetDropResponseAfterDelete(enable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropResponseAfterDelete = enable
}

func (m *MockWebDAV) SetFailGetStatus(code int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failGetStatus = code
}

func (m *MockWebDAV) SetFailHeadStatus(code int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failHeadStatus = code
}

func (m *MockWebDAV) SetFailOptionsStatus(code int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failOptionsStatus = code
}

func (m *MockWebDAV) SetOffline(enable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.offline = enable
}

func (m *MockWebDAV) SetRedirectPutTo(targetURL string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.redirectPutTo = targetURL
}

func (m *MockWebDAV) SetStrictParentDir(enable bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.strictParentDir = enable
}

func (m *MockWebDAV) serveHTTP(w http.ResponseWriter, r *http.Request) {
	m.requestCount.Add(1)
	switch r.Method {
	case http.MethodPut:
		m.putCount.Add(1)
	case http.MethodGet:
		m.getCount.Add(1)
	case http.MethodHead:
		m.headCount.Add(1)
	case http.MethodDelete:
		m.deleteCount.Add(1)
	case "MKCOL":
		m.mkcolCount.Add(1)
	case http.MethodOptions:
		m.optionsCount.Add(1)
	case "PROPFIND":
		m.propfindCount.Add(1)
	}

	m.mu.RLock()
	offline := m.offline
	wantUser := m.username
	wantPass := m.password
	m.mu.RUnlock()

	if offline {
		drainMockBody(r.Body)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	if wantUser != "" || wantPass != "" {
		if !checkBasicAuth(r, wantUser, wantPass) {
			drainMockBody(r.Body)
			w.Header().Set("WWW-Authenticate", `Basic realm="MockWebDAV"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}

	switch r.Method {
	case http.MethodOptions:
		m.handleOptions(w, r)
	case "PROPFIND":
		m.handlePropfind(w, r)
	case "MKCOL":
		m.handleMkcol(w, r)
	case http.MethodPut:
		m.handlePut(w, r)
	case http.MethodHead:
		m.handleHead(w, r)
	case http.MethodGet:
		m.handleGet(w, r)
	case http.MethodDelete:
		m.handleDelete(w, r)
	default:
		drainMockBody(r.Body)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (m *MockWebDAV) handleOptions(w http.ResponseWriter, r *http.Request) {
	drainMockBody(r.Body)
	m.mu.RLock()
	failStatus := m.failOptionsStatus
	m.mu.RUnlock()
	if failStatus > 0 {
		w.WriteHeader(failStatus)
		return
	}
	w.Header().Set("DAV", "1, 2")
	w.Header().Set("Allow", "OPTIONS, PROPFIND, MKCOL, GET, HEAD, PUT, DELETE")
	w.WriteHeader(http.StatusOK)
}

func (m *MockWebDAV) handlePropfind(w http.ResponseWriter, r *http.Request) {
	drainMockBody(r.Body)
	norm := normalizeMockPath(r.URL.Path)

	m.mu.RLock()
	obj, isObj := m.objects[norm]
	_, isDir := m.dirs[norm]
	m.mu.RUnlock()

	if !isObj && !isDir {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	buf.WriteString(`<d:multistatus xmlns:d="DAV:"><d:response><d:href>`)
	_ = xml.EscapeText(&buf, []byte(r.URL.EscapedPath()))
	buf.WriteString(`</d:href><d:propstat><d:prop>`)
	if isObj {
		buf.WriteString(`<d:getcontentlength>`)
		buf.WriteString(strconv.Itoa(len(obj.data)))
		buf.WriteString(`</d:getcontentlength><d:getetag>`)
		_ = xml.EscapeText(&buf, []byte(obj.etag))
		buf.WriteString(`</d:getetag><d:getcontenttype>`)
		_ = xml.EscapeText(&buf, []byte(obj.contentType))
		buf.WriteString(`</d:getcontenttype><d:getlastmodified>`)
		_ = xml.EscapeText(&buf, []byte(obj.lastModified.UTC().Format(http.TimeFormat)))
		buf.WriteString(`</d:getlastmodified>`)
	} else {
		buf.WriteString(`<d:resourcetype><d:collection/></d:resourcetype>`)
	}
	buf.WriteString(`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write(buf.Bytes())
}

func (m *MockWebDAV) handleMkcol(w http.ResponseWriter, r *http.Request) {
	drainMockBody(r.Body)
	norm := normalizeMockPath(r.URL.Path)

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.dirs[norm]; exists {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if _, exists := m.objects[norm]; exists {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parent := path.Dir(norm)
	if m.strictParentDir {
		if _, ok := m.dirs[parent]; !ok {
			w.WriteHeader(http.StatusConflict)
			return
		}
	} else {
		m.ensureAncestorsLocked(parent)
	}
	m.dirs[norm] = struct{}{}
	w.WriteHeader(http.StatusCreated)
}

func (m *MockWebDAV) handlePut(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	redirectTo := m.redirectPutTo
	blockCh := m.blockPut
	delay := m.putDelay
	failStatus := m.failPutStatus
	dropAfterWrite := m.dropResponseAfterWrite
	strictParent := m.strictParentDir
	m.mu.RUnlock()

	if redirectTo != "" {
		// 先消费请求体再回 307，避免 Windows 下客户端写体未完收到重置。
		drainMockBody(r.Body)
		w.Header().Set("Location", redirectTo)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}

	if blockCh != nil {
		select {
		case <-blockCh:
		case <-r.Context().Done():
			return
		case <-m.closed:
			return
		}
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-m.closed:
			timer.Stop()
			return
		}
		timer.Stop()
	}

	if failStatus > 0 {
		drainMockBody(r.Body)
		w.WriteHeader(failStatus)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	norm := normalizeMockPath(r.URL.Path)
	parent := path.Dir(norm)
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		ct = "application/octet-stream"
	}
	etag := computeMockETag(body)

	m.mu.Lock()
	if strictParent {
		if _, ok := m.dirs[parent]; !ok {
			m.mu.Unlock()
			w.WriteHeader(http.StatusConflict)
			return
		}
	} else {
		m.ensureAncestorsLocked(parent)
	}
	_, existed := m.objects[norm]
	m.objects[norm] = mockWebDAVObject{
		data:         body,
		contentType:  ct,
		etag:         etag,
		lastModified: time.Now().UTC().Truncate(time.Second),
	}
	// 再次读取最新标志，兼容阻塞期间动态切换。
	dropAfterWrite = m.dropResponseAfterWrite
	m.mu.Unlock()

	if dropAfterWrite {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, hErr := hj.Hijack(); hErr == nil {
				_ = conn.Close()
				return
			}
		}
	}

	w.Header().Set("ETag", etag)
	if existed {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (m *MockWebDAV) handleHead(w http.ResponseWriter, r *http.Request) {
	drainMockBody(r.Body)
	m.mu.RLock()
	failStatus := m.failHeadStatus
	norm := normalizeMockPath(r.URL.Path)
	obj, isObj := m.objects[norm]
	_, isDir := m.dirs[norm]
	m.mu.RUnlock()

	if failStatus > 0 {
		w.WriteHeader(failStatus)
		return
	}
	if isObj {
		w.Header().Set("Content-Type", obj.contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
		w.Header().Set("ETag", obj.etag)
		w.Header().Set("Last-Modified", obj.lastModified.UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
		return
	}
	if isDir {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (m *MockWebDAV) handleGet(w http.ResponseWriter, r *http.Request) {
	drainMockBody(r.Body)
	m.mu.RLock()
	failStatus := m.failGetStatus
	corrupt := m.corruptOnGet
	norm := normalizeMockPath(r.URL.Path)
	obj, isObj := m.objects[norm]
	m.mu.RUnlock()

	if failStatus > 0 {
		w.WriteHeader(failStatus)
		return
	}
	if !isObj {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	payload := append([]byte(nil), obj.data...)
	if corrupt {
		if len(payload) > 0 {
			payload[0] ^= 0xFF
		} else {
			payload = []byte{0xFF}
		}
	}
	w.Header().Set("Content-Type", obj.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.Header().Set("ETag", obj.etag)
	w.Header().Set("Last-Modified", obj.lastModified.UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func (m *MockWebDAV) handleDelete(w http.ResponseWriter, r *http.Request) {
	drainMockBody(r.Body)
	norm := normalizeMockPath(r.URL.Path)

	m.mu.Lock()
	failStatus := m.failDeleteStatus
	dropAfterDelete := m.dropResponseAfterDelete
	if failStatus > 0 {
		m.mu.Unlock()
		w.WriteHeader(failStatus)
		return
	}
	_, existedObj := m.objects[norm]
	if existedObj {
		delete(m.objects, norm)
	}
	m.mu.Unlock()

	if !existedObj {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if dropAfterDelete {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *MockWebDAV) ensureAncestorsLocked(dir string) {
	norm := normalizeMockPath(dir)
	m.dirs["/"] = struct{}{}
	if norm == "/" {
		return
	}
	parts := strings.Split(strings.Trim(norm, "/"), "/")
	cur := ""
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		cur += "/" + seg
		m.dirs[cur] = struct{}{}
	}
}

func normalizeMockPath(raw string) string {
	cleaned := path.Clean("/" + strings.TrimSpace(raw))
	if cleaned == "." || cleaned == "" {
		return "/"
	}
	return cleaned
}

func checkBasicAuth(r *http.Request, wantUser, wantPass string) bool {
	raw := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(raw, "Basic ") {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(raw, "Basic ")))
	if err != nil {
		return false
	}
	return string(decoded) == wantUser+":"+wantPass
}

func computeMockETag(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf(`"%s"`, hex.EncodeToString(sum[:8]))
}

func drainMockBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, body)
	_ = body.Close()
}
