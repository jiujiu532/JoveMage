package vivify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

var (
	errMissingCredential = errors.New("vivify credential (session_token, cookie, or access_token) is required")
	errForeignChannel    = errors.New("account credential does not belong to vivify channel")
)

var setCookieSessionRe = regexp.MustCompile(`(?i)(?:^|[;,]\s*)(?:__Secure-)?better-auth\.session_token=([^;,\s]+)`)

type authCredential struct {
	SessionToken string
	CookieHeader string
	UserAgent    string
	Secrets      []string
}

type cookiePair struct {
	Name  string
	Value string
}

// extractCredential 从请求 token 与账号快照中提取已有 Vivify 账号凭据，并收集敏感值列表用于脱敏。
// 严格校验渠道归属：显式标记为非 vivify（含已移除渠道或其他渠道）的账号一律拒绝，绝不跨渠道混用或改写。
func extractCredential(accessToken string, account map[string]any) (authCredential, error) {
	var secrets []string
	if tok := strings.TrimSpace(accessToken); tok != "" {
		secrets = appendSecretVariants(secrets, tok)
	}
	if account != nil {
		for _, k := range []string{"session_token", "access_token", "token", "refresh_token", "proxy"} {
			if s := scalarString(account[k]); s != "" {
				secrets = appendSecretVariants(secrets, s)
			}
		}
		if err := validateVivifySource(account); err != nil {
			return authCredential{Secrets: secrets}, err
		}
	}

	var (
		sessionToken string
		extraPairs   []cookiePair
		userAgent    string
	)

	if account != nil {
		userAgent = firstNonEmpty(scalarString(account["user-agent"]), scalarString(account["user_agent"]))

		// 1. 优先读取显式 session_token 字段
		if rawSess := scalarString(account["session_token"]); rawSess != "" {
			tok, pairs := parseSessionOrCookieText(rawSess)
			if tok != "" {
				sessionToken = tok
			}
			extraPairs = append(extraPairs, pairs...)
		}

		// 2. 解析 cookie / cookies（支持字符串或结构化对象/切片）
		for _, key := range []string{"cookie", "cookies"} {
			if rawCookie, exists := account[key]; exists && rawCookie != nil {
				tok, pairs, cookieSecrets := parseCookieValue(rawCookie)
				for _, cs := range cookieSecrets {
					secrets = appendSecretVariants(secrets, cs)
				}
				if sessionToken == "" && tok != "" {
					sessionToken = tok
				}
				extraPairs = append(extraPairs, pairs...)
			}
		}
	}

	// 3. 回退 req.AccessToken / account["access_token"] / account["token"]
	if sessionToken == "" {
		for _, candidate := range []string{
			strings.TrimSpace(accessToken),
			mapString(account, "access_token"),
			mapString(account, "token"),
		} {
			if candidate == "" {
				continue
			}
			tok, pairs := parseSessionOrCookieText(candidate)
			if tok != "" {
				sessionToken = tok
				extraPairs = append(extraPairs, pairs...)
				break
			}
		}
	}

	sessionToken = sanitizeHeaderValue(sessionToken)
	cookieHeader := buildCookieHeader(sessionToken, extraPairs)
	if sessionToken == "" && cookieHeader == "" {
		return authCredential{Secrets: secrets}, errMissingCredential
	}

	if sessionToken != "" {
		secrets = appendSecretVariants(secrets, sessionToken)
	}
	if cookieHeader != "" {
		secrets = appendSecretVariants(secrets, cookieHeader)
	}
	for _, p := range extraPairs {
		if len(p.Value) >= 4 {
			secrets = appendSecretVariants(secrets, p.Value)
		}
	}

	return authCredential{
		SessionToken: sessionToken,
		CookieHeader: cookieHeader,
		UserAgent:    sanitizeHeaderValue(userAgent),
		Secrets:      secrets,
	}, nil
}

func validateVivifySource(account map[string]any) error {
	for _, key := range []string{"source_type", "channel", "channel_id"} {
		val := strings.ToLower(strings.TrimSpace(scalarString(account[key])))
		if val == "" {
			continue
		}
		// 仅允许 vivify 自身（任何其他或已删除渠道来源标识一律拒绝）
		if val != ChannelID {
			return errForeignChannel
		}
	}
	return nil
}

func parseSessionOrCookieText(raw string) (string, []cookiePair) {
	cleaned := sanitizeHeaderValue(raw)
	if cleaned == "" {
		return "", nil
	}
	if !strings.Contains(cleaned, "=") && !strings.Contains(cleaned, ";") {
		return cleaned, nil
	}
	tok, pairs, _ := parseCookieString(cleaned)
	return tok, pairs
}

func parseCookieValue(raw any) (sessionToken string, pairs []cookiePair, secrets []string) {
	switch typed := raw.(type) {
	case nil:
		return "", nil, nil

	case string:
		trimmed := sanitizeHeaderValue(typed)
		if trimmed == "" {
			return "", nil, nil
		}
		secrets = append(secrets, trimmed)
		if !strings.Contains(trimmed, "=") && !strings.Contains(trimmed, ";") {
			return trimmed, nil, secrets
		}
		tok, parsedPairs, strSecrets := parseCookieString(trimmed)
		secrets = append(secrets, strSecrets...)
		return tok, parsedPairs, secrets

	case []byte:
		return parseCookieValue(string(typed))

	case []any:
		for _, item := range typed {
			tok, itemPairs, itemSecrets := parseCookieValue(item)
			if sessionToken == "" && tok != "" {
				sessionToken = tok
			}
			pairs = append(pairs, itemPairs...)
			secrets = append(secrets, itemSecrets...)
		}
		return sessionToken, pairs, secrets

	case []map[string]any:
		for _, item := range typed {
			tok, itemPairs, itemSecrets := parseCookieValue(item)
			if sessionToken == "" && tok != "" {
				sessionToken = tok
			}
			pairs = append(pairs, itemPairs...)
			secrets = append(secrets, itemSecrets...)
		}
		return sessionToken, pairs, secrets

	case map[string]string:
		converted := make(map[string]any, len(typed))
		for k, v := range typed {
			converted[k] = v
		}
		return parseCookieValue(converted)

	case map[string]any:
		if inner, ok := typed["cookie"]; ok && inner != nil {
			tok, innerPairs, innerSecrets := parseCookieValue(inner)
			if sessionToken == "" && tok != "" {
				sessionToken = tok
			}
			pairs = append(pairs, innerPairs...)
			secrets = append(secrets, innerSecrets...)
		}
		if inner, ok := typed["cookies"]; ok && inner != nil {
			tok, innerPairs, innerSecrets := parseCookieValue(inner)
			if sessionToken == "" && tok != "" {
				sessionToken = tok
			}
			pairs = append(pairs, innerPairs...)
			secrets = append(secrets, innerSecrets...)
		}
		name := sanitizeHeaderValue(scalarString(typed["name"]))
		if valRaw, hasValue := typed["value"]; name != "" && hasValue {
			val := sanitizeHeaderValue(scalarString(valRaw))
			if val != "" {
				secrets = append(secrets, val)
				if isSessionCookieName(name) {
					if sessionToken == "" {
						sessionToken = val
					}
				} else {
					pairs = append(pairs, cookiePair{Name: name, Value: val})
				}
			}
			return sessionToken, pairs, secrets
		}
		// 兼容键值形式的 cookie 字典：{"__Secure-better-auth.session_token": "xxx", ...}
		for k, v := range typed {
			if k == "cookie" || k == "cookies" || k == "domain" || k == "path" || k == "secure" || k == "httpOnly" || k == "sameSite" || k == "expires" {
				continue
			}
			val := sanitizeHeaderValue(scalarString(v))
			key := sanitizeHeaderValue(k)
			if key == "" || val == "" {
				continue
			}
			secrets = append(secrets, val)
			if isSessionCookieName(key) {
				if sessionToken == "" {
					sessionToken = val
				}
			} else {
				pairs = append(pairs, cookiePair{Name: key, Value: val})
			}
		}
		return sessionToken, pairs, secrets

	default:
		return "", nil, nil
	}
}

func parseCookieString(raw string) (sessionToken string, pairs []cookiePair, secrets []string) {
	cleaned := sanitizeHeaderValue(raw)
	if cleaned == "" {
		return "", nil, nil
	}
	if strings.HasPrefix(strings.ToLower(cleaned), "cookie:") {
		cleaned = strings.TrimSpace(cleaned[len("cookie:"):])
	}
	secrets = append(secrets, cleaned)
	segments := strings.Split(cleaned, ";")
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		k, v, ok := strings.Cut(seg, "=")
		if !ok {
			continue
		}
		name := sanitizeHeaderValue(k)
		val := sanitizeHeaderValue(v)
		if name == "" || val == "" || isCookieAttributeName(name) {
			continue
		}
		secrets = append(secrets, val)
		if isSessionCookieName(name) {
			if sessionToken == "" {
				sessionToken = val
			}
		} else {
			pairs = append(pairs, cookiePair{Name: name, Value: val})
		}
	}
	return sessionToken, pairs, secrets
}

func isSessionCookieName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == strings.ToLower(SessionCookieName) ||
		low == strings.ToLower(AltSessionCookieName) ||
		low == "session_token" ||
		low == "session-token"
}

func isCookieAttributeName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "path", "domain", "expires", "max-age", "samesite", "priority":
		return true
	default:
		return false
	}
}

func buildCookieHeader(sessionToken string, extras []cookiePair) string {
	var parts []string
	seen := make(map[string]struct{})
	if tok := sanitizeHeaderValue(sessionToken); tok != "" {
		parts = append(parts, SessionCookieName+"="+tok)
		seen[strings.ToLower(SessionCookieName)] = struct{}{}
	}
	for _, p := range extras {
		name := sanitizeHeaderValue(p.Name)
		val := sanitizeHeaderValue(p.Value)
		if name == "" || val == "" {
			continue
		}
		lk := strings.ToLower(name)
		if _, exists := seen[lk]; exists {
			continue
		}
		seen[lk] = struct{}{}
		parts = append(parts, name+"="+val)
	}
	return strings.Join(parts, "; ")
}

// resolveOutboundProxy 统一解析请求级、账号级与插件默认级的出口代理 URL 与强制代理开关。
func resolveOutboundProxy(
	reqProxy string,
	reqRequireProxy bool,
	account map[string]any,
	defaultProxy string,
	defaultRequireProxy bool,
) (proxyURL string, requireProxy bool, proxySecrets []string) {
	accProxy := mapString(account, "proxy")
	if strings.EqualFold(strings.TrimSpace(accProxy), "global") {
		accProxy = ""
	}
	if strings.EqualFold(strings.TrimSpace(reqProxy), "global") {
		reqProxy = ""
	}
	accRequire, hasAccRequire := mapBool(account, "require_proxy")

	requireProxy = reqRequireProxy || defaultRequireProxy || (hasAccRequire && accRequire)

	rawProxy := firstNonEmpty(reqProxy, accProxy, defaultProxy)
	if rawProxy != "" {
		proxySecrets = extractProxySecrets(rawProxy)
	}

	if strings.EqualFold(strings.TrimSpace(rawProxy), "direct") {
		if requireProxy {
			// 强制要求代理时，"direct" 绝不能静默放行直连；置空由传输层按 ErrProxyRequired 拦截。
			return "", true, proxySecrets
		}
		return "", false, proxySecrets
	}

	return strings.TrimSpace(rawProxy), requireProxy, proxySecrets
}

func extractProxySecrets(rawProxy string) []string {
	var secrets []string
	trimmed := strings.TrimSpace(rawProxy)
	if trimmed == "" {
		return nil
	}
	if idx := strings.Index(trimmed, "://"); idx > 0 {
		rest := trimmed[idx+3:]
		if at := strings.Index(rest, "@"); at > 0 {
			userinfo := rest[:at]
			secrets = appendSecretVariants(secrets, userinfo)
			for _, part := range strings.SplitN(userinfo, ":", 2) {
				if part != "" {
					secrets = appendSecretVariants(secrets, part)
				}
			}
		}
	}
	if parsed, err := url.Parse(trimmed); err == nil && parsed != nil && parsed.User != nil {
		if u := parsed.User.Username(); u != "" {
			secrets = appendSecretVariants(secrets, u)
		}
		if p, ok := parsed.User.Password(); ok && p != "" {
			secrets = appendSecretVariants(secrets, p)
		}
	}
	return secrets
}

func appendSecretVariants(list []string, raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 3 {
		return list
	}
	list = appendUnique(list, trimmed)
	if strings.Contains(trimmed, "%") {
		if unescaped, err := url.QueryUnescape(trimmed); err == nil && len(strings.TrimSpace(unescaped)) >= 3 {
			list = appendUnique(list, strings.TrimSpace(unescaped))
		}
	}
	escaped := url.QueryEscape(trimmed)
	if escaped != trimmed && len(escaped) >= 3 {
		list = appendUnique(list, escaped)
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

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return scalarString(m[key])
}

func mapBool(m map[string]any, key string) (bool, bool) {
	if m == nil {
		return false, false
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return false, false
	}
	switch typed := raw.(type) {
	case bool:
		return typed, true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off":
			return false, true
		}
	case int:
		return typed != 0, true
	case int64:
		return typed != 0, true
	case float64:
		return typed != 0, true
	}
	return false, false
}

// ExtractSessionTokenFromSetCookie 从响应头 Set-Cookie 提取轮换后的 session_token。
func ExtractSessionTokenFromSetCookie(headers map[string]string) string {
	for k, v := range headers {
		if !strings.EqualFold(strings.TrimSpace(k), "set-cookie") {
			continue
		}
		if m := setCookieSessionRe.FindStringSubmatch(v); len(m) >= 2 {
			candidate := strings.TrimSpace(m[1])
			if candidate != "" {
				return candidate
			}
		}
	}
	return ""
}

// ReplaceSessionInCookie 将 cookie 字符串中旧的 better-auth session 字段替换为新会话令牌，
// 同时保留 cf_clearance 等其余非会话 cookie 项，避免续期后旧 cookie 覆盖新会话。
func ReplaceSessionInCookie(rawCookie string, newSessionToken string) string {
	newTok := sanitizeHeaderValue(newSessionToken)
	if newTok == "" {
		return strings.TrimSpace(rawCookie)
	}
	cleaned := sanitizeHeaderValue(rawCookie)
	if cleaned == "" {
		return SessionCookieName + "=" + newTok
	}
	if !strings.Contains(cleaned, "=") && !strings.Contains(cleaned, ";") {
		return newTok
	}
	_, extras, _ := parseCookieString(cleaned)
	return buildCookieHeader(newTok, extras)
}

type terminalRefreshError struct {
	status   int
	message  string
	terminal bool
}

func (e *terminalRefreshError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

func (e *terminalRefreshError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.status
}

func (e *terminalRefreshError) IsTerminal() bool {
	return e != nil && e.terminal
}

// Refresher 实现已有 Vivify 账号的凭据归一化与 better-auth 会话校验续期（channels.CredentialRefresher）。
// 仅维护已有账号会话，绝不执行任何注册、补号或跨渠道改写。
type Refresher struct {
	plugin *Plugin
}

// Normalize 校验并归一化已有 Vivify 账号凭据，保持原渠道归属且绝不接受非 vivify 渠道凭据。
func (r *Refresher) Normalize(raw any) (channels.Credential, error) {
	var cred authCredential
	var err error

	switch typed := raw.(type) {
	case nil:
		return channels.Credential{}, errors.New("vivify credential is required")
	case string:
		cred, err = extractCredential("", map[string]any{"cookie": typed})
	case map[string]any:
		cred, err = extractCredential("", typed)
	default:
		return channels.Credential{}, errors.New("unsupported vivify credential format")
	}
	if err != nil {
		return channels.Credential{}, errors.New(sanitizeText(err.Error(), cred.Secrets...))
	}

	token := cred.SessionToken
	return channels.Credential{
		Cookie:      cred.CookieHeader,
		AccessToken: token,
		UserAgent:   firstNonEmpty(cred.UserAgent, DefaultUserAgent),
	}, nil
}

// Refresh 经纯 Go 传输器请求 GET /api/auth/get-session 核验已有账号会话并提取可能的轮换会话令牌。
// 遵守账号或插件配置的 Proxy 与 RequireProxy，绝不回显凭据原文。
func (r *Refresher) Refresh(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.RefreshResult{}, err
	}
	if account == nil {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   http.StatusUnauthorized,
			message:  "vivify account is required",
			terminal: true,
		}
	}

	cred, err := extractCredential("", account)
	if err != nil {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   http.StatusUnauthorized,
			message:  sanitizeText(err.Error(), cred.Secrets...),
			terminal: true,
		}
	}

	p := r.effectivePlugin()
	proxyURL, requireProxy, proxySecrets := resolveOutboundProxy("", false, account, p.DefaultProxy, p.RequireProxy)
	secrets := append(append([]string(nil), cred.Secrets...), proxySecrets...)

	headers := AuthHeaders(cred.CookieHeader, p.BaseURL, "")
	if cred.UserAgent != "" {
		headers["User-Agent"] = cred.UserAgent
	}

	skipSSLVerify, _ := mapBool(account, "skip_ssl_verify")
	resp, doErr := p.transport().Do(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           NormalizeBaseURL(p.BaseURL) + "/api/auth/get-session",
		Headers:       headers,
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSLVerify,
		Timeout:       p.probeTimeout(),
	})
	if doErr != nil {
		if ctx.Err() != nil {
			return channels.RefreshResult{}, ctx.Err()
		}
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   0,
			message:  sanitizeText(fmt.Sprintf("vivify session check failed: %v", doErr), secrets...),
			terminal: false,
		}
	}

	bodyText := resp.Text()
	// Cloudflare / 人机验证挑战属于临时风控拦截，不能误判为凭据永久失效。
	if isVerificationChallenge(resp.Status, resp.Headers, bodyText) {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   resp.Status,
			message:  "vivify session check blocked by verification challenge",
			terminal: false,
		}
	}

	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   resp.Status,
			message:  sanitizeText(fmt.Sprintf("vivify session invalidated (status %d)", resp.Status), secrets...),
			terminal: true,
		}
	}
	if resp.Status >= 400 {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   resp.Status,
			message:  sanitizeText(fmt.Sprintf("vivify session check upstream status %d", resp.Status), secrets...),
			terminal: false,
		}
	}

	trimmed := strings.TrimSpace(bodyText)
	if trimmed == "" || trimmed == "null" {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   http.StatusUnauthorized,
			message:  "vivify session has ended",
			terminal: true,
		}
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   http.StatusBadGateway,
			message:  "vivify session response is not valid JSON",
			terminal: false,
		}
	}

	userObj, _ := payload["user"].(map[string]any)
	sessObj, _ := payload["session"].(map[string]any)
	if len(userObj) == 0 && len(sessObj) == 0 {
		return channels.RefreshResult{}, &terminalRefreshError{
			status:   http.StatusUnauthorized,
			message:  "vivify session has ended",
			terminal: true,
		}
	}

	rotatedToken := ExtractSessionTokenFromSetCookie(resp.Headers)
	if rotatedToken == "" && sessObj != nil {
		rotatedToken = scalarString(sessObj["token"])
	}
	finalToken := firstNonEmpty(rotatedToken, cred.SessionToken)

	var out channels.RefreshResult
	out.AccessToken = finalToken
	if userObj != nil {
		out.AccountID = scalarString(userObj["id"])
		out.Email = scalarString(userObj["email"])
		out.DisplayName = scalarString(userObj["name"])
	}
	if sessObj != nil {
		if expStr := scalarString(sessObj["expiresAt"]); expStr != "" {
			if expTime, parseErr := time.Parse(time.RFC3339, expStr); parseErr == nil {
				rem := int(time.Until(expTime).Seconds())
				if rem > 0 {
					out.ExpiresIn = &rem
				}
			}
		}
	}
	return out, nil
}

func (r *Refresher) effectivePlugin() *Plugin {
	if r != nil && r.plugin != nil {
		return r.plugin
	}
	return NewPlugin(Config{})
}

var _ channels.CredentialRefresher = (*Refresher)(nil)
