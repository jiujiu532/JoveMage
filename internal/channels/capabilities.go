package channels

import "context"

// CredentialRefresher 是可选渠道能力：归一化凭据并用上游换取短期 token。
// 实现不得持久化 cookie/token，也不得改账号 status / RR / ledger。
type CredentialRefresher interface {
	Normalize(raw any) (Credential, error)
	Refresh(ctx context.Context, account map[string]any) (RefreshResult, error)
}

type Credential struct {
	Cookie      string
	AccessToken string
	AccountID   string
}

type RefreshResult struct {
	AccessToken      string
	ExpiresIn        *int
	AccountID        string
	DisplayName      string
	Email            string
	CreditsAvailable *int
	CreditsTotal     *int
	CreditsUsed      *int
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
