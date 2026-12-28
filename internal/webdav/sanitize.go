package webdav

import (
	"encoding/base64"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	redactedPlaceholder     = "[REDACTED]"
	redactedURLPlaceholder  = "[REDACTED_URL]"
	redactedHostPlaceholder = "[REDACTED_HOST]"
	minBareSecretLen        = 3
	maxSanitizedErrorRunes  = 512
)

var protectedPlaceholders = []string{
	redactedURLPlaceholder,
	redactedHostPlaceholder,
	redactedPlaceholder,
}

var (
	reX509ValidFor  = regexp.MustCompile(`(?i)x509:\s+certificate\s+is\s+valid\s+for\s+[^"';)\r\n]+`)
	reURLUserinfo   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@"'<>]+@)`)
	reHTTPURL       = regexp.MustCompile(`(?i)https?://(?:\\.|[^\s"'<>\\])+`)
	reAuthScheme    = regexp.MustCompile(`(?i)\b(Basic|Bearer)\s+[A-Za-z0-9+/=._-]+`)
	reKVSecret      = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|authorization)\s*[:=]\s*(?:"(?:\\.|[^"\\])*"|'[^']*'|\[REDACTED\]|[^\s,;"']+)`)
	reLookupHost    = regexp.MustCompile(`(?i)\blookup\s+[^\s:;,'"]+`)
	reNetOpAddr     = regexp.MustCompile(`(?i)\b(dial|read|write)\s+(tcp[46]?|udp[46]?|ip[46]?)\s+(?:\[[0-9a-fA-F:]+(?:%[^\]]+)?\](?::\d+)?|[^\s:,'"]+(?::\d+)?)(?:->(?:\[[0-9a-fA-F:]+(?:%[^\]]+)?\](?::\d+)?|[^\s:,'"]+(?::\d+)?))?`)
	reBracketIPv6   = regexp.MustCompile(`\[(?:[0-9a-fA-F]{0,4}:){2,7}[0-9a-fA-F]{0,4}(?:%[A-Za-z0-9_.-]+)?\](?::\d+)?`)
	reIPv4AddrPort  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b`)
	reBareIPv6Token = regexp.MustCompile(`[0-9a-fA-F:]+(?:%[A-Za-z0-9_.-]+)?`)
)

// SanitizeError 彻底脱敏错误文本，确保不泄露 node.Password、node.Username、node.URL（含 host/path）、
// Basic Auth base64、x509 对端证书 SAN 域名列表与任意 URL userinfo，适用于日志、数据库与 HTTP 响应输出。
func SanitizeError(err error, node NodeConfig) string {
	if err == nil {
		return ""
	}
	return sanitizeString(err.Error(), node)
}

func sanitizeString(raw string, node NodeConfig) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	// 先将换行/控制字符替换为空格，防止日志注入。
	text = flattenControlChars(text)

	// 1. 先脱敏 x509 证书 SAN 域名列表、任意协议 URL 中的 userinfo 及整段 http(s) URL（支持 %q 内部转义引号）。
	text = reX509ValidFor.ReplaceAllString(text, "x509: certificate is valid for "+redactedHostPlaceholder)
	text = reURLUserinfo.ReplaceAllString(text, "${1}"+redactedPlaceholder+"@")
	text = reHTTPURL.ReplaceAllString(text, redactedURLPlaceholder)

	// 2. 抹除 Basic/Bearer 鉴权头、常见敏感键值对（支持 1-2 字符短密码）以及网络底层主机名与 IPv4/IPv6 地址。
	text = reAuthScheme.ReplaceAllString(text, "${1} "+redactedPlaceholder)
	text = reKVSecret.ReplaceAllString(text, "${1}="+redactedPlaceholder)
	text = stripNetworkAddresses(text)

	// 3. 单轮扫描替换节点显式敏感信息（长模式优先，且跳过已生成的 [REDACTED*] 占位符，绝不二次破坏占位符）。
	secrets := collectNodeSecrets(node)
	if len(secrets) > 0 {
		text = replaceOutsidePlaceholders(text, secrets)
	}

	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) > maxSanitizedErrorRunes {
		text = string(runes[:maxSanitizedErrorRunes]) + "..."
	}
	return text
}

type secretPattern struct {
	value           string
	replacement     string
	caseInsensitive bool
}

func collectNodeSecrets(node NodeConfig) []secretPattern {
	seen := make(map[string]struct{})
	var list []secretPattern
	add := func(val, repl string, ci bool) {
		if val == "" {
			return
		}
		key := val
		if ci {
			key = "ci:" + strings.ToLower(val)
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		list = append(list, secretPattern{
			value:           val,
			replacement:     repl,
			caseInsensitive: ci,
		})
	}

	addCredentialVariants := func(val string) {
		// W-2：仅对长度 >= 3 的独立用户名/密码执行裸子串全局替换；
		// 1–2 字符短凭据仅经 URL userinfo、Authorization: Basic 与 password=... KV 正则脱敏，
		// 防止单字符密码 'e'/'E' 破坏常规错误报文并反向暴露密码字符。
		if len(val) < minBareSecretLen {
			return
		}
		add(val, redactedPlaceholder, false)

		qe := url.QueryEscape(val)
		add(qe, redactedPlaceholder, false)
		add(lowerPercentHex(qe), redactedPlaceholder, false)

		pe := url.PathEscape(val)
		add(pe, redactedPlaceholder, false)
		add(lowerPercentHex(pe), redactedPlaceholder, false)

		// Go net/url UserPassword 编码变体与标准 RFC 3986 百分号编码（空格为 %20，':' 为 %3A/%3a）。
		ue := strings.TrimPrefix(url.UserPassword("", val).String(), ":")
		add(ue, redactedPlaceholder, false)
		add(lowerPercentHex(ue), redactedPlaceholder, false)
		add(rfc3986PercentEncode(val, true), redactedPlaceholder, false)
		add(rfc3986PercentEncode(val, false), redactedPlaceholder, false)

		// strconv.Quote 内部转义变体（覆盖含 '"' 或 '\' 的密码在 fmt %q 报错中的转义形态）。
		q1 := trimOuterQuotes(strconv.Quote(val))
		if len(q1) >= minBareSecretLen {
			add(q1, redactedPlaceholder, false)
		}
		q2 := trimOuterQuotes(strconv.Quote(q1))
		if len(q2) >= minBareSecretLen {
			add(q2, redactedPlaceholder, false)
		}
	}

	// Basic Auth base64（含标准填充与无填充变体）。
	if node.Username != "" || node.Password != "" {
		rawCred := node.Username + ":" + node.Password
		if len(rawCred) >= 4 || (node.Username != "" && node.Password != "") {
			add(rawCred, redactedPlaceholder, false)
			qCred := trimOuterQuotes(strconv.Quote(rawCred))
			add(qCred, redactedPlaceholder, false)
		}
		stdB64 := base64.StdEncoding.EncodeToString([]byte(rawCred))
		if len(stdB64) >= 4 {
			add(stdB64, redactedPlaceholder, false)
		}
		rawB64 := base64.RawStdEncoding.EncodeToString([]byte(rawCred))
		if len(rawB64) >= 4 {
			add(rawB64, redactedPlaceholder, false)
		}
	}

	// 密码与用户名（含原始值、RFC 3986 大小写 hex 编码及 %q 转义形式）。
	addCredentialVariants(node.Password)
	addCredentialVariants(node.Username)

	// 节点 URL 及其拆分出的 host、hostname、path、userinfo。
	rawURL := strings.TrimSpace(node.URL)
	if rawURL != "" {
		add(rawURL, redactedURLPlaceholder, true)
		add(strings.TrimRight(rawURL, "/"), redactedURLPlaceholder, true)
		if parsed, err := url.Parse(rawURL); err == nil && parsed != nil {
			add(parsed.String(), redactedURLPlaceholder, true)
			if parsed.User != nil {
				if ui := parsed.User.String(); len(ui) >= 4 {
					add(ui, redactedPlaceholder, false)
				}
				addCredentialVariants(parsed.User.Username())
				if p, ok := parsed.User.Password(); ok {
					addCredentialVariants(p)
				}
			}
			if parsed.Scheme != "" && parsed.Host != "" {
				origin := parsed.Scheme + "://" + parsed.Host
				add(origin, redactedURLPlaceholder, true)
				if parsed.Path != "" && parsed.Path != "/" {
					add(origin+parsed.Path, redactedURLPlaceholder, true)
					add(origin+strings.TrimRight(parsed.Path, "/"), redactedURLPlaceholder, true)
				}
			}
			if len(parsed.Host) >= minBareSecretLen {
				add(parsed.Host, redactedPlaceholder, true)
			}
			if hostOnly := parsed.Hostname(); len(hostOnly) >= minBareSecretLen {
				add(hostOnly, redactedPlaceholder, true)
			}
			if p := strings.TrimRight(parsed.Path, "/"); p != "" && p != "/" {
				add(p, redactedPlaceholder, false)
			}
			if ep := strings.TrimRight(parsed.EscapedPath(), "/"); ep != "" && ep != "/" {
				add(ep, redactedPlaceholder, false)
			}
		}
	}

	// 节点根目录（仅当带有明显路径前缀时抹除，避免误伤通用单词）。
	if rp := strings.TrimRight(strings.TrimSpace(node.RootPath), "/"); rp != "" && rp != "/" {
		if strings.HasPrefix(rp, "/") {
			add(rp, redactedPlaceholder, false)
		} else {
			add("/"+rp, redactedPlaceholder, false)
		}
	}

	// 按字节长度降序排列，确保长模式优先替换。
	sort.SliceStable(list, func(i, j int) bool {
		return len(list[i].value) > len(list[j].value)
	})
	return list
}

func trimOuterQuotes(quoted string) string {
	if len(quoted) >= 2 && quoted[0] == '"' && quoted[len(quoted)-1] == '"' {
		return quoted[1 : len(quoted)-1]
	}
	return quoted
}

// rfc3986PercentEncode 按 RFC 3986 Section 2.3 对非 unreserved 字节执行标准百分号编码（空格为 %20）。
func rfc3986PercentEncode(s string, upperHex bool) string {
	const upperDigits = "0123456789ABCDEF"
	const lowerDigits = "0123456789abcdef"
	digits := lowerDigits
	if upperHex {
		digits = upperDigits
	}
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(digits[c>>4])
			b.WriteByte(digits[c&0x0F])
		}
	}
	return b.String()
}

// lowerPercentHex 将字符串中所有 %XX 转义的十六进制字母转为小写（如 %3A -> %3a）。
func lowerPercentHex(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	buf := []byte(s)
	for i := 0; i+2 < len(buf); i++ {
		if buf[i] == '%' && isHexByte(buf[i+1]) && isHexByte(buf[i+2]) {
			if buf[i+1] >= 'A' && buf[i+1] <= 'F' {
				buf[i+1] += 'a' - 'A'
			}
			if buf[i+2] >= 'A' && buf[i+2] <= 'F' {
				buf[i+2] += 'a' - 'A'
			}
			i += 2
		}
	}
	return string(buf)
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// findNextPlaceholder 查找 text[from:] 中最近一个受保护占位符的起始绝对下标及长度；不存在时返回 (-1, 0)。
func findNextPlaceholder(text string, from int) (pos int, length int) {
	bestPos := -1
	bestLen := 0
	sub := text[from:]
	for _, ph := range protectedPlaceholders {
		if idx := strings.Index(sub, ph); idx >= 0 {
			absIdx := from + idx
			if bestPos < 0 || absIdx < bestPos || (absIdx == bestPos && len(ph) > bestLen) {
				bestPos = absIdx
				bestLen = len(ph)
			}
		}
	}
	return bestPos, bestLen
}

// replaceOutsidePlaceholders 执行单轮最长优先替换，原样跳过已存在的 [REDACTED] / [REDACTED_URL] / [REDACTED_HOST]，
// 且替换输出直接写入 Builder 不参与二次匹配，彻底防止密码包含 RED/ACT/URL 等字符时破坏占位符。
func replaceOutsidePlaceholders(text string, secrets []secretPattern) string {
	var out strings.Builder
	out.Grow(len(text))

	nextPHPos, nextPHLen := findNextPlaceholder(text, 0)
	for i := 0; i < len(text); {
		if nextPHPos >= 0 && i > nextPHPos {
			nextPHPos, nextPHLen = findNextPlaceholder(text, i)
		}
		if i == nextPHPos {
			out.WriteString(text[i : i+nextPHLen])
			i += nextPHLen
			nextPHPos, nextPHLen = findNextPlaceholder(text, i)
			continue
		}

		limit := len(text)
		if nextPHPos >= 0 && nextPHPos < limit {
			limit = nextPHPos
		}
		avail := limit - i

		matched := false
		for _, secret := range secrets {
			patLen := len(secret.value)
			if patLen == 0 || patLen > avail {
				continue
			}
			candidate := text[i : i+patLen]
			var hit bool
			if secret.caseInsensitive {
				hit = equalFoldASCII(candidate, secret.value)
			} else {
				hit = candidate == secret.value
			}
			if hit {
				out.WriteString(secret.replacement)
				i += patLen
				matched = true
				break
			}
		}
		if matched {
			continue
		}

		_, width := utf8.DecodeRuneInString(text[i:])
		if width <= 0 {
			width = 1
		}
		if nextPHPos >= 0 && i+width > nextPHPos {
			width = 1
		}
		out.WriteString(text[i : i+width])
		i += width
	}
	return out.String()
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func flattenControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stripNetworkAddresses 剥离 dial/read/write tcp/udp、lookup <host> 及错误文本中解析后的 IPv4/IPv6 地址，
// 防止将内网拓扑 IP 或 DNS 解析主机名写入日志、数据库与前端报错。
func stripNetworkAddresses(text string) string {
	text = reLookupHost.ReplaceAllString(text, "lookup "+redactedPlaceholder)
	text = reNetOpAddr.ReplaceAllString(text, "${1} ${2} "+redactedPlaceholder)
	text = reBracketIPv6.ReplaceAllString(text, redactedPlaceholder)
	text = reIPv4AddrPort.ReplaceAllStringFunc(text, func(match string) string {
		ipPart := match
		if idx := strings.LastIndexByte(match, ':'); idx > 0 {
			ipPart = match[:idx]
		}
		if ip := net.ParseIP(ipPart); ip != nil && ip.To4() != nil {
			return redactedPlaceholder
		}
		return match
	})
	text = reBareIPv6Token.ReplaceAllStringFunc(text, func(match string) string {
		if strings.Count(match, ":") < 2 {
			return match
		}
		candidate := match
		trailing := ""
		// 保留 Go 错误文案中紧贴 IPv6 末尾的冒号分隔符（例如 "fe80::1: no route"）。
		if strings.HasSuffix(candidate, ":") && !strings.HasSuffix(candidate, "::") {
			candidate = candidate[:len(candidate)-1]
			trailing = ":"
		}
		ipPart := candidate
		if zoneIdx := strings.IndexByte(ipPart, '%'); zoneIdx > 0 {
			ipPart = ipPart[:zoneIdx]
		}
		if ip := net.ParseIP(ipPart); ip != nil && ip.To4() == nil {
			return redactedPlaceholder + trailing
		}
		return match
	})
	return text
}
