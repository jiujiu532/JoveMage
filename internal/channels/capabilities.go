package channels

import (
	"context"
	"time"
)

// CredentialRefresher 是可选渠道能力：归一化凭据并用上游换取短期 token。
// 实现不得持久化 cookie/token，也不得改账号 status / RR / ledger。
type CredentialRefresher interface {
	Normalize(raw any) (Credential, error)
	Refresh(ctx context.Context, account map[string]any) (RefreshResult, error)
}

type Credential struct {
	Cookie       string
	AccessToken  string
	RefreshToken string
	AccountID    string
	DeviceID     string
	SessionID    string
	UserAgent    string
	Fingerprint  map[string]string
}

type RefreshResult struct {
	AccessToken       string
	RefreshToken      string
	IDToken           string
	ExpiresIn         *int
	AccountID         string
	DisplayName       string
	Email             string
	Quota             *int
	ImageQuotaUnknown bool
	CreditsAvailable  *int
	CreditsTotal      *int
	CreditsUsed       *int
}

// 以下 ChatMessage / ChatRequest / ChatEvent / ChatResult / ChatProvider 仅供
// internal/channels/chatgpt 内部解析上游 /backend-api/f/conversation 会话事件流以完成图片任务，
// 绝不据此对外暴露任何文字对话或聊天格式生图 API（R2）。

type ChatMessage struct {
	Role    string
	Content any
}

type ChatRequest struct {
	AccessToken     string
	Account         map[string]any
	Model           string
	Messages        []ChatMessage
	Prompt          string
	SystemHints     []string
	ThinkingEffort  string
	HistoryText     string
	HistoryMessages []string
	Proxy           string
	Timeout         time.Duration
	TraceID         string
	// Mode 明确上游会话路径：image|picture|picture_v2 走 /backend-api/f/conversation。
	Mode string
}

type ChatEvent struct {
	Type           string
	Text           string
	RawText        string
	Delta          string
	ConversationID string
	FileIDs        []string
	SedimentIDs    []string
	Blocked        bool
	ToolInvoked    *bool
	TurnUseCase    string
	Terminal       bool
	UpstreamID     string
	Raw            any
}

type ChatResult struct {
	Text           string
	RawText        string
	ConversationID string
	FileIDs        []string
	SedimentIDs    []string
	Blocked        bool
	ToolInvoked    *bool
	TurnUseCase    string
	Events         []ChatEvent
}

type ChatProvider interface {
	Complete(ctx context.Context, req ChatRequest) (ChatResult, error)
	Stream(ctx context.Context, req ChatRequest, sink func(ChatEvent) error) error
}

// InputImage 描述统一媒体调度传入的单张参考图或蒙版数据。
type InputImage struct {
	Bytes       []byte
	ContentType string
	FileName    string
}

// SubStageSink 是渠道向观测层上报受控上游子步骤的可选回调（nil-safe），
// 仅上报真实执行的子步骤（upload/requirements/submit/poll/stream/download/auth_refresh），绝不改变业务逻辑。
type SubStageSink func(subStage, status, reason string)

// ImageRequest 描述统一文生图调度请求，覆盖三渠道四线路与出口代理策略。
type ImageRequest struct {
	AccessToken    string
	LineID         string
	Account        map[string]any
	Proxy          string
	RequireProxy   bool
	SkipSSLVerify  bool
	Model          string
	Prompt         string
	Size           string
	Quality        string
	N              int
	Seeds          []int
	ResponseFormat string
	// OnAccepted 可选受理检查点回调：仅在收到可信上游异步受理号后、进入轮询等待前同步触发。
	OnAccepted AcceptanceSink
	// OnSubStage 可选受控子事件回调（nil-safe），上报真实经过的上传/前置校验/提交/流式/轮询/下载子步骤。
	OnSubStage SubStageSink
}

// EditRequest 描述参考图生成或图片编辑调度请求。
// 保留 ReferenceIDs / ImageBytes / ContentType 兼容字段，并通过 Images / Mask 承载多参考图与蒙版。
type EditRequest struct {
	ImageRequest
	ReferenceIDs []string
	ImageBytes   []byte
	ContentType  string
	Images       []InputImage
	Mask         *InputImage
}

// GeneratedImage 描述渠道单次生成或编辑产出的单张图片结果。
type GeneratedImage struct {
	Bytes         []byte
	ContentType   string
	URL           string
	RevisedPrompt string
}

// MediaResult 描述渠道图片生成或编辑的统一返回结构。
type MediaResult struct {
	Bytes      []byte
	URL        string
	Ext        string
	UpstreamID string
	Model      string
	Operation  string
	ChannelID  string
	LineID     string
	Images     []GeneratedImage
}

// ImageProvider 是渠道图片能力接口。仅支持文生图的渠道必须在 Edit 中明确拒绝，不得丢弃参考图降级为文生图。
type ImageProvider interface {
	Generate(ctx context.Context, req ImageRequest) (MediaResult, error)
	Edit(ctx context.Context, req EditRequest) (MediaResult, error)
}
