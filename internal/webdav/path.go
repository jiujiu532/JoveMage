package webdav

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"
)

// NormalizeObjectPath 校验并规范拼接 rootPath 与 objectRel，确保结果绝对落在 rootPath 内。
// 拒绝空路径、"."、".."、反斜杠、控制字符、查询串/片段注入（?/#）及编码斜杠/空字节（%2f/%5c/%00 等）。
func NormalizeObjectPath(rootPath, objectRel string) (string, error) {
	normRoot, err := normalizeRootPath(rootPath)
	if err != nil {
		return "", err
	}
	relSegs, err := parseObjectRelSegments(objectRel)
	if err != nil {
		return "", err
	}
	relJoined := strings.Join(relSegs, "/")
	var full string
	if normRoot == "/" {
		full = "/" + relJoined
	} else {
		full = normRoot + "/" + relJoined
	}
	cleaned := path.Clean(full)
	if cleaned != full {
		return "", fmt.Errorf("%w: non-canonical object path", ErrInvalidObjectPath)
	}
	if normRoot == "/" {
		if !strings.HasPrefix(cleaned, "/") || len(cleaned) <= 1 {
			return "", fmt.Errorf("%w: object escapes root", ErrInvalidObjectPath)
		}
	} else {
		if !strings.HasPrefix(cleaned, normRoot+"/") {
			return "", fmt.Errorf("%w: object escapes root path", ErrInvalidObjectPath)
		}
	}
	return cleaned, nil
}

// BuildObjectURL 规范拼接 node.URL、node.RootPath 与 objectRel，返回安全编码后的目标对象 URL。
func BuildObjectURL(node NodeConfig, objectRel string) (string, error) {
	baseURL, basePath, normRoot, err := validateNodeConfig(node)
	if err != nil {
		return "", err
	}
	objPath, err := NormalizeObjectPath(normRoot, objectRel)
	if err != nil {
		return "", err
	}
	combined := basePath + objPath
	expectedPrefix := basePath + "/"
	if normRoot != "/" {
		expectedPrefix = basePath + normRoot + "/"
	}
	if !strings.HasPrefix(combined, expectedPrefix) {
		return "", fmt.Errorf("%w: target URL escapes root path", ErrInvalidObjectPath)
	}
	out := url.URL{
		Scheme: baseURL.Scheme,
		Host:   baseURL.Host,
		Path:   combined,
	}
	return out.String(), nil
}

// validateNodeConfig 校验节点基础 URL 与 RootPath，返回规范化后的基础 URL、基础路径与规范 RootPath。
func validateNodeConfig(node NodeConfig) (*url.URL, string, string, error) {
	rawURL := strings.TrimSpace(node.URL)
	if rawURL == "" {
		return nil, "", "", fmt.Errorf("%w: empty node URL", ErrInvalidNodeConfig)
	}
	if !utf8.ValidString(rawURL) || containsControlOrBackslash(rawURL) {
		return nil, "", "", fmt.Errorf("%w: node URL contains illegal characters", ErrInvalidNodeConfig)
	}
	if strings.ContainsAny(rawURL, "?#") {
		return nil, "", "", fmt.Errorf("%w: node URL must not contain query or fragment", ErrInvalidNodeConfig)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: malformed node URL", ErrInvalidNodeConfig)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, "", "", fmt.Errorf("%w: unsupported URL scheme", ErrInvalidNodeConfig)
	}
	if strings.TrimSpace(parsed.Host) == "" || strings.TrimSpace(parsed.Hostname()) == "" {
		return nil, "", "", fmt.Errorf("%w: missing host in node URL", ErrInvalidNodeConfig)
	}
	if parsed.User != nil {
		return nil, "", "", fmt.Errorf("%w: node URL must not embed credentials", ErrInvalidNodeConfig)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, "", "", fmt.Errorf("%w: node URL must not contain query or fragment", ErrInvalidNodeConfig)
	}
	rawPathCheck := parsed.RawPath
	if rawPathCheck == "" {
		rawPathCheck = parsed.Path
	}
	if rawPathCheck != "" && hasForbiddenEncodedChars(rawPathCheck) {
		return nil, "", "", fmt.Errorf("%w: node URL path contains forbidden escape sequences", ErrInvalidNodeConfig)
	}
	basePath, err := normalizeBaseURLPath(parsed.Path)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: invalid base URL path", ErrInvalidNodeConfig)
	}
	normRoot, err := normalizeRootPath(node.RootPath)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: invalid root path", ErrInvalidNodeConfig)
	}
	cleanBase := &url.URL{
		Scheme: scheme,
		Host:   parsed.Host,
		Path:   basePath,
	}
	return cleanBase, basePath, normRoot, nil
}

// normalizeBaseURLPath 校验并规范化 node.URL 自身的路径前缀（返回 "" 或 "/a/b"，不含尾部斜杠）。
func normalizeBaseURLPath(p string) (string, error) {
	if p == "" || p == "/" {
		return "", nil
	}
	if !utf8.ValidString(p) || containsControlOrBackslash(p) || strings.ContainsAny(p, "?#") || hasForbiddenEncodedChars(p) {
		return "", ErrInvalidNodeConfig
	}
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return "", nil
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if err := validatePathSegment(seg); err != nil {
			return "", ErrInvalidNodeConfig
		}
	}
	return "/" + strings.Join(segs, "/"), nil
}

// normalizeRootPath 校验并规范化节点根目录，返回 "/" 或 "/a/b"（无尾随斜杠）。
func normalizeRootPath(rootPath string) (string, error) {
	if rootPath == "" {
		return "/", nil
	}
	if !utf8.ValidString(rootPath) || containsControlOrBackslash(rootPath) {
		return "", fmt.Errorf("%w: root path contains illegal characters", ErrInvalidObjectPath)
	}
	if strings.ContainsAny(rootPath, "?#") || hasForbiddenEncodedChars(rootPath) {
		return "", fmt.Errorf("%w: root path contains forbidden sequences", ErrInvalidObjectPath)
	}
	trimmedSpace := strings.TrimSpace(rootPath)
	if trimmedSpace == "" {
		return "/", nil
	}
	if trimmedSpace != rootPath {
		return "", fmt.Errorf("%w: root path has leading or trailing whitespace", ErrInvalidObjectPath)
	}
	if strings.Contains(rootPath, "//") {
		return "", fmt.Errorf("%w: root path contains empty segment", ErrInvalidObjectPath)
	}
	trimmed := strings.Trim(rootPath, "/")
	if trimmed == "" {
		return "/", nil
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if err := validatePathSegment(seg); err != nil {
			return "", err
		}
	}
	return "/" + strings.Join(segs, "/"), nil
}

// parseObjectRelSegments 校验对象相对路径并返回合法段切片（不允许空路径或目录尾随斜杠）。
func parseObjectRelSegments(objectRel string) ([]string, error) {
	if objectRel == "" || strings.TrimSpace(objectRel) == "" {
		return nil, fmt.Errorf("%w: empty object path", ErrInvalidObjectPath)
	}
	if !utf8.ValidString(objectRel) || containsControlOrBackslash(objectRel) {
		return nil, fmt.Errorf("%w: object path contains illegal characters", ErrInvalidObjectPath)
	}
	if strings.ContainsAny(objectRel, "?#") || hasForbiddenEncodedChars(objectRel) {
		return nil, fmt.Errorf("%w: object path contains forbidden characters or escapes", ErrInvalidObjectPath)
	}
	if strings.HasPrefix(objectRel, "//") || strings.HasSuffix(objectRel, "/") {
		return nil, fmt.Errorf("%w: object path must reference a file", ErrInvalidObjectPath)
	}
	trimmed := strings.TrimPrefix(objectRel, "/")
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty object path", ErrInvalidObjectPath)
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if err := validatePathSegment(seg); err != nil {
			return nil, err
		}
	}
	return segs, nil
}

// parseRelDirSegments 校验目录相对路径并返回合法段切片（允许空串或 "/" 表示节点根目录本身）。
func parseRelDirSegments(relDir string) ([]string, error) {
	if relDir == "" {
		return nil, nil
	}
	if !utf8.ValidString(relDir) || containsControlOrBackslash(relDir) {
		return nil, fmt.Errorf("%w: directory path contains illegal characters", ErrInvalidObjectPath)
	}
	if strings.ContainsAny(relDir, "?#") || hasForbiddenEncodedChars(relDir) {
		return nil, fmt.Errorf("%w: directory path contains forbidden characters or escapes", ErrInvalidObjectPath)
	}
	if strings.TrimSpace(relDir) == "" {
		return nil, fmt.Errorf("%w: directory path is whitespace only", ErrInvalidObjectPath)
	}
	if strings.Contains(relDir, "//") {
		return nil, fmt.Errorf("%w: directory path contains empty segment", ErrInvalidObjectPath)
	}
	trimmed := strings.Trim(relDir, "/")
	if trimmed == "" {
		return nil, nil
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		if err := validatePathSegment(seg); err != nil {
			return nil, err
		}
	}
	return segs, nil
}

// validatePathSegment 校验单个路径段，阻止空段、"."、".." 以及一/二次 URL 编码后的穿越与分隔符。
func validatePathSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: invalid path segment", ErrInvalidObjectPath)
	}
	if containsControlOrBackslash(seg) || strings.ContainsAny(seg, "/?#") || hasForbiddenEncodedChars(seg) {
		return fmt.Errorf("%w: forbidden character in path segment", ErrInvalidObjectPath)
	}
	// 最多展开两轮 percent-decoding，拦截 %2e%2e、.%2e、%252f、%252e%252e 等混淆穿越。
	cur := seg
	for i := 0; i < 2; i++ {
		decoded, err := url.PathUnescape(cur)
		if err != nil {
			// 存在非法百分号编码，拒绝以避免歧义解析。
			return fmt.Errorf("%w: malformed percent-encoding in path segment", ErrInvalidObjectPath)
		}
		if decoded == "." || decoded == ".." || containsControlOrBackslash(decoded) || strings.ContainsAny(decoded, "/?#") || hasForbiddenEncodedChars(decoded) {
			return fmt.Errorf("%w: encoded traversal or separator in path segment", ErrInvalidObjectPath)
		}
		if decoded == cur {
			break
		}
		cur = decoded
	}
	return nil
}

func containsControlOrBackslash(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	return false
}

func hasForbiddenEncodedChars(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "%2f") ||
		strings.Contains(lower, "%5c") ||
		strings.Contains(lower, "%00") ||
		strings.Contains(lower, "%3f") ||
		strings.Contains(lower, "%23")
}

func splitCleanSegments(normPath string) []string {
	trimmed := strings.Trim(normPath, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

// buildDirURL 生成以 "/" 结尾的 WebDAV 目录 URL，避免服务端因缺少尾斜杠返回 301 重定向。
func buildDirURL(baseURL *url.URL, basePath, dirPath string) string {
	combined := basePath
	if dirPath != "" && dirPath != "/" {
		combined += dirPath
	}
	if !strings.HasSuffix(combined, "/") {
		combined += "/"
	}
	out := url.URL{
		Scheme: baseURL.Scheme,
		Host:   baseURL.Host,
		Path:   combined,
	}
	return out.String()
}

// sameOriginURL 严格比较两个 URL 的 scheme、hostname 与有效端口是否完全同源。
func sameOriginURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	schemeA := strings.ToLower(strings.TrimSpace(a.Scheme))
	schemeB := strings.ToLower(strings.TrimSpace(b.Scheme))
	if schemeA == "" || schemeA != schemeB {
		return false
	}
	hostA := strings.ToLower(strings.TrimSpace(a.Hostname()))
	hostB := strings.ToLower(strings.TrimSpace(b.Hostname()))
	if hostA == "" || hostA != hostB {
		return false
	}
	return effectivePort(schemeA, a.Port()) == effectivePort(schemeB, b.Port())
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}
