package proxy

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var proxyCredentialPattern = regexp.MustCompile(`(?i)((?:https?|socks5h?|socks)://)([^/\s/@:]+):([^/\s/@]+)@`)

// NormalizeProxyURL 对齐 Python normalize_proxy_url：
// socks/socks5 升级为 socks5h（远端 DNS）；host:port 与 host:port:user:pass 补成 http URL。
func NormalizeProxyURL(raw string) string {
	candidate := strings.TrimSpace(raw)
	if candidate == "" {
		return ""
	}
	if !strings.Contains(candidate, "://") {
		candidate = colonProxyToURL(candidate)
	}
	lowered := strings.ToLower(candidate)
	switch {
	case strings.HasPrefix(lowered, "socks://"):
		return "socks5h://" + candidate[len("socks://"):]
	case strings.HasPrefix(lowered, "socks5://"):
		return "socks5h://" + candidate[len("socks5://"):]
	default:
		return candidate
	}
}

func colonProxyToURL(raw string) string {
	parts := strings.SplitN(raw, ":", 4)
	if len(parts) == 4 {
		if _, err := strconv.Atoi(parts[1]); err == nil {
			user := url.UserPassword(parts[2], parts[3])
			return "http://" + user.String() + "@" + parts[0] + ":" + parts[1]
		}
	}
	if len(parts) == 2 {
		if _, err := strconv.Atoi(parts[1]); err == nil {
			return "http://" + raw
		}
	}
	return raw
}

// MaskProxyURL 去掉 user:password，公共投影禁止带回明文密码。
func MaskProxyURL(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	return proxyCredentialPattern.ReplaceAllString(NormalizeProxyURL(text), "${1}[REDACTED]@")
}

// MaskProxyCredentials 仅在字符串含代理 URL userinfo 时屏蔽凭据，不做 scheme 归一化。
// 与 MaskProxyURL 不同，本函数用于存储/配置投影的安全兜底：无凭据的字符串保持原样，
// 避免把 host:port 误改写成带 scheme 的 URL，也避免污染非敏感字段。
func MaskProxyCredentials(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	if masked := proxyCredentialPattern.ReplaceAllString(text, "${1}[REDACTED]@"); masked != text {
		return masked
	}
	if strings.Contains(text, "://") {
		return text
	}
	if normalized := colonProxyToURL(text); normalized != text {
		if masked := proxyCredentialPattern.ReplaceAllString(normalized, "${1}[REDACTED]@"); masked != normalized {
			return masked
		}
	}
	return text
}

func EgressKeyForProxy(raw string) string {
	normalized := NormalizeProxyURL(strings.TrimSpace(raw))
	if normalized == "" {
		return SourceDirect
	}
	return "proxy:" + normalized
}

func maskEgressKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return SourceDirect
	}
	if strings.HasPrefix(key, "proxy:") {
		return "proxy:" + MaskProxyURL(strings.TrimPrefix(key, "proxy:"))
	}
	return key
}

func clean(value string) string {
	return strings.TrimSpace(value)
}

func slugID(value string) string {
	raw := strings.ToLower(strings.TrimSpace(value))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || unicode.IsSpace(r):
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

func maskReference(ref string) string {
	raw := strings.TrimSpace(ref)
	lower := strings.ToLower(raw)
	if raw == "" || lower == SourceDirect || lower == "global" || strings.HasPrefix(lower, "group:") || strings.HasPrefix(lower, "profile:") {
		return raw
	}
	return MaskProxyURL(raw)
}
