package observability

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"
)

const redacted = "[REDACTED]"

var (
	cookieDoubleQuotedPattern = regexp.MustCompile(`(?i)(["']?\b(?:set-)?cookies?["']?\s*[:=]\s*")(?:\[REDACTED\]|(?:\\.|[^"\\\r\n])+)("?)`)
	cookieSingleQuotedPattern = regexp.MustCompile(`(?i)(["']?\b(?:set-)?cookies?["']?\s*[:=]\s*')(?:\[REDACTED\]|(?:\\.|[^'\\\r\n])+)('?)`)
	cookieHeaderPattern       = regexp.MustCompile(`(?i)(\b(?:set-)?cookie\s*:\s*)(?:\[REDACTED\]|[^\s\r\n"'}][^\r\n"'}]*)`)
	authorizationPattern      = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*)(?:\[REDACTED\]|(?:(?:basic|bearer|digest|token|negotiate)\s+)?[^\s,;"'}\]]+)`)
	bearerPattern             = regexp.MustCompile(`(?i)\bBearer\s+(?:\[REDACTED\]|[^\s,;"'}\]]+)`)
	jwtPattern                = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)
	openaiKeyPattern          = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`)
	prefixedTokenPattern      = regexp.MustCompile(`\b(?:rt_|jm_)[A-Za-z0-9_-]{8,}\b`)
	sensitiveQueryPattern     = regexp.MustCompile(`(?i)([?&](?:access_token|refresh_token|session_token|id_token|authorization|cookie|cf_clearance|clearance|otp|code|token|state|nonce|code_verifier|oai-sc|api_key|apikey|client_secret|password|proxy|x-amz-signature|x-amz-credential|x-amz-security-token|x-goog-signature|x-goog-credential|x-signature|signature|sig|ossaccesskeyid)=)(?:\[REDACTED\]|[^&#\s]*)`)
	proxyCredentialsPattern   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s?#"'<>]+)@`)
	dataURLPattern          = regexp.MustCompile(`data:image/[^;]+;base64,[A-Za-z0-9+/=]+`)
	jsonB64Pattern          = regexp.MustCompile(`("b64_json"\s*:\s*")([A-Za-z0-9+/=]+)(")`)
	authSecretPattern       = regexp.MustCompile(`(?i)(["']?(?:[a-z0-9_]*(?:access_token|refresh_token|session_token|id_token|token|cookie|session|clearance|auth|password|passwd|api_key|apikey|client_secret|secret)|otp|code|oai-sc|proxy)["']?\s*[:=]\s*)(["']?)(\[REDACTED\]|[^\s,;&}\]"']+)`)
)

var sensitiveKeyTokens = []string{
	"token", "cookie", "authorization", "password", "secret", "api_key", "apikey",
	"clearance", "bearer", "passphrase", "access_key",
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func DiagnosticExcerpt(value string, limit int) string {
	text := strings.TrimSpace(value)
	if limit <= 0 {
		limit = 1000
	}
	if len(text) <= limit {
		return text
	}
	if limit <= 15 {
		return truncateUTF8Bytes(text, limit)
	}
	return strings.TrimRight(truncateUTF8Bytes(text, limit-15), " ") + "...[truncated]"
}

// mayContainSensitiveAuthText 以 O(n) 纯字节扫描判断是否可能命中 RedactAuth 的 13 条正则，
// 100% 覆盖全部必要触发特征（':'/'='、'sk-'/'rt_'/'jm_'、'eyJ'、大小写不敏感 'bearer'），
// 对无触发特征的普通文本免去正则状态机开销且语义严格等价。
func mayContainSensitiveAuthText(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ':', '=':
			return true
		case 's':
			if i+2 < len(s) && s[i+1] == 'k' && s[i+2] == '-' {
				return true
			}
		case 'r':
			if i+2 < len(s) && s[i+1] == 't' && s[i+2] == '_' {
				return true
			}
		case 'j':
			if i+2 < len(s) && s[i+1] == 'm' && s[i+2] == '_' {
				return true
			}
		case 'e':
			if i+2 < len(s) && s[i+1] == 'y' && s[i+2] == 'J' {
				return true
			}
		case 'b', 'B':
			if i+5 < len(s) && strings.EqualFold(s[i:i+6], "bearer") {
				return true
			}
		}
	}
	return false
}

// RedactAuth 屏蔽 token / cookie / Bearer / API key / 密码 / 代理凭据 / 签名 URL 查询参数 / base64 图片正文，供日志和错误诊断使用。
func RedactAuth(value string, limit int) string {
	text := strings.TrimSpace(value)
	if text == "" || !mayContainSensitiveAuthText(text) {
		return DiagnosticExcerpt(text, limit)
	}
	text = dataURLPattern.ReplaceAllString(text, "[REDACTED_IMAGE]")
	text = jsonB64Pattern.ReplaceAllString(text, `${1}[REDACTED_IMAGE]${3}`)
	text = cookieDoubleQuotedPattern.ReplaceAllString(text, "${1}"+redacted+"${2}")
	text = cookieSingleQuotedPattern.ReplaceAllString(text, "${1}"+redacted+"${2}")
	text = cookieHeaderPattern.ReplaceAllString(text, "${1}"+redacted)
	text = authorizationPattern.ReplaceAllString(text, "${1}"+redacted)
	text = bearerPattern.ReplaceAllString(text, "Bearer "+redacted)
	text = jwtPattern.ReplaceAllString(text, redacted)
	text = openaiKeyPattern.ReplaceAllString(text, redacted)
	text = prefixedTokenPattern.ReplaceAllString(text, redacted)
	text = sensitiveQueryPattern.ReplaceAllString(text, "${1}"+redacted)
	text = proxyCredentialsPattern.ReplaceAllString(text, "${1}"+redacted+"@")
	text = authSecretPattern.ReplaceAllStringFunc(text, func(match string) string {
		sub := authSecretPattern.FindStringSubmatch(match)
		if len(sub) < 4 {
			return redacted
		}
		if sub[3] == redacted {
			return match
		}
		return sub[1] + sub[2] + redacted + sub[2]
	})
	return DiagnosticExcerpt(text, limit)
}

func MaskBase64(value string) string {
	text := strings.TrimSpace(value)
	if strings.HasPrefix(text, "data:") && strings.Contains(text, ";base64,") {
		header, data, ok := strings.Cut(text, ",")
		if !ok {
			return maskString(text, 24)
		}
		return header + "," + maskString(data, 24) + " (base64 len=" + itoa(len(data)) + ")"
	}
	return maskString(text, 24) + " (base64 len=" + itoa(len(text)) + ")"
}

func SanitizeValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			lowered := strings.ToLower(key)
			if str, ok := item.(string); ok && isSensitiveKey(lowered) {
				if lowered == "dx" || strings.Contains(lowered, "token") {
					out[key] = maskString(str, 10)
				} else if strings.Contains(lowered, "cookie") || strings.Contains(lowered, "password") || strings.Contains(lowered, "secret") {
					// Cookie/password/secret values are opaque credentials even when
					// they do not use a recognizable key=value format.
					out[key] = redacted
				} else {
					out[key] = RedactAuth(str, 1000)
				}
				continue
			}
			if str, ok := item.(string); ok && (strings.Contains(lowered, "base64") || lowered == "b64_json") {
				out[key] = MaskBase64(str)
				continue
			}
			out[key] = SanitizeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = SanitizeValue(item)
		}
		return out
	case string:
		return sanitizeString(typed)
	default:
		return value
	}
}

func sanitizeString(value string) string {
	stripped := strings.TrimSpace(value)
	if strings.HasPrefix(stripped, "data:") && strings.Contains(stripped, ";base64,") {
		return MaskBase64(stripped)
	}
	if isBareBase64(stripped) {
		return MaskBase64(stripped)
	}
	sanitized := dataURLPattern.ReplaceAllStringFunc(value, MaskBase64)
	sanitized = jsonB64Pattern.ReplaceAllStringFunc(sanitized, func(match string) string {
		sub := jsonB64Pattern.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		return sub[1] + MaskBase64(sub[2]) + sub[3]
	})
	if sanitized != value {
		return sanitized
	}
	return RedactAuth(value, 4000)
}

// isBareBase64 对齐 Python Logger._is_base64_string：长度 >= 64、能被 4 整除、
// 含 +/=，且能通过严格 base64 校验。
func isBareBase64(value string) bool {
	if len(value) < 64 || len(value)%4 != 0 {
		return false
	}
	if !strings.ContainsAny(value, "+/=") {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(value)
	return err == nil
}

func isSensitiveKey(key string) bool {
	if key == "dx" {
		return true
	}
	for _, token := range sensitiveKeyTokens {
		if strings.Contains(key, token) {
			return true
		}
	}
	return false
}

func maskString(value string, keep int) string {
	if len(value) <= keep {
		return value
	}
	return value[:keep] + "..."
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
