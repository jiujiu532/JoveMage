package chatgpt

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type Refresher struct {
	Transport transport.Transport
	Now       func() time.Time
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
	form := url.Values{}
	form.Set("grant_type", OAuthGrant)
	form.Set("refresh_token", refreshToken)
	form.Set("client_id", OAuthClientID)
	timeout := time.Duration(OAuthTimeoutSeconds) * time.Second
	resp, err := r.Transport.Do(ctx, transport.Request{
		Method: "POST",
		URL:    OAuthTokenURL,
		Headers: map[string]string{
			"Accept":       "application/json",
			"Content-Type": "application/x-www-form-urlencoded",
			"User-Agent":   firstNonEmpty(OAuthUserAgent, cred.UserAgent, DefaultUserAgent),
		},
		Form:    form,
		Body:    []byte(form.Encode()),
		Proxy:   asString(account["proxy"]),
		Timeout: timeout,
	})
	if err != nil {
		if ctx.Err() != nil {
			return channels.RefreshResult{}, ctx.Err()
		}
		return channels.RefreshResult{}, TemporaryError("oauth refresh network error: "+err.Error(), 0)
	}
	if resp.Status != 200 {
		code, description := oauthErrorFields(resp.Body)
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

func oauthErrorFields(body []byte) (code, description string) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err == nil {
		code = asString(payload["error"])
		description = firstNonEmpty(asString(payload["error_description"]), asString(payload["message"]), string(body))
	} else {
		description = string(body)
	}
	return code, redactDiagnostic(description)
}
