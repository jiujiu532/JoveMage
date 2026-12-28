package chatgpt

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
)

type Fingerprint struct {
	UserAgent       string
	Impersonate     string
	DeviceID        string
	SessionID       string
	SecCHUA         string
	SecCHUAMobile   string
	SecCHUAPlatform string
}

func NormalizeCredential(raw any) (channels.Credential, error) {
	object, _ := raw.(map[string]any)
	access := firstNonEmpty(
		asString(raw),
		fieldString(object, "access_token"),
		fieldString(object, "token"),
	)
	refresh := fieldString(object, "refresh_token")
	if access == "" && refresh == "" {
		return channels.Credential{}, ValidationError("access_token is required")
	}
	fp := NormalizeFingerprint(raw)
	cred := channels.Credential{
		AccessToken:  access,
		RefreshToken: refresh,
		AccountID:    firstNonEmpty(fieldString(object, "chatgpt_account_id"), fieldString(object, "account_id"), DecodeJWTAccountID(access)),
		DeviceID:     fp.DeviceID,
		SessionID:    fp.SessionID,
		UserAgent:    fp.UserAgent,
		Fingerprint:  fp.Map(),
	}
	return cred, nil
}

// ExtractWorkspaceAccountID 提取真实 ChatGPT Team / Enterprise 工作区 ID（专供 ChatGPT-Account-ID 请求头使用）：
//   - 优先读取显式导入的 chatgpt_account_id；
//   - 其次读取显式 account_id（排除含 @ 的邮箱、user- 个人 ID、auth0|/google-oauth2| 等个人身份 sub 以及似凭据串）；
//   - 最后仅在 JWT 明确声明工作区（team/enterprise/edu/business 或 is_workspace=true）时读取 auth.chatgpt_account_id；
//   - 绝不将个人 user_id 或 sub 误注入 ChatGPT-Account-ID 请求头导致 403 workspace mismatch。
func ExtractWorkspaceAccountID(account map[string]any, accessToken string) string {
	if account != nil {
		if ws := sanitizeWorkspaceCandidate(asString(account["chatgpt_account_id"])); ws != "" {
			return ws
		}
		if rawAccID := sanitizeWorkspaceCandidate(asString(account["account_id"])); rawAccID != "" {
			return rawAccID
		}
	}
	tok := strings.TrimSpace(accessToken)
	if tok == "" && account != nil {
		tok = firstNonEmpty(asString(account["access_token"]), asString(account["token"]))
	}
	if tok == "" {
		return ""
	}
	claims := DecodeJWTPayload(tok)
	auth, ok := claims["https://api.openai.com/auth"].(map[string]any)
	if !ok || auth == nil {
		return ""
	}
	wsID := sanitizeWorkspaceCandidate(asString(auth["chatgpt_account_id"]))
	if wsID == "" {
		return ""
	}
	// 若 JWT 中 chatgpt_account_id 与个人 user_id 相同则属于个人空间，不发工作区头。
	if uid := strings.TrimSpace(asString(auth["user_id"])); uid != "" && strings.EqualFold(wsID, uid) {
		return ""
	}
	plan := strings.ToLower(strings.TrimSpace(asString(auth["chatgpt_plan_type"])))
	switch plan {
	case "team", "enterprise", "edu", "business", "workspace":
		return wsID
	case "free", "plus", "pro":
		return ""
	}
	if asBool(auth["is_workspace"]) {
		return wsID
	}
	return ""
}

func sanitizeWorkspaceCandidate(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "@") || strings.Contains(trimmed, "|") || strings.Contains(trimmed, " ") {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "user-") || strings.HasPrefix(lower, "user_") ||
		strings.HasPrefix(lower, "eyj") || strings.HasPrefix(lower, "bearer ") ||
		strings.HasPrefix(lower, "token:") {
		return ""
	}
	return trimmed
}

func NormalizeFingerprint(raw any) Fingerprint {
	object, _ := raw.(map[string]any)
	fp := Fingerprint{}
	if nested, ok := object["fp"].(map[string]any); ok {
		fp = fingerprintFromMap(nested)
	}
	overlay := fingerprintFromMap(object)
	if overlay.UserAgent != "" {
		fp.UserAgent = overlay.UserAgent
	}
	if overlay.Impersonate != "" {
		fp.Impersonate = overlay.Impersonate
	}
	if overlay.DeviceID != "" {
		fp.DeviceID = overlay.DeviceID
	}
	if overlay.SessionID != "" {
		fp.SessionID = overlay.SessionID
	}
	if overlay.SecCHUA != "" {
		fp.SecCHUA = overlay.SecCHUA
	}
	if overlay.SecCHUAMobile != "" {
		fp.SecCHUAMobile = overlay.SecCHUAMobile
	}
	if overlay.SecCHUAPlatform != "" {
		fp.SecCHUAPlatform = overlay.SecCHUAPlatform
	}
	if fp.UserAgent == "" {
		fp.UserAgent = DefaultUserAgent
	}
	if fp.Impersonate == "" {
		fp.Impersonate = DefaultImpersonate
	}
	if fp.SecCHUA == "" {
		fp.SecCHUA = DefaultSecCHUA
	}
	if fp.SecCHUAMobile == "" {
		fp.SecCHUAMobile = "?0"
	}
	if fp.SecCHUAPlatform == "" {
		fp.SecCHUAPlatform = `"Windows"`
	}
	return fp
}

func fingerprintFromMap(raw map[string]any) Fingerprint {
	if raw == nil {
		return Fingerprint{}
	}
	return Fingerprint{
		UserAgent:       firstNonEmpty(asString(raw["user-agent"]), asString(raw["user_agent"])),
		Impersonate:     asString(raw["impersonate"]),
		DeviceID:        firstNonEmpty(asString(raw["oai-device-id"]), asString(raw["device_id"])),
		SessionID:       firstNonEmpty(asString(raw["oai-session-id"]), asString(raw["session_id"])),
		SecCHUA:         asString(raw["sec-ch-ua"]),
		SecCHUAMobile:   asString(raw["sec-ch-ua-mobile"]),
		SecCHUAPlatform: asString(raw["sec-ch-ua-platform"]),
	}
}

func (f Fingerprint) Map() map[string]string {
	return map[string]string{
		"user-agent":         f.UserAgent,
		"impersonate":        f.Impersonate,
		"oai-device-id":      f.DeviceID,
		"oai-session-id":     f.SessionID,
		"sec-ch-ua":          f.SecCHUA,
		"sec-ch-ua-mobile":   f.SecCHUAMobile,
		"sec-ch-ua-platform": f.SecCHUAPlatform,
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
	if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		if id := firstNonEmpty(asString(auth["user_id"]), asString(auth["chatgpt_account_id"])); id != "" {
			return id
		}
	}
	return firstNonEmpty(asString(claims["email"]), asString(claims["user_id"]), asString(claims["sub"]))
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
		skewSeconds = AccessTokenRefreshSkewSeconds
	}
	return exp-int64(skewSeconds) <= now.Unix()
}

func TokenAlias(current, previous string) map[string]string {
	current = strings.TrimSpace(current)
	previous = strings.TrimSpace(previous)
	if current == "" || previous == "" || current == previous {
		return map[string]string{}
	}
	return map[string]string{previous: current}
}

func ResolveAlias(token string, aliases map[string]string) string {
	seen := map[string]struct{}{}
	current := strings.TrimSpace(token)
	for current != "" {
		if _, ok := seen[current]; ok {
			break
		}
		seen[current] = struct{}{}
		next := strings.TrimSpace(aliases[current])
		if next == "" || next == current {
			break
		}
		current = next
	}
	return current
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

func fieldString(object map[string]any, key string) string {
	if object == nil {
		return ""
	}
	return asString(object[key])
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

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
