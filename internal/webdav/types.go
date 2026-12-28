package webdav

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultRequestTimeout 为单次 WebDAV HTTP 请求的默认超时时间。
	DefaultRequestTimeout = 30 * time.Second
	// DefaultMaxReadBytes 为单次对象读取/核验允许的默认最大字节数（32 MiB）。
	DefaultMaxReadBytes int64 = 32 * 1024 * 1024
	// DefaultDirCacheMaxEntries 为已创建目录内存缓存的默认最大条目数。
	DefaultDirCacheMaxEntries = 2048
	// DefaultMaxRedirects 为允许的同源重定向最大跳数。
	DefaultMaxRedirects = 3
)

var (
	// ErrInvalidNodeConfig 表示节点配置不合法（如 URL 协议、主机或根目录非法）。
	ErrInvalidNodeConfig = errors.New("webdav: invalid node config")
	// ErrInvalidObjectPath 表示对象或目录相对路径不合法（如空路径、路径穿越或控制字符）。
	ErrInvalidObjectPath = errors.New("webdav: invalid object path")
	// ErrNodeDisabled 表示目标 WebDAV 节点已禁用，客户端已拦截且零出站请求。
	ErrNodeDisabled = errors.New("webdav: node is disabled")
	// ErrNotFound 表示远端对象不存在（404）。
	ErrNotFound = errors.New("webdav: object not found")
	// ErrUnauthorized 表示远端鉴权失败或无权限（401/403）。
	ErrUnauthorized = errors.New("webdav: unauthorized")
	// ErrObjectTooLarge 表示远端对象超过允许读取/核验的大小上限。
	ErrObjectTooLarge = errors.New("webdav: object exceeds maximum allowed size")
	// ErrIntegrityMismatch 表示完整性核验参数或校验结果不匹配。
	ErrIntegrityMismatch = errors.New("webdav: integrity mismatch")
	// ErrObjectConflict 表示远端路径或资源状态冲突（409）。
	ErrObjectConflict = errors.New("webdav: object conflict")

	// errCrossOriginRedirect 内部哨兵错误，用于拦截跨源重定向防止凭据与数据泄露。
	errCrossOriginRedirect = errors.New("webdav: cross-origin redirect blocked")
	// errTooManyRedirects 内部哨兵错误，用于拦截超过跳数上限的重定向。
	errTooManyRedirects = errors.New("webdav: too many redirects")
)

// NodeConfig 描述单个 WebDAV 存储节点的连接与鉴权配置。
type NodeConfig struct {
	ID       string
	Name     string
	URL      string
	RootPath string
	Username string
	Password string
	Enabled  bool
}

// ClientOptions 配置纯 Go WebDAV 客户端的超时、读取上限与目录缓存容量。
type ClientOptions struct {
	HTTPClient         *http.Client
	RequestTimeout     time.Duration
	MaxReadBytes       int64
	DirCacheMaxEntries int
}

// TestResult 表示只读连通性与根目录探测的结果（Message 已严格脱敏）。
type TestResult struct {
	OK         bool
	StatusCode int
	RootExists bool
	LatencyMs  int64
	Message    string
}

// ObjectInfo 表示远端 WebDAV 对象的元信息。
type ObjectInfo struct {
	Size         int64
	ETag         string
	ContentType  string
	LastModified time.Time
}

// VerifyResult 表示流式下载并计算 SHA-256 后的完整性核验结果。
type VerifyResult struct {
	Matched        bool
	Exists         bool
	ActualSize     int64
	ActualSHA256   string
	MismatchReason string
}

// StatusError 表示已脱敏的 WebDAV 操作或 HTTP 状态错误，同时保留哨兵错误链路。
type StatusError struct {
	Op         string
	StatusCode int
	Message    string
	Err        error
}

// Error 返回脱敏后的可读错误摘要，不包含任何网盘地址或凭据。
func (e *StatusError) Error() string {
	if e == nil {
		return ""
	}
	op := strings.TrimSpace(e.Op)
	msg := strings.TrimSpace(e.Message)
	switch {
	case op != "" && e.StatusCode > 0 && msg != "":
		return fmt.Sprintf("webdav %s failed (status %d): %s", op, e.StatusCode, msg)
	case op != "" && e.StatusCode > 0:
		return fmt.Sprintf("webdav %s failed (status %d)", op, e.StatusCode)
	case op != "" && msg != "":
		return fmt.Sprintf("webdav %s failed: %s", op, msg)
	case msg != "":
		return msg
	case e.Err != nil:
		return e.Err.Error()
	default:
		return "webdav: operation failed"
	}
}

// Unwrap 仅暴露安全的哨兵或上下文错误，避免原始底层 *url.Error 泄露地址。
func (e *StatusError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
