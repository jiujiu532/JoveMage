package chatgpt

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// MeQuotaProbe 是 ChatGPT quota 探活的 transport-backed 实现，镜像 Python
// OpenAIAccountSession.get_user_info：GET /backend-api/me + POST
// /backend-api/conversation/init，从 limits_progress 提取 image_gen 剩余额度。
//
// 本 slice 只用 fake transport 验证（不访问真实上游）；生产接入时替换为真实
// transport（Go TLS / curl_cffi bridge）即可。实现不持久化任何凭据。
type MeQuotaProbe struct {
	Transport transport.Transport
	Timeout   time.Duration
}

func NewMeQuotaProbe(t transport.Transport) *MeQuotaProbe {
	return &MeQuotaProbe{Transport: t}
}

func (p *MeQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.QuotaProbeResult{}, err
	}
	token := strings.TrimSpace(asString(account["access_token"]))
	if token == "" {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid},
			ValidationError("access_token is required")
	}
	if p == nil || p.Transport == nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError("chatgpt quota probe transport is required", 0)
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = time.Duration(OAuthTimeoutSeconds) * time.Second
	}
	userAgent := firstNonEmpty(asString(account["user-agent"]), DefaultUserAgent)

	meStatus, _, err := p.fetchMe(ctx, token, userAgent, timeout)
	if err != nil {
		return probeResultFromError(err)
	}
	if meStatus != 200 {
		return probeResultFromStatus(meStatus)
	}
	initStatus, initBody, err := p.fetchInit(ctx, token, userAgent, timeout)
	if err != nil {
		return probeResultFromError(err)
	}
	if initStatus != 200 {
		return probeResultFromStatus(initStatus)
	}
	var initPayload map[string]any
	if err := json.Unmarshal(initBody, &initPayload); err != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError("chatgpt quota probe init response is not valid json", 0)
	}
	quota, restoreAt, unknown := extractQuotaAndRestoreAt(initPayload["limits_progress"])
	outcome := channels.ProbeOK
	if !unknown && quota == 0 {
		outcome = channels.ProbeExhausted
	}
	return channels.QuotaProbeResult{
		Outcome:           outcome,
		Quota:             &quota,
		ImageQuotaUnknown: &unknown,
		RestoreAt:         restoreAt,
	}, nil
}

func (p *MeQuotaProbe) fetchMe(ctx context.Context, token, userAgent string, timeout time.Duration) (int, []byte, error) {
	resp, err := p.Transport.Do(ctx, transport.Request{
		Method: "GET",
		URL:    BaseURL + UserInfoPath,
		Headers: map[string]string{
			"Authorization": "Bearer " + token,
			"Accept":        "application/json",
			"User-Agent":    userAgent,
		},
		Timeout: timeout,
	})
	if err != nil {
		return 0, nil, err
	}
	return resp.Status, resp.Body, nil
}

func (p *MeQuotaProbe) fetchInit(ctx context.Context, token, userAgent string, timeout time.Duration) (int, []byte, error) {
	resp, err := p.Transport.Do(ctx, transport.Request{
		Method: "POST",
		URL:    BaseURL + "/backend-api/conversation/init",
		Headers: map[string]string{
			"Authorization": "Bearer " + token,
			"Accept":        "application/json",
			"Content-Type":  "application/json",
			"User-Agent":    userAgent,
		},
		Body: transport.JSONBody(map[string]any{
			"gizmo_id":                nil,
			"requested_default_model": nil,
			"conversation_id":         nil,
			"timezone_offset_min":     -480,
		}),
		Timeout: timeout,
	})
	if err != nil {
		return 0, nil, err
	}
	return resp.Status, resp.Body, nil
}

// extractQuotaAndRestoreAt 镜像 Python _extract_quota_and_restore_at：
// 从 limits_progress 找 feature_name == "image_gen" 的条目，读 remaining /
// reset_after；找不到则 image_quota_unknown=true、quota=0。
func extractQuotaAndRestoreAt(value any) (int, string, bool) {
	items, ok := value.([]any)
	if !ok {
		return 0, "", true
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if asString(item["feature_name"]) != "image_gen" {
			continue
		}
		remaining := 0
		if n, ok := asNonNegInt(item["remaining"]); ok {
			remaining = n
		}
		return remaining, strings.TrimSpace(asString(item["reset_after"])), false
	}
	return 0, "", true
}

// probeResultFromError 把 probe 网络/解析错误映射为四态结论（复用 ProbeFromError）。
func probeResultFromError(err error) (channels.QuotaProbeResult, error) {
	return channels.QuotaProbeResult{Outcome: ProbeFromError(err)}, err
}

// probeResultFromStatus 把非 200 的 upstream status 映射为四态结论 + 错误。
func probeResultFromStatus(status int) (channels.QuotaProbeResult, error) {
	switch {
	case status == 401 || status == 403:
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid},
			AuthError("token invalid or expired", status)
	case status == 429:
		zero := 0
		unknown := false
		return channels.QuotaProbeResult{Outcome: channels.ProbeExhausted, Quota: &zero, ImageQuotaUnknown: &unknown},
			QuotaError("quota exhausted", status)
	case status >= 500:
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError("upstream temporary error", status)
	default:
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError("unexpected upstream status", status)
	}
}

var _ channels.QuotaProbe = (*MeQuotaProbe)(nil)
