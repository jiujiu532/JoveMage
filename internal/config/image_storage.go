package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/proxy"
)

const (
	// ImageStorageModeLocal 表示新生成图片仅保存在本地数据目录。
	ImageStorageModeLocal = "local"
	// ImageStorageModeWebDAV 表示新生成图片主存 WebDAV，上传失败时本地私有暂存并后台补传。
	ImageStorageModeWebDAV = "webdav"
	// ImageStorageModeBoth 表示新生成图片先落本地正式副本并立即交付，同时异步补传至 WebDAV。
	ImageStorageModeBoth = "both"

	// DefaultWebDAVNodeID 是兼容单组 WebDAV 配置升级为多节点时的默认稳定节点标识。
	DefaultWebDAVNodeID = "default"
	// DefaultWebDAVRootPath 是受管 WebDAV 图片存储的默认根目录（相对节点 URL）。
	DefaultWebDAVRootPath = "jovemage/images"
	// DefaultLocalRetentionDays 是本地正式原图默认保留天数（Q4：15 天，0 表示永久）。
	DefaultLocalRetentionDays = 15
	// DefaultWebDAVRetentionDays 是 WebDAV 远端原图默认保留天数（Q4：0 表示永久保留）。
	DefaultWebDAVRetentionDays = 0
	// DefaultThumbnailRetentionDays 是本地缩略图缓存默认保留天数（Q4：15 天，0 表示永久）。
	DefaultThumbnailRetentionDays = 15
)

var validWebDAVNodeIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// WebDAVNodeConfig 描述单个受管 WebDAV 存储节点配置（Q3 多节点单默认写节点模型）。
type WebDAVNodeConfig struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	RootPath    string `json:"root_path"`
	Username    string `json:"username"`
	Password    string `json:"password,omitempty"`
	HasPassword bool   `json:"has_password,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// ImageStorageConfig 是归一化的强类型图片存储配置，供 config、media、httpapi、backup 与 app 共用。
type ImageStorageConfig struct {
	Enabled                bool               `json:"enabled"`
	Mode                   string             `json:"mode"`
	DefaultNodeID          string             `json:"default_node_id"`
	Nodes                  []WebDAVNodeConfig `json:"nodes"`
	LocalRetentionDays     int                `json:"local_retention_days"`
	WebDAVRetentionDays    int                `json:"webdav_retention_days"`
	ThumbnailRetentionDays int                `json:"thumbnail_retention_days"`
	WebDAVAutoCleanup      bool               `json:"webdav_auto_cleanup"`
	PublicBaseURL          string             `json:"public_base_url"`
}

// NodeByID 按稳定节点标识查找 WebDAV 存储节点（大小写精确匹配）。
func (c ImageStorageConfig) NodeByID(id string) (WebDAVNodeConfig, bool) {
	want := strings.TrimSpace(id)
	if want == "" {
		return WebDAVNodeConfig{}, false
	}
	for _, n := range c.Nodes {
		if n.ID == want {
			return n, true
		}
	}
	return WebDAVNodeConfig{}, false
}

// DefaultNode 返回当前默认写入 WebDAV 节点（若未配置或不存在返回 false）。
func (c ImageStorageConfig) DefaultNode() (WebDAVNodeConfig, bool) {
	return c.NodeByID(c.DefaultNodeID)
}

// ImageStorageConfig 返回强类型且含真实凭据的图片存储配置副本（仅服务端内部使用，严禁直接返回给外部客户端）。
func (s *Store) ImageStorageConfig() ImageStorageConfig {
	if s == nil {
		return ParseImageStorageConfig(nil)
	}
	raw := s.loadRaw()
	section := mapOf(raw["image_storage"])
	cfg := ParseImageStorageConfig(section)
	// 若用户未显式配置 image_storage.local_retention_days 但配置了顶层 image_retention_days，
	// 沿用顶层保留天数作为本地原图默认保留期（不覆盖显式设置的 0=永久）。
	if section == nil || section["local_retention_days"] == nil {
		if topDays, hasTop := raw["image_retention_days"]; hasTop && topDays != nil {
			if parsed, ok := parseNonNegativeInt(topDays); ok {
				cfg.LocalRetentionDays = parsed
			}
		}
	}
	return cfg
}

// ParseImageStorageConfig 将原始或归一化后的 image_storage 字典解析为强类型 ImageStorageConfig。
func ParseImageStorageConfig(value any) ImageStorageConfig {
	norm := normalizeImageStorageSettings(value)
	cfg := ImageStorageConfig{
		Enabled:                asBool(norm["enabled"], false),
		Mode:                   asString(norm["mode"]),
		DefaultNodeID:          strings.TrimSpace(asString(norm["default_node_id"])),
		LocalRetentionDays:     asInt(norm["local_retention_days"], DefaultLocalRetentionDays),
		WebDAVRetentionDays:    asInt(norm["webdav_retention_days"], DefaultWebDAVRetentionDays),
		ThumbnailRetentionDays: asInt(norm["thumbnail_retention_days"], DefaultThumbnailRetentionDays),
		WebDAVAutoCleanup:      asBool(norm["webdav_auto_cleanup"], false),
		PublicBaseURL:          strings.TrimSpace(asString(norm["public_base_url"])),
		Nodes:                  []WebDAVNodeConfig{},
	}
	if cfg.Mode != ImageStorageModeLocal && cfg.Mode != ImageStorageModeWebDAV && cfg.Mode != ImageStorageModeBoth {
		cfg.Mode = ImageStorageModeLocal
	}
	for _, item := range anySlice(norm["nodes"]) {
		m := mapOf(item)
		if m == nil {
			continue
		}
		pass := strings.TrimSpace(asString(m["password"]))
		cfg.Nodes = append(cfg.Nodes, WebDAVNodeConfig{
			ID:          strings.TrimSpace(asString(m["id"])),
			Name:        strings.TrimSpace(asString(m["name"])),
			URL:         trimRightSlash(asString(m["url"])),
			RootPath:    normalizeWebDAVRootPath(asString(m["root_path"])),
			Username:    strings.TrimSpace(asString(m["username"])),
			Password:    pass,
			HasPassword: pass != "" || asBool(m["has_password"], false),
			Enabled:     asBool(m["enabled"], true),
		})
	}
	return cfg
}

func normalizeWebDAVRootPath(raw string) string {
	clean := strings.TrimSpace(raw)
	clean = strings.Trim(clean, "/")
	if clean == "" {
		return DefaultWebDAVRootPath
	}
	return clean
}

func containsControlOrBackslashChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	return false
}

func hasForbiddenWebDAVEscape(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "%2f") ||
		strings.Contains(lower, "%5c") ||
		strings.Contains(lower, "%00") ||
		strings.Contains(lower, "%3f") ||
		strings.Contains(lower, "%23") ||
		strings.Contains(lower, "%2e%2e")
}

func validateWebDAVPathSegment(seg, label string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%s不能包含空段或相对路径段", label)
	}
	if containsControlOrBackslashChar(seg) || strings.ContainsAny(seg, "/?#") {
		return fmt.Errorf("%s包含非法字符", label)
	}
	if hasForbiddenWebDAVEscape(seg) {
		return fmt.Errorf("%s包含非法编码序列", label)
	}
	// 最多展开两轮 percent-decoding，拦截 %2e%2e、.%2e、%252f、%252e%252e 等混淆穿越。
	cur := seg
	for i := 0; i < 2; i++ {
		decoded, err := url.PathUnescape(cur)
		if err != nil {
			return fmt.Errorf("%s包含无效的百分号编码", label)
		}
		if decoded == "." || decoded == ".." {
			return fmt.Errorf("%s不能包含空段或相对路径段", label)
		}
		if containsControlOrBackslashChar(decoded) || strings.ContainsAny(decoded, "/?#") || hasForbiddenWebDAVEscape(decoded) {
			return fmt.Errorf("%s包含非法编码序列", label)
		}
		if decoded == cur {
			break
		}
		cur = decoded
	}
	return nil
}

// ValidateWebDAVRootPath 校验 WebDAV 节点根目录（与 internal/webdav/path.go 对齐）：
// 拒绝控制字符、反斜杠、查询串/片段（?/#）、空段、相对路径段（./..）及一/二次编码穿越（%2f/%5c/%2e%2e 等）。
func ValidateWebDAVRootPath(raw string) error {
	if !utf8.ValidString(raw) || containsControlOrBackslashChar(raw) || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("WebDAV 根目录包含非法字符")
	}
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil
	}
	if hasForbiddenWebDAVEscape(clean) {
		return fmt.Errorf("WebDAV 根目录包含非法编码序列")
	}
	if strings.Contains(clean, "//") {
		return fmt.Errorf("WebDAV 根目录不能包含空段或相对路径段")
	}
	trimmed := strings.Trim(clean, "/")
	if trimmed == "" {
		return nil
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if err := validateWebDAVPathSegment(seg, "WebDAV 根目录"); err != nil {
			return err
		}
	}
	return nil
}

func validateWebDAVRootPath(raw string) error {
	return ValidateWebDAVRootPath(raw)
}

// extractRawURLPath 提取原始 URL authority 之后的路径子串（不经过自动解码），用于拦截 %2f/%5c/%2e%2e 等编码穿越。
func extractRawURLPath(rawURL string) string {
	idx := strings.Index(rawURL, "://")
	if idx < 0 {
		return ""
	}
	rest := rawURL[idx+3:]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return ""
	}
	return rest[slash:]
}

// ValidateWebDAVNodeURL 校验 WebDAV 节点 URL（与 internal/webdav/path.go 对齐）：
// 要求合法 http(s):// 且 Hostname 非空、无内嵌 userinfo/query/fragment，且路径不含相对段或编码穿越。
func ValidateWebDAVNodeURL(raw string) error {
	if !utf8.ValidString(raw) || containsControlOrBackslashChar(raw) {
		return fmt.Errorf("WebDAV 节点 URL 包含非法字符")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("WebDAV 节点 URL 不能为空")
	}
	if strings.ContainsAny(trimmed, "?#") {
		return fmt.Errorf("WebDAV 节点 URL 不能包含查询参数或片段")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("WebDAV 节点 URL 格式无效")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("WebDAV 节点 URL 仅支持 http:// 或 https://")
	}
	if strings.TrimSpace(parsed.Host) == "" || strings.TrimSpace(parsed.Hostname()) == "" {
		return fmt.Errorf("WebDAV 节点 URL 缺少主机地址")
	}
	if parsed.User != nil {
		return fmt.Errorf("WebDAV 节点 URL 禁止内嵌用户名或密码，请使用独立账号密码字段")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("WebDAV 节点 URL 不能包含查询参数或片段")
	}

	rawPath := extractRawURLPath(trimmed)
	for _, candidate := range []string{rawPath, parsed.RawPath, parsed.Path} {
		if candidate == "" || candidate == "/" {
			continue
		}
		if containsControlOrBackslashChar(candidate) || strings.ContainsAny(candidate, "?#") {
			return fmt.Errorf("WebDAV 节点 URL 路径包含非法字符")
		}
		if hasForbiddenWebDAVEscape(candidate) {
			return fmt.Errorf("WebDAV 节点 URL 路径包含非法编码序列")
		}
		if strings.Contains(candidate, "//") {
			return fmt.Errorf("WebDAV 节点 URL 路径不能包含空段或相对路径段")
		}
		segTrimmed := strings.Trim(candidate, "/")
		if segTrimmed == "" {
			continue
		}
		for _, seg := range strings.Split(segTrimmed, "/") {
			if err := validateWebDAVPathSegment(seg, "WebDAV 节点 URL 路径"); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateWebDAVNodeURL(raw string) error {
	return ValidateWebDAVNodeURL(raw)
}

// ValidatePublicBaseURL 校验 image_storage.public_base_url（非空时须为合法 http:// 或 https://，无 userinfo/query/fragment）。
func ValidatePublicBaseURL(raw string) error {
	if !utf8.ValidString(raw) || containsControlOrBackslashChar(raw) {
		return fmt.Errorf("公开访问基础地址（public_base_url）包含非法字符")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsAny(trimmed, "?#") {
		return fmt.Errorf("公开访问基础地址（public_base_url）不能包含查询参数或片段")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("公开访问基础地址（public_base_url）格式无效")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("公开访问基础地址（public_base_url）仅支持 http:// 或 https://")
	}
	if strings.TrimSpace(parsed.Host) == "" || strings.TrimSpace(parsed.Hostname()) == "" {
		return fmt.Errorf("公开访问基础地址（public_base_url）缺少主机地址")
	}
	if parsed.User != nil {
		return fmt.Errorf("公开访问基础地址（public_base_url）禁止内嵌用户名或密码")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("公开访问基础地址（public_base_url）不能包含查询参数或片段")
	}
	return nil
}

func parseNonNegativeInt(value any) (int, bool) {
	if value == nil {
		return 0, false
	}
	switch v := value.(type) {
	case bool:
		return 0, false
	case int:
		return v, v >= 0
	case int64:
		return int(v), v >= 0
	case float64:
		if v < 0 || v != float64(int(v)) {
			return 0, false
		}
		return int(v), true
	default:
		parsed := asInt(value, -1)
		return parsed, parsed >= 0
	}
}

func anySlice(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []map[string]any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, item)
		}
		return out
	case []WebDAVNodeConfig:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, map[string]any{
				"id":        item.ID,
				"name":      item.Name,
				"url":       item.URL,
				"root_path": item.RootPath,
				"username":  item.Username,
				"password":  item.Password,
				"enabled":   item.Enabled,
			})
		}
		return out
	default:
		return nil
	}
}

func normalizeImageStorageSettings(value any) map[string]any {
	source := mapOf(value)
	if source == nil {
		source = map[string]any{}
	}

	mode := strings.ToLower(strings.TrimSpace(asString(source["mode"])))
	if mode != ImageStorageModeLocal && mode != ImageStorageModeWebDAV && mode != ImageStorageModeBoth {
		mode = ImageStorageModeLocal
	}
	_, hasEnabled := source["enabled"]
	enabled := asBool(source["enabled"], mode != ImageStorageModeLocal)
	if hasEnabled && !enabled {
		mode = ImageStorageModeLocal
	}
	if mode == ImageStorageModeLocal {
		enabled = false
	}

	localRetention := DefaultLocalRetentionDays
	if v, has := source["local_retention_days"]; has && v != nil {
		if parsed, ok := parseNonNegativeInt(v); ok {
			localRetention = parsed
		} else {
			localRetention = -1
		}
	}
	webdavRetention := DefaultWebDAVRetentionDays
	if v, has := source["webdav_retention_days"]; has && v != nil {
		if parsed, ok := parseNonNegativeInt(v); ok {
			webdavRetention = parsed
		} else {
			webdavRetention = -1
		}
	}
	thumbRetention := DefaultThumbnailRetentionDays
	if v, has := source["thumbnail_retention_days"]; has && v != nil {
		if parsed, ok := parseNonNegativeInt(v); ok {
			thumbRetention = parsed
		} else {
			thumbRetention = -1
		}
	}
	webdavAutoCleanup := asBool(source["webdav_auto_cleanup"], false)

	// 兼容单组 WebDAV 字段与多节点数组：
	// - 若显式提交了 nodes 键（含空数组 []），以 nodes 为准；
	// - 若未提供 nodes 且提供了单组 webdav_url/username/password，则自动投影为稳定节点 "default"。
	_, hasNodesField := source["nodes"]
	rawNodes := anySlice(source["nodes"])
	nodesOut := make([]any, 0, len(rawNodes))

	legacyURL := trimRightSlash(asString(source["webdav_url"]))
	legacyUser := strings.TrimSpace(asString(source["webdav_username"]))
	legacyPass := strings.TrimSpace(asString(source["webdav_password"]))
	legacyRootRaw := asString(source["webdav_root_path"])
	legacyRoot := normalizeWebDAVRootPath(legacyRootRaw)

	if hasNodesField {
		for _, item := range rawNodes {
			m := mapOf(item)
			if m == nil {
				continue
			}
			id := strings.TrimSpace(asString(m["id"]))
			name := strings.TrimSpace(asString(m["name"]))
			if name == "" {
				name = id
			}
			nodeRootRaw := asString(m["root_path"])
			nodeRoot := normalizeWebDAVRootPath(nodeRootRaw)
			if ValidateWebDAVRootPath(nodeRootRaw) != nil {
				// 保留原值以便 validateImageStorageSettings 显式报错拦截。
				nodeRoot = strings.TrimSpace(nodeRootRaw)
				if nodeRoot == "" {
					nodeRoot = nodeRootRaw
				}
			}
			nodesOut = append(nodesOut, map[string]any{
				"id":        id,
				"name":      name,
				"url":       trimRightSlash(asString(m["url"])),
				"root_path": nodeRoot,
				"username":  strings.TrimSpace(asString(m["username"])),
				"password":  strings.TrimSpace(asString(m["password"])),
				"enabled":   asBool(m["enabled"], true),
			})
		}
	} else if legacyURL != "" || legacyUser != "" || legacyPass != "" {
		nodeRoot := legacyRoot
		if ValidateWebDAVRootPath(legacyRootRaw) != nil {
			nodeRoot = strings.TrimSpace(legacyRootRaw)
			if nodeRoot == "" {
				nodeRoot = legacyRootRaw
			}
		}
		nodesOut = append(nodesOut, map[string]any{
			"id":        DefaultWebDAVNodeID,
			"name":      "默认 WebDAV 节点",
			"url":       legacyURL,
			"root_path": nodeRoot,
			"username":  legacyUser,
			"password":  legacyPass,
			"enabled":   true,
		})
	}

	defaultNodeID := strings.TrimSpace(asString(source["default_node_id"]))
	if defaultNodeID == "" && len(nodesOut) == 1 {
		if m := mapOf(nodesOut[0]); m != nil && asBool(m["enabled"], true) {
			defaultNodeID = strings.TrimSpace(asString(m["id"]))
		}
	}

	// 将默认节点同步回顶层兼容字段，确保既有单组读取与测试无破坏。
	compatURL := ""
	compatUser := ""
	compatPass := ""
	compatRoot := DefaultWebDAVRootPath
	var selected map[string]any
	for _, item := range nodesOut {
		m := mapOf(item)
		if m == nil {
			continue
		}
		if defaultNodeID != "" && strings.TrimSpace(asString(m["id"])) == defaultNodeID {
			selected = m
			break
		}
		if selected == nil {
			selected = m
		}
	}
	if selected != nil {
		compatURL = trimRightSlash(asString(selected["url"]))
		compatUser = strings.TrimSpace(asString(selected["username"]))
		compatPass = strings.TrimSpace(asString(selected["password"]))
		compatRoot = normalizeWebDAVRootPath(asString(selected["root_path"]))
	} else if !hasNodesField {
		compatURL = legacyURL
		compatUser = legacyUser
		compatPass = legacyPass
		compatRoot = legacyRoot
	}

	return map[string]any{
		"enabled":                  enabled,
		"mode":                     mode,
		"default_node_id":          defaultNodeID,
		"nodes":                    nodesOut,
		"local_retention_days":     localRetention,
		"webdav_retention_days":    webdavRetention,
		"thumbnail_retention_days": thumbRetention,
		"webdav_auto_cleanup":      webdavAutoCleanup,
		"public_base_url":          trimRightSlash(asString(source["public_base_url"])),
		"webdav_url":               compatURL,
		"webdav_username":          compatUser,
		"webdav_password":          compatPass,
		"webdav_root_path":         compatRoot,
	}
}

func validateImageStorageSettings(settings map[string]any) error {
	if asInt(settings["local_retention_days"], 0) < 0 {
		return fmt.Errorf("本地原图保留天数必须为非负整数（0 表示永久保留）")
	}
	if asInt(settings["webdav_retention_days"], 0) < 0 {
		return fmt.Errorf("WebDAV 远端原图保留天数必须为非负整数（0 表示永久保留）")
	}
	if asInt(settings["thumbnail_retention_days"], 0) < 0 {
		return fmt.Errorf("缩略图缓存保留天数必须为非负整数（0 表示永久保留）")
	}
	if err := ValidatePublicBaseURL(asString(settings["public_base_url"])); err != nil {
		return err
	}

	nodes := anySlice(settings["nodes"])
	seenIDs := make(map[string]map[string]any, len(nodes))
	for idx, item := range nodes {
		m := mapOf(item)
		if m == nil {
			return fmt.Errorf("第 %d 个 WebDAV 节点配置格式无效", idx+1)
		}
		id := strings.TrimSpace(asString(m["id"]))
		if id == "" || !validWebDAVNodeIDPattern.MatchString(id) {
			return fmt.Errorf("WebDAV 节点 ID %q 无效（仅支持 1-64 位字母、数字、下划线或连字符，且以字母或数字开头）", id)
		}
		if _, dup := seenIDs[id]; dup {
			return fmt.Errorf("WebDAV 节点 ID %q 重复", id)
		}
		if err := validateWebDAVNodeURL(asString(m["url"])); err != nil {
			return fmt.Errorf("WebDAV 节点 %q：%v", id, err)
		}
		if err := validateWebDAVRootPath(asString(m["root_path"])); err != nil {
			return fmt.Errorf("WebDAV 节点 %q：%v", id, err)
		}
		seenIDs[id] = m
	}

	defaultNodeID := strings.TrimSpace(asString(settings["default_node_id"]))
	if defaultNodeID != "" {
		if _, exists := seenIDs[defaultNodeID]; !exists {
			return fmt.Errorf("默认 WebDAV 节点 %q 不存在", defaultNodeID)
		}
	}

	mode := strings.ToLower(strings.TrimSpace(asString(settings["mode"])))
	enabled := asBool(settings["enabled"], false)
	if !enabled || mode == ImageStorageModeLocal {
		return nil
	}

	if len(seenIDs) == 0 {
		return fmt.Errorf("启用 WebDAV 图片存储后必须至少配置一个启用的 WebDAV 节点并填写 URL 与密码")
	}
	if defaultNodeID == "" {
		return fmt.Errorf("启用 WebDAV 或双存储模式后必须指定默认写入 WebDAV 节点")
	}
	defNode := seenIDs[defaultNodeID]
	if !asBool(defNode["enabled"], true) {
		return fmt.Errorf("默认写入 WebDAV 节点 %q 当前已禁用，请启用该节点或切换默认节点后再保存", defaultNodeID)
	}
	if strings.TrimSpace(asString(defNode["url"])) == "" {
		return fmt.Errorf("启用 WebDAV 图片存储后必须填写 WebDAV URL")
	}
	if strings.TrimSpace(asString(defNode["password"])) == "" {
		return fmt.Errorf("启用 WebDAV 图片存储后必须填写 WebDAV 密码")
	}
	return nil
}

// ImageStorageNodeMutationDiff 描述本次 image_storage 配置变更中对既有 WebDAV 节点的删除与存储位置变动，
// 供 HTTP/仓储层在持久化前执行 Q3 关联引用与位置锁定校验。
type ImageStorageNodeMutationDiff struct {
	DeletedNodeIDs         []string
	LocationChangedNodeIDs []string
}

// PreviewMergedImageStorage 结合既有 raw image_storage 与候选补丁字典，推演合并后的强类型配置快照
// （应用与 Update 相同的节点密码/局部字段保留规则，供 HTTP 层在写盘前执行 Q3 节点引用与位置锁定校验）。
func PreviewMergedImageStorage(prevRaw map[string]any, incoming any) ImageStorageConfig {
	nextMap := cloneMap(mapOf(incoming))
	if nextMap == nil {
		return ParseImageStorageConfig(prevRaw)
	}
	preserveImageStorageNodeSecrets(prevRaw, nextMap)
	return ParseImageStorageConfig(nextMap)
}

// DiffImageStorageNodeMutations 对比新旧图片存储配置，找出被删除或修改了 URL/RootPath 的既有节点 ID。
// 仅修改节点 name、username、password 或 enabled 不会触发位置变动拦截。
func DiffImageStorageNodeMutations(prev, next ImageStorageConfig) ImageStorageNodeMutationDiff {
	nextByID := make(map[string]WebDAVNodeConfig, len(next.Nodes))
	for _, n := range next.Nodes {
		nextByID[n.ID] = n
	}
	var diff ImageStorageNodeMutationDiff
	for _, oldNode := range prev.Nodes {
		newNode, exists := nextByID[oldNode.ID]
		if !exists {
			diff.DeletedNodeIDs = append(diff.DeletedNodeIDs, oldNode.ID)
			continue
		}
		if trimRightSlash(oldNode.URL) != trimRightSlash(newNode.URL) ||
			normalizeWebDAVRootPath(oldNode.RootPath) != normalizeWebDAVRootPath(newNode.RootPath) {
			diff.LocationChangedNodeIDs = append(diff.LocationChangedNodeIDs, oldNode.ID)
		}
	}
	return diff
}

const internalOriginChangedMissingPasswordKey = "__origin_changed_missing_password"

// IsSameHTTPOrigin 严格比较两个 HTTP(S) URL 的源（小写协议、小写去括号主机名、含默认 80/443 的有效端口）。
func IsSameHTTPOrigin(rawA, rawB string) bool {
	uA, errA := url.Parse(strings.TrimSpace(rawA))
	uB, errB := url.Parse(strings.TrimSpace(rawB))
	if errA != nil || errB != nil || uA == nil || uB == nil {
		return false
	}
	schemeA := strings.ToLower(strings.TrimSpace(uA.Scheme))
	schemeB := strings.ToLower(strings.TrimSpace(uB.Scheme))
	if (schemeA != "http" && schemeA != "https") || schemeA != schemeB {
		return false
	}
	hostA := strings.ToLower(strings.TrimSpace(uA.Hostname()))
	hostB := strings.ToLower(strings.TrimSpace(uB.Hostname()))
	if hostA == "" || hostA != hostB {
		return false
	}
	portOf := func(scheme, explicit string) string {
		if explicit != "" {
			return explicit
		}
		if scheme == "https" {
			return "443"
		}
		return "80"
	}
	return portOf(schemeA, uA.Port()) == portOf(schemeB, uB.Port())
}

func isBlankOrSentinelSecret(incoming any) bool {
	text := strings.TrimSpace(asString(incoming))
	return text == "" || text == SecretSentinel || text == "[REDACTED]"
}

func checkImageStorageOriginPasswordChange(raw any) error {
	m := mapOf(raw)
	if m == nil {
		return nil
	}
	if flagged := strings.TrimSpace(asString(m[internalOriginChangedMissingPasswordKey])); flagged != "" {
		return fmt.Errorf("修改 WebDAV 节点地址后请重新输入密码（禁止跨源沿用已保存密码）")
	}
	return nil
}

// preserveImageStorageNodeSecrets 保留未填写新密码且 URL 同源的 WebDAV 节点旧密码，
// 并在局部 patch（如仅切回 mode:"local" 未携带 nodes）时保留既有节点与保留策略（Q2），
// 同时允许提交非空明文新密码直接更新（即便前端同时携带了 has_password: true）。
// 安全红线：当节点已有密码且新旧 URL 不同源时，严禁跨源继承旧密码。
func preserveImageStorageNodeSecrets(prev, next map[string]any) {
	if next == nil {
		return
	}
	delete(next, internalOriginChangedMissingPasswordKey)

	var prevNorm map[string]any
	var prevNodes []any
	prevPassByID := map[string]string{}
	prevURLByID := map[string]string{}
	if prev != nil {
		prevNorm = normalizeImageStorageSettings(prev)
		prevNodes = anySlice(prevNorm["nodes"])
		// C-1：仅当既有配置不存在任何多节点记录时，才允许将顶层单组兼容字段映射到 "default"，
		// 彻底阻断 default_node_id（如 "nas_a"）镜像到顶层 webdav_password 后跨源嫁接至无密码 "default" 节点。
		if len(prevNodes) == 0 {
			if legacy := strings.TrimSpace(asString(prevNorm["webdav_password"])); legacy != "" {
				prevPassByID[DefaultWebDAVNodeID] = legacy
			}
			if legacyURL := trimRightSlash(asString(prevNorm["webdav_url"])); legacyURL != "" {
				prevURLByID[DefaultWebDAVNodeID] = legacyURL
			}
		}
		for _, item := range prevNodes {
			m := mapOf(item)
			if m == nil {
				continue
			}
			if id := strings.TrimSpace(asString(m["id"])); id != "" {
				// 无条件记录每个既有节点的真实值（含空串），防止被顶层兼容字段污染。
				prevPassByID[id] = strings.TrimSpace(asString(m["password"]))
				prevURLByID[id] = trimRightSlash(asString(m["url"]))
			}
		}
	}

	// Q2 + W-5 保护：
	// - 局部 patch 未传 nodes 且未传单组字段时，完整保留原有节点列表与 default_node_id；
	// - 已有 nodes（len(prevNodes) > 0）且本次未传 nodes 但传了旧版顶层单组字段时，
	//   克隆保留全部既有备用节点，仅针对目标节点（原 default_node_id 或 "default"，不存在则新建 "default"）
	//   合并单组字段，并复用下方统一的节点级 IsSameHTTPOrigin 跨源禁借密检查。
	_, hasNodes := next["nodes"]
	_, hasLegacyURL := next["webdav_url"]
	_, hasLegacyUser := next["webdav_username"]
	_, hasLegacyPass := next["webdav_password"]
	_, hasLegacyRoot := next["webdav_root_path"]
	hasAnyLegacy := hasLegacyURL || hasLegacyUser || hasLegacyPass || hasLegacyRoot
	if prevNorm != nil && !hasNodes && len(prevNodes) > 0 {
		clonedNodes := make([]any, 0, len(prevNodes)+1)
		for _, item := range prevNodes {
			if m := mapOf(item); m != nil {
				clonedNodes = append(clonedNodes, cloneMap(m))
			}
		}
		prevDefID := strings.TrimSpace(asString(prevNorm["default_node_id"]))
		if hasAnyLegacy {
			var targetNode map[string]any
			if prevDefID != "" {
				for _, item := range clonedNodes {
					if m := mapOf(item); m != nil && strings.TrimSpace(asString(m["id"])) == prevDefID {
						targetNode = m
						break
					}
				}
			}
			if targetNode == nil {
				for _, item := range clonedNodes {
					if m := mapOf(item); m != nil && strings.TrimSpace(asString(m["id"])) == DefaultWebDAVNodeID {
						targetNode = m
						break
					}
				}
			}
			if targetNode == nil {
				targetNode = map[string]any{
					"id":        DefaultWebDAVNodeID,
					"name":      "默认 WebDAV 节点",
					"url":       "",
					"root_path": DefaultWebDAVRootPath,
					"username":  "",
					"password":  "",
					"enabled":   true,
				}
				clonedNodes = append(clonedNodes, targetNode)
			}
			if hasLegacyURL {
				targetNode["url"] = trimRightSlash(asString(next["webdav_url"]))
			}
			if hasLegacyUser {
				targetNode["username"] = strings.TrimSpace(asString(next["webdav_username"]))
			}
			if hasLegacyRoot {
				targetNode["root_path"] = asString(next["webdav_root_path"])
			}
			if hasLegacyPass {
				targetNode["password"] = next["webdav_password"]
			} else {
				// 置空以便交由下方统一的节点同源保留 / 跨源拦截逻辑判定，防止克隆出的旧密码绕过跨源校验。
				targetNode["password"] = ""
			}
			if _, ok := next["default_node_id"]; !ok {
				if prevDefID != "" {
					next["default_node_id"] = prevDefID
				} else {
					next["default_node_id"] = strings.TrimSpace(asString(targetNode["id"]))
				}
			}
		} else {
			if _, ok := next["default_node_id"]; !ok {
				next["default_node_id"] = prevDefID
			}
		}
		next["nodes"] = clonedNodes
		hasNodes = true
	} else if prevNorm != nil {
		if _, ok := next["default_node_id"]; !ok {
			if hasNodes {
				prevDefID := strings.TrimSpace(asString(prevNorm["default_node_id"]))
				if prevDefID != "" {
					for _, item := range anySlice(next["nodes"]) {
						if m := mapOf(item); m != nil && strings.TrimSpace(asString(m["id"])) == prevDefID {
							next["default_node_id"] = prevDefID
							break
						}
					}
				}
			} else if !hasAnyLegacy {
				next["default_node_id"] = asString(prevNorm["default_node_id"])
			}
		}
	}
	if prevNorm != nil {
		// 局部补丁未显式提交 mode / enabled 时继承既有值，避免仅改保留天数或清理开关时静默关闭 WebDAV；
		// 若显式提交了 mode 但未提交 enabled，则按目标模式推导 enabled（local→false，both/webdav→true）。
		_, hasMode := next["mode"]
		_, hasEnabled := next["enabled"]
		if !hasMode {
			next["mode"] = prevNorm["mode"]
		}
		if !hasEnabled {
			if !hasMode {
				next["enabled"] = prevNorm["enabled"]
			} else {
				nextMode := strings.ToLower(strings.TrimSpace(asString(next["mode"])))
				next["enabled"] = nextMode == ImageStorageModeWebDAV || nextMode == ImageStorageModeBoth
			}
		}
		for _, keepKey := range []string{
			"local_retention_days",
			"webdav_retention_days",
			"thumbnail_retention_days",
			"webdav_auto_cleanup",
			"public_base_url",
		} {
			if _, ok := next[keepKey]; !ok {
				next[keepKey] = prevNorm[keepKey]
			}
		}
	}

	// 兼容顶层 webdav_password（仅在无多节点列表且未跨源变更 webdav_url 时允许沿用旧密码）
	if prevNorm != nil {
		prevLegacy := strings.TrimSpace(asString(prevNorm["webdav_password"]))
		prevLegacyURL := trimRightSlash(asString(prevNorm["webdav_url"]))
		nextLegacyURL := trimRightSlash(asString(next["webdav_url"]))
		if !hasNodes && prevLegacy != "" && prevLegacyURL != "" && nextLegacyURL != "" && !IsSameHTTPOrigin(prevLegacyURL, nextLegacyURL) {
			if isBlankOrSentinelSecret(next["webdav_password"]) {
				next["webdav_password"] = ""
				next[internalOriginChangedMissingPasswordKey] = DefaultWebDAVNodeID
			}
		} else if !hasNodes && hasLegacyPass {
			next["webdav_password"] = preserveSecretIfBlankOrSentinel(next["webdav_password"], prevLegacy)
		}
		delete(next, "has_webdav_password")
	}

	if hasNodes {
		nodes := anySlice(next["nodes"])
		updated := make([]any, 0, len(nodes))
		for _, item := range nodes {
			m := mapOf(item)
			if m == nil {
				continue
			}
			cloned := cloneMap(m)
			id := strings.TrimSpace(asString(cloned["id"]))
			prevPass := prevPassByID[id]
			prevURL := prevURLByID[id]
			nextURL := trimRightSlash(asString(cloned["url"]))
			if prevPass != "" && prevURL != "" && nextURL != "" && !IsSameHTTPOrigin(prevURL, nextURL) {
				if isBlankOrSentinelSecret(cloned["password"]) {
					cloned["password"] = ""
					next[internalOriginChangedMissingPasswordKey] = id
				} else {
					cloned["password"] = strings.TrimSpace(asString(cloned["password"]))
				}
			} else {
				cloned["password"] = preserveSecretIfBlankOrSentinel(cloned["password"], prevPass)
			}
			delete(cloned, "has_password")
			updated = append(updated, cloned)
		}
		next["nodes"] = updated
	}
}

func preserveSecretIfBlankOrSentinel(incoming any, previous string) string {
	if isBlankOrSentinelSecret(incoming) {
		return previous
	}
	return strings.TrimSpace(asString(incoming))
}

func maskPublicImageStorage(settings map[string]any) map[string]any {
	public := cloneMap(settings)
	if public == nil {
		public = map[string]any{}
	}
	password := strings.TrimSpace(asString(public["webdav_password"]))
	public["webdav_password"] = ""
	public["has_webdav_password"] = password != ""
	if rawURL := strings.TrimSpace(asString(public["webdav_url"])); rawURL != "" {
		public["webdav_url"] = proxy.MaskProxyCredentials(rawURL)
	}

	nodes := anySlice(public["nodes"])
	maskedNodes := make([]any, 0, len(nodes))
	for _, item := range nodes {
		m := mapOf(item)
		if m == nil {
			continue
		}
		cloned := cloneMap(m)
		nodePass := strings.TrimSpace(asString(cloned["password"]))
		cloned["password"] = ""
		cloned["has_password"] = nodePass != ""
		if u := strings.TrimSpace(asString(cloned["url"])); u != "" {
			cloned["url"] = proxy.MaskProxyCredentials(u)
		}
		maskedNodes = append(maskedNodes, cloned)
	}
	public["nodes"] = maskedNodes
	return public
}
