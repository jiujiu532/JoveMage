package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type Refresher struct {
	Transport transport.Transport
	TokenURL  string
	Now       func() time.Time
}

func (r Refresher) tokenURL() string {
	if trimmed := strings.TrimSpace(r.TokenURL); trimmed != "" {
		return trimmed
	}
	return OAuthTokenURL
}

func (r Refresher) Normalize(raw any) (channels.Credential, error) {
	return NormalizeCredential(raw)
}

func (r Refresher) Refresh(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.RefreshResult{}, err
	}
	cred, err := r.Normalize(account)
	if err != nil {
		return channels.RefreshResult{}, err
	}
	if r.Transport == nil {
		return channels.RefreshResult{}, TemporaryError("chatgpt transport is required", 0)
	}
	refreshToken := strings.TrimSpace(cred.RefreshToken)
	if refreshToken == "" {
		if strings.TrimSpace(cred.AccessToken) == "" {
			return channels.RefreshResult{}, ValidationError("access_token is required")
		}
		return channels.RefreshResult{
			AccessToken: cred.AccessToken,
			AccountID:   cred.AccountID,
		}, nil
	}
	codexDefaultOrFallback := OAuthClientID
	if isCodexAccountHint(account) {
		codexDefaultOrFallback = CodexOAuthClientID
	}
	clientID := firstNonEmpty(
		fieldString(account, "client_id"),
		DecodeJWTClientID(cred.AccessToken),
		codexDefaultOrFallback,
	)
	form := url.Values{}
	form.Set("grant_type", OAuthGrant)
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", clientID)

	proxyURL, requireProxy := resolveAccountEgress(account)
	secrets := collectSecrets(cred.AccessToken, proxyURL, account)
	timeout := time.Duration(OAuthTimeoutSeconds) * time.Second
	resp, err := r.Transport.Do(ctx, transport.Request{
		Method: "POST",
		URL:    r.tokenURL(),
		Headers: map[string]string{
			"Accept":       "application/json",
			"Content-Type": "application/x-www-form-urlencoded",
			"User-Agent":   firstNonEmpty(OAuthUserAgent, cred.UserAgent, DefaultUserAgent),
		},
		Form:          form,
		Body:          []byte(form.Encode()),
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: asBool(account["skip_ssl_verify"]),
		Timeout:       timeout,
	})
	if err != nil {
		if ctx.Err() != nil {
			return channels.RefreshResult{}, ctx.Err()
		}
		if errors.Is(err, transport.ErrProxyRequired) || errors.Is(err, transport.ErrProxyUnavailable) {
			return channels.RefreshResult{}, err
		}
		return channels.RefreshResult{}, TemporaryError("oauth refresh network error: "+sanitizeWithSecrets(err.Error(), secrets...), 0)
	}
	if resp.Status != 200 {
		code, description := oauthErrorFields(resp.Body, secrets...)
		terminal := IsTerminalRefresh(resp.Status, code, description)
		return channels.RefreshResult{}, RefreshError(description, resp.Status, code, terminal)
	}
	var payload map[string]any
	if err := resp.JSON(&payload); err != nil {
		return channels.RefreshResult{}, TemporaryError("oauth refresh response is not valid json", 0)
	}
	access := strings.TrimSpace(asString(payload["access_token"]))
	if access == "" {
		return channels.RefreshResult{}, AuthError("oauth refresh missing access_token", resp.Status)
	}
	result := channels.RefreshResult{
		AccessToken:  access,
		RefreshToken: firstNonEmpty(asString(payload["refresh_token"]), refreshToken),
		IDToken:      asString(payload["id_token"]),
		AccountID:    firstNonEmpty(cred.AccountID, DecodeJWTAccountID(access)),
	}
	if n, ok := asInt64(payload["expires_in"]); ok {
		expires := int(n)
		result.ExpiresIn = &expires
	}
	return result, nil
}

// DecodeJWTClientID 从 access_token JWT 载荷中提取 client_id 声明（兼容顶层与嵌套 https://api.openai.com/auth）。
func DecodeJWTClientID(token string) string {
	if strings.TrimSpace(token) == "" {
		return ""
	}
	payload := DecodeJWTPayload(token)
	if cid := asString(payload["client_id"]); cid != "" {
		return cid
	}
	if authSection, ok := payload["https://api.openai.com/auth"].(map[string]any); ok {
		return asString(authSection["client_id"])
	}
	return ""
}

// isCodexAccountHint 判断账号显式字段是否标记为 Codex 线路账号。
func isCodexAccountHint(account map[string]any) bool {
	if len(account) == 0 {
		return false
	}
	if asBool(account["is_codex"]) {
		return true
	}
	if strings.EqualFold(fieldString(account, "source_type"), LineCodex) {
		return true
	}
	if strings.EqualFold(fieldString(account, "line"), LineCodex) {
		return true
	}
	return false
}

func oauthErrorFields(body []byte, secrets ...string) (code, description string) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err == nil {
		code = asString(payload["error"])
		description = firstNonEmpty(asString(payload["error_description"]), asString(payload["message"]), string(body))
	} else {
		description = string(body)
	}
	return code, sanitizeWithSecrets(description, secrets...)
}
