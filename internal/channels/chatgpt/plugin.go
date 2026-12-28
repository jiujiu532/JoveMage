package chatgpt

import (
	"context"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// Plugin 聚合 ChatGPT 渠道（Web + Codex 双图片线路）的纯 Go 图片生成、参考图编辑、OAuth 续期与额度探活能力。
type Plugin struct {
	Transport        transport.Transport
	Meter            channels.ChannelMeter
	Requirements     RequirementsPort
	BaseURL          string
	OAuthTokenURL    string
	ImageModelName   string
	WebUpstreamModel string
	CodexModel       string
	CodexImageModel  string
	CodexTimeout     time.Duration
}

func New(transportLayer transport.Transport) Plugin {
	return Plugin{
		Transport:    transportLayer,
		Meter:        NewQuotaMeter(),
		Requirements: StaticRequirements{},
	}
}

// NewDescriptor 返回与 channels.Default() 严格对齐的纯图片网关渠道描述符（R1, R2, R12）。
func NewDescriptor() channels.Descriptor {
	return channels.Descriptor{
		ID:               ChannelID,
		Name:             "ChatGPT",
		Icon:             "mdi:chat-outline",
		Color:            nil,
		IsDefault:        true,
		CredentialType:   "token",
		Registerable:     false,
		Capabilities:     []string{"image", "edit"},
		Enabled:          true,
		ConfigNS:         "",
		MeterKind:        "quota",
		ImageFamilies:    []string{"gpt-image"},
		ShortName:        "ChatGPT",
		Owner:            "chatgpt2api",
		SettingsPanel:    "chatgpt",
		CredentialField:  "access_token",
		NeedsTurnstile:   false,
		TurnstileSitekey: "",
		TurnstileAction:  "",
		ImageModels:      append([]string(nil), ImageModels...),
	}
}

func (p Plugin) Descriptor() channels.Descriptor {
	desc := NewDescriptor()
	if model := strings.TrimSpace(p.ImageModelName); model != "" {
		desc.ImageModels = []string{model}
	}
	return desc
}

func (p Plugin) Refresher() Refresher {
	return Refresher{
		Transport: p.Transport,
		TokenURL:  p.OAuthTokenURL,
	}
}

func (p Plugin) Client() Client {
	reqs := p.Requirements
	if reqs == nil {
		reqs = StaticRequirements{}
	}
	return Client{
		Transport:        p.Transport,
		Requirements:     reqs,
		BaseURL:          p.BaseURL,
		ImageModelName:   p.ImageModelName,
		WebUpstreamModel: p.WebUpstreamModel,
		CodexModel:       p.CodexModel,
		CodexImageModel:  p.CodexImageModel,
		CodexTimeout:     p.CodexTimeout,
	}
}

func (p Plugin) Probe() QuotaProbe {
	meter := p.Meter
	if meter == nil {
		meter = NewQuotaMeter()
	}
	refresher := p.Refresher()
	return QuotaProbe{Meter: meter, Refresher: &refresher}
}

// MeProbe 返回基于纯 Go 传输层的远端额度探活器（支持代理出口透传）。
func (p Plugin) MeProbe() *MeQuotaProbe {
	return &MeQuotaProbe{
		Transport: p.Transport,
		BaseURL:   p.BaseURL,
	}
}

func (p Plugin) Complete(ctx context.Context, req channels.ChatRequest) (channels.ChatResult, error) {
	return p.Client().Complete(ctx, req)
}

func (p Plugin) Stream(ctx context.Context, req channels.ChatRequest, sink func(channels.ChatEvent) error) error {
	_, err := p.Client().StreamConversation(ctx, req, sink)
	return err
}

// DownloadRecoveredAssets 在上游已受理生成后仅恢复拉取已产出图片资产（绝不重提生成）。
func (p Plugin) DownloadRecoveredAssets(ctx context.Context, req channels.ImageRequest, authErr *AssetDownloadAuthError) (channels.MediaResult, error) {
	return p.Client().DownloadRecoveredAssets(ctx, req, authErr)
}

var (
	_ channels.CredentialRefresher   = Refresher{}
	_ channels.ChannelProbe          = QuotaProbe{}
	_ channels.QuotaProbe            = (*MeQuotaProbe)(nil)
	_ channels.ChannelMeter          = QuotaMeter{}
	_ channels.ChatProvider          = Plugin{}
	_ channels.ImageProvider         = Plugin{}
	_ AssetDownloadRecoveryProvider  = Plugin{}
)
