package firefly

import (
	"context"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
)

type Plugin struct {
	Transport Transport
	Meter     channels.ChannelMeter
}

func New(transport Transport) Plugin {
	return Plugin{Transport: transport, Meter: channels.NewCreditsMeter()}
}

func NewDescriptor() channels.Descriptor {
	return channels.Descriptor{
		ID:              ChannelID,
		Name:            "Adobe Firefly",
		Icon:            "mdi:fire",
		Color:           "ember",
		CredentialType:  "cookie",
		Capabilities:    []string{"image", "edit", "video"},
		ConfigNS:        "channels.firefly",
		MeterKind:       "credits",
		ImageFamilies:   []string{"nano-banana", "gpt-image"},
		VideoFamilies:   []string{"sora2", "veo31", "kling"},
		ShortName:       "Firefly",
		Owner:           "adobe-firefly",
		ImportMode:      "firefly_cookie",
		SettingsPanel:   "firefly",
		CredentialField: "cookie",
		ImageModels:     ListImageFamilies(),
		VideoModels:     ListVideoFamilies(),
	}
}

func (p Plugin) Descriptor() channels.Descriptor {
	return NewDescriptor()
}

func (p Plugin) Refresher() Refresher {
	return Refresher{Transport: p.Transport}
}

func (p Plugin) Client() Client {
	return Client{Transport: p.Transport}
}

func (p Plugin) Probe() Probe {
	meter := p.Meter
	if meter == nil {
		meter = channels.NewCreditsMeter()
	}
	return Probe{Transport: p.Transport, Meter: meter, Refresher: p.Refresher()}
}

func (p Plugin) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	return p.Client().GenerateImage(ctx, req)
}

func (p Plugin) Edit(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	return p.Client().Edit(ctx, req)
}

func (p Plugin) GenerateVideo(ctx context.Context, req channels.VideoRequest) (channels.MediaResult, error) {
	return p.Client().GenerateVideo(ctx, req)
}

func (p Plugin) AttemptImage(ctx context.Context, _ accounts.Reservation, account accounts.AccountSnapshot, req channels.ImageRequest) (any, accounts.Outcome, error) {
	req.AccessToken = firstNonEmpty(req.AccessToken, account.AccessToken)
	if strings.TrimSpace(req.AccessToken) == "" {
		// cookie-only 账号：先从私有 ProviderView 取 cookie 刷新 IMS token。
		// refresh 结果与 cookie 只在本回调内存在，不进入 outcome/ledger/trace。
		view := account.ProviderView()
		if cookie := view["cookie"]; cookie == nil || NormalizeCookie(cookie) == "" {
			err := AuthError("empty access token and no cookie", 401)
			return nil, Classify(err), err
		}
		refreshed, err := p.Refresher().Refresh(ctx, view)
		if err != nil {
			return nil, Classify(err), err
		}
		req.AccessToken = refreshed.AccessToken
	}
	result, err := p.Generate(ctx, req)
	if err != nil {
		return nil, Classify(err), err
	}
	return result, accounts.SuccessOutcome().WithUpstreamID(result.UpstreamID), nil
}

func MediaMetadataFrom(result channels.MediaResult, traceID, taskID string) media.MediaMetadata {
	return media.MediaMetadata{
		ChannelID:  firstNonEmpty(result.ChannelID, ChannelID),
		Model:      result.Model,
		Operation:  result.Operation,
		TraceID:    traceID,
		TaskID:     taskID,
		Provenance: media.Provenance{ChannelID: firstNonEmpty(result.ChannelID, ChannelID), Model: result.Model, Operation: result.Operation, TraceID: traceID, TaskID: taskID},
	}
}

type Probe struct {
	Transport Transport
	Meter     channels.ChannelMeter
	Refresher Refresher
}

func (p Probe) Probe(ctx context.Context, account map[string]any) channels.ProbeOutcome {
	if ctx != nil && ctx.Err() != nil {
		return channels.ProbeUnreachable
	}
	if account == nil {
		return channels.ProbeInvalid
	}
	if p.Transport == nil {
		return channels.NewCreditsProbe(p.Meter).Probe(ctx, account)
	}
	result, err := p.Refresher.Refresh(ctx, account)
	if err != nil {
		return ProbeFromError(err)
	}
	view := map[string]any{}
	for key, value := range account {
		view[key] = value
	}
	if result.CreditsAvailable != nil {
		view["remaining_credits"] = *result.CreditsAvailable
	}
	if strings.TrimSpace(result.AccessToken) != "" {
		view["access_token"] = result.AccessToken
	}
	return channels.NewCreditsProbe(p.Meter).Probe(ctx, view)
}

var (
	_ channels.CredentialRefresher = Refresher{}
	_ channels.ChannelProbe        = Probe{}
	_ channels.ImageProvider       = Plugin{}
	_ channels.VideoProvider       = videoAdapter{}
)

type videoAdapter struct{ Plugin }

func (v videoAdapter) Generate(ctx context.Context, req channels.VideoRequest) (channels.MediaResult, error) {
	return v.Plugin.GenerateVideo(ctx, req)
}
