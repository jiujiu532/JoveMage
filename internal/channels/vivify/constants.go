// Package vivify 实现纯 Go 标准库的 Vivify 渠道文生图、已有账号额度探测、已有会话校验续期与积分计量适配器。
// 首版严格仅支持文生图与已有账号维护，不包含任何上游账号注册、Turnstile 打码、外部传输桥或图片编辑逻辑。
package vivify

import (
	"net/url"
	"strings"
	"time"
)

const (
	// ChannelID 是 Vivify 渠道唯一标识。
	ChannelID = "vivify"
	// LineID 是 Vivify 渠道内部唯一执行线路标识。
	LineID = "vivify"

	// DefaultBaseURL 是 Vivify 官方上游基础域名。
	DefaultBaseURL = "https://vivify.video"

	// SessionCookieName 是 Vivify better-auth 生产环境会话 Cookie 名称。
	SessionCookieName = "__Secure-better-auth.session_token"
	// AltSessionCookieName 是兼容非 HTTPS/简化环境的 better-auth 会话 Cookie 名称。
	AltSessionCookieName = "better-auth.session_token"

	// DefaultChannelModel 是渠道默认文生图模型 ID。
	DefaultChannelModel = "vivify-gpt-image-2"
	// DefaultUpstreamModel 是默认上游模型名称。
	DefaultUpstreamModel = "gpt-image-2"
	// DefaultProvider 是上游默认子推理供应商。
	DefaultProvider = "kie"

	// DefaultResolution 是默认输出分辨率档位。
	DefaultResolution = "1K"
	// DefaultSize 是默认输出画面宽高比。
	DefaultSize = "1:1"

	// MediaTypeImage 与 SceneTextToImage 是 Vivify 文生图接口固定协议常量。
	MediaTypeImage   = "image"
	SceneTextToImage = "text-to-image"

	// MinGenerateCount 与 MaxGenerateCount 限制单次文生图允许的张数范围（1..4）。
	MinGenerateCount = 1
	MaxGenerateCount = 4

	// 默认超时与轮询参数。
	DefaultRequestTimeout = 60 * time.Second
	DefaultProbeTimeout   = 30 * time.Second
	DefaultPollInterval   = 2 * time.Second
	DefaultPollTimeout    = 180 * time.Second
	MinPollInterval       = 1 * time.Millisecond
	MinPollTimeout        = 50 * time.Millisecond

	// DefaultUserAgent 与 DefaultSecCHUA 用于构造常规同源 API 请求头。
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
	DefaultSecCHUA   = `"Not:A-Brand";v="99", "Google Chrome";v="145", "Chromium";v="145"`

	redactExcerptLimit = 300
)

// SupportedRatios 列出 Vivify 上游文生图支持的宽高比枚举。
var SupportedRatios = []string{
	"1:1", "1:2", "2:1", "1:3", "3:1", "1:4", "4:1", "1:8", "8:1",
	"2:3", "3:2", "3:4", "4:3", "4:5", "5:4", "9:16", "16:9", "9:21", "21:9",
}

var (
	terminalStatuses = map[string]struct{}{
		"success":   {},
		"succeeded": {},
		"completed": {},
		"done":      {},
		"failed":    {},
		"error":     {},
		"canceled":  {},
		"cancelled": {},
	}
	successStatuses = map[string]struct{}{
		"success":   {},
		"succeeded": {},
		"completed": {},
		"done":      {},
	}
)

func isTerminalStatus(status string) bool {
	_, ok := terminalStatuses[strings.ToLower(strings.TrimSpace(status))]
	return ok
}

func isSuccessStatus(status string) bool {
	_, ok := successStatuses[strings.ToLower(strings.TrimSpace(status))]
	return ok
}

// NormalizeBaseURL 规范化上游基础 URL（去除尾部斜杠，空值回退 DefaultBaseURL）。
func NormalizeBaseURL(baseURL string) string {
	text := strings.TrimSpace(baseURL)
	if text == "" {
		text = DefaultBaseURL
	}
	return strings.TrimRight(text, "/")
}

// BrowserHeaders 构造 Vivify 同源 API 请求头（不包含任何敏感凭据）。
func BrowserHeaders(baseURL string) map[string]string {
	origin := NormalizeBaseURL(baseURL)
	return map[string]string{
		"User-Agent":         DefaultUserAgent,
		"Origin":             origin,
		"Referer":            origin + "/zh/ai-image-generator",
		"Accept":             "application/json",
		"Accept-Language":    "en-US,en;q=0.9",
		"Sec-Ch-Ua":          DefaultSecCHUA,
		"Sec-Ch-Ua-Mobile":   "?0",
		"Sec-Ch-Ua-Platform": `"Windows"`,
		"Sec-Fetch-Site":     "same-origin",
		"Sec-Fetch-Mode":     "cors",
		"Sec-Fetch-Dest":     "empty",
	}
}

// DownloadHeaders 构造下载结果图片字节的请求头（不携带账号 Cookie，防止向跨域 CDN 泄露会话凭据）。
func DownloadHeaders(baseURL string) map[string]string {
	origin := NormalizeBaseURL(baseURL)
	return map[string]string{
		"User-Agent":      DefaultUserAgent,
		"Referer":         origin + "/",
		"Accept":          "image/avif,image/webp,image/apng,image/*,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.9",
	}
}

// AuthHeaders 在常规浏览器请求头基础上注入已有账号 Cookie 与可选 Content-Type。
func AuthHeaders(cookieHeader, baseURL, contentType string) map[string]string {
	headers := BrowserHeaders(baseURL)
	if trimmedCookie := sanitizeHeaderValue(cookieHeader); trimmedCookie != "" {
		headers["Cookie"] = trimmedCookie
	}
	if trimmedCT := strings.TrimSpace(contentType); trimmedCT != "" {
		headers["Content-Type"] = trimmedCT
	}
	return headers
}

// resolveDownloadURL 将上游返回的图片地址解析为合法的 HTTP/HTTPS 绝对 URL。
func resolveDownloadURL(baseURL, rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", errInvalidDownloadURL
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		trimmed = NormalizeBaseURL(baseURL) + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed == nil || strings.TrimSpace(parsed.Host) == "" {
		return "", errInvalidDownloadURL
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", errInvalidDownloadURL
	}
	return parsed.String(), nil
}

func sanitizeHeaderValue(val string) string {
	val = strings.ReplaceAll(val, "\r", "")
	val = strings.ReplaceAll(val, "\n", "")
	return strings.TrimSpace(val)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
