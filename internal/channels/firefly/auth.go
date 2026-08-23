package firefly

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
)

const defaultSkewSeconds = 300

type Refresher struct {
	Transport Transport
	Now       func() time.Time
}

func (r Refresher) Normalize(raw any) (channels.Credential, error) {
	cookie := NormalizeCookie(raw)
	if cookie == "" {
		token := strings.TrimSpace(asString(raw))
		if token == "" {
			if object, ok := raw.(map[string]any); ok {
				token = strings.TrimSpace(asString(object["access_token"]))
			}
		}
		if token == "" {
			return channels.Credential{}, ValidationError("cookie is required")
		}
		return channels.Credential{AccessToken: token, AccountID: DecodeJWTAccountID(token)}, nil
	}
	return channels.Credential{Cookie: cookie}, nil
}

func (r Refresher) Refresh(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if r.Transport == nil {
		return channels.RefreshResult{}, TemporaryError("firefly transport is required", 0)
	}
	cred, err := r.Normalize(account)
	if err != nil {
		return channels.RefreshResult{}, err
	}
	token := strings.TrimSpace(cred.AccessToken)
	if token == "" {
		token = strings.TrimSpace(asString(account["access_token"]))
	}
	if token == "" || IsTokenExpired(token, defaultSkewSeconds, r.now()) {
		if cred.Cookie == "" {
			cred.Cookie = NormalizeCookie(account["cookie"])
		}
		if cred.Cookie == "" {
			return channels.RefreshResult{}, ValidationError("cookie is required")
		}
		refreshed, err := r.refreshAccessToken(ctx, cred.Cookie)
		if err != nil {
			return channels.RefreshResult{}, err
		}
		token = refreshed.AccessToken
		cred.AccountID = firstNonEmpty(cred.AccountID, refreshed.AccountID, DecodeJWTAccountID(token))
		result := refreshed
		profile, _ := r.fetchProfile(ctx, token)
		if profile.DisplayName != "" {
			result.DisplayName = profile.DisplayName
		}
		if profile.Email != "" {
			result.Email = profile.Email
		}
		if profile.AccountID != "" {
			result.AccountID = profile.AccountID
			cred.AccountID = profile.AccountID
		}
		credits, err := r.fetchCredits(ctx, token, firstNonEmpty(cred.AccountID, result.AccountID, adobeAccountID(account, token)))
		if err != nil {
			return result, err
		}
		result.CreditsAvailable = credits.CreditsAvailable
		result.CreditsTotal = credits.CreditsTotal
		result.CreditsUsed = credits.CreditsUsed
		return result, nil
	}
	accountID := firstNonEmpty(cred.AccountID, adobeAccountID(account, token), DecodeJWTAccountID(token))
	result := channels.RefreshResult{AccessToken: token, AccountID: accountID}
	profile, _ := r.fetchProfile(ctx, token)
	if profile.DisplayName != "" {
		result.DisplayName = profile.DisplayName
	}
	if profile.Email != "" {
		result.Email = profile.Email
	}
	if profile.AccountID != "" {
		result.AccountID = profile.AccountID
		accountID = profile.AccountID
	}
	credits, err := r.fetchCredits(ctx, token, accountID)
	if err != nil {
		return result, err
	}
	result.CreditsAvailable = credits.CreditsAvailable
	result.CreditsTotal = credits.CreditsTotal
	result.CreditsUsed = credits.CreditsUsed
	return result, nil
}

func (r Refresher) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r Refresher) refreshAccessToken(ctx context.Context, cookie string) (channels.RefreshResult, error) {
	form := url.Values{}
	form.Set("client_id", IMSClientID)
	form.Set("guest_allowed", "true")
	form.Set("scope", IMSDefaultScope)
	resp, err := r.Transport.Do(ctx, Request{
		Method: "POST",
		URL:    IMSCheckURL,
		Headers: map[string]string{
			"Accept":          "*/*",
			"Accept-Language": "en-US,en;q=0.9",
			"Content-Type":    "application/x-www-form-urlencoded;charset=UTF-8",
			"Cookie":          cookie,
			"Origin":          ExpressOrigin,
			"Referer":         ExpressReferer,
			"User-Agent":      DefaultUserAgent,
		},
		Form: form,
		Body: []byte(form.Encode()),
	})
	if err != nil {
		return channels.RefreshResult{}, TemporaryError("refresh request network error: "+err.Error(), 0)
	}
	if resp.Status != 200 {
		return channels.RefreshResult{}, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), "refresh request failed")
	}
	var payload map[string]any
	if err := resp.JSON(&payload); err != nil {
		return channels.RefreshResult{}, TemporaryError("refresh response is not valid json", 0)
	}
	token := strings.TrimSpace(asString(payload["access_token"]))
	if token == "" {
		return channels.RefreshResult{}, AuthError("refresh response missing access_token", resp.Status)
	}
	result := channels.RefreshResult{
		AccessToken: token,
		AccountID:   DecodeJWTAccountID(token),
	}
	if n, ok := asInt(payload["expires_in"]); ok {
		result.ExpiresIn = &n
	}
	return result, nil
}

func (r Refresher) fetchProfile(ctx context.Context, token string) (channels.RefreshResult, error) {
	headers := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"User-Agent":    DefaultUserAgent,
	}
	for _, profileURL := range IMSProfileURLs {
		resp, err := r.Transport.Do(ctx, Request{
			Method:  "GET",
			URL:     profileURL,
			Headers: headers,
		})
		if err != nil || resp.Status != 200 {
			continue
		}
		var payload map[string]any
		if err := resp.JSON(&payload); err != nil {
			continue
		}
		result := channels.RefreshResult{
			DisplayName: firstNonEmpty(asString(payload["displayName"]), asString(payload["name"]), asString(payload["fullName"])),
			Email:       asString(payload["email"]),
			AccountID:   firstNonEmpty(asString(payload["userId"]), asString(payload["authId"])),
		}
		if result.DisplayName != "" || result.Email != "" || result.AccountID != "" {
			return result, nil
		}
	}
	return channels.RefreshResult{}, nil
}

func (r Refresher) fetchCredits(ctx context.Context, token, accountID string) (channels.RefreshResult, error) {
	if strings.TrimSpace(token) == "" {
		return channels.RefreshResult{}, AuthError("empty access token", 401)
	}
	if strings.TrimSpace(accountID) == "" {
		accountID = DecodeJWTAccountID(token)
	}
	if strings.TrimSpace(accountID) == "" {
		return channels.RefreshResult{}, ValidationError("missing account id")
	}
	headers := AuthHeaders(token, CreditsAPIKey, "application/json")
	headers["x-account-id"] = accountID
	headers["Accept"] = "application/json"
	resp, err := r.Transport.Do(ctx, Request{
		Method:  "GET",
		URL:     CreditsURL,
		Headers: headers,
	})
	if err != nil {
		return channels.RefreshResult{}, TemporaryError("credits request network error: "+err.Error(), 0)
	}
	if resp.Status != 200 {
		return channels.RefreshResult{}, ClassifyHTTP(resp.Status, resp.Headers, resp.Text(), "credits request failed")
	}
	var payload map[string]any
	if err := resp.JSON(&payload); err != nil {
		return channels.RefreshResult{}, TemporaryError("credits response invalid json", 0)
	}
	total := asObject(payload["total"])
	quota := asObject(total["quota"])
	result := channels.RefreshResult{}
	if n, ok := asInt(quota["available"]); ok {
		result.CreditsAvailable = &n
	}
	if n, ok := asInt(quota["total"]); ok {
		result.CreditsTotal = &n
	}
	if n, ok := asInt(quota["used"]); ok {
		result.CreditsUsed = &n
	}
	return result, nil
}

func NormalizeCookie(raw any) string {
	switch typed := raw.(type) {
	case nil:
		return ""
	case string:
		text := strings.TrimSpace(typed)
		if strings.HasPrefix(strings.ToLower(text), "cookie:") {
			_, rest, _ := strings.Cut(text, ":")
			return strings.TrimSpace(rest)
		}
		return text
	case map[string]any:
		if cookies, ok := typed["cookies"].([]any); ok {
			return NormalizeCookie(cookies)
		}
		if cookie, ok := typed["cookie"]; ok && cookie != nil {
			return NormalizeCookie(cookie)
		}
		return ""
	case []any:
		pairs := make([]string, 0, len(typed))
		for _, item := range typed {
			switch cookie := item.(type) {
			case string:
				if text := strings.TrimSpace(cookie); text != "" {
					pairs = append(pairs, text)
				}
			case map[string]any:
				name := strings.TrimSpace(asString(cookie["name"]))
				value := strings.TrimSpace(asString(cookie["value"]))
				if name != "" {
					pairs = append(pairs, name+"="+value)
				}
			}
		}
		return strings.Join(pairs, "; ")
	default:
		return strings.TrimSpace(asString(raw))
	}
}

func DecodeJWTPayload(token string) map[string]any {
	raw := strings.TrimSpace(token)
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return map[string]any{}
	}
	payload := parts[1]
	if pad := len(payload) % 4; pad != 0 {
		payload += strings.Repeat("=", 4-pad)
	}
	decoded, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
		if err != nil {
			return map[string]any{}
		}
	}
	var out map[string]any
	if err := json.Unmarshal(decoded, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func DecodeJWTAccountID(token string) string {
	claims := DecodeJWTPayload(token)
	return firstNonEmpty(asString(claims["user_id"]), asString(claims["aa_id"]), asString(claims["sub"]))
}

func DecodeJWTExp(token string) (int64, bool) {
	claims := DecodeJWTPayload(token)
	if n, ok := asInt64(claims["exp"]); ok && n > 0 {
		return n, true
	}
	created, okCreated := asInt64(claims["created_at"])
	expires, okExpires := asInt64(claims["expires_in"])
	if !okCreated || !okExpires || created <= 0 || expires <= 0 {
		return 0, false
	}
	if created > 10_000_000_000 {
		created = created / 1000
	}
	if expires > 86400*2 {
		expires = expires / 1000
	}
	return created + expires, true
}

func IsTokenExpired(token string, skewSeconds int, now time.Time) bool {
	exp, ok := DecodeJWTExp(token)
	if !ok {
		return false
	}
	if skewSeconds <= 0 {
		skewSeconds = defaultSkewSeconds
	}
	return exp-int64(skewSeconds) <= now.Unix()
}

func adobeAccountID(account map[string]any, token string) string {
	for _, key := range []string{"account_id", "adobe_account_id", "user_id"} {
		if value := strings.TrimSpace(asString(account[key])); value != "" {
			return value
		}
	}
	return DecodeJWTAccountID(token)
}

func asString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case []byte:
		return strings.TrimSpace(string(typed))
	default:
		return strings.TrimSpace(toString(typed))
	}
}

func toString(value any) string {
	switch typed := value.(type) {
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

func asInt(value any) (int, bool) {
	n, ok := asInt64(value)
	if !ok {
		return 0, false
	}
	return int(n), true
}

func asInt64(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		return int64(typed), true
	case json.Number:
		n, err := typed.Int64()
		return n, err == nil
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		n, err := strconv.ParseInt(text, 10, 64)
		if err == nil {
			return n, true
		}
		f, err := strconv.ParseFloat(text, 64)
		return int64(f), err == nil
	default:
		return 0, false
	}
}

func asObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	if object == nil {
		return map[string]any{}
	}
	return object
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
