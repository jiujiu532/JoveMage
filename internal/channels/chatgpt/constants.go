package chatgpt

import (
	"net/url"
	"strings"
)

const (
	ChannelID = "chatgpt"

	OAuthClientID = "app_2SKx67EdpoN0G6j64rFvigXD"
	OAuthTokenURL = "https://auth.openai.com/oauth/token"
	OAuthGrant    = "refresh_token"

	// DefaultPowScript 与 Python utils.pow.DEFAULT_POW_SCRIPT 一致。
	DefaultPowScript = "https://chatgpt.com/backend-api/sentinel/sdk.js"
	// DefaultRequirementsTimeoutSeconds 与 Python _get_chat_requirements 的 30s 一致。
	DefaultRequirementsTimeoutSeconds = 30

	DefaultUserAgent   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0"
	DefaultImpersonate = "chrome110"
	DefaultSecCHUA     = `"Microsoft Edge";v="143", "Chromium";v="143", "Not A(Brand";v="24"`

	BaseURL = "https://chatgpt.com"
	// TextConversationPath 是普通文本/search 对话入口。
	TextConversationPath = "/backend-api/conversation"
	// ImageConversationPath 仅 picture_v2 / 图片模型使用，禁止文本误打。
	ImageConversationPath = "/backend-api/f/conversation"
	ConversationPath      = TextConversationPath
	RequirementsPath      = "/backend-api/sentinel/chat-requirements"
	AnonRequirementsPath  = "/backend-anon/sentinel/chat-requirements"
	UserInfoPath          = "/backend-api/me"

	AccessTokenRefreshSkewSeconds = 24 * 60 * 60
	RefreshTokenKeepaliveSeconds  = 3 * 24 * 60 * 60

	DefaultConversationTimeoutSeconds = 300
	OAuthTimeoutSeconds               = 60
	OAuthUserAgent                    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"

	ModeText  = "text"
	ModeChat  = "chat"
	ModeImage = "image"
)

var (
	DefaultChatModels = []string{
		"auto",
		"gpt-5",
		"gpt-5-1",
		"gpt-5-2",
		"gpt-5-3",
		"gpt-5-3-mini",
		"gpt-5-5",
		"gpt-5-mini",
	}
	ImageModels = []string{"gpt-image-2", "codex-gpt-image-2"}
	SearchHint  = "search"
	ImageHint   = "picture_v2"
)

// AllowedUpstreamHosts 是 ChatGPT 插件实际访问的上游主机集合，
// 用于收紧 curl_cffi bridge 的显式目标 allowlist（单一来源，派生自 URL 常量）。
func AllowedUpstreamHosts() []string {
	return []string{hostOf(BaseURL), hostOf(OAuthTokenURL)}
}

func hostOf(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
}
