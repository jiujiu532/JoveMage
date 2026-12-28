package chatgpt

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// MeQuotaProbe 是 ChatGPT 远端配额探活的纯 Go 传输实现：
// 请求 GET /backend-api/me + POST /backend-api/conversation/init，从 limits_progress 提取 image_gen 剩余额度，
// 严格区分已知正数余额、已知零值（ProbeExhausted）、额度未知（ImageQuotaUnknown=true, ProbeOK）与鉴权失效/不可达，
// 并全程遵守账号代理与强制代理出口约束（R6, R12）。实现只读账号 map，不持久化任何凭据。
type MeQuotaProbe struct {
	Transport transport.Transport
	BaseURL   string
	Timeout   time.Duration
}

func NewMeQuotaProbe(t transport.Transport) *MeQuotaProbe {
	return &MeQuotaProbe{Transport: t}
}

func (p *MeQuotaProbe) baseURL() string {
	if p != nil {
		if trimmed := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"); trimmed != "" {
			return trimmed
		}
	}
	return BaseURL
}

func (p *MeQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.QuotaProbeResult{}, err
	}
	token := strings.TrimSpace(accessTokenOf(account))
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
	fp := NormalizeFingerprint(account)
	userAgent := firstNonEmpty(asString(account["user-agent"]), fp.UserAgent, DefaultUserAgent)
	workspaceID := ExtractWorkspaceAccountID(account, token)
	proxyURL, requireProxy := resolveAccountEgress(account)
	skipSSLVerify := asBool(account["skip_ssl_verify"])
	secrets := collectSecrets(token, proxyURL, account)

	meStatus, meBody, err := p.fetchMe(ctx, token, workspaceID, userAgent, proxyURL, requireProxy, skipSSLVerify, timeout)
	if err != nil {
		return probeResultFromError(err, secrets...)
	}
	if meStatus != 200 {
		return probeResultFromStatus(meStatus, string(meBody), secrets...)
	}
	initStatus, initBody, err := p.fetchInit(ctx, token, workspaceID, userAgent, proxyURL, requireProxy, skipSSLVerify, timeout)
	if err != nil {
		return probeResultFromError(err, secrets...)
	}
	if initStatus != 200 {
		return probeResultFromStatus(initStatus, string(initBody), secrets...)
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

func (p *MeQuotaProbe) fetchMe(
	ctx context.Context,
	token, workspaceID, userAgent, proxyURL string,
	requireProxy, skipSSLVerify bool,
	timeout time.Duration,
) (int, []byte, error) {
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"User-Agent":    userAgent,
	}
	if workspaceID != "" {
		headers["ChatGPT-Account-ID"] = workspaceID
	}
	resp, err := p.Transport.Do(ctx, transport.Request{
		Method:        "GET",
		URL:           p.baseURL() + UserInfoPath,
		Headers:       headers,
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSLVerify,
		Timeout:       timeout,
	})
	if err != nil {
		return 0, nil, err
	}
	return resp.Status, resp.Body, nil
}

func (p *MeQuotaProbe) fetchInit(
	ctx context.Context,
	token, workspaceID, userAgent, proxyURL string,
	requireProxy, skipSSLVerify bool,
	timeout time.Duration,
) (int, []byte, error) {
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"Content-Type":  "application/json",
		"User-Agent":    userAgent,
	}
	if workspaceID != "" {
		headers["ChatGPT-Account-ID"] = workspaceID
	}
	resp, err := p.Transport.Do(ctx, transport.Request{
		Method:  "POST",
		URL:     p.baseURL() + ConversationInitPath,
		Headers: headers,
		Body: transport.JSONBody(map[string]any{
			"gizmo_id":                nil,
			"requested_default_model": nil,
			"conversation_id":         nil,
			"timezone_offset_min":     -480,
		}),
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSLVerify,
		Timeout:       timeout,
	})
	if err != nil {
		return 0, nil, err
	}
	return resp.Status, resp.Body, nil
}

// extractQuotaAndRestoreAt 从 limits_progress 提取 feature_name == "image_gen" 的额度信息：
//   - 找到且 remaining 为合法非负整数（>0 或 ==0）：返回 (remaining, reset_after, unknown=false)；
//   - 未找到或 remaining 缺失/null/无法解析：返回 (0, "", unknown=true)，避免将未知状态混淆为已确认零值。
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
		remaining, hasRemaining := asNonNegInt(item["remaining"])
		if !hasRemaining {
			return 0, strings.TrimSpace(asString(item["reset_after"])), true
		}
		return remaining, strings.TrimSpace(asString(item["reset_after"])), false
	}
	return 0, "", true
}

// probeResultFromError 把传输或解析错误脱敏并映射为四态结论。
func probeResultFromError(err error, secrets ...string) (channels.QuotaProbeResult, error) {
	if statusErr := asStatusError(err); statusErr != nil {
		return probeResultFromStatus(statusErr.StatusCode(), statusErr.Message, secrets...)
	}
	outcome := ProbeFromError(err)
	// 若底层并非已脱敏的 *Error 或 *transport.ProxyError，包装为脱敏错误防止敏感凭据外泄。
	var cerr *Error
	var proxyErr *transport.ProxyError
	if !isKnownSafeProbeError(err, &cerr, &proxyErr) {
		return channels.QuotaProbeResult{Outcome: outcome},
			TemporaryError("quota probe transport error: "+sanitizeWithSecrets(err.Error(), secrets...), 0)
	}
	return channels.QuotaProbeResult{Outcome: outcome}, err
}

func isKnownSafeProbeError(err error, cerr **Error, proxyErr **transport.ProxyError) bool {
	if err == nil {
		return true
	}
	if err == transport.ErrProxyRequired || err == transport.ErrProxyUnavailable ||
		err == context.Canceled || err == context.DeadlineExceeded {
		return true
	}
	if asChatGPTError(err, cerr) || asTransportProxyError(err, proxyErr) {
		return true
	}
	return false
}

func asChatGPTError(err error, target **Error) bool {
	for cur := err; cur != nil; {
		if typed, ok := cur.(*Error); ok {
			*target = typed
			return true
		}
		u, ok := cur.(interface{ Unwrap() error })
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	return false
}

func asTransportProxyError(err error, target **transport.ProxyError) bool {
	for cur := err; cur != nil; {
		if typed, ok := cur.(*transport.ProxyError); ok {
			*target = typed
			return true
		}
		u, ok := cur.(interface{ Unwrap() error })
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	return false
}

// probeResultFromStatus 把非 200 的上游 HTTP 状态码映射为四态结论与脱敏错误。
func probeResultFromStatus(status int, body string, secrets ...string) (channels.QuotaProbeResult, error) {
	safeDetail := sanitizeWithSecrets(body, secrets...)
	switch {
	case status == 401:
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid},
			AuthError("token invalid or expired", status)
	case status == 403:
		// 若 403 是 Cloudflare / Arkose 验证挑战，不应误判为令牌永久失效（返回 ProbeUnreachable）。
		if reVerificationText.MatchString(body) {
			return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
				TemporaryError(firstNonEmpty(safeDetail, "upstream verification challenge during probe"), status)
		}
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid},
			AuthError("token invalid or forbidden", status)
	case status == 429:
		if reQuotaExhaustedText.MatchString(body) || strings.TrimSpace(body) == "" {
			zero := 0
			unknown := false
			return channels.QuotaProbeResult{Outcome: channels.ProbeExhausted, Quota: &zero, ImageQuotaUnknown: &unknown},
				QuotaError(firstNonEmpty(safeDetail, "quota exhausted"), status)
		}
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError(firstNonEmpty(safeDetail, "quota probe rate limited"), status)
	case status >= 500:
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError(firstNonEmpty(safeDetail, "upstream temporary error"), status)
	default:
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			TemporaryError(firstNonEmpty(safeDetail, "unexpected upstream status"), status)
	}
}

var _ channels.QuotaProbe = (*MeQuotaProbe)(nil)
