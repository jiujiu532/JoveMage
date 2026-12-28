package webdav

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxDrainBytes 限制错误/丢弃分支下响应体排空上限，防止超大响应阻塞连接关闭。
	maxDrainBytes int64 = 64 * 1024
	// maxPropfindBodyBytes 限制 PROPFIND XML 响应体最大读取大小（1 MiB）。
	maxPropfindBodyBytes int64 = 1 * 1024 * 1024
	// verifyStreamBufferSize 为 VerifyIntegrity 流式哈希使用的常量缓冲区大小（32 KiB）。
	verifyStreamBufferSize = 32 * 1024
	// propfindDepthZeroBody 为最小化 PROPFIND Depth: 0 请求体（含 resourcetype 以区分目录集合与文件）。
	propfindDepthZeroBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:getcontentlength/><d:getetag/><d:getcontenttype/><d:getlastmodified/><d:resourcetype/></d:prop></d:propfind>`
)

var errOutOfScopeRedirect = errors.New("webdav: redirect target escapes configured root path")

type redirectAllowedPrefixCtxKey struct{}

// Client 是纯 Go 标准库实现的 WebDAV 客户端，提供安全路径、同源重定向守卫、
// 有界目录缓存、流式 SHA-256 核验与错误脱敏能力。
type Client struct {
	httpClient     *http.Client
	requestTimeout time.Duration
	maxReadBytes   int64
	dirCache       *dirLRUCache
}

// NewClient 根据给定选项构造 WebDAV 客户端；不会原地修改调用方传入的 *http.Client。
func NewClient(opts ClientOptions) *Client {
	timeout := opts.RequestTimeout
	if timeout <= 0 {
		if opts.HTTPClient != nil && opts.HTTPClient.Timeout > 0 {
			timeout = opts.HTTPClient.Timeout
		} else {
			timeout = DefaultRequestTimeout
		}
	}
	maxRead := opts.MaxReadBytes
	if maxRead <= 0 {
		maxRead = DefaultMaxReadBytes
	}
	cacheMax := opts.DirCacheMaxEntries
	if cacheMax <= 0 {
		cacheMax = DefaultDirCacheMaxEntries
	}

	var clonedClient http.Client
	if opts.HTTPClient != nil {
		clonedClient = *opts.HTTPClient
	}
	if clonedClient.Transport == nil {
		dialer := &net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}
		clonedClient.Transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
		}
	}
	// 统一由单次请求的 context.WithTimeout 控制截止时间，避免与 http.Client.Timeout 叠加歧义。
	clonedClient.Timeout = 0
	// 严禁跨节点或跨请求持久化 Cookie。
	clonedClient.Jar = nil
	// 强制注入安全重定向策略：禁止跨源重定向（杜绝 Basic Auth / Cookie / 图像内容外泄），同源最多 3 跳。
	clonedClient.CheckRedirect = safeCheckRedirect

	return &Client{
		httpClient:     &clonedClient,
		requestTimeout: timeout,
		maxReadBytes:   maxRead,
		dirCache:       newDirLRUCache(cacheMax),
	}
}

// ClearDirCache 清空客户端内存中的已建目录缓存。
func (c *Client) ClearDirCache() {
	if c != nil && c.dirCache != nil {
		c.dirCache.clear()
	}
}

// CloseIdleConnections 关闭底层 HTTP 客户端持有的空闲连接，供进程停机时回收网络资源。
func (c *Client) CloseIdleConnections() {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.CloseIdleConnections()
}

// TestConnection 执行只读 OPTIONS（必要时回退 PROPFIND Depth: 0）探测连通性与鉴权，
// 并只读检查 rootPath 是否已存在；绝不创建目录、修改远端或触发上传。
func (c *Client) TestConnection(ctx context.Context, node NodeConfig) (TestResult, error) {
	if !node.Enabled {
		return TestResult{
			OK:      false,
			Message: ErrNodeDisabled.Error(),
		}, ErrNodeDisabled
	}
	baseURL, basePath, normRoot, err := validateNodeConfig(node)
	if err != nil {
		return TestResult{
			OK:      false,
			Message: SanitizeError(err, node),
		}, err
	}

	start := time.Now()
	baseDirURL := buildDirURL(baseURL, basePath, "/")
	rootDirURL := buildDirURL(baseURL, basePath, normRoot)

	// 步骤 1：先向节点根入口发起只读 OPTIONS 探测连通性与 Basic Auth（重定向限制在 basePath 内）。
	baseProbeCtx := withAllowedRedirectPrefix(ctx, buildManagedPathPrefix(basePath, "/"))
	optStatus, optUsedPropfind, optBaseExists, optErr := c.probeOptionsReadOnly(baseProbeCtx, node, baseDirURL)
	if optErr != nil {
		return TestResult{
			OK:         false,
			StatusCode: optStatus,
			LatencyMs:  elapsedMs(start),
			Message:    SanitizeError(optErr, node),
		}, optErr
	}

	// 步骤 2：只读探测 rootPath 是否存在（绝不执行 MKCOL）。
	var rootExists bool
	var rootStatus int
	if optUsedPropfind && rootDirURL == baseDirURL {
		rootExists = optBaseExists
		rootStatus = optStatus
	} else {
		var rootErr error
		rootExists, rootStatus, rootErr = c.probeDirExistsReadOnly(ctx, node, rootDirURL)
		if rootErr != nil {
			return TestResult{
				OK:         false,
				StatusCode: rootStatus,
				LatencyMs:  elapsedMs(start),
				Message:    SanitizeError(rootErr, node),
			}, rootErr
		}
	}

	statusCode := optStatus
	if statusCode == 0 {
		statusCode = rootStatus
	}
	msg := "connected"
	if !rootExists {
		msg = "connected (root path does not exist yet)"
	}
	return TestResult{
		OK:         true,
		StatusCode: statusCode,
		RootExists: rootExists,
		LatencyMs:  elapsedMs(start),
		Message:    msg,
	}, nil
}

// EnsureDir 按层级幂等执行 MKCOL 创建目录（从 node.RootPath 到 relDir），
// 201/200/204/301/405 均视为目录已存在；使用有界缓存避免高频重复 MKCOL；
// 遇 409 或 404 时清除对应节点缓存并从顶层重试逐级建目录。
func (c *Client) EnsureDir(ctx context.Context, node NodeConfig, relDir string) error {
	if !node.Enabled {
		return ErrNodeDisabled
	}
	baseURL, basePath, normRoot, err := validateNodeConfig(node)
	if err != nil {
		return err
	}
	relSegs, err := parseRelDirSegments(relDir)
	if err != nil {
		return err
	}
	rootSegs := splitCleanSegments(normRoot)
	allSegs := append(rootSegs, relSegs...)
	if len(allSegs) == 0 {
		return nil
	}

	baseKey := buildCacheBaseKey(node.ID, node.Username, baseURL, basePath)
	deepestDir := "/" + strings.Join(allSegs, "/")
	if c.dirCache.has(baseKey + "|" + deepestDir) {
		return nil
	}

	retryUncached, err := c.ensureSegments(ctx, node, baseURL, basePath, baseKey, allSegs, len(rootSegs), true)
	if err == nil {
		return nil
	}
	if retryUncached {
		// 缓存中的某级父目录可能在远端已被删除（返回 409 或 404），清缓存后逐级重建一次。
		c.dirCache.deleteByPrefix(baseKey + "|")
		_, retryErr := c.ensureSegments(ctx, node, baseURL, basePath, baseKey, allSegs, len(rootSegs), false)
		return retryErr
	}
	return err
}

// Put 先确保父目录存在，再上传对象字节（显式设置 Content-Length 与 Content-Type），仅接受 2xx。
// 若命中父目录缓存后 PUT 返回 409 或 404，清缓存重建父目录并补发一次 PUT；其他 4xx/5xx 与网络错误不自动重试。
func (c *Client) Put(ctx context.Context, node NodeConfig, objectRel string, content []byte, contentType string) error {
	if !node.Enabled {
		return ErrNodeDisabled
	}
	baseURL, basePath, normRoot, err := validateNodeConfig(node)
	if err != nil {
		return err
	}
	relSegs, err := parseObjectRelSegments(objectRel)
	if err != nil {
		return err
	}
	objURL, err := BuildObjectURL(node, objectRel)
	if err != nil {
		return err
	}

	parentRelDir := ""
	if len(relSegs) > 1 {
		parentRelDir = strings.Join(relSegs[:len(relSegs)-1], "/")
	}
	parentSegs := append(splitCleanSegments(normRoot), relSegs[:len(relSegs)-1]...)
	baseKey := buildCacheBaseKey(node.ID, node.Username, baseURL, basePath)
	parentWasCached := len(parentSegs) > 0 && c.dirCache.has(baseKey+"|/"+strings.Join(parentSegs, "/"))

	if err := c.EnsureDir(ctx, node, parentRelDir); err != nil {
		return err
	}

	ct := strings.TrimSpace(contentType)
	if ct == "" {
		ct = "application/octet-stream"
	}

	status, putErr := c.doPutOnce(ctx, node, objURL, content, ct)
	if putErr == nil {
		return nil
	}
	// 仅在父目录此前命中缓存且本次 PUT 返回 409 或 404 时，清除目录缓存重建父目录后重试一次。
	if parentWasCached && (status == http.StatusConflict || status == http.StatusNotFound) {
		c.dirCache.deleteByPrefix(baseKey + "|")
		if err := c.EnsureDir(ctx, node, parentRelDir); err != nil {
			return err
		}
		_, retryErr := c.doPutOnce(ctx, node, objURL, content, ct)
		return retryErr
	}
	return putErr
}

// Head 探测对象元信息；404 返回 (ObjectInfo{}, false, nil)；
// 当服务端不支持 HEAD（返回 405/501）时自动回退 PROPFIND Depth: 0 解析对象属性。
func (c *Client) Head(ctx context.Context, node NodeConfig, objectRel string) (ObjectInfo, bool, error) {
	if !node.Enabled {
		return ObjectInfo{}, false, ErrNodeDisabled
	}
	objURL, err := BuildObjectURL(node, objectRel)
	if err != nil {
		return ObjectInfo{}, false, err
	}

	resp, cancel, err := c.doRequest(ctx, node, http.MethodHead, objURL, nil, 0, nil)
	if err != nil {
		return ObjectInfo{}, false, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return objectInfoFromHeaders(resp.Header, resp.ContentLength), true, nil
	case resp.StatusCode == http.StatusNotFound:
		return ObjectInfo{}, false, nil
	case resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented:
		return c.propfindObjectInfo(ctx, node, objURL)
	default:
		return ObjectInfo{}, false, mapHTTPStatusError("head", resp.StatusCode, node)
	}
}

// Get 执行有界流式下载；超过 maxBytes（<=0 时采用 ClientOptions.MaxReadBytes）立即中止并返回 ErrObjectTooLarge；
// 404 返回 ErrNotFound。
func (c *Client) Get(ctx context.Context, node NodeConfig, objectRel string, maxBytes int64) ([]byte, ObjectInfo, error) {
	if !node.Enabled {
		return nil, ObjectInfo{}, ErrNodeDisabled
	}
	objURL, err := BuildObjectURL(node, objectRel)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	limit := maxBytes
	if limit <= 0 {
		limit = c.maxReadBytes
	}

	resp, cancel, err := c.doRequest(ctx, node, http.MethodGet, objURL, nil, 0, nil)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	if resp.StatusCode == http.StatusNotFound {
		return nil, ObjectInfo{}, &StatusError{
			Op:         "get",
			StatusCode: http.StatusNotFound,
			Message:    ErrNotFound.Error(),
			Err:        ErrNotFound,
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, ObjectInfo{}, mapHTTPStatusError("get", resp.StatusCode, node)
	}
	if resp.ContentLength > limit {
		return nil, ObjectInfo{}, &StatusError{
			Op:         "get",
			StatusCode: resp.StatusCode,
			Message:    ErrObjectTooLarge.Error(),
			Err:        ErrObjectTooLarge,
		}
	}

	data, readErr := readBounded(resp.Body, limit)
	if readErr != nil {
		if errors.Is(readErr, ErrObjectTooLarge) {
			return nil, ObjectInfo{}, &StatusError{
				Op:         "get",
				StatusCode: resp.StatusCode,
				Message:    ErrObjectTooLarge.Error(),
				Err:        ErrObjectTooLarge,
			}
		}
		return nil, ObjectInfo{}, c.wrapTransportError("get", resp.Request.Context(), readErr, node)
	}

	info := objectInfoFromHeaders(resp.Header, int64(len(data)))
	info.Size = int64(len(data))
	return data, info, nil
}

// VerifyIntegrity 通过流式 GET 边读边计算 SHA-256 并统计精确字节数（常量内存，不信任 PUT 200/ETag/Content-Length）。
// 超出 expectedSize+1 或 maxBytes 立即中止；404 返回 Exists=false, Matched=false, err=nil；
// 长度或摘要不符返回 Exists=true, Matched=false 及 ActualSize/ActualSHA256/MismatchReason, err=nil。
func (c *Client) VerifyIntegrity(ctx context.Context, node NodeConfig, objectRel string, expectedSize int64, expectedSHA256 string) (VerifyResult, error) {
	if !node.Enabled {
		return VerifyResult{}, ErrNodeDisabled
	}
	objURL, err := BuildObjectURL(node, objectRel)
	if err != nil {
		return VerifyResult{}, err
	}
	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if expectedSize < 0 || !isValidSHA256Hex(wantSHA) {
		return VerifyResult{}, &StatusError{
			Op:      "verify",
			Message: "invalid expected size or sha256",
			Err:     ErrIntegrityMismatch,
		}
	}
	if expectedSize > c.maxReadBytes {
		return VerifyResult{}, &StatusError{
			Op:      "verify",
			Message: ErrObjectTooLarge.Error(),
			Err:     ErrObjectTooLarge,
		}
	}

	resp, cancel, err := c.doRequest(ctx, node, http.MethodGet, objURL, nil, 0, nil)
	if err != nil {
		return VerifyResult{}, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	if resp.StatusCode == http.StatusNotFound {
		return VerifyResult{
			Exists:  false,
			Matched: false,
		}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return VerifyResult{}, mapHTTPStatusError("verify", resp.StatusCode, node)
	}

	// 流式常量内存读取，最多读取 expectedSize+1 字节（且不超过 maxReadBytes+1），发现超长立即截停。
	streamCap := expectedSize + 1
	if c.maxReadBytes < streamCap-1 {
		streamCap = c.maxReadBytes + 1
	}

	hasher := sha256.New()
	buf := make([]byte, verifyStreamBufferSize)
	lr := io.LimitReader(resp.Body, streamCap)
	var actualSize int64
	for {
		n, readErr := lr.Read(buf)
		if n > 0 {
			actualSize += int64(n)
			_, _ = hasher.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return VerifyResult{}, c.wrapTransportError("verify", resp.Request.Context(), readErr, node)
		}
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if actualSize > expectedSize {
		return VerifyResult{
			Exists:         true,
			Matched:        false,
			ActualSize:     actualSize,
			ActualSHA256:   actualSHA,
			MismatchReason: fmt.Sprintf("size mismatch: expected %d bytes, got more than %d bytes", expectedSize, expectedSize),
		}, nil
	}
	if actualSize != expectedSize {
		return VerifyResult{
			Exists:         true,
			Matched:        false,
			ActualSize:     actualSize,
			ActualSHA256:   actualSHA,
			MismatchReason: fmt.Sprintf("size mismatch: expected %d bytes, got %d bytes", expectedSize, actualSize),
		}, nil
	}
	if !strings.EqualFold(actualSHA, wantSHA) {
		return VerifyResult{
			Exists:         true,
			Matched:        false,
			ActualSize:     actualSize,
			ActualSHA256:   actualSHA,
			MismatchReason: "sha256 digest mismatch",
		}, nil
	}
	return VerifyResult{
		Exists:       true,
		Matched:      true,
		ActualSize:   actualSize,
		ActualSHA256: actualSHA,
	}, nil
}

// Delete 删除指定受控对象；200/204 返回 (true, nil)，404 返回 (false, nil)，
// 网络错误或非预期状态（如 5xx）返回 (false, err)，绝不将故障当成删除成功。
func (c *Client) Delete(ctx context.Context, node NodeConfig, objectRel string) (bool, error) {
	if !node.Enabled {
		return false, ErrNodeDisabled
	}
	objURL, err := BuildObjectURL(node, objectRel)
	if err != nil {
		return false, err
	}

	resp, cancel, err := c.doRequest(ctx, node, http.MethodDelete, objURL, nil, 0, nil)
	if err != nil {
		return false, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, mapHTTPStatusError("delete", resp.StatusCode, node)
	}
}

func isHTMLNonWebDAVResponse(resp *http.Response) bool {
	if resp == nil || resp.StatusCode != http.StatusOK {
		return false
	}
	if strings.TrimSpace(resp.Header.Get("DAV")) != "" {
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	return strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml+xml")
}

func (c *Client) probeOptionsReadOnly(ctx context.Context, node NodeConfig, targetURL string) (status int, usedPropfind bool, exists bool, err error) {
	resp, cancel, err := c.doRequest(ctx, node, http.MethodOptions, targetURL, nil, 0, nil)
	if err != nil {
		return 0, false, false, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if isHTMLNonWebDAVResponse(resp) {
			return resp.StatusCode, false, false, &StatusError{
				Op:         "test_connection",
				StatusCode: resp.StatusCode,
				Message:    "unexpected HTML response without DAV header (possible SSO login page or non-WebDAV endpoint)",
			}
		}
		return resp.StatusCode, false, true, nil
	}
	// 部分轻量 WebDAV 服务端对 OPTIONS 返回 405/501，此时改用只读 PROPFIND Depth: 0 验证连通与鉴权。
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		pfExists, pfStatus, pfErr := c.probeDirExistsReadOnly(ctx, node, targetURL)
		return pfStatus, true, pfExists, pfErr
	}
	return resp.StatusCode, false, false, mapHTTPStatusError("test_connection", resp.StatusCode, node)
}

func (c *Client) probeDirExistsReadOnly(ctx context.Context, node NodeConfig, dirURL string) (bool, int, error) {
	headers := map[string]string{
		"Depth":        "0",
		"Content-Type": "application/xml; charset=utf-8",
	}
	body := []byte(propfindDepthZeroBody)
	resp, cancel, err := c.doRequest(ctx, node, "PROPFIND", dirURL, body, int64(len(body)), headers)
	if err != nil {
		return false, 0, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	switch {
	case resp.StatusCode == http.StatusMultiStatus:
		return true, resp.StatusCode, nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if isHTMLNonWebDAVResponse(resp) {
			return false, resp.StatusCode, &StatusError{
				Op:         "test_connection",
				StatusCode: resp.StatusCode,
				Message:    "unexpected HTML response without DAV header (possible SSO login page or non-WebDAV endpoint)",
			}
		}
		return true, resp.StatusCode, nil
	case resp.StatusCode == http.StatusNotFound:
		return false, resp.StatusCode, nil
	case resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented:
		// 极少数实现不开放 PROPFIND，退回只读 HEAD 探测目录存在性。
		hResp, hCancel, hErr := c.doRequest(ctx, node, http.MethodHead, dirURL, nil, 0, nil)
		if hErr != nil {
			return false, 0, hErr
		}
		defer hCancel()
		defer drainAndClose(hResp.Body)
		if hResp.StatusCode >= 200 && hResp.StatusCode < 300 {
			if isHTMLNonWebDAVResponse(hResp) {
				return false, hResp.StatusCode, &StatusError{
					Op:         "test_connection",
					StatusCode: hResp.StatusCode,
					Message:    "unexpected HTML response without DAV header (possible SSO login page or non-WebDAV endpoint)",
				}
			}
			return true, hResp.StatusCode, nil
		}
		if hResp.StatusCode == http.StatusNotFound {
			return false, hResp.StatusCode, nil
		}
		return false, hResp.StatusCode, mapHTTPStatusError("test_connection", hResp.StatusCode, node)
	default:
		return false, resp.StatusCode, mapHTTPStatusError("test_connection", resp.StatusCode, node)
	}
}

func (c *Client) ensureSegments(ctx context.Context, node NodeConfig, baseURL *url.URL, basePath, baseKey string, allSegs []string, rootSegCount int, skipCached bool) (bool, error) {
	for i := range allSegs {
		dirPath := "/" + strings.Join(allSegs[:i+1], "/")
		cacheKey := baseKey + "|" + dirPath
		if skipCached && c.dirCache.has(cacheKey) {
			continue
		}
		dirURL := buildDirURL(baseURL, basePath, dirPath)
		mkcolCtx := ctx
		if i < rootSegCount-1 {
			mkcolCtx = withAllowedRedirectPrefix(ctx, buildManagedPathPrefix(basePath, dirPath))
		}
		resp, cancel, err := c.doRequest(mkcolCtx, node, "MKCOL", dirURL, nil, 0, nil)
		if err != nil {
			return false, err
		}
		status := resp.StatusCode
		drainAndClose(resp.Body)
		cancel()

		switch status {
		case http.StatusCreated, http.StatusOK, http.StatusNoContent, http.StatusMovedPermanently, http.StatusMethodNotAllowed:
			c.dirCache.put(cacheKey)
		case http.StatusConflict, http.StatusNotFound:
			return skipCached, mapHTTPStatusError("mkcol", status, node)
		default:
			return false, mapHTTPStatusError("mkcol", status, node)
		}
	}
	return false, nil
}

func (c *Client) doPutOnce(ctx context.Context, node NodeConfig, objURL string, content []byte, contentType string) (int, error) {
	if content == nil {
		content = []byte{}
	}
	headers := map[string]string{
		"Content-Type": contentType,
	}
	resp, cancel, err := c.doRequest(ctx, node, http.MethodPut, objURL, content, int64(len(content)), headers)
	if err != nil {
		return 0, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, mapHTTPStatusError("put", resp.StatusCode, node)
}

func (c *Client) propfindObjectInfo(ctx context.Context, node NodeConfig, objURL string) (ObjectInfo, bool, error) {
	headers := map[string]string{
		"Depth":        "0",
		"Content-Type": "application/xml; charset=utf-8",
	}
	body := []byte(propfindDepthZeroBody)
	resp, cancel, err := c.doRequest(ctx, node, "PROPFIND", objURL, body, int64(len(body)), headers)
	if err != nil {
		return ObjectInfo{}, false, err
	}
	defer cancel()
	defer drainAndClose(resp.Body)

	if resp.StatusCode == http.StatusNotFound {
		return ObjectInfo{}, false, nil
	}
	// C-2：PROPFIND 除 404 外仅接受标准 207 Multi-Status；网关返回的 200 OK 错误页等非 207 状态一律报错，绝不误判为 404。
	if resp.StatusCode != http.StatusMultiStatus {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return ObjectInfo{}, false, &StatusError{
				Op:         "propfind",
				StatusCode: resp.StatusCode,
				Message:    "unexpected non-multistatus response",
			}
		}
		return ObjectInfo{}, false, mapHTTPStatusError("propfind", resp.StatusCode, node)
	}

	rawXML, readErr := readBounded(resp.Body, maxPropfindBodyBytes)
	if readErr != nil {
		return ObjectInfo{}, false, c.wrapTransportError("propfind", resp.Request.Context(), readErr, node)
	}
	info, exists, parseErr := parsePropfindResponse(rawXML)
	if parseErr != nil {
		var stErr *StatusError
		if errors.As(parseErr, &stErr) {
			return ObjectInfo{}, false, &StatusError{
				Op:         stErr.Op,
				StatusCode: stErr.StatusCode,
				Message:    SanitizeError(stErr, node),
				Err:        stErr.Err,
			}
		}
		return ObjectInfo{}, false, &StatusError{
			Op:         "propfind",
			StatusCode: resp.StatusCode,
			Message:    SanitizeError(parseErr, node),
		}
	}
	return info, exists, nil
}

func withAllowedRedirectPrefix(ctx context.Context, prefix string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, redirectAllowedPrefixCtxKey{}, normalizeAllowedPrefix(prefix))
}

func buildManagedPathPrefix(basePath, subPath string) string {
	combined := strings.TrimRight(basePath, "/")
	cleanSub := strings.Trim(subPath, "/")
	if cleanSub != "" {
		combined += "/" + cleanSub
	}
	if combined == "" {
		return "/"
	}
	return path.Clean(combined)
}

func normalizeAllowedPrefix(prefix string) string {
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(trimmed, "/"))
	if cleaned == "." || cleaned == "" {
		return "/"
	}
	return cleaned
}

func isPathWithinManagedPrefix(rawNextPath, allowedPrefix string) bool {
	normPrefix := normalizeAllowedPrefix(allowedPrefix)
	raw := rawNextPath
	if raw == "" {
		raw = "/"
	}
	if !strings.HasPrefix(raw, "/") {
		return false
	}
	cleaned := path.Clean(raw)
	if normPrefix == "/" {
		return strings.HasPrefix(cleaned, "/")
	}
	return cleaned == normPrefix || strings.HasPrefix(cleaned, normPrefix+"/")
}

// doRequest 构造并发送带限时上下文、同源受管根路径重定向边界与 Basic Auth 的单次 HTTP 请求，统一脱敏传输层错误。
func (c *Client) doRequest(
	ctx context.Context,
	node NodeConfig,
	method string,
	targetURL string,
	body []byte,
	contentLength int64,
	headers map[string]string,
) (*http.Response, context.CancelFunc, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasPrefix := ctx.Value(redirectAllowedPrefixCtxKey{}).(string); !hasPrefix {
		if _, basePath, normRoot, cfgErr := validateNodeConfig(node); cfgErr == nil {
			ctx = withAllowedRedirectPrefix(ctx, buildManagedPathPrefix(basePath, normRoot))
		}
	}
	reqCtx := ctx
	cancel := func() {}
	if c.requestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, c.requestTimeout)
	}

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, targetURL, bodyReader)
	if err != nil {
		cancel()
		return nil, nil, &StatusError{
			Op:      strings.ToLower(method),
			Message: SanitizeError(err, node),
		}
	}
	if body != nil {
		req.ContentLength = contentLength
		// 显式保留 GetBody，确保同源 307/308 重定向时可完整重放请求体。
		payload := body
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(payload)), nil
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if node.Username != "" || node.Password != "" {
		req.SetBasicAuth(node.Username, node.Password)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		cancel()
		return nil, nil, c.wrapTransportError(strings.ToLower(method), reqCtx, err, node)
	}
	return resp, cancel, nil
}

// safeCheckRedirect 实施严格同源重定向守卫：
// 1. 跨源（scheme/host/port 任一不同）或含内嵌 userinfo 一律拒绝，零请求发往异源，防止 Basic Auth 与数据外泄；
// 2. MKCOL 收到同源 301 时保留原响应交由 EnsureDir 按“目录已存在”处理，不转为 GET；
// 3. 同源重定向最多允许 DefaultMaxRedirects（3）跳，并保留原始 Authorization 头。
func safeCheckRedirect(next *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if next == nil || next.URL == nil || next.URL.User != nil {
		return errCrossOriginRedirect
	}
	scheme := strings.ToLower(strings.TrimSpace(next.URL.Scheme))
	if scheme != "http" && scheme != "https" {
		return errCrossOriginRedirect
	}
	for _, prev := range via {
		if prev == nil || !sameOriginURL(prev.URL, next.URL) {
			return errCrossOriginRedirect
		}
	}
	// W-4：同源重定向目标路径经规范化后必须仍位于当前受管路径前缀内，
	// 严禁越界重定向至 /login 或其他租户目录重放 PUT/DELETE 或产生假阳性。
	if containsControlOrBackslash(next.URL.Path) || hasForbiddenEncodedChars(next.URL.EscapedPath()) {
		return errOutOfScopeRedirect
	}
	if allowedPrefix, ok := via[0].Context().Value(redirectAllowedPrefixCtxKey{}).(string); ok && allowedPrefix != "" {
		if !isPathWithinManagedPrefix(next.URL.Path, allowedPrefix) {
			return errOutOfScopeRedirect
		}
	}
	// MKCOL 遇同源 301 时直接返回原响应，避免 Go 将 MKCOL 改写为 GET。
	if via[0].Method == "MKCOL" && next.Response != nil && next.Response.StatusCode == http.StatusMovedPermanently {
		return http.ErrUseLastResponse
	}
	if len(via) > DefaultMaxRedirects {
		return errTooManyRedirects
	}
	// 同源重定向严格保留原始 HTTP 方法与请求体，防止 301/302 将 PUT/DELETE 静默降级为 GET。
	orig := via[0]
	if next.Method != orig.Method {
		if orig.ContentLength > 0 && orig.GetBody == nil {
			return http.ErrUseLastResponse
		}
		next.Method = orig.Method
		if orig.GetBody != nil {
			bodyCopy, err := orig.GetBody()
			if err != nil {
				return err
			}
			next.Body = bodyCopy
			next.ContentLength = orig.ContentLength
			next.GetBody = orig.GetBody
		}
		if ct := orig.Header.Get("Content-Type"); ct != "" && next.Header.Get("Content-Type") == "" {
			next.Header.Set("Content-Type", ct)
		}
	}
	// 确认同源后显式保留首跳 Authorization，防止默认端口写法差异导致丢失鉴权头。
	if auth := orig.Header.Get("Authorization"); auth != "" && next.Header.Get("Authorization") == "" {
		next.Header.Set("Authorization", auth)
	}
	return nil
}

func (c *Client) wrapTransportError(op string, reqCtx context.Context, err error, node NodeConfig) error {
	var sentinel error
	switch {
	case errors.Is(err, errCrossOriginRedirect):
		sentinel = errCrossOriginRedirect
	case errors.Is(err, errOutOfScopeRedirect):
		sentinel = errOutOfScopeRedirect
	case errors.Is(err, errTooManyRedirects):
		sentinel = errTooManyRedirects
	case errors.Is(err, context.Canceled) || (reqCtx != nil && errors.Is(reqCtx.Err(), context.Canceled)):
		sentinel = context.Canceled
	case errors.Is(err, context.DeadlineExceeded) || (reqCtx != nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded)):
		sentinel = context.DeadlineExceeded
	}
	msg := SanitizeError(err, node)
	if errors.Is(err, errCrossOriginRedirect) {
		msg = errCrossOriginRedirect.Error()
	} else if errors.Is(err, errOutOfScopeRedirect) {
		msg = errOutOfScopeRedirect.Error()
	} else if errors.Is(err, errTooManyRedirects) {
		msg = errTooManyRedirects.Error()
	}
	return &StatusError{
		Op:      op,
		Message: msg,
		Err:     sentinel,
	}
}

func mapHTTPStatusError(op string, statusCode int, _ NodeConfig) error {
	var sentinel error
	msg := http.StatusText(statusCode)
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		sentinel = ErrUnauthorized
		msg = ErrUnauthorized.Error()
	case http.StatusNotFound:
		sentinel = ErrNotFound
		msg = ErrNotFound.Error()
	case http.StatusConflict:
		sentinel = ErrObjectConflict
		msg = ErrObjectConflict.Error()
	case http.StatusRequestEntityTooLarge:
		sentinel = ErrObjectTooLarge
		msg = ErrObjectTooLarge.Error()
	}
	return &StatusError{
		Op:         op,
		StatusCode: statusCode,
		Message:    msg,
		Err:        sentinel,
	}
}

func objectInfoFromHeaders(h http.Header, contentLength int64) ObjectInfo {
	info := ObjectInfo{
		Size:        contentLength,
		ETag:        strings.TrimSpace(h.Get("ETag")),
		ContentType: strings.TrimSpace(h.Get("Content-Type")),
	}
	if info.Size < 0 {
		if rawLen := strings.TrimSpace(h.Get("Content-Length")); rawLen != "" {
			if n, err := strconv.ParseInt(rawLen, 10, 64); err == nil && n >= 0 {
				info.Size = n
			}
		}
	}
	if rawMod := strings.TrimSpace(h.Get("Last-Modified")); rawMod != "" {
		if t, err := http.ParseTime(rawMod); err == nil {
			info.LastModified = t.UTC()
		}
	}
	return info
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, ErrObjectTooLarge
	}
	lr := io.LimitReader(r, limit+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrObjectTooLarge
	}
	return data, nil
}

func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
	_ = body.Close()
}

func buildCacheBaseKey(nodeID, username string, baseURL *url.URL, basePath string) string {
	normURL := baseURL.Scheme + "://" + strings.ToLower(baseURL.Host) + basePath
	return nodeID + "|" + username + "|" + normURL
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func elapsedMs(start time.Time) int64 {
	d := time.Since(start).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}

// --- PROPFIND Depth: 0 XML 解析 ---

type davMultistatus struct {
	XMLName   xml.Name      `xml:""`
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href      string        `xml:"href"`
	Status    string        `xml:"status"`
	Propstats []davPropstat `xml:"propstat"`
}

type davPropstat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}

type davResourceType struct {
	Collection *struct{} `xml:"collection"`
}

type davProp struct {
	ContentLength string          `xml:"getcontentlength"`
	ETag          string          `xml:"getetag"`
	ContentType   string          `xml:"getcontenttype"`
	LastModified  string          `xml:"getlastmodified"`
	ResourceType  davResourceType `xml:"resourcetype"`
}

func parseHTTPStatusLineCode(raw string) (int, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) < 2 || !strings.HasPrefix(strings.ToUpper(fields[0]), "HTTP/") {
		return 0, false
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil || code < 100 || code > 599 {
		return 0, false
	}
	return code, true
}

func parsePropfindResponse(raw []byte) (ObjectInfo, bool, error) {
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return ObjectInfo{}, false, fmt.Errorf("invalid propfind xml: %w", err)
	}
	if !strings.EqualFold(ms.XMLName.Local, "multistatus") || len(ms.Responses) == 0 {
		return ObjectInfo{}, false, fmt.Errorf("invalid propfind multistatus response")
	}
	resp := ms.Responses[0]
	var info ObjectInfo
	info.Size = -1
	foundOK := false
	firstErrCode := 0
	for _, ps := range resp.Propstats {
		code, ok := parseHTTPStatusLineCode(ps.Status)
		if !ok {
			return ObjectInfo{}, false, fmt.Errorf("invalid propfind propstat status")
		}
		if code >= 200 && code < 300 {
			if ps.Prop.ResourceType.Collection != nil {
				return ObjectInfo{}, false, &StatusError{
					Op:         "propfind",
					StatusCode: http.StatusConflict,
					Err:        ErrObjectConflict,
					Message:    "remote path is a directory collection",
				}
			}
			foundOK = true
			if rawLen := strings.TrimSpace(ps.Prop.ContentLength); rawLen != "" {
				if n, err := strconv.ParseInt(rawLen, 10, 64); err == nil && n >= 0 {
					info.Size = n
				}
			}
			if etag := strings.TrimSpace(ps.Prop.ETag); etag != "" {
				info.ETag = etag
			}
			if ct := strings.TrimSpace(ps.Prop.ContentType); ct != "" {
				info.ContentType = ct
			}
			if lm := strings.TrimSpace(ps.Prop.LastModified); lm != "" {
				if t, err := http.ParseTime(lm); err == nil {
					info.LastModified = t.UTC()
				} else if t, err := time.Parse(time.RFC3339, lm); err == nil {
					info.LastModified = t.UTC()
				}
			}
			continue
		}
		if code != http.StatusNotFound && firstErrCode == 0 {
			firstErrCode = code
		}
	}
	if foundOK {
		return info, true, nil
	}
	if firstErrCode != 0 {
		return ObjectInfo{}, false, mapHTTPStatusError("propfind", firstErrCode, NodeConfig{})
	}
	// 未找到任何 2xx propstat：仅当无文件属性级 propstat 且响应级 <status> 明确为 404 时，才判定对象不存在；
	// 属性级 404、401/403/423/500 或缺失有效状态一律返回 error，杜绝删后复核误判已删除。
	if len(resp.Propstats) == 0 {
		respCode, ok := parseHTTPStatusLineCode(resp.Status)
		if !ok {
			return ObjectInfo{}, false, fmt.Errorf("missing valid status in propfind response")
		}
		if respCode == http.StatusNotFound {
			return ObjectInfo{}, false, nil
		}
		if respCode >= 200 && respCode < 300 {
			return ObjectInfo{}, false, fmt.Errorf("propfind 2xx response missing propstat")
		}
		return ObjectInfo{}, false, mapHTTPStatusError("propfind", respCode, NodeConfig{})
	}
	return ObjectInfo{}, false, fmt.Errorf("propfind returned no 2xx properties")
}

// --- 有界并发安全 LRU 目录缓存 ---

type dirLRUCache struct {
	mu      sync.Mutex
	max     int
	entries map[string]*list.Element
	order   *list.List
}

func newDirLRUCache(maxEntries int) *dirLRUCache {
	if maxEntries <= 0 {
		maxEntries = DefaultDirCacheMaxEntries
	}
	return &dirLRUCache{
		max:     maxEntries,
		entries: make(map[string]*list.Element, min(maxEntries, 128)),
		order:   list.New(),
	}
}

func (c *dirLRUCache) has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.order.MoveToFront(elem)
		return true
	}
	return false
}

func (c *dirLRUCache) put(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.order.MoveToFront(elem)
		return
	}
	elem := c.order.PushFront(key)
	c.entries[key] = elem
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		c.order.Remove(oldest)
		if oldKey, ok := oldest.Value.(string); ok {
			delete(c.entries, oldKey)
		}
	}
}

func (c *dirLRUCache) deleteByPrefix(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, elem := range c.entries {
		if strings.HasPrefix(k, prefix) {
			c.order.Remove(elem)
			delete(c.entries, k)
		}
	}
}

func (c *dirLRUCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*list.Element)
	c.order.Init()
}
