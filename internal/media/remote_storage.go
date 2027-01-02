package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
)

const (
	// DefaultRemoteUploadTimeout 是 webdav 模式下同步尝试首次上传的默认超时上限。
	DefaultRemoteUploadTimeout = 10 * time.Second
	// DefaultRemoteReadTimeout 是按需从远端节点读取已核验原图的默认超时上限。
	DefaultRemoteReadTimeout = 30 * time.Second
	// DefaultRemoteMaxReadBytes 是从远端读取单张图片允许的默认字节上限（32 MiB）。
	DefaultRemoteMaxReadBytes int64 = 32 * 1024 * 1024

	remoteRedactedPlaceholder    = "[REDACTED]"
	remoteRedactedURLPlaceholder = "[REDACTED_URL]"
	maxSanitizedSyncErrorRunes   = 500
)

var (
	// ErrImageUnavailable 表示调用方有权访问该图库条目，但本地、私有暂存与绑定远端均无可读副本。
	ErrImageUnavailable = errors.New("media: image replica unavailable")
	// ErrRemoteNodeDisabled 表示目标 WebDAV 节点当前已禁用，已拦截且零出站请求。
	ErrRemoteNodeDisabled = errors.New("media: remote storage node is disabled")
	// ErrRemoteNodeNotFound 表示目标 WebDAV 节点在配置中不存在。
	ErrRemoteNodeNotFound = errors.New("media: remote storage node not found")
	// ErrRemoteNodeNotConfigured 表示需要远端写入（webdav/both）但未配置有效默认节点。
	ErrRemoteNodeNotConfigured = errors.New("media: default remote storage node is not configured")
	// ErrRemoteClientUnavailable 表示尚未装配远端存储客户端实现。
	ErrRemoteClientUnavailable = errors.New("media: remote storage client is unavailable")
	// ErrRemoteNotFound 表示远端存储对象不存在（404）。
	ErrRemoteNotFound = errors.New("media: remote object not found")
	// ErrRemoteIntegrityMismatch 表示远端对象字节长度或 SHA-256 核验不匹配。
	ErrRemoteIntegrityMismatch = errors.New("media: remote object integrity mismatch")
	// ErrRemoteObjectConflict 表示远端目标路径已存在不同内容对象，拒绝覆盖。
	ErrRemoteObjectConflict = errors.New("media: remote object conflict")
	// ErrNodeHasReferences 表示该 WebDAV 节点仍被图库条目或未完成补传任务引用，禁止删除或改写存储位置。
	ErrNodeHasReferences = errors.New("media: remote storage node still has active references")
)

// RemoteNode 描述单个受管远端存储节点配置，与 config.WebDAVNodeConfig 及 internal/webdav.NodeConfig 1:1 对齐。
type RemoteNode struct {
	ID       string
	Name     string
	URL      string
	RootPath string
	Username string
	Password string
	Enabled  bool
}

// RemoteNodeFromConfig 将 config.WebDAVNodeConfig 转换为解耦的 RemoteNode。
func RemoteNodeFromConfig(cfg config.WebDAVNodeConfig) RemoteNode {
	return RemoteNode{
		ID:       strings.TrimSpace(cfg.ID),
		Name:     strings.TrimSpace(cfg.Name),
		URL:      strings.TrimRight(strings.TrimSpace(cfg.URL), "/"),
		RootPath: strings.TrimSpace(cfg.RootPath),
		Username: strings.TrimSpace(cfg.Username),
		Password: cfg.Password,
		Enabled:  cfg.Enabled,
	}
}

// RemoteTestResult 表示只读连通性与根目录探测结果（Message 已严格脱敏）。
type RemoteTestResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	RootExists bool   `json:"root_exists"`
	LatencyMs  int64  `json:"latency_ms"`
	Message    string `json:"message,omitempty"`
}

// RemoteObjectInfo 表示远端对象的元信息（对齐 internal/webdav.ObjectInfo）。
type RemoteObjectInfo struct {
	Size         int64
	ETag         string
	ContentType  string
	LastModified time.Time
}

// RemoteVerifyResult 表示流式下载并计算 SHA-256 后的完整性核验结果（对齐 internal/webdav.VerifyResult）。
type RemoteVerifyResult struct {
	Matched        bool
	Exists         bool
	ActualSize     int64
	ActualSHA256   string
	MismatchReason string
}

// RemoteStorageClient 是解耦于具体 WebDAV 实现的远端对象存储端口（与 internal/webdav.Client 方法 1:1 对齐）。
// 业务层通过本接口与远端交互，严禁在 internal/media 内直接 import internal/webdav。
type RemoteStorageClient interface {
	TestConnection(ctx context.Context, node RemoteNode) (RemoteTestResult, error)
	Put(ctx context.Context, node RemoteNode, objectRel string, content []byte, contentType string) error
	Head(ctx context.Context, node RemoteNode, objectRel string) (RemoteObjectInfo, bool, error)
	Get(ctx context.Context, node RemoteNode, objectRel string, maxBytes int64) ([]byte, RemoteObjectInfo, error)
	VerifyIntegrity(ctx context.Context, node RemoteNode, objectRel string, expectedSize int64, expectedSHA256 string) (RemoteVerifyResult, error)
	Delete(ctx context.Context, node RemoteNode, objectRel string) (bool, error)
}

// ImageStorageConfigProvider 动态提供最新的强类型图片存储配置快照（支持后台热更新，含凭据仅限服务端内部使用）。
type ImageStorageConfigProvider func() config.ImageStorageConfig

const (
	minStandaloneCredentialLen = 3
)

var (
	reRemoteURLUserinfo       = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s?#"'><]+)@`)
	reRemoteHTTPURL           = regexp.MustCompile(`(?i)(?:https?|webdavs?|davs?)://[^\s"'<>]+`)
	reRemoteJovemageSession   = regexp.MustCompile(`(?i)(jovemage_session=)(?:\[REDACTED\]|[^\s;,'"}]+)`)
	reRemoteQuotedCookie      = regexp.MustCompile(`(?i)(["']?(?:set-)?cookies?["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reRemoteCookieHeader      = regexp.MustCompile(`(?i)(\b(?:set-)?cookies?\s*[:=]\s*)(?:\[REDACTED\]|[^\r\n"'}]+)`)
	reRemoteQuotedAuthHeader  = regexp.MustCompile(`(?i)(["']?[a-z0-9_.-]*authorization["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reRemoteAuthHeader        = regexp.MustCompile(`(?i)(\b[a-z0-9_.-]*authorization\s*[:=]\s*)(?:\[REDACTED\]|(?:(?:basic|bearer|digest|token|negotiate)\s+)?(?:\[REDACTED\]|[^\s,;"'}\]]+)+)`)
	reRemoteAuthScheme        = regexp.MustCompile(`(?i)\b(Basic|Bearer|Digest|Token)\s+(?:\[REDACTED\]|[^\s,;"'}\]]+)+`)
	reRemoteJWT               = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{3,}\.[A-Za-z0-9_-]{3,}\.[A-Za-z0-9_-]*`)
	reRemoteJMLiveKey         = regexp.MustCompile(`jm_live_[A-Za-z0-9_-]+`)
	reRemoteOpenAIKey         = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	reRemoteRefreshPrefix     = regexp.MustCompile(`\b(?:rt_|sess_|rtok_)[A-Za-z0-9._-]{3,}`)
	reRemoteQuotedKVSecret    = regexp.MustCompile(`(?i)(["']?[a-z0-9_.-]*(?:password|passwd|pwd|passphrase|secret[-_]?access[-_]?key|secret|token|api[-_]?key|apikey|access[-_]?key(?:[-_]?id)?|private[-_]?key|auth|authorization)["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	reRemoteKVSecret          = regexp.MustCompile(`(?i)(["']?[a-z0-9_.-]*(?:password|passwd|pwd|passphrase|secret[-_]?access[-_]?key|secret|token|api[-_]?key|apikey|access[-_]?key(?:[-_]?id)?|private[-_]?key|auth|authorization)["']?\s*[:=]\s*)(?:\[REDACTED\]|[^\s,;\"')\}\]]+)+`)
	reRemoteX509ValidForNot   = regexp.MustCompile(`(?i)(x509:\s+certificate is valid for\s+).+?(\s*,\s*not\s+)[^\s,;)"']+`)
	reRemoteX509ValidFor      = regexp.MustCompile(`(?i)(x509:\s+certificate is valid for\s+)[^:;)"']+`)
	reRemoteX509NotValidMatch = regexp.MustCompile(`(?i)(x509:\s+certificate is not valid for any names,\s+but wanted to match\s+)[^\s,;)"']+`)
	reRemoteX509CannotValid   = regexp.MustCompile(`(?i)(x509:\s+cannot validate certificate for\s+)[^\s,;)"']+`)
	reRemoteLookupHost        = regexp.MustCompile(`(?i)\blookup\s+[^\s:;,'"]+`)
	reRemoteNetOpAddr         = regexp.MustCompile(`(?i)\b(dial|read|write)\s+(tcp[46]?|udp[46]?|ip[46]?)\s+(?:\[[0-9a-fA-F:]+(?:%[^\]]+)?\](?::\d+)?|[^\s:,'"]+(?::\d+)?)(?:->(?:\[[0-9a-fA-F:]+(?:%[^\]]+)?\](?::\d+)?|[^\s:,'"]+(?::\d+)?))?`)
	reRemoteBracketIPv6       = regexp.MustCompile(`\[(?:[0-9a-fA-F]{0,4}:){2,7}[0-9a-fA-F]{0,4}(?:%[A-Za-z0-9_.-]+)?\](?::\d+)?`)
	reRemoteIPv4AddrPort      = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b`)
	reRemoteBareIPv6Token     = regexp.MustCompile(`[0-9a-fA-F:]+(?:%[A-Za-z0-9_.-]+)?`)
)

func replaceRemoteQuotedValue(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string {
		sub := re.FindStringSubmatch(match)
		if len(sub) < 3 || len(sub[2]) == 0 {
			return remoteRedactedPlaceholder
		}
		quote := sub[2][:1]
		return sub[1] + quote + remoteRedactedPlaceholder + quote
	})
}

// SanitizeRemoteError 彻底脱敏远端错误文本，剥离节点密码、用户名、Basic Auth Base64、
// 节点 URL/Host/路径、x509 SAN 域名列表、底层网络 IP/主机、Cookie/Session/JWT/API Key、
// 任意 URL userinfo（含密码内 @）及 http(s)/webdav(s)/dav(s) URL，
// 并对 1-2 字符短凭据设置门槛、采用单轮占位符保护替换防止破坏 [REDACTED] / [REDACTED_URL]。
func SanitizeRemoteError(err error, node RemoteNode) string {
	if err == nil {
		return ""
	}
	return sanitizeRemoteErrorString(err.Error(), node)
}

func sanitizeRemoteErrorString(raw string, node RemoteNode) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	// 先替换除 \r/\n 外的控制字符，待整行 Cookie/Set-Cookie 头脱敏后再展平换行，避免多行错误吞掉后续诊断信息。
	var preFlat strings.Builder
	preFlat.Grow(len(text))
	for _, r := range text {
		if (r < 0x20 && r != '\r' && r != '\n') || r == 0x7f {
			preFlat.WriteByte(' ')
		} else {
			preFlat.WriteRune(r)
		}
	}
	text = preFlat.String()

	// 1. 先抹除任意协议 URL userinfo（支持密码内含 @）与 http(s)/webdav(s)/dav(s) URL。
	text = reRemoteURLUserinfo.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder+"@")
	text = reRemoteHTTPURL.ReplaceAllString(text, remoteRedactedURLPlaceholder)

	// 2. 抹除 Cookie / Set-Cookie（含引号与整行形态）与 jovemage_session=，随后展平换行符。
	text = reRemoteJovemageSession.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)
	text = replaceRemoteQuotedValue(reRemoteQuotedCookie, text)
	text = reRemoteCookieHeader.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " ")

	// 3. 单轮安全替换节点凭据（含 RFC 3986 %20/%3A 大小写不敏感与引号转义变体）及主机路径，
	//    遇到已生成的 [REDACTED] / [REDACTED_URL] 原子跳过绝不破坏。
	secrets := collectRemoteNodeSecrets(node)
	if len(secrets) > 0 {
		text = replaceRemoteSecretsSinglePass(text, secrets)
	}

	// 4. 剥离 x509 证书 SAN 域名列表、底层网络 IP/主机、Auth 头/方案、独立令牌前缀及带前缀敏感 KV 对。
	text = stripRemoteX509AndNetworkDetails(text)
	text = replaceRemoteQuotedValue(reRemoteQuotedAuthHeader, text)
	text = reRemoteAuthHeader.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)
	text = reRemoteAuthScheme.ReplaceAllString(text, "${1} "+remoteRedactedPlaceholder)
	text = reRemoteJWT.ReplaceAllString(text, remoteRedactedPlaceholder)
	text = reRemoteJMLiveKey.ReplaceAllString(text, remoteRedactedPlaceholder)
	text = reRemoteOpenAIKey.ReplaceAllString(text, remoteRedactedPlaceholder)
	text = reRemoteRefreshPrefix.ReplaceAllString(text, remoteRedactedPlaceholder)
	text = replaceRemoteQuotedValue(reRemoteQuotedKVSecret, text)
	text = reRemoteKVSecret.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)

	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) > maxSanitizedSyncErrorRunes {
		text = string(runes[:maxSanitizedSyncErrorRunes]) + "..."
	}
	return text
}

type remoteSecretPattern struct {
	value           string
	replacement     string
	caseInsensitive bool
	percentHexCI    bool
}

func collectRemoteNodeSecrets(node RemoteNode) []remoteSecretPattern {
	seen := make(map[string]struct{})
	var list []remoteSecretPattern
	add := func(val, repl string, ci, pctHexCI bool) {
		if val == "" {
			return
		}
		key := val
		if ci {
			key = "ci:" + strings.ToLower(val)
		} else if pctHexCI {
			key = "pct:" + normalizePercentHexLower(val)
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		list = append(list, remoteSecretPattern{
			value:           val,
			replacement:     repl,
			caseInsensitive: ci,
			percentHexCI:    pctHexCI,
		})
	}

	addStandaloneCred := func(val string) {
		if len(val) < minStandaloneCredentialLen {
			return
		}
		add(val, remoteRedactedPlaceholder, false, false)
		if qe := url.QueryEscape(val); len(qe) >= minStandaloneCredentialLen {
			add(qe, remoteRedactedPlaceholder, false, strings.IndexByte(qe, '%') >= 0)
		}
		if pe := url.PathEscape(val); len(pe) >= minStandaloneCredentialLen {
			add(pe, remoteRedactedPlaceholder, false, strings.IndexByte(pe, '%') >= 0)
		}
		if rfc := rfc3986EscapeAll(val); len(rfc) >= minStandaloneCredentialLen {
			add(rfc, remoteRedactedPlaceholder, false, strings.IndexByte(rfc, '%') >= 0)
		}
		if q := strconv.Quote(val); len(q) >= 2 {
			if inner := q[1 : len(q)-1]; len(inner) >= minStandaloneCredentialLen {
				add(inner, remoteRedactedPlaceholder, false, false)
			}
		}
		if jb, err := json.Marshal(val); err == nil && len(jb) >= 2 {
			if inner := string(jb[1 : len(jb)-1]); len(inner) >= minStandaloneCredentialLen {
				add(inner, remoteRedactedPlaceholder, false, false)
			}
		}
		sq := strings.ReplaceAll(strings.ReplaceAll(val, `\`, `\\`), `'`, `\'`)
		if len(sq) >= minStandaloneCredentialLen {
			add(sq, remoteRedactedPlaceholder, false, false)
		}
	}

	if node.Username != "" || node.Password != "" {
		rawCred := node.Username + ":" + node.Password
		if node.Username != "" && node.Password != "" && len(rawCred) >= minStandaloneCredentialLen {
			add(rawCred, remoteRedactedPlaceholder, false, false)
			escapedCred := rfc3986EscapeAll(node.Username) + ":" + rfc3986EscapeAll(node.Password)
			add(escapedCred, remoteRedactedPlaceholder, false, strings.IndexByte(escapedCred, '%') >= 0)
		}
		if stdB64 := base64.StdEncoding.EncodeToString([]byte(rawCred)); len(stdB64) >= minStandaloneCredentialLen {
			add(stdB64, remoteRedactedPlaceholder, false, false)
		}
		if rawB64 := base64.RawStdEncoding.EncodeToString([]byte(rawCred)); len(rawB64) >= minStandaloneCredentialLen {
			add(rawB64, remoteRedactedPlaceholder, false, false)
		}
	}
	addStandaloneCred(node.Password)
	addStandaloneCred(node.Username)

	rawURL := strings.TrimSpace(node.URL)
	if rawURL != "" {
		add(rawURL, remoteRedactedURLPlaceholder, true, false)
		add(strings.TrimRight(rawURL, "/"), remoteRedactedURLPlaceholder, true, false)
		if parsed, err := url.Parse(rawURL); err == nil && parsed != nil {
			add(parsed.String(), remoteRedactedURLPlaceholder, true, false)
			if parsed.User != nil {
				if uStr := parsed.User.String(); len(uStr) >= minStandaloneCredentialLen && strings.IndexByte(uStr, ':') >= 0 {
					add(uStr, remoteRedactedPlaceholder, false, strings.IndexByte(uStr, '%') >= 0)
				}
				addStandaloneCred(parsed.User.Username())
				if p, ok := parsed.User.Password(); ok {
					addStandaloneCred(p)
				}
			}
			if parsed.Scheme != "" && parsed.Host != "" {
				origin := parsed.Scheme + "://" + parsed.Host
				add(origin, remoteRedactedURLPlaceholder, true, false)
				if parsed.Path != "" && parsed.Path != "/" {
					add(origin+parsed.Path, remoteRedactedURLPlaceholder, true, false)
					add(origin+strings.TrimRight(parsed.Path, "/"), remoteRedactedURLPlaceholder, true, false)
				}
			}
			if parsed.Host != "" && (len(parsed.Host) >= minStandaloneCredentialLen || strings.ContainsAny(parsed.Host, ".:")) {
				add(parsed.Host, remoteRedactedPlaceholder, true, false)
			}
			if h := parsed.Hostname(); h != "" && (len(h) >= minStandaloneCredentialLen || strings.IndexByte(h, '.') >= 0) {
				add(h, remoteRedactedPlaceholder, true, false)
			}
			if p := strings.TrimRight(parsed.Path, "/"); p != "" && p != "/" && len(p) >= 2 {
				add(p, remoteRedactedPlaceholder, false, false)
			}
			if ep := strings.TrimRight(parsed.EscapedPath(), "/"); ep != "" && ep != "/" && len(ep) >= 2 {
				add(ep, remoteRedactedPlaceholder, false, strings.IndexByte(ep, '%') >= 0)
			}
		}
	}
	if rp := strings.TrimRight(strings.TrimSpace(node.RootPath), "/"); rp != "" && rp != "/" {
		if !strings.HasPrefix(rp, "/") {
			rp = "/" + rp
		}
		if len(rp) >= 2 {
			add(rp, remoteRedactedPlaceholder, false, false)
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		return len(list[i].value) > len(list[j].value)
	})
	return list
}

func replaceRemoteSecretsSinglePass(text string, secrets []remoteSecretPattern) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], remoteRedactedURLPlaceholder) {
			b.WriteString(remoteRedactedURLPlaceholder)
			i += len(remoteRedactedURLPlaceholder)
			continue
		}
		if strings.HasPrefix(text[i:], remoteRedactedPlaceholder) {
			b.WriteString(remoteRedactedPlaceholder)
			i += len(remoteRedactedPlaceholder)
			continue
		}
		matched := false
		for _, s := range secrets {
			if matchRemoteSecretAt(text, i, s) {
				b.WriteString(s.replacement)
				i += len(s.value)
				matched = true
				break
			}
		}
		if !matched {
			b.WriteByte(text[i])
			i++
		}
	}
	return b.String()
}

func matchRemoteSecretAt(text string, pos int, s remoteSecretPattern) bool {
	n := len(s.value)
	if n == 0 || pos+n > len(text) {
		return false
	}
	if !s.caseInsensitive && !s.percentHexCI {
		return text[pos:pos+n] == s.value
	}
	if s.caseInsensitive {
		for j := 0; j < n; j++ {
			if asciiLowerByte(text[pos+j]) != asciiLowerByte(s.value[j]) {
				return false
			}
		}
		return true
	}
	for j := 0; j < n; {
		if s.value[j] == '%' && j+2 < n && isASCIIHexByte(s.value[j+1]) && isASCIIHexByte(s.value[j+2]) {
			if text[pos+j] != '%' ||
				asciiLowerByte(text[pos+j+1]) != asciiLowerByte(s.value[j+1]) ||
				asciiLowerByte(text[pos+j+2]) != asciiLowerByte(s.value[j+2]) {
				return false
			}
			j += 3
			continue
		}
		if text[pos+j] != s.value[j] {
			return false
		}
		j++
	}
	return true
}

func rfc3986EscapeAll(raw string) string {
	const upperHex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0f])
		}
	}
	return b.String()
}

func normalizePercentHexLower(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	buf := []byte(s)
	for i := 0; i+2 < len(buf); i++ {
		if buf[i] == '%' && isASCIIHexByte(buf[i+1]) && isASCIIHexByte(buf[i+2]) {
			buf[i+1] = asciiLowerByte(buf[i+1])
			buf[i+2] = asciiLowerByte(buf[i+2])
			i += 2
		}
	}
	return string(buf)
}

func asciiLowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func isASCIIHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func stripRemoteX509AndNetworkDetails(text string) string {
	text = reRemoteX509ValidForNot.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder+"${2}"+remoteRedactedPlaceholder)
	text = reRemoteX509ValidFor.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)
	text = reRemoteX509NotValidMatch.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)
	text = reRemoteX509CannotValid.ReplaceAllString(text, "${1}"+remoteRedactedPlaceholder)

	text = reRemoteLookupHost.ReplaceAllString(text, "lookup "+remoteRedactedPlaceholder)
	text = reRemoteNetOpAddr.ReplaceAllString(text, "${1} ${2} "+remoteRedactedPlaceholder)
	text = reRemoteBracketIPv6.ReplaceAllString(text, remoteRedactedPlaceholder)
	text = reRemoteIPv4AddrPort.ReplaceAllStringFunc(text, func(match string) string {
		ipPart := match
		if idx := strings.LastIndexByte(match, ':'); idx > 0 {
			ipPart = match[:idx]
		}
		if ip := net.ParseIP(ipPart); ip != nil && ip.To4() != nil {
			return remoteRedactedPlaceholder
		}
		return match
	})
	text = reRemoteBareIPv6Token.ReplaceAllStringFunc(text, func(match string) string {
		if strings.Count(match, ":") < 2 {
			return match
		}
		candidate := match
		trailing := ""
		if strings.HasSuffix(candidate, ":") && !strings.HasSuffix(candidate, "::") {
			candidate = candidate[:len(candidate)-1]
			trailing = ":"
		}
		ipPart := candidate
		if zoneIdx := strings.IndexByte(ipPart, '%'); zoneIdx > 0 {
			ipPart = ipPart[:zoneIdx]
		}
		if ip := net.ParseIP(ipPart); ip != nil && ip.To4() == nil {
			return remoteRedactedPlaceholder + trailing
		}
		return match
	})
	return text
}

// detectImageContentType 优先基于魔数识别图像 MIME，其次根据扩展名兜底。
func detectImageContentType(rel string, payload []byte) string {
	if len(payload) >= 8 && string(payload[:8]) == "\x89PNG\r\n\x1a\n" {
		return "image/png"
	}
	if len(payload) >= 3 && payload[0] == 0xff && payload[1] == 0xd8 && payload[2] == 0xff {
		return "image/jpeg"
	}
	if len(payload) >= 6 && (string(payload[:6]) == "GIF87a" || string(payload[:6]) == "GIF89a") {
		return "image/gif"
	}
	if len(payload) >= 12 && string(payload[:4]) == "RIFF" && string(payload[8:12]) == "WEBP" {
		return "image/webp"
	}
	if len(payload) >= 2 && payload[0] == 'B' && payload[1] == 'M' {
		return "image/bmp"
	}
	switch strings.ToLower(path.Ext(strings.TrimSpace(rel))) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	default:
		return "application/octet-stream"
	}
}
