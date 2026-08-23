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
	// Mode 明确文本/图片链路：text|chat 走 /backend-api/conversation；
	// image|picture|picture_v2 走 /backend-api/f/conversation。空则按 hint/model 推断。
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

type ImageRequest struct {
	AccessToken string
	Model       string
	Prompt      string
	Size        string
	Quality     string
	N           int
	Seeds       []int
}

type EditRequest struct {
	ImageRequest
	ReferenceIDs []string
	ImageBytes   []byte
	ContentType  string
}

type VideoRequest struct {
	AccessToken  string
	Model        string
	Prompt       string
	Size         string
	ReferenceIDs []string
	Negative     string
}

type MediaResult struct {
	Bytes      []byte
	URL        string
	Ext        string
	UpstreamID string
	Model      string
	Operation  string
	ChannelID  string
}

type ImageProvider interface {
	Generate(ctx context.Context, req ImageRequest) (MediaResult, error)
	Edit(ctx context.Context, req EditRequest) (MediaResult, error)
}

type VideoProvider interface {
	Generate(ctx context.Context, req VideoRequest) (MediaResult, error)
}
