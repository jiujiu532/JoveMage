package chatgpt

import (
	"context"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type Plugin struct {
	Transport    transport.Transport
	Meter        channels.ChannelMeter
	Requirements RequirementsPort
}

func New(transportLayer transport.Transport) Plugin {
	return Plugin{
		Transport:    transportLayer,
		Meter:        NewQuotaMeter(),
		Requirements: StaticRequirements{},
	}
}

func NewDescriptor() channels.Descriptor {
	return channels.Descriptor{
		ID:             ChannelID,
		Name:           "ChatGPT",
		Icon:           "mdi:chat-outline",
		Color:          nil,
		IsDefault:      true,
		CredentialType: "token",
		Registerable:   true,
		// 本 slice 只实现 ChatProvider（含 search hint）。image/edit 仍由 Python 持有，
		// 不在 Go plugin descriptor 宣称 ready，避免 /v1/models 暴露未实现图片。
		Capabilities:    []string{"chat", "search"},
		Enabled:         true,
		ConfigNS:        "",
		MeterKind:       "quota",
		ShortName:       "ChatGPT",
		Owner:           "chatgpt2api",
		SettingsPanel:   "chatgpt",
		CredentialField: "access_token",
	}
}

func (p Plugin) Descriptor() channels.Descriptor {
	return NewDescriptor()
}

func (p Plugin) Refresher() Refresher {
	return Refresher{Transport: p.Transport}
}

func (p Plugin) Client() Client {
	reqs := p.Requirements
	if reqs == nil {
		reqs = StaticRequirements{}
	}
	return Client{Transport: p.Transport, Requirements: reqs}
}

func (p Plugin) Probe() QuotaProbe {
	meter := p.Meter
	if meter == nil {
		meter = NewQuotaMeter()
	}
	refresher := p.Refresher()
	return QuotaProbe{Meter: meter, Refresher: &refresher}
}

func (p Plugin) Complete(ctx context.Context, req channels.ChatRequest) (channels.ChatResult, error) {
	return p.Client().Complete(ctx, req)
}

func (p Plugin) Stream(ctx context.Context, req channels.ChatRequest, sink func(channels.ChatEvent) error) error {
	_, err := p.Client().StreamConversation(ctx, req, sink)
	return err
}

var (
	_ channels.CredentialRefresher = Refresher{}
	_ channels.ChannelProbe        = QuotaProbe{}
	_ channels.ChannelMeter        = QuotaMeter{}
	_ channels.ChatProvider        = Plugin{}
)
