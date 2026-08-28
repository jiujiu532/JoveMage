package httpapi

import (
	"bytes"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/protocol"
)

// MediaReadHandler 是可挂载的只读媒体静态文件 handler。
//
// 它从 media.BlobStore 安全读取文件并直接交给 http.ServeContent 输出
// （支持 Range、If-Modified-Since 与 HEAD）。路径安全完全委托给
// media.NormalizeRelativePath / ResolveUnderRoot：拒绝 traversal、绝对路径、
// 反斜杠/盘符/空段/NUL/Windows 保留名，并拒绝符号链接逃逸，只允许在
// BlobStore root 内读取。错误使用现有 protocol 的 FastAPI detail envelope。
//
// 挂载方式（不经过 http.StripPrefix）：
//
//	mux.Handle("/images/", httpapi.NewMediaReadHandler(imagesBlob, "/images/"))
//	mux.Handle("/image-thumbnails/", httpapi.NewMediaReadHandler(thumbBlob, "/image-thumbnails/").WithSuffix(".png"))
type MediaReadHandler struct {
	// Blob 是文件来源；root 由 BlobStore 决定。
	Blob media.BlobStore
	// Prefix 是挂载 URL 前缀，例如 "/images/"；用于从 r.URL.Path 剥离出相对路径。
	Prefix string
	// Suffix 在规范化相对路径之后追加，例如 "/image-thumbnails/" 的 rel -> rel.png 映射。
	Suffix string
	// NotFoundDetail 是 404 时的 FastAPI detail 文案；默认 "image not found"。
	NotFoundDetail string
}

// NewMediaReadHandler 构造一个挂载在 prefix 下的只读媒体 handler。
func NewMediaReadHandler(blob media.BlobStore, prefix string) *MediaReadHandler {
	return &MediaReadHandler{Blob: blob, Prefix: prefix}
}

// WithSuffix 返回带后缀的副本（链式设置，不修改接收者）。
func (h *MediaReadHandler) WithSuffix(suffix string) *MediaReadHandler {
	clone := *h
	clone.Suffix = suffix
	return &clone
}

// WithNotFoundDetail 返回带自定义 404 detail 文案的副本。
func (h *MediaReadHandler) WithNotFoundDetail(detail string) *MediaReadHandler {
	clone := *h
	clone.NotFoundDetail = detail
	return &clone
}

func (h *MediaReadHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// CORS 在进入任何分支前设置，错误响应（404/405/typed-nil）也能被浏览器读取。
	setMediaCORS(w)
	if h == nil || isNilMediaStore(h.Blob) {
		protocol.WriteError(w, r, http.StatusNotFound, h.detail())
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		protocol.WriteError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	// r.URL.Path 是解码后的路径：`a%2fb.png` 会被解码成嵌套路径 `a/b.png`，`%5c`
	// 在 Windows 上同样会变成路径分隔符。必须在进入前缀剥离/规范化之前按原始转义
	// 形式整体拒绝，避免静态 handler 意外服务解码后的嵌套文件或绕过前缀边界。
	if hasEncodedSeparator(r.URL) {
		protocol.WriteError(w, r, http.StatusNotFound, h.detail())
		return
	}
	rel, ok := stripURLPrefix(r.URL.Path, h.Prefix)
	if !ok || strings.TrimSpace(rel) == "" {
		protocol.WriteError(w, r, http.StatusNotFound, h.detail())
		return
	}
	normalized, err := media.NormalizeRelativePath(rel)
	if err != nil {
		protocol.WriteError(w, r, http.StatusNotFound, h.detail())
		return
	}
	if h.Suffix != "" {
		normalized += h.Suffix
	}
	name := path.Base(normalized)
	if ctype := mediaTypeFor(name); ctype != "" {
		w.Header().Set("Content-Type", ctype)
	}

	// 优先流式输出（LocalBlobStore.Open 已做 root 限制与 symlink 拒绝）；
	// 其余 BlobStore 走 Get 内存回退。
	switch store := h.Blob.(type) {
	case fileOpener:
		f, err := store.Open(normalized)
		if err != nil {
			protocol.WriteError(w, r, http.StatusNotFound, h.detail())
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			protocol.WriteError(w, r, http.StatusNotFound, h.detail())
			return
		}
		http.ServeContent(w, r, name, info.ModTime(), f)
	default:
		payload, err := h.Blob.Get(normalized)
		if err != nil {
			protocol.WriteError(w, r, http.StatusNotFound, h.detail())
			return
		}
		// Stat 仅用于提供 modtime；Get 已成功取得内容时，Stat 失败降级为零
		// modtime 继续输出，不因元数据缺失把已读取的内容变成 404。路径安全已由
		// NormalizeRelativePath + store 自身解析保证，未牺牲任何安全语义。
		modtime := time.Time{}
		if info, statErr := h.Blob.Stat(normalized); statErr == nil {
			modtime = info.ModTime()
		}
		http.ServeContent(w, r, name, modtime, bytes.NewReader(payload))
	}
}

func (h *MediaReadHandler) detail() string {
	if h != nil && strings.TrimSpace(h.NotFoundDetail) != "" {
		return h.NotFoundDetail
	}
	return "image not found"
}

// mediaImageHandler 返回挂载到 `/images/` 的公开原图静态 handler。
// Gallery 未接线或本地 blob root 不可用时 Blob 为 nil/typed-nil，返回 fail-safe 404；
// 本 handler 只读，不写 catalog/tags/thumbnail，也不生成任何文件。
func (s *Server) mediaImageHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Server.Media 与只读 /api/images 一样按请求取得，避免组合根后续替换同一
		// Server 的 Gallery 时 static mux 继续持有陈旧 BlobStore。
		NewMediaReadHandler(s.media().Blobs, "/images/").ServeHTTP(w, r)
	})
}

// mediaThumbnailHandler 返回挂载到 `/image-thumbnails/` 的公开缩略图静态 handler。
// 通过 WithSuffix(".png") 只服务已存在的 `<thumbnail-root>/<rel>.png`；缩略图缓存
// 未装配（webdav/缺 root/重叠）时返回 fail-safe 404，绝不按需生成或修改原图。
func (s *Server) mediaThumbnailHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 与原图路由相同，按请求读取当前 Gallery，保持与只读 API 的装配语义一致。
		NewMediaReadHandler(s.media().Thumbnails, "/image-thumbnails/").WithSuffix(".png").ServeHTTP(w, r)
	})
}

// fileOpener 是 LocalBlobStore.Open 的窄接口，用于流式读取。
type fileOpener interface {
	Open(rel string) (*os.File, error)
}

// isNilMediaStore 判断 BlobStore 接口是否为空或持有 nil 指针/可空值。
// 接口持有 typed-nil 指针时 `b == nil` 为 false，随后调用 Open/Get 会在方法内
// 解引用 nil 指针 panic；这里统一视为未配置，与未设置 Blob 同语义。
func isNilMediaStore(b media.BlobStore) bool {
	return isNilInterface(b)
}

// isNilInterface 判断任意接口是否为空或持有 nil 指针/可空值（typed-nil）。
func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map, reflect.Chan, reflect.Func:
		return rv.IsNil()
	default:
		return false
	}
}

// hasEncodedSeparator 检测请求 URL 的原始转义路径是否含编码的 `/`（%2f）或
// 反斜杠 `\`（%5c）。EscapedPath 优先返回客户端原始 RawPath，因此能区分
// `a%2fb.png`（应拒绝）与 `a%252fb.png`（字面量 `%2f` 文件名，不解码为分隔符）。
// 返回 true 时调用方按 fail-closed 拒绝请求。
func hasEncodedSeparator(u *url.URL) bool {
	if u == nil {
		return false
	}
	lower := strings.ToLower(u.EscapedPath())
	return strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c")
}

// stripURLPrefix 从 urlPath 中剥离已规范化的前缀，返回剩余相对路径。
// ok=false 表示该路径不属于此前缀。
func stripURLPrefix(urlPath, prefix string) (string, bool) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return strings.TrimPrefix(urlPath, "/"), true
	}
	prefix = "/" + strings.Trim(prefix, "/")
	if urlPath == prefix || urlPath == prefix+"/" {
		return "", true
	}
	if strings.HasPrefix(urlPath, prefix+"/") {
		return urlPath[len(prefix)+1:], true
	}
	return "", false
}

func setMediaCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
}

// mediaContentTypes 与 internal/media types.go 的扩展名集合保持一致；
// 显式映射优先于 mime.TypeByExtension，避免依赖平台 registry。
var mediaContentTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
	".bmp":  "image/bmp",
	".mp4":  "video/mp4",
	".webm": "video/webm",
	".mov":  "video/quicktime",
	".m4v":  "video/x-m4v",
	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".m4a":  "audio/mp4",
	".flac": "audio/flac",
	".vtt":  "text/vtt",
	".lrc":  "text/plain",
	".txt":  "text/plain",
}

func mediaTypeFor(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ctype, ok := mediaContentTypes[ext]; ok {
		return ctype
	}
	return mime.TypeByExtension(ext)
}
