package ops

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	redactedPlaceholder       = "[REDACTED]"
	redactedBinaryPlaceholder = "[REDACTED_BINARY]"
	maxSanitizeDepth          = 12
)

var (
	reJWT               = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{3,}\.[A-Za-z0-9_-]{3,}\.[A-Za-z0-9_-]*`)
	reBearerOrBasic     = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+(?:\[REDACTED\]|[^\s,;"'}\]]+)`)
	reQuotedAuthHeader  = regexp.MustCompile(`(?i)(["']?authorization["']?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)
	reAuthHeader        = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*)(?:\[REDACTED\]|(?:(?:basic|bearer|digest|token|negotiate)\s+)?[^\s,;"'}\]]+)`)
	reQuotedCookie      = regexp.MustCompile(`(?i)(["']?(?:set-)?cookies?["']?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)
	reCookieHeader      = regexp.MustCompile(`(?i)(\b(?:set-)?cookies?\s*[:=]\s*)(?:\[REDACTED\]|[^\r\n"'}]+)`)
	reJovemageSession   = regexp.MustCompile(`(?i)(jovemage_session=)([^\s;,'"}]+)`)
	reProxyUserinfo     = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s?#]+)@`)
	reJMLiveKey         = regexp.MustCompile(`jm_live_[A-Za-z0-9_-]+`)
	reOpenAIKey         = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
	reRefreshPrefix     = regexp.MustCompile(`\b(?:rt_|sess_|rtok_)[A-Za-z0-9._-]{3,}`)
	reDataImageURL      = regexp.MustCompile(`data:image/[^;]+;base64,[A-Za-z0-9+/=]+`)
	reJSONB64           = regexp.MustCompile(`("b64_json"\s*:\s*")([A-Za-z0-9+/=]+)(")`)
	reOpaqueAccountID   = regexp.MustCompile(`^token:[0-9a-f]{10}$`)
	reSensitiveQuotedKV = regexp.MustCompile(`(?i)(["']?(?:[a-z0-9_.-]*(?:access[-_]?token|refresh[-_]?token|session[-_]?token|sessiontoken|id[-_]?token|csrf[-_]?token|auth[-_]?token|resolution[-_]?token|password|passwd|passphrase|secret[-_]?access[-_]?key|access[-_]?key[-_]?id|access[-_]?key|client[-_]?secret|secret|api[-_]?key|apikey|raw[-_]?key|key[-_]?hash|cf[-_]?clearance|clearance|csrf|private[-_]?key|x[-_]?forwarded[-_]?for|x[-_]?real[-_]?ip)|token)["']?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)
	reSensitiveKV       = regexp.MustCompile(`(?i)(["']?(?:[a-z0-9_.-]*(?:access[-_]?token|refresh[-_]?token|session[-_]?token|sessiontoken|id[-_]?token|csrf[-_]?token|auth[-_]?token|resolution[-_]?token|password|passwd|passphrase|secret[-_]?access[-_]?key|access[-_]?key[-_]?id|access[-_]?key|client[-_]?secret|secret|api[-_]?key|apikey|raw[-_]?key|key[-_]?hash|cf[-_]?clearance|clearance|csrf|private[-_]?key|x[-_]?forwarded[-_]?for|x[-_]?real[-_]?ip)|token)["']?\s*([:=])\s*)(["']?)(\[REDACTED\]|[^\s,;&}\]"']+)`)
	reSensitiveQueryKV  = regexp.MustCompile(`(?i)([?&](?:access[-_]?token|refresh[-_]?token|session[-_]?token|id[-_]?token|auth[-_]?token|resolution[-_]?token|authorization|cookie|cf[-_]?clearance|clearance|token|api[-_]?key|apikey|access[-_]?key[-_]?id|access[-_]?key|raw[-_]?key|key[-_]?hash|client[-_]?secret|password|passphrase|proxy)=)(?:\[REDACTED\]|[^&#\s]*)`)
)

func replaceQuotedValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) < 3 || len(sub[2]) == 0 {
			return redactedPlaceholder
		}
		quote := sub[2][:1]
		return sub[1] + quote + redactedPlaceholder + quote
	})
}

// mayNeedOpsSanitize 以 O(n) 单次扫描判断是否可能命中 SanitizeText 的 16 条正则，
// 100% 覆盖全部必要触发特征（':'/'='、大小写不敏感 'bearer'/'basic'、'eyJ'、
// 'jm_live_'/'sk-'/'rt_'/'sess_'/'rtok_'），避免万级批次冻结时对纯邮箱/ID 做无谓正则扫描。
func mayNeedOpsSanitize(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ':', '=':
			return true
		case 'e':
			if i+2 < len(s) && s[i+1] == 'y' && s[i+2] == 'J' {
				return true
			}
		case 'j':
			if i+7 < len(s) && s[i:i+8] == "jm_live_" {
				return true
			}
		case 's':
			if i+2 < len(s) && s[i+1] == 'k' && s[i+2] == '-' {
				return true
			}
			if i+4 < len(s) && s[i:i+5] == "sess_" {
				return true
			}
		case 'r':
			if i+2 < len(s) && s[i+1] == 't' && s[i+2] == '_' {
				return true
			}
			if i+4 < len(s) && s[i:i+5] == "rtok_" {
				return true
			}
		case 'b', 'B':
			// Go RE2 (?i) 遵循 unicode.SimpleFold，ASCII 's' 会与 2 字节长 s '\u017f' 折叠，
			// 故 "basic" 的 UTF-8 匹配长度可能为 5 或 6 字节（如 "ba\u017fic"）。
			if i+5 < len(s) && (strings.EqualFold(s[i:i+6], "bearer") || strings.EqualFold(s[i:i+6], "basic")) {
				return true
			}
			if i+4 < len(s) && strings.EqualFold(s[i:i+5], "basic") {
				return true
			}
		}
	}
	return false
}

// SanitizeText 对任意文本执行严格敏感凭据脱敏并按字节上限安全截断（保留完整 UTF-8 字符）。
// 确保 JWT、Bearer/Basic、Authorization、Cookie、access_token、refresh_token、session_token、
// password、passphrase、代理 URL 用户密码（含密码内 @）以及 jm_live_/sk-/rt_/sess_/rtok_ 绝不进入持久化字段。
func SanitizeText(text string, maxBytes int) string {
	s := strings.ReplaceAll(text, "\x00", "")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if !mayNeedOpsSanitize(s) {
		if maxBytes > 0 {
			return truncateUTF8Bytes(s, maxBytes)
		}
		return s
	}

	s = reDataImageURL.ReplaceAllString(s, redactedBinaryPlaceholder)
	s = reJSONB64.ReplaceAllString(s, "${1}"+redactedBinaryPlaceholder+"${3}")
	s = reProxyUserinfo.ReplaceAllString(s, "${1}"+redactedPlaceholder+"@")
	s = reJovemageSession.ReplaceAllString(s, "${1}"+redactedPlaceholder)
	s = replaceQuotedValue(reQuotedCookie, s)
	s = reCookieHeader.ReplaceAllString(s, "${1}"+redactedPlaceholder)
	s = replaceQuotedValue(reQuotedAuthHeader, s)
	s = reAuthHeader.ReplaceAllString(s, "${1}"+redactedPlaceholder)
	s = reBearerOrBasic.ReplaceAllString(s, "${1} "+redactedPlaceholder)
	s = reJWT.ReplaceAllString(s, redactedPlaceholder)
	s = reJMLiveKey.ReplaceAllString(s, redactedPlaceholder)
	s = reOpenAIKey.ReplaceAllString(s, redactedPlaceholder)
	s = reRefreshPrefix.ReplaceAllString(s, redactedPlaceholder)
	s = reSensitiveQueryKV.ReplaceAllString(s, "${1}"+redactedPlaceholder)
	s = replaceQuotedValue(reSensitiveQuotedKV, s)
	s = reSensitiveKV.ReplaceAllStringFunc(s, func(match string) string {
		// 保留不透明账号标识 token:<10位小写十六进制>，避免误伤正常账号 ID 摘要展示。
		if reOpaqueAccountID.MatchString(match) {
			return match
		}
		sub := reSensitiveKV.FindStringSubmatch(match)
		if len(sub) < 5 {
			return redactedPlaceholder
		}
		return sub[1] + sub[3] + redactedPlaceholder + sub[3]
	})

	if maxBytes > 0 {
		s = truncateUTF8Bytes(s, maxBytes)
	}
	return s
}

// SanitizeMap 递归清理 map 中的敏感键与敏感文本，返回全新可安全序列化的 map。
func SanitizeMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{}
	}
	out, ok := sanitizeValue(m, false, 0).(map[string]any)
	if !ok || out == nil {
		return map[string]any{}
	}
	return out
}

// SanitizeDiff 递归清理字段差异对象：所有敏感字段值一律折叠为 {"changed": true}，
// 绝不保留敏感原值或前后对比；普通字段值仍会经过文本级脱敏（如剥离代理 URL 凭据）。
func SanitizeDiff(diff map[string]any) map[string]any {
	if len(diff) == 0 {
		return map[string]any{}
	}
	out, ok := sanitizeValue(diff, true, 0).(map[string]any)
	if !ok || out == nil {
		return map[string]any{}
	}
	return out
}

func sanitizeValue(val any, diffMode bool, depth int) any {
	if val == nil {
		return nil
	}
	if depth >= maxSanitizeDepth {
		return "[TRUNCATED]"
	}
	switch typed := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			cleanKey := truncateUTF8Runes(strings.TrimSpace(k), 128)
			if cleanKey == "" {
				continue
			}
			if isSensitiveFieldKey(cleanKey, v) {
				if diffMode {
					out[cleanKey] = map[string]any{"changed": true}
				} else {
					out[cleanKey] = redactedPlaceholder
				}
				continue
			}
			if isBinaryFieldKey(cleanKey) {
				if diffMode {
					out[cleanKey] = map[string]any{"changed": true}
				} else {
					out[cleanKey] = redactedBinaryPlaceholder
				}
				continue
			}
			out[cleanKey] = sanitizeValue(v, diffMode, depth+1)
		}
		return out
	case map[string]string:
		converted := make(map[string]any, len(typed))
		for k, v := range typed {
			converted[k] = v
		}
		return sanitizeValue(converted, diffMode, depth)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeValue(item, diffMode, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeValue(item, diffMode, depth+1)
		}
		return out
	case []byte:
		return redactedBinaryPlaceholder
	case []string:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = SanitizeText(item, 1024)
		}
		return out
	case string:
		return SanitizeText(typed, 2048)
	default:
		return typed
	}
}

func isSensitiveFieldKey(key string, val any) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	// 统一将连字符归并为下划线，覆盖 x-api-key / api-key / x-auth-token / set-cookie 等常见头与字段名。
	norm := strings.ReplaceAll(lower, "-", "_")
	// 仅报告存在性的布尔标记（如 has_passphrase / has_secret_access_key / has_refresh_token）本身不是秘密。
	if strings.HasPrefix(norm, "has_") {
		if _, isBool := val.(bool); isBool {
			return false
		}
	}
	switch norm {
	case "token", "access_token", "refresh_token", "session_token", "sessiontoken",
		"id_token", "csrf_token", "csrf", "cookie", "cookies", "authorization",
		"password", "passwd", "passphrase", "confirm_passphrase", "secret",
		"secret_access_key", "access_key", "access_key_id", "api_key", "apikey", "client_secret",
		"cf_clearance", "clearance", "private_key", "credentials", "credential",
		"bearer", "dx", "oai_sc", "resolution_token", "raw_key", "key_plaintext",
		"prompt", "prompts", "key_hash", "x_forwarded_for", "x_real_ip", "forwarded", "raw_headers":
		return true
	}
	sensitiveSubstrings := []string{
		"access_token", "refresh_token", "session_token", "sessiontoken", "id_token",
		"csrf_token", "auth_token", "resolution_token", "password", "passwd", "passphrase", "secret", "cookie",
		"authorization", "api_key", "apikey", "access_key", "raw_key", "key_hash", "clearance", "private_key", "bearer",
		"x_forwarded_for", "x_real_ip", "raw_headers",
	}
	for _, sub := range sensitiveSubstrings {
		if strings.Contains(norm, sub) {
			return true
		}
	}
	return strings.HasSuffix(norm, "_token") || strings.HasSuffix(norm, "_prompt")
}

func isBinaryFieldKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	return lower == "b64_json" || strings.Contains(lower, "base64")
}

func marshalSanitizedMap(m map[string]any) string {
	clean := SanitizeMap(m)
	if len(clean) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func marshalSanitizedDiff(m map[string]any) string {
	clean := SanitizeDiff(m)
	if len(clean) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return "{}"
	}
	return string(raw)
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

func truncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}
