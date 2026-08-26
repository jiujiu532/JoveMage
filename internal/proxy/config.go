package proxy

// 本文件实现 Phase C2 Proxy 域的配置模型与纯函数辅助：
//   - profile/group 写 DTO 与 raw config item 归一化（对齐 Python _upsert_proxy_*）
//   - 从 raw config 装载唯一 GroupRegistry（组合根/写后重载共用）
//   - 删除引用保护（CheckDeleteReference）：账号、账号组、默认出口、fallback、
//     runtime proxy_url/resource_proxy_url 仍引用时禁止删除
//
// 本包不依赖 config/httpapi，所有函数不触碰磁盘，便于单测。

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ProfileInput 是 profile 写 DTO（HTTP 层解析 body 后传入）。
type ProfileInput struct {
	ID         string
	Name       string
	Proxy      string
	NoProxy    string
	Enabled    bool
	Notes      string
	CreateOnly bool
}

// NodeInput 是 proxy group 节点写 DTO。
type NodeInput struct {
	ID                    string
	Name                  string
	URL                   string
	Enabled               bool
	ImageConcurrencyLimit int
	Notes                 string
}

// GroupInput 是 proxy group 写 DTO。
type GroupInput struct {
	ID                      string
	Name                    string
	Strategy                string
	RotationIntervalMinutes float64
	Enabled                 bool
	Notes                   string
	Nodes                   []NodeInput
	CreateOnly              bool
}

// ValidationError 表示 profile/group 业务校验失败（对应 Python ValueError → 400）。
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// ReferenceError 表示删除被拒绝：对象仍被账号/账号组/默认出口等引用。
type ReferenceError struct {
	Kind         string // "profile" | "group"
	ID           string
	ReferencedBy string
}

func (e *ReferenceError) Error() string {
	return fmt.Sprintf("proxy %s %q is still referenced by %s", e.Kind, e.ID, e.ReferencedBy)
}

// SlugID 导出 slug 归一化（Python _slug_id 对齐）。
func SlugID(value string) string { return slugID(value) }

// StripPrefix 去除 "profile:" / "group:" 前缀（大小写不敏感）。
func StripPrefix(value, prefix string) string { return stripPrefix(value, prefix) }

// NormalizeStrategy 导出 group strategy 归一化。
func NormalizeStrategy(value string) string { return normalizeStrategy(value) }

// ClampRotationMinutes 导出 rotation 分钟 clamp（[0, MaxRotationMinutes]）。
func ClampRotationMinutes(value float64) float64 { return clampRotationMinutes(value) }

// ClampConcurrencyValue 导出节点并发 clamp（[0, MaxNodeImageConcurrency]）。
func ClampConcurrencyValue(value int) int { return clampConcurrencyValue(value) }

// ConfigList 把 raw config 中的 list 值归一化为 map 列表；非 list 返回空。
func ConfigList(raw any) []map[string]any {
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case []map[string]any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, cloneMapAny(item))
		}
		return out
	default:
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if object, ok := item.(map[string]any); ok && object != nil {
			out = append(out, cloneMapAny(object))
		}
	}
	return out
}

func cloneMapAny(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func configMap(raw any) map[string]any {
	object, _ := raw.(map[string]any)
	if object == nil {
		return map[string]any{}
	}
	return object
}

// NormalizeProfileItem 把 profile 写输入归一化为 raw config item（对齐 Python）。
func NormalizeProfileItem(input ProfileInput) (map[string]any, error) {
	id := SlugID(StripPrefix(input.ID, "profile:"))
	if id == "" {
		id = SlugID(input.Name)
	}
	if id == "" {
		return nil, &ValidationError{Message: "profile id is required"}
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = id
	}
	return map[string]any{
		"id":       id,
		"name":     name,
		"proxy":    NormalizeProxyURL(strings.TrimSpace(input.Proxy)),
		"no_proxy": strings.TrimSpace(input.NoProxy),
		"enabled":  input.Enabled,
		"notes":    strings.TrimSpace(input.Notes),
	}, nil
}

// NormalizeGroupItem 把 group 写输入归一化为 raw config item（对齐 Python
// _upsert_proxy_group：节点 id 由 id/name/index 派生，并发限制 clamp）。
func NormalizeGroupItem(input GroupInput) (map[string]any, error) {
	id := SlugID(StripPrefix(input.ID, "group:"))
	if id == "" {
		id = SlugID(input.Name)
	}
	if id == "" {
		return nil, &ValidationError{Message: "proxy group id is required"}
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = id
	}
	nodes := make([]any, 0, len(input.Nodes))
	seen := map[string]int{}
	used := map[string]struct{}{}
	for index, node := range input.Nodes {
		baseID := SlugID(node.ID)
		if baseID == "" {
			baseID = SlugID(node.Name)
		}
		if baseID == "" {
			baseID = fmt.Sprintf("node-%d", index+1)
		}
		nodeID := baseID
		for {
			count := seen[baseID]
			if count > 0 {
				nodeID = fmt.Sprintf("%s-%d", baseID, count+1)
			}
			seen[baseID] = count + 1
			if _, exists := used[nodeID]; !exists {
				used[nodeID] = struct{}{}
				break
			}
		}
		nodeName := strings.TrimSpace(node.Name)
		if nodeName == "" {
			nodeName = nodeID
		}
		limit := ClampConcurrencyValue(node.ImageConcurrencyLimit)
		nodes = append(nodes, map[string]any{
			"id":                      nodeID,
			"name":                    nodeName,
			"url":                     NormalizeProxyURL(strings.TrimSpace(node.URL)),
			"enabled":                 node.Enabled,
			"image_concurrency_limit": limit,
			"notes":                   strings.TrimSpace(node.Notes),
		})
	}
	return map[string]any{
		"id":                        id,
		"name":                      name,
		"strategy":                  NormalizeStrategy(input.Strategy),
		"rotation_interval_minutes": ClampRotationMinutes(input.RotationIntervalMinutes),
		"enabled":                   input.Enabled,
		"notes":                     strings.TrimSpace(input.Notes),
		"nodes":                     nodes,
	}, nil
}

// RegistryFromConfig 从 raw config 装载唯一 GroupRegistry：proxy_profiles、
// proxy_groups、account_groups、默认出口引用与 proxy_runtime。
// 组合根启动与每次 proxy 写后都用它重建同一实例，保证读投影与写状态同源。
func RegistryFromConfig(raw map[string]any) *GroupRegistry {
	reg := NewGroupRegistry()
	for _, item := range ConfigList(raw["proxy_profiles"]) {
		profile := NamedProfile{
			ID:      cleanStringAny(item["id"]),
			Name:    cleanStringAny(item["name"]),
			Proxy:   cleanStringAny(item["proxy"]),
			NoProxy: cleanStringAny(item["no_proxy"]),
			Enabled: BoolPtr(rawBoolAny(item["enabled"], true)),
			Notes:   cleanStringAny(item["notes"]),
		}
		if _, err := reg.UpsertNamedProfile(profile); err == nil {
			// 忽略单条非法 profile；registry 保留可装载部分。
		}
	}
	for _, item := range ConfigList(raw["proxy_groups"]) {
		group := Group{
			ID:                      cleanStringAny(item["id"]),
			Name:                    cleanStringAny(item["name"]),
			Enabled:                 BoolPtr(rawBoolAny(item["enabled"], true)),
			Strategy:                cleanStringAny(item["strategy"]),
			RotationIntervalMinutes: rawFloatAny(item["rotation_interval_minutes"], 0),
			Notes:                   cleanStringAny(item["notes"]),
		}
		for index, rawNode := range ConfigList(item["nodes"]) {
			limitValue, limitSet := rawNode["image_concurrency_limit"]
			if !limitSet {
				limitValue, limitSet = rawNode["image_concurrency"]
			}
			if !limitSet {
				limitValue, limitSet = rawNode["max_image_concurrency"]
			}
			limit := 0
			if limitSet {
				limit = ClampConcurrencyValue(int(rawFloatAny(limitValue, float64(DefaultNodeImageConcurrency))))
			}
			group.Nodes = append(group.Nodes, Node{
				ID:                    cleanStringAny(rawNode["id"]),
				Name:                  cleanStringAny(rawNode["name"]),
				URL:                   cleanStringAny(rawNode["url"]),
				Enabled:               BoolPtr(rawBoolAny(rawNode["enabled"], true)),
				ImageConcurrencyLimit: limit,
				ImageConcurrencySet:   limitSet,
				Notes:                 cleanStringAny(rawNode["notes"]),
			})
			if group.Nodes[len(group.Nodes)-1].ID == "" {
				group.Nodes[len(group.Nodes)-1].ID = fmt.Sprintf("node-%d", index+1)
			}
		}
		if _, err := reg.UpsertGroup(group); err == nil {
			// 忽略单条非法 group。
		}
	}
	for _, item := range ConfigList(raw["account_groups"]) {
		reg.SetAccountGroup(AccountGroup{
			ID:           cleanStringAny(item["id"]),
			Enabled:      BoolPtr(rawBoolAny(item["enabled"], true)),
			Proxy:        cleanStringAny(item["proxy"]),
			ProxyGroupID: cleanStringAny(item["proxy_group_id"]),
		})
	}
	if ref := cleanStringAny(raw["proxy"]); ref != "" {
		reg.SetDefaultReference(ref)
	} else if basic := configMap(raw["basic"]); cleanStringAny(basic["proxy"]) != "" {
		reg.SetDefaultReference(cleanStringAny(basic["proxy"]))
	}
	reg.SetFallbackReference(cleanStringAny(raw["fallback_proxy"]))
	runtime := configMap(raw["proxy_runtime"])
	reg.SetRuntime(RuntimeSettings{
		Enabled:                 rawBoolAny(runtime["enabled"], false),
		EgressMode:              cleanStringAny(runtime["egress_mode"]),
		ProxyURL:                cleanStringAny(runtime["proxy_url"]),
		ResourceProxyURL:        cleanStringAny(runtime["resource_proxy_url"]),
		SkipSSLVerify:           rawBoolAny(runtime["skip_ssl_verify"], false),
		ResetSessionStatusCodes: rawStatusCodesAny(runtime["reset_session_status_codes"]),
		Clearance:               normalizeClearance(clearanceFromMap(configMap(runtime["clearance"]))),
	})
	return reg
}

func clearanceFromMap(source map[string]any) ClearanceSettings {
	return ClearanceSettings{
		Enabled:         rawBoolAny(source["enabled"], false),
		Mode:            cleanStringAny(source["mode"]),
		CFCookies:       cleanStringAny(source["cf_cookies"]),
		CFClearance:     cleanStringAny(source["cf_clearance"]),
		UserAgent:       cleanStringAny(source["user_agent"]),
		FlareSolverrURL: cleanStringAny(source["flaresolverr_url"]),
		TimeoutSec:      int(rawFloatAny(source["timeout_sec"], 60)),
		RefreshInterval: int(rawFloatAny(source["refresh_interval"], 3600)),
	}
}

func rawStatusCodesAny(value any) []int {
	var out []int
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if n, ok := asIntAny(item); ok && n >= 100 && n <= 599 {
				out = append(out, n)
			}
		}
	case []int:
		out = append(out, typed...)
	}
	// 兼容 map 列表形态。
	for _, item := range ConfigList(value) {
		if n, ok := asIntAny(item["code"]); ok && n >= 100 && n <= 599 {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func asIntAny(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	case json.Number:
		n, err := typed.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func rawFloatAny(value any, fallback float64) float64 {
	switch typed := value.(type) {
	case nil:
		return fallback
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case json.Number:
		n, err := typed.Float64()
		if err != nil {
			return fallback
		}
		return n
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return fallback
		}
		return n
	default:
		return fallback
	}
}

func rawBoolAny(value any, fallback bool) bool {
	switch typed := value.(type) {
	case nil:
		return fallback
	case bool:
		return typed
	case string:
		return strings.TrimSpace(typed) != "" && strings.ToLower(strings.TrimSpace(typed)) != "false"
	default:
		return fallback
	}
}

func cleanStringAny(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

// CheckDeleteReference 校验 profile/group 删除：仍被账号、账号组、默认出口、
// fallback 或 runtime proxy 引用时返回 *ReferenceError。raw 为当前 raw config，
// accounts 为存储中的账号列表（可为 nil）。
func CheckDeleteReference(raw map[string]any, accounts []map[string]any, kind, id string) error {
	normalized := SlugID(StripPrefix(id, kind+":"))
	if normalized == "" {
		return nil
	}
	prefix := kind + ":"
	for _, account := range accounts {
		if account == nil {
			continue
		}
		if refReferences(cleanStringAny(account["proxy"]), prefix, normalized) {
			return &ReferenceError{Kind: kind, ID: normalized, ReferencedBy: "account"}
		}
	}
	for _, group := range ConfigList(raw["account_groups"]) {
		if refReferences(cleanStringAny(group["proxy"]), prefix, normalized) {
			return &ReferenceError{Kind: kind, ID: normalized, ReferencedBy: "account_group"}
		}
		if kind == "group" {
			if SlugID(StripPrefix(cleanStringAny(group["proxy_group_id"]), "group:")) == normalized {
				return &ReferenceError{Kind: kind, ID: normalized, ReferencedBy: "account_group"}
			}
		}
	}
	for _, key := range []string{"proxy", "fallback_proxy"} {
		if refReferences(cleanStringAny(raw[key]), prefix, normalized) {
			return &ReferenceError{Kind: kind, ID: normalized, ReferencedBy: "default_proxy"}
		}
	}
	if basic := configMap(raw["basic"]); refReferences(cleanStringAny(basic["proxy"]), prefix, normalized) {
		return &ReferenceError{Kind: kind, ID: normalized, ReferencedBy: "default_proxy"}
	}
	if runtime := configMap(raw["proxy_runtime"]); runtime != nil {
		for _, key := range []string{"proxy_url", "resource_proxy_url"} {
			if refReferences(cleanStringAny(runtime[key]), prefix, normalized) {
				return &ReferenceError{Kind: kind, ID: normalized, ReferencedBy: "runtime_proxy"}
			}
		}
	}
	return nil
}

func refReferences(reference, prefix, id string) bool {
	lower := strings.ToLower(strings.TrimSpace(reference))
	if !strings.HasPrefix(lower, prefix) {
		return false
	}
	return SlugID(StripPrefix(reference, prefix)) == id
}
