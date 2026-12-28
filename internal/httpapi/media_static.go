package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// MediaReadHandler 是可挂载的只读图片静态文件 handler。
//
// 它从 media.BlobStore 安全读取图片文件并直接交给 http.ServeContent 输出
// （支持 Range、If-Modified-Since 与 HEAD）。路径安全完全委托给
// media.NormalizeRelativePath / ResolveUnderRoot，仅允许受支持的图片格式（拒绝任何音视频或文本扩展名）。
type MediaReadHandler struct {
	// Blob 是文件来源；root 由 BlobStore 决定。
	Blob media.BlobStore
	// Prefix 是挂载 URL 前缀，例如 "/images/"；用于从 r.URL.Path 剥离出相对路径。
	Prefix string
	// Suffix 在规范化相对路径之后追加，例如 "/image-thumbnails/" 的 rel -> rel.png 映射。
	Suffix string
	// NotFoundDetail 是 404 时的 FastAPI detail 文案；默认 "image not found"。
	NotFoundDetail string

	// sameOriginOnly 为 true 时表示经管理员同源 Cookie 授权读图：不输出 CORS 放行头并附加 CORP: same-origin（W-5）。
	sameOriginOnly bool
}

// NewMediaReadHandler 构造一个挂载在 prefix 下的只读图片媒体 handler。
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

func (h *MediaReadHandler) withSameOriginOnly() *MediaReadHandler {
	clone := *h
	clone.sameOriginOnly = true
	return &clone
}

func (h *MediaReadHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h != nil && h.sameOriginOnly {
		setSameOriginMediaHeaders(w)
	} else {
		setMediaCORS(w)
	}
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
	baseRel, ok := normalizeMediaImageRel(r, h.Prefix)
	if !ok {
		protocol.WriteError(w, r, http.StatusNotFound, h.detail())
		return
	}
	normalized := baseRel
	if h.Suffix != "" {
		normalized += h.Suffix
	}
	name := path.Base(normalized)
	ctype, ok := mediaTypeFor(name)
	if !ok {
		protocol.WriteError(w, r, http.StatusNotFound, h.detail())
		return
	}
	w.Header().Set("Content-Type", ctype)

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

// mediaImageHandler 返回挂载到 `/images/` 的受保护原图静态 handler（按管理员会话或 API Key 资源归属鉴权）。
func (s *Server) mediaImageHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveProtectedMedia(w, r, s.media().Blobs, "/images/", "")
	})
}

// mediaThumbnailHandler 返回挂载到 `/image-thumbnails/` 的受保护缩略图静态 handler（按管理员会话或 API Key 资源归属鉴权）。
func (s *Server) mediaThumbnailHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveProtectedMedia(w, r, s.media().Thumbnails, "/image-thumbnails/", ".png")
	})
}

// serveProtectedMedia 执行媒体静态文件的资源归属与跨源安全鉴权（P1-Q1 / Q2）：
//  1. 跨源媒体请求（携带跨源 Origin / Referer 或 Sec-Fetch-Site: cross-site）绝不允许借管理员会话 Cookie 读图，
//     仅允许通过独立应用 API Key + IP/CIDR 访问策略 + Catalog 归属校验读取；
//  2. 同源请求若携带有效管理员会话 Cookie，拥有完整图库读取权限；
//  3. 否则必须携带有效且启用的独立应用 API Key，并通过全局+密钥级 IP/CIDR 黑白名单校验，
//     且仅当 Catalog 中该图片记录的 api_key_id（或 owner_id）非空且精确匹配当前密钥 ID 时放行（否则 404）；
//  4. 无有效凭据返回 401 JSON 错误。
func (s *Server) serveProtectedMedia(w http.ResponseWriter, r *http.Request, blob media.BlobStore, prefix, suffix string) {
	if r.Method == http.MethodOptions {
		setMediaCORS(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		setMediaCORS(w)
		protocol.WriteError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	// 0. 先执行纯 URL 语法与支持图片扩展名校验（不查磁盘与 Catalog，零枚举泄露）：
	//    空路径（/images/）、含编码分隔符（%2f/%5c）、路径穿越或非图片扩展名统一返回无 CORS 头的 JSON 404（W-4）。
	baseRel, ok := normalizeMediaImageRel(r, prefix)
	if !ok {
		protocol.WriteError(w, r, http.StatusNotFound, "image not found")
		return
	}

	// 1. 仅允许同源管理员会话 Cookie 读取全量图库；跨源请求禁止借用管理员 Cookie。
	//    管理员 Cookie 放行分支不输出 Access-Control-Allow-Origin 并设置 Cross-Origin-Resource-Policy: same-origin，
	//    防止局域网明文 HTTP（非 Secure Context 无 Sec-Fetch-Site）下同 IP 异端口借 SameSite=Lax Cookie 嵌图（W-5）。
	if !isCrossOriginMediaRequest(r) {
		if _, adminOK := s.sessions().ValidateRequest(r); adminOK {
			setSameOriginMediaHeaders(w)
			if s.Media == nil && s.domainNotReady(storage.DomainGallery) {
				s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
				return
			}
			if s.serveViaReplicaManager(w, r, baseRel, suffix, true, nil) {
				return
			}
			if suffix == "" && s.isMediaMarkedUnavailable(baseRel) {
				protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
					"detail": map[string]any{
						"error": "图片原文件当前不可用，请补齐原图并完成核验后重试",
						"code":  media.ErrCodeImageUnavailable,
					},
				})
				return
			}
			NewMediaReadHandler(blob, prefix).WithSuffix(suffix).withSameOriginOnly().ServeHTTP(w, r)
			return
		}
	}

	// 2. 否则按外部应用 API Key 模式开放无 Cookie 跨域读取，并执行全局与密钥级 IP/CIDR 黑白名单校验。
	setMediaCORS(w)
	if (s.Keys == nil || s.Media == nil) && s.domainNotReady(storage.DomainGallery) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainGallery)
		return
	}
	keyIdentity, authErr := auth.RequireAPIKey(r, s.keySource())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	if !s.enforceBusinessIPAccess(w, r, keyIdentity, false) {
		return
	}

	// 3. 校验 Catalog 资源归属：DB 瞬时故障返回 503 image_unavailable（绝不伪装为 404），
	//    非本密钥所有的图片一律返回 404（绝不触达 WebDAV 远端）；
	//    归属校验通过后将已查出的 meta 直接传入 ReplicaManager 流式输出，消除双次查库与整文件读入内存。
	meta, owned, lookupErr := s.mediaOwnedByKeyStrict(r.Context(), baseRel, keyIdentity.ID)
	if lookupErr != nil {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "图片读取暂不可用，请稍后重试",
				"code":  media.ErrCodeImageUnavailable,
			},
		})
		return
	}
	if !owned {
		protocol.WriteError(w, r, http.StatusNotFound, "image not found")
		return
	}
	if s.serveViaReplicaManager(w, r, baseRel, suffix, false, &meta) {
		return
	}
	if suffix == "" && meta.ReplicaStatus == media.ReplicaStatusMissingLocal {
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": "图片原文件当前不可用，请等待管理员补齐原图并核验后重试",
				"code":  media.ErrCodeImageUnavailable,
			},
		})
		return
	}
	NewMediaReadHandler(blob, prefix).WithSuffix(suffix).ServeHTTP(w, r)
}

// serveViaReplicaManager 在已通过鉴权与归属核验的前提下，经 P4 ReplicaManager 统一提供原图
// （本地正式原图 -> 私有暂存 -> 绑定已启用远端 WebDAV）及按需生成缩略图缓存。
// 当未装配 ReplicaManager 时返回 false，回退旧只读 BlobStore 路径保持测试兼容。
func (s *Server) serveViaReplicaManager(
	w http.ResponseWriter,
	r *http.Request,
	baseRel, suffix string,
	sameOriginOnly bool,
	preloadedMeta *media.MediaMetadata,
) bool {
	gallery := s.media()
	if gallery.Replicas == nil {
		return false
	}
	if sameOriginOnly {
		setSameOriginMediaHeaders(w)
	} else {
		setMediaCORS(w)
	}

	if suffix == "" {
		var err error
		if preloadedMeta != nil {
			err = gallery.Replicas.ServeAuthorizedOriginalWithMeta(w, r, *preloadedMeta)
		} else {
			err = gallery.Replicas.ServeAuthorizedOriginal(w, r, baseRel)
		}
		if err != nil {
			s.writeReplicaReadError(w, r, err, sameOriginOnly)
		}
		return true
	}

	// 缩略图（/image-thumbnails/<rel>）：按需从已授权原图生成并缓存；原图与缩略图严格保持相同权限边界。
	data, ctype, modTime, err := gallery.Replicas.ReadOrGenerateThumbnail(r.Context(), baseRel)
	if err != nil {
		s.writeReplicaReadError(w, r, err, sameOriginOnly)
		return true
	}
	if strings.TrimSpace(ctype) == "" {
		ctype = "image/png"
	}
	w.Header().Set("Content-Type", ctype)
	name := path.Base(baseRel) + suffix
	if ctype == "image/webp" {
		name = path.Base(baseRel)
	}
	http.ServeContent(w, r, name, modTime, bytes.NewReader(data))
	return true
}

func (s *Server) writeReplicaReadError(w http.ResponseWriter, r *http.Request, err error, sameOriginOnly bool) {
	if errors.Is(err, media.ErrImageUnavailable) || errors.Is(err, media.ErrRemoteNodeDisabled) || errors.Is(err, media.ErrRemoteNodeNotFound) {
		msg := "图片原文件当前不可用，请等待管理员补齐原图或恢复存储节点后重试"
		if sameOriginOnly {
			msg = "图片原文件当前不可用，请补齐原图、恢复存储节点或重新核验副本后重试"
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
			"detail": map[string]any{
				"error": msg,
				"code":  media.ErrCodeImageUnavailable,
			},
		})
		return
	}
	if errors.Is(err, media.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		protocol.WriteError(w, r, http.StatusNotFound, "image not found")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusServiceUnavailable, map[string]any{
		"detail": map[string]any{
			"error": "图片读取暂不可用，请稍后重试",
			"code":  media.ErrCodeImageUnavailable,
		},
	})
}

func isCrossOriginMediaRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	// 对 Fetch Metadata Sec-Fetch-Site 采用逐条严格白名单判定（W-3）：
	// 若携带该头，必须仅含单条非空值且为 same-origin 或 none；
	// 空值、多条重复头、逗号多值、same-site、cross-site 或未知值一律视为跨源，严禁借用管理员 Cookie。
	if fetchVals := r.Header.Values("Sec-Fetch-Site"); len(fetchVals) > 0 {
		if len(fetchVals) != 1 {
			return true
		}
		fetchSite := strings.ToLower(strings.TrimSpace(fetchVals[0]))
		if fetchSite != "same-origin" && fetchSite != "none" {
			return true
		}
	}
	return auth.VerifySameOrigin(r) != nil
}

func (s *Server) isMediaOwnedByKey(baseRel, keyID string) bool {
	_, owned := s.mediaOwnedByKey(baseRel, keyID)
	return owned
}

func (s *Server) mediaOwnedByKeyStrict(ctx context.Context, baseRel, keyID string) (media.MediaMetadata, bool, error) {
	if s == nil || strings.TrimSpace(baseRel) == "" || strings.TrimSpace(keyID) == "" {
		return media.MediaMetadata{}, false, nil
	}
	gallery := s.media()
	if isNilInterface(gallery.Catalog) {
		return media.MediaMetadata{}, false, nil
	}
	var (
		meta  media.MediaMetadata
		found bool
	)
	if sqlCat, ok := gallery.Catalog.(*media.SQLCatalog); ok {
		if sqlCat == nil {
			return media.MediaMetadata{}, false, nil
		}
		var err error
		meta, found, err = sqlCat.GetStrict(ctx, baseRel)
		if err != nil {
			return media.MediaMetadata{}, false, err
		}
	} else {
		meta, found = gallery.Catalog.Get(baseRel)
		if !found {
			if jsonCat, ok := gallery.Catalog.(*media.JSONCatalog); ok && jsonCat != nil {
				_ = jsonCat.Reload()
				meta, found = jsonCat.Get(baseRel)
			}
		}
	}
	if !found {
		return media.MediaMetadata{}, false, nil
	}
	ownerKeyID := extractMediaOwnerKeyID(meta)
	if ownerKeyID == "" || ownerKeyID != keyID {
		return media.MediaMetadata{}, false, nil
	}
	return meta, true, nil
}

func (s *Server) mediaOwnedByKey(baseRel, keyID string) (media.MediaMetadata, bool) {
	if s == nil || strings.TrimSpace(baseRel) == "" || strings.TrimSpace(keyID) == "" {
		return media.MediaMetadata{}, false
	}
	gallery := s.media()
	if isNilInterface(gallery.Catalog) {
		return media.MediaMetadata{}, false
	}
	meta, found := gallery.Catalog.Get(baseRel)
	if !found {
		if jsonCat, ok := gallery.Catalog.(*media.JSONCatalog); ok && jsonCat != nil {
			_ = jsonCat.Reload()
			meta, found = jsonCat.Get(baseRel)
		}
	}
	if !found {
		return media.MediaMetadata{}, false
	}
	ownerKeyID := extractMediaOwnerKeyID(meta)
	if ownerKeyID == "" || ownerKeyID != keyID {
		return media.MediaMetadata{}, false
	}
	return meta, true
}

func (s *Server) isMediaMarkedUnavailable(baseRel string) bool {
	if s == nil || strings.TrimSpace(baseRel) == "" {
		return false
	}
	gallery := s.media()
	if isNilInterface(gallery.Catalog) {
		return false
	}
	meta, found := gallery.Catalog.Get(baseRel)
	if !found {
		return false
	}
	return meta.ReplicaStatus == media.ReplicaStatusMissingLocal
}

func extractMediaOwnerKeyID(meta media.MediaMetadata) string {
	if len(meta.Extra) == 0 {
		return ""
	}
	for _, field := range []string{"api_key_id", "owner_id"} {
		if id := cleanString(meta.Extra[field]); id != "" {
			return id
		}
	}
	return ""
}

func normalizeMediaImageRel(r *http.Request, prefix string) (string, bool) {
	if r == nil || r.URL == nil || hasEncodedSeparator(r.URL) {
		return "", false
	}
	rel, ok := stripURLPrefix(r.URL.Path, prefix)
	if !ok || strings.TrimSpace(rel) == "" {
		return "", false
	}
	normalized, err := media.NormalizeRelativePath(rel)
	if err != nil || normalized != rel {
		return "", false
	}
	if _, isImage := mediaTypeFor(path.Base(normalized)); !isImage {
		return "", false
	}
	return normalized, true
}

// fileOpener 是 LocalBlobStore.Open 的窄接口，用于流式读取。
type fileOpener interface {
	Open(rel string) (*os.File, error)
}

func isNilMediaStore(b media.BlobStore) bool {
	return isNilInterface(b)
}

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

func hasEncodedSeparator(u *url.URL) bool {
	if u == nil {
		return false
	}
	lower := strings.ToLower(u.EscapedPath())
	return strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c")
}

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
	if w != nil {
		w.Header().Del("Cross-Origin-Resource-Policy")
	}
	applyCORSHeaders(w, corsProtectedMedia, nil)
}

func setSameOriginMediaHeaders(w http.ResponseWriter) {
	if w == nil {
		return
	}
	hdr := w.Header()
	hdr.Del("Access-Control-Allow-Origin")
	hdr.Del("Access-Control-Allow-Methods")
	hdr.Del("Access-Control-Allow-Headers")
	hdr.Del("Access-Control-Expose-Headers")
	hdr.Del("Access-Control-Allow-Credentials")
	hdr.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// mediaImageContentTypes 仅保留首版支持的图片格式映射，彻底移除音视频及字幕/文本 MIME 映射。
var mediaImageContentTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
	".bmp":  "image/bmp",
}

func mediaTypeFor(name string) (string, bool) {
	ext := strings.ToLower(path.Ext(name))
	ctype, ok := mediaImageContentTypes[ext]
	return ctype, ok
}
