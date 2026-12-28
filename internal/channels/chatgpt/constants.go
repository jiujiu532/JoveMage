package chatgpt

import (
	"net/url"
	"strings"
)

const (
	ChannelID = "chatgpt"

	LineWeb   = "web"
	LineCodex = "codex"

	OAuthClientID      = "app_2SKx67EdpoN0G6j64rFvigXD"
	CodexOAuthClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	OAuthTokenURL      = "https://auth.openai.com/oauth/token"
	OAuthGrant         = "refresh_token"

	// DefaultImageModelName 是 ChatGPT 渠道对外暴露的默认统一图片模型名（支持 Web/Codex 自动分流）。
	DefaultImageModelName = "gpt-image-2.6"
	// DefaultWebUpstreamModel 是 Web 图片线路提交上游会话时默认使用的模型标识。
	DefaultWebUpstreamModel = "auto"
	// DefaultCodexModel 是 Codex Responses 图片线路顶层请求默认使用的模型标识。
	DefaultCodexModel = "gpt-6-luna"
	// DefaultCodexImageModel 是 Codex Responses image_generation 工具默认使用的图片模型标识。
	DefaultCodexImageModel = "gpt-image-2.6"
	// DefaultCodexTimeoutSeconds 是 Codex 图片生成单次请求的默认超时（秒）。
	DefaultCodexTimeoutSeconds = 1200

	// DefaultPowScript 是 Sentinel PoW 指纹使用的默认脚本标识。
	DefaultPowScript = "https://chatgpt.com/backend-api/sentinel/sdk.js"
	// DefaultRequirementsTimeoutSeconds 是 chat-requirements 预检默认超时（秒）。
	DefaultRequirementsTimeoutSeconds = 30

	DefaultUserAgent   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0"
	DefaultImpersonate = "chrome110"
	DefaultSecCHUA     = `"Microsoft Edge";v="143", "Chromium";v="143", "Not A(Brand";v="24"`

	CodexClientVersion = "0.171.0"
	CodexUserAgent     = "codex_cli_rs/" + CodexClientVersion + " (Windows 11; x86_64)"

	BaseURL = "https://chatgpt.com"
	// TextConversationPath 是内部会话流默认路径。
	TextConversationPath = "/backend-api/conversation"
	// ImageConversationPath 仅 picture_v2 / Web 图片模型使用。
	ImageConversationPath   = "/backend-api/f/conversation"
	ConversationPath        = TextConversationPath
	ConversationsPath       = "/backend-api/conversations/"
	ConversationDetailPath  = "/backend-api/conversation/"
	ConversationInitPath    = "/backend-api/conversation/init"
	FilesPath               = "/backend-api/files"
	FilesDownloadMetaPath   = "/backend-api/files/download/"
	FilesLegacyDownloadPath = "/backend-api/files/"
	CodexResponsesPath      = "/backend-api/codex/responses"
	RequirementsPath        = "/backend-api/sentinel/chat-requirements"
	AnonRequirementsPath    = "/backend-anon/sentinel/chat-requirements"
	UserInfoPath            = "/backend-api/me"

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
	WebImageModels = []string{
		"gpt-image-2",
		"gpt-image-1.5",
		"gpt-image-1",
	}
	CodexImageModels = []string{
		"codex-gpt-image-2",
		"codex-gpt-image-1.5",
		"codex-gpt-image-1",
	}
	ImageModels = []string{
		DefaultImageModelName,
	}
	SearchHint = "search"
	ImageHint  = "picture_v2"
)

// AllowedUpstreamHosts 返回 ChatGPT 渠道默认访问的上游主机集合（单一事实源，派生自 URL 常量）。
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
