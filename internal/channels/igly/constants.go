// Package igly 实现 igly.ai 纯 Go 文生图与管理端远端额度探测适配器。
// 仅保留已有账号 Cookie/session_token 鉴权、文生图（同步与异步排队轮询+下载）及积分余额探测；
// 不包含任何外部传输桥接、账号注册或非图片生成能力。
package igly

import (
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/transport"
)

const (
	// ChannelID 是 igly 渠道唯一标识符。
	ChannelID = "igly"
	// LineID 是 igly 渠道唯一执行线路标识符。
	LineID = "igly"

	// DefaultBaseURL 是 igly 官方上游默认根域名。
	DefaultBaseURL = "https://igly.ai"

	// Auth.js 会话与 CSRF Cookie 键名。
	SessionCookieName         = "__Secure-authjs.session-token"
	FallbackSessionCookieName = "authjs.session-token"
	CSRFCookieName            = "__Host-authjs.csrf-token"
	CallbackCookieName        = "__Secure-authjs.callback-url"

	// 浏览器同源 tRPC 请求头默认值。
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
	DefaultSecCHUA   = `"Not:A-Brand";v="99", "Google Chrome";v="145", "Chromium";v="145"`

	// ChannelPrefix 是 igly 显式注册图片模型的固定前缀。
	ChannelPrefix = "igly-"

	// MinGenerateCredits 是 igly 生成单张图片所需的最小积分门槛（flash / seedream-5-lite 最低 10 积分）。
	MinGenerateCredits = 10

	// MaxGenerateCount 是单次文生图请求允许的最大张数 N。
	MaxGenerateCount = 4

	// 默认模型参数常量。
	DefaultAspect       = "1:1"
	DefaultResolution   = "1K"
	DefaultStylePreset  = "photorealistic"
	DefaultColorPalette = "auto"

	// 默认传输与轮询超时配置。
	DefaultPollInterval   = 2 * time.Second
	DefaultPollTimeout    = 180 * time.Second
	DefaultRequestTimeout = 60 * time.Second
	DefaultGenerateTime   = 180 * time.Second

	// 诊断消息最大脱敏保留字节数。
	redactLimit = 300
)

// sharedDefaultTransport 懒初始化包级共享的纯 Go 标准库传输器，避免未显式注入 Transport 时重复创建连接池。
var sharedDefaultTransport = sync.OnceValue(func() *transport.GoTransport {
	return transport.NewGoTransport(transport.GoTransportOptions{})
})

// ConfigView 抽象渠道配置读取视图，兼容 *config.Store。
type ConfigView interface {
	ChannelValue(channelID, key string) (any, bool)
}

var _ ConfigView = (*config.Store)(nil)

var terminalStatuses = map[string]struct{}{
	"completed": {},
	"success":   {},
	"succeeded": {},
	"done":      {},
	"failed":    {},
	"canceled":  {},
	"cancelled": {},
	"rejected":  {},
	"error":     {},
}

var successStatuses = map[string]struct{}{
	"completed": {},
	"success":   {},
	"succeeded": {},
	"done":      {},
}

func isTerminalStatus(status string) bool {
	_, ok := terminalStatuses[strings.ToLower(strings.TrimSpace(status))]
	return ok
}

func isSuccessStatus(status string) bool {
	_, ok := successStatuses[strings.ToLower(strings.TrimSpace(status))]
	return ok
}

// NormalizeBaseURL 规范化上游根地址，空值时回退到官方默认地址并去除末尾斜杠。
func NormalizeBaseURL(baseURL string) string {
	text := strings.TrimSpace(baseURL)
	if text == "" {
		text = DefaultBaseURL
	}
	return strings.TrimRight(text, "/")
}

// LoadBaseURL 从配置存储读取 channels.igly.base_url，未配置时返回 DefaultBaseURL。
func LoadBaseURL(view ConfigView) string {
	if view != nil {
		if v, ok := view.ChannelValue(ChannelID, "base_url"); ok {
			if text, ok := v.(string); ok && strings.TrimSpace(text) != "" {
				return NormalizeBaseURL(text)
			}
		}
	}
	return DefaultBaseURL
}

// BrowserHeaders 构造访问 igly 上游所需的标准浏览器请求头（不含敏感凭据）。
func BrowserHeaders(baseURL string) map[string]string {
	origin := NormalizeBaseURL(baseURL)
	return map[string]string{
		"User-Agent":         DefaultUserAgent,
		"Origin":             origin,
		"Referer":            origin + "/create",
		"Accept":             "application/json",
		"Accept-Language":    "en-US,en;q=0.9",
		"Sec-Ch-Ua":          DefaultSecCHUA,
		"Sec-Ch-Ua-Mobile":   "?0",
		"Sec-Ch-Ua-Platform": `"Windows"`,
		"Sec-Fetch-Site":     "same-origin",
		"Sec-Fetch-Mode":     "cors",
		"Sec-Fetch-Dest":     "empty",
		"Trpc-Accept":        "application/json",
	}
}

// AuthHeaders 构造携带 Cookie 与可选 Content-Type 的上游 tRPC 请求头。
func AuthHeaders(cookie, baseURL, contentType string) map[string]string {
	headers := BrowserHeaders(baseURL)
	if text := strings.TrimSpace(cookie); text != "" {
		headers["Cookie"] = text
	}
	if strings.TrimSpace(contentType) != "" {
		headers["Content-Type"] = strings.TrimSpace(contentType)
	}
	return headers
}
