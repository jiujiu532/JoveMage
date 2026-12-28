package igly

import (
	"net/url"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/observability"
)

// AuthMaterial 保存从已有账号记录中提取出的请求 Cookie 头及需要严格屏蔽的敏感原值集合。
// 仅在单次请求内存中短期使用，绝不写盘或记入日志。
type AuthMaterial struct {
	Cookie  string
	Secrets []string
}

// EgressConfig 描述单次上游调用的出口代理与 TLS 约束。
type EgressConfig struct {
	Proxy         string
	RequireProxy  bool
	SkipSSLVerify bool
	Secrets       []string
}

// ExtractAuthMaterial 从 account map 与可选 fallbackToken 中提取 session_token、cookie（字符串或结构化）或 access_token。
func ExtractAuthMaterial(account map[string]any, fallbackToken string) AuthMaterial {
	var secrets []string

	rawToken := firstNonEmpty(
		strings.TrimSpace(fallbackToken),
		accountString(account, "session_token"),
		accountString(account, "sessionToken"),
		accountString(account, "access_token"),
		accountString(account, "accessToken"),
		accountString(account, "token"),
	)
	if rawToken != "" {
		secrets = appendSecretWithVariants(secrets, rawToken)
	}

	var cookieHeader string
	if account != nil {
		if rawCookie, exists := account["cookie"]; exists && rawCookie != nil {
			cookieHeader, secrets = buildCookieHeader(rawCookie, secrets)
		}
		if cookieHeader == "" {
			if rawCookies, exists := account["cookies"]; exists && rawCookies != nil {
				cookieHeader, secrets = buildCookieHeader(rawCookies, secrets)
			}
		}
	}

	cookieHeader = mergeSessionTokenIntoCookie(cookieHeader, rawToken)
	if cookieHeader != "" {
		secrets = appendSecretWithVariants(secrets, cookieHeader)
		secrets = collectCookieValueSecrets(secrets, cookieHeader)
	}

	return AuthMaterial{
		Cookie:  cookieHeader,
		Secrets: secrets,
	}
}

// ResolveEgress 从请求级参数与账号级字段（account["proxy"] / account["require_proxy"] / account["skip_ssl_verify"]）解析出口约束。
func ResolveEgress(requestProxy string, requestRequireProxy bool, account map[string]any) EgressConfig {
	requireProxy := requestRequireProxy || ResolveAccountRequireProxy(account)
	proxyURL := strings.TrimSpace(requestProxy)
	if strings.EqualFold(proxyURL, "global") {
		proxyURL = ""
	}
	if proxyURL == "" {
		proxyURL = ResolveAccountProxy(account)
	}
	if strings.EqualFold(proxyURL, "direct") || strings.EqualFold(proxyURL, "global") {
		proxyURL = ""
	}

	var secrets []string
	if proxyURL != "" {
		secrets = collectProxySecrets(secrets, proxyURL)
	}
	if accProxy := accountString(account, "proxy"); accProxy != "" && !strings.EqualFold(accProxy, "direct") && !strings.EqualFold(accProxy, "global") {
		secrets = collectProxySecrets(secrets, accProxy)
	}

	var skipSSL bool
	if account != nil {
		skipSSL = asBool(account["skip_ssl_verify"])
	}

	return EgressConfig{
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSL,
		Secrets:       secrets,
	}
}

// ResolveAccountProxy 提取账号绑定的代理地址。
func ResolveAccountProxy(account map[string]any) string {
	if account == nil {
		return ""
	}
	return accountString(account, "proxy")
}

// ResolveAccountRequireProxy 提取账号绑定的强制代理标记（account["require_proxy"] 或 account["requireProxy"]）。
func ResolveAccountRequireProxy(account map[string]any) bool {
	if account == nil {
		return false
	}
	for _, key := range []string{"require_proxy", "requireProxy"} {
		if raw, exists := account[key]; exists && raw != nil {
			return asBool(raw)
		}
	}
	return false
}

// SessionCookieHeader 将裸 session_token 封装为 Auth.js 标准 Cookie 键值对。
func SessionCookieHeader(sessionToken string) string {
	token := strings.TrimSpace(sessionToken)
	if token == "" {
		return ""
	}
	if hasSessionCookieKey(token) {
		return token
	}
	return SessionCookieName + "=" + token
}

// CookieHeader 将字符串、切片或字典形式的结构化 Cookie 归一化为 HTTP Cookie 请求头。
func CookieHeader(raw any) string {
	header, _ := buildCookieHeader(raw, nil)
	return header
}

func buildCookieHeader(raw any, secrets []string) (string, []string) {
	switch typed := raw.(type) {
	case nil:
		return "", secrets

	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return "", secrets
		}
		secrets = appendSecretWithVariants(secrets, trimmed)
		if !strings.Contains(trimmed, "=") {
			return SessionCookieName + "=" + trimmed, secrets
		}
		return trimmed, secrets

	case []string:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			h, nextSecrets := buildCookieHeader(item, secrets)
			secrets = nextSecrets
			if h != "" {
				parts = append(parts, h)
			}
		}
		return strings.Join(parts, "; "), secrets

	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			h, nextSecrets := buildCookieHeader(item, secrets)
			secrets = nextSecrets
			if h != "" {
				parts = append(parts, h)
			}
		}
		return strings.Join(parts, "; "), secrets

	case map[string]string:
		return joinCookieMap(typed, secrets)

	case map[string]any:
		if nested, ok := typed["cookie"]; ok && nested != nil {
			return buildCookieHeader(nested, secrets)
		}
		if nested, ok := typed["cookies"]; ok && nested != nil {
			return buildCookieHeader(nested, secrets)
		}
		name, hasName := typed["name"]
		val, hasVal := typed["value"]
		if hasName && hasVal {
			k := strings.TrimSpace(scalarString(name))
			v := strings.TrimSpace(scalarString(val))
			if k != "" && v != "" {
				secrets = appendSecretWithVariants(secrets, v)
				return k + "=" + v, secrets
			}
			return "", secrets
		}
		pairs := make(map[string]string, len(typed))
		for k, v := range typed {
			pairs[k] = scalarString(v)
		}
		return joinCookieMap(pairs, secrets)

	default:
		return "", secrets
	}
}

func joinCookieMap(cookies map[string]string, secrets []string) (string, []string) {
	keys := make([]string, 0, len(cookies))
	for k, v := range cookies {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			keys = append(keys, strings.TrimSpace(k))
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		val := strings.TrimSpace(cookies[k])
		secrets = appendSecretWithVariants(secrets, val)
		parts = append(parts, k+"="+val)
	}
	return strings.Join(parts, "; "), secrets
}

func mergeSessionTokenIntoCookie(cookieHeader, rawToken string) string {
	header := strings.TrimSpace(cookieHeader)
	token := strings.TrimSpace(rawToken)
	if header == "" {
		if token == "" {
			return ""
		}
		if strings.Contains(token, "=") {
			return token
		}
		return SessionCookieHeader(token)
	}
	if token == "" || hasSessionCookieKey(header) {
		return header
	}
	if hasSessionCookieKey(token) {
		return header + "; " + token
	}
	if strings.Contains(token, "=") {
		return header
	}
	return header + "; " + SessionCookieHeader(token)
}

func hasSessionCookieKey(cookie string) bool {
	return strings.Contains(cookie, SessionCookieName+"=") ||
		strings.Contains(cookie, FallbackSessionCookieName+"=")
}

func collectCookieValueSecrets(secrets []string, cookieHeader string) []string {
	for _, pair := range strings.Split(cookieHeader, ";") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		if _, val, ok := strings.Cut(pair, "="); ok {
			val = strings.TrimSpace(val)
			if len(val) >= 3 {
				secrets = appendSecretWithVariants(secrets, val)
			}
		} else if len(pair) >= 3 {
			secrets = appendSecretWithVariants(secrets, pair)
		}
	}
	return secrets
}

func collectProxySecrets(secrets []string, rawProxy string) []string {
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" {
		return secrets
	}
	if parsed, err := url.Parse(trimmed); err == nil && parsed != nil && parsed.User != nil {
		secrets = appendSecretWithVariants(secrets, parsed.User.String())
		if u := parsed.User.Username(); u != "" {
			secrets = appendSecretWithVariants(secrets, u)
		}
		if p, ok := parsed.User.Password(); ok && p != "" {
			secrets = appendSecretWithVariants(secrets, p)
		}
	}
	if atIdx := strings.Index(trimmed, "@"); atIdx > 0 {
		prefix := trimmed[:atIdx]
		if schemeIdx := strings.Index(prefix, "://"); schemeIdx >= 0 {
			userinfo := prefix[schemeIdx+3:]
			secrets = appendSecretWithVariants(secrets, userinfo)
			for _, part := range strings.SplitN(userinfo, ":", 2) {
				secrets = appendSecretWithVariants(secrets, part)
			}
		}
	}
	// 兼容 host:port:user:pass 冒号代理格式
	if !strings.Contains(trimmed, "://") {
		parts := strings.SplitN(trimmed, ":", 4)
		if len(parts) == 4 {
			secrets = appendSecretWithVariants(secrets, parts[2])
			secrets = appendSecretWithVariants(secrets, parts[3])
		}
	}
	return secrets
}

func appendSecretWithVariants(list []string, raw string) []string {
	s := strings.TrimSpace(raw)
	if len(s) < 3 {
		return list
	}
	list = appendUnique(list, s)
	if encoded := url.QueryEscape(s); encoded != s && len(encoded) >= 3 {
		list = appendUnique(list, encoded)
	}
	if decoded, err := url.QueryUnescape(s); err == nil && decoded != s && len(strings.TrimSpace(decoded)) >= 3 {
		list = appendUnique(list, strings.TrimSpace(decoded))
	}
	return list
}

func appendUnique(list []string, item string) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}

func mergeSecrets(groups ...[]string) []string {
	var merged []string
	for _, g := range groups {
		for _, item := range g {
			if strings.TrimSpace(item) != "" {
				merged = appendUnique(merged, item)
			}
		}
	}
	// 按长度降序排列，优先替换完整长凭据再替换短子串，防止残留半截敏感字符。
	sort.SliceStable(merged, func(i, j int) bool {
		return len(merged[i]) > len(merged[j])
	})
	return merged
}

// sanitizeText 使用已知凭据原值与通用鉴权正则彻底清洗诊断消息。
func sanitizeText(raw string, secrets ...string) string {
	masked := strings.TrimSpace(raw)
	if masked == "" {
		return ""
	}
	for _, secret := range secrets {
		s := strings.TrimSpace(secret)
		if len(s) >= 3 {
			masked = strings.ReplaceAll(masked, s, "[REDACTED]")
		}
	}
	return observability.RedactAuth(masked, redactLimit)
}

// sanitizeDiagnosticHeaders 仅保留风控与限流诊断所需的非敏感响应头，彻底剔除 Set-Cookie 等凭据头。
func sanitizeDiagnosticHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	safe := make(map[string]string)
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		switch lk {
		case "retry-after", "x-ratelimit-reset-after", "cf-mitigated", "content-type":
			safe[k] = observability.RedactAuth(strings.TrimSpace(v), 120)
		}
	}
	if len(safe) == 0 {
		return nil
	}
	return safe
}

func accountString(account map[string]any, key string) string {
	if account == nil {
		return ""
	}
	return scalarString(account[key])
}

func scalarString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case []byte:
		return strings.TrimSpace(string(typed))
	default:
		return ""
	}
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "y", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
