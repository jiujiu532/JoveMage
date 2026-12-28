package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
)

type corsProfile uint8

const (
	// corsNone 表示仅同源访问（/auth/*、/api/*、页面及未知路由），不输出任何跨域放行头。
	corsNone corsProfile = iota
	// corsPublicRead 表示公开只读健康探针（/health），无 Cookie、仅允许 GET/HEAD/OPTIONS。
	corsPublicRead
	// corsBusinessAPI 表示对外 /v1 业务接口，允许无 Cookie 跨域并显式放行 API Key 契约请求头。
	corsBusinessAPI
	// corsProtectedMedia 表示受保护图片资源（/images/*、/image-thumbnails/*），允许无 Cookie 跨域读取。
	corsProtectedMedia
)

const (
	// 按 WHATWG Fetch 无凭据模式（永不返回 Access-Control-Allow-Credentials）设置 *, Authorization...，
	// 兼容浏览器端官方 OpenAI JS/TS SDK 的 x-stainless-* 等扩展头并显式保留 Authorization（W-2）。
	businessCORSAllowHeaders  = "*, Authorization, Content-Type, Idempotency-Key, X-Request-ID, X-Trace-ID"
	businessCORSExposeHeaders = "X-Request-ID, X-Trace-ID, Retry-After"
	mediaCORSAllowHeaders     = "Authorization, Range, If-Modified-Since, If-None-Match, If-Range, X-Request-ID, X-Trace-ID"
	mediaCORSExposeHeaders    = "X-Request-ID, X-Trace-ID, Content-Length, Content-Range, Accept-Ranges, ETag"
	healthCORSAllowHeaders    = "X-Request-ID, X-Trace-ID"
	healthCORSExposeHeaders   = "X-Request-ID, X-Trace-ID"
)

// requestIDAndAccessLogMiddleware 统一消毒/回写 X-Request-ID 与 X-Trace-ID，并记录脱敏访问日志：
// 绝不记录查询参数（RawQuery）、Authorization、Cookie 或任意明文凭据。
func requestIDAndAccessLogMiddleware(logger *observability.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		requestID, traceID := observability.IDsFromRequest(r)
		c.Writer.Header().Set(observability.RequestIDHeader, requestID)
		c.Writer.Header().Set(observability.TraceIDHeader, traceID)
		ctx := observability.WithRequestIDs(r.Context(), requestID, traceID)
		c.Request = r.WithContext(ctx)

		c.Next()

		if logger != nil {
			logger.Debug(map[string]any{
				"event":      "http_request",
				"method":     r.Method,
				"path":       r.URL.Path,
				"status":     c.Writer.Status(),
				"request_id": requestID,
				"trace_id":   traceID,
			})
		}
	}
}

// recoveryMiddleware 捕获处理器中的意外 panic，记录脱敏日志并返回标准域错误信封（HEAD 无正文），
// 绝不向客户端暴露堆栈或内部敏感状态。
func recoveryMiddleware(logger *observability.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				if logger != nil {
					logger.Error(map[string]any{
						"event":      "http_panic_recovered",
						"method":     c.Request.Method,
						"path":       c.Request.URL.Path,
						"request_id": observability.RequestIDFrom(c.Request.Context()),
						"trace_id":   observability.TraceIDFrom(c.Request.Context()),
					})
				}
				if !c.Writer.Written() {
					protocol.WriteError(c.Writer, c.Request, http.StatusInternalServerError, "Internal Server Error")
					c.Writer.WriteHeaderNow()
				}
				c.Abort()
			}
		}()
		c.Next()
	}
}

// applyCORSHeaders 按路径域写出精确的跨域响应头；始终不设置 Access-Control-Allow-Credentials，
// 确保第三方网页绝不能借管理员 Cookie 绕过同源保护。
func applyCORSHeaders(w http.ResponseWriter, profile corsProfile, allowedMethods []string) {
	if w == nil || profile == corsNone {
		return
	}
	h := w.Header()
	h.Del("Access-Control-Allow-Credentials")
	switch profile {
	case corsPublicRead:
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		h.Set("Access-Control-Allow-Headers", healthCORSAllowHeaders)
		h.Set("Access-Control-Expose-Headers", healthCORSExposeHeaders)
	case corsBusinessAPI:
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", formatAllowedMethodsWithOptions(allowedMethods))
		h.Set("Access-Control-Allow-Headers", businessCORSAllowHeaders)
		h.Set("Access-Control-Expose-Headers", businessCORSExposeHeaders)
	case corsProtectedMedia:
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		h.Set("Access-Control-Allow-Headers", mediaCORSAllowHeaders)
		h.Set("Access-Control-Expose-Headers", mediaCORSExposeHeaders)
	}
}

func formatAllowedMethodsWithOptions(methods []string) string {
	out := make([]string, 0, len(methods)+1)
	seen := make(map[string]bool, len(methods)+1)
	for _, m := range methods {
		up := strings.ToUpper(strings.TrimSpace(m))
		if up == "" || seen[up] {
			continue
		}
		seen[up] = true
		out = append(out, up)
	}
	if !seen[http.MethodOptions] {
		out = append(out, http.MethodOptions)
	}
	return strings.Join(out, ", ")
}

func corsMiddleware(profile corsProfile, allowedMethods []string) gin.HandlerFunc {
	if profile == corsNone {
		return func(c *gin.Context) { c.Next() }
	}
	methodsCopy := append([]string(nil), allowedMethods...)
	return func(c *gin.Context) {
		applyCORSHeaders(c.Writer, profile, methodsCopy)
		c.Next()
	}
}

// makePreflightHandler 为开放跨域的合法路径生成显式 OPTIONS 预检处理器：
//   - 不要求 API Key，不触发生图或计量；
//   - 若浏览器通过 Access-Control-Request-Method 请求了该路径不支持的方法，返回 405（仍附带 CORS 头）；
//   - 有效预检返回 204 No Content（带该路径允许的 CORS 头及 X-Request-ID / X-Trace-ID）。
func makePreflightHandler(profile corsProfile, allowedMethods []string) gin.HandlerFunc {
	allowedSet := make(map[string]bool, len(allowedMethods)+1)
	for _, m := range allowedMethods {
		allowedSet[strings.ToUpper(strings.TrimSpace(m))] = true
	}
	allowedSet[http.MethodOptions] = true
	methodsCopy := append([]string(nil), allowedMethods...)

	return func(c *gin.Context) {
		applyCORSHeaders(c.Writer, profile, methodsCopy)
		c.Writer.Header().Add("Vary", "Access-Control-Request-Method")
		if acrmVals := c.Request.Header.Values("Access-Control-Request-Method"); len(acrmVals) > 0 {
			if len(acrmVals) != 1 {
				protocol.WriteError(c.Writer, c.Request, http.StatusMethodNotAllowed, "Method Not Allowed")
				c.Writer.WriteHeaderNow()
				return
			}
			reqMethod := strings.ToUpper(strings.TrimSpace(acrmVals[0]))
			if reqMethod == "" || !allowedSet[reqMethod] {
				protocol.WriteError(c.Writer, c.Request, http.StatusMethodNotAllowed, "Method Not Allowed")
				c.Writer.WriteHeaderNow()
				return
			}
		}
		c.Status(http.StatusNoContent)
		c.Writer.WriteHeaderNow()
	}
}
