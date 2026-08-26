package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件实现管理台 HTTP API 切片（admin-only，Bearer，非 /v1 错误使用 detail envelope）。
// 除 handleAPISettingsPost（C1 Settings 写，经 control.Manager.WithWrite owner gate）
// 外，其余 handler 只读：不写入 accounts/auth_keys/channel_usage/其他 data/ 文件。

func (s *Server) handleAPISettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPISettingsGet(w, r)
	case http.MethodPost:
		s.handleAPISettingsPost(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

func (s *Server) handleAPISettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	config := map[string]any{}
	generation := uint64(0)
	if s.Config != nil {
		config, generation = s.Config.PublicWithGeneration()
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"config":     config,
		"generation": generation,
	})
}

func (s *Server) handleAPIModelCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	accountsRaw := channels.AccountsFromRaw(s.storage().LoadAccounts())
	payload := channels.ModelCatalog(s.registry(), s.Config, accountsRaw)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) handleAPIStorageInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	info := s.storage().Backend()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, info.Payload())
}

// handleAPIAccounts 兼容 Python /api/accounts：GET/HEAD 分页列表（admin projection，
// 仅顶层 access_token raw），POST create/import，DELETE 同步批量删除。
func (s *Server) handleAPIAccounts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPIAccountsList(w, r)
	case http.MethodPost:
		s.handleAPIAccountCreate(w, r)
	case http.MethodDelete:
		s.handleAPIAccountDelete(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// handleAPIAccountsList 兼容 Python GET /api/accounts：分页 + keyword/status/group_id/source_type 筛选。
// 返回的 items 使用 AdminProjectAccounts：递归 secret 投影后只恢复顶层 access_token
// （Vue 需要它建立逐账号 token 映射），cookie / refresh/id token 等其余凭据 [REDACTED]。
func (s *Server) handleAPIAccountsList(w http.ResponseWriter, r *http.Request) {
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	all := s.storage().LoadAccounts()
	query := r.URL.Query()
	filtered := filterAccounts(s.registry(), all, query)
	page, pageSize := parseAccountPage(query)
	start := (page - 1) * pageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":     storage.AdminProjectAccounts(filtered[start:end]),
		"total":     len(filtered),
		"all_total": len(all),
		"page":      page,
		"page_size": pageSize,
	})
}

// handleAPIAccountIDs 兼容 Python GET /api/accounts/ids：按 keyword/status/group_id/source_type
// 筛选并排除 demo 账号，返回全部匹配 access_token（不分页）。
// 这是唯一允许 admin 读取原始 token 的端点；其余端点一律经 storage.ProjectRecords 投影。
func (s *Server) handleAPIAccountIDs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	all := s.storage().LoadAccounts()
	filtered := filterAccounts(s.registry(), all, r.URL.Query())
	tokens := make([]string, 0, len(filtered))
	for _, item := range filtered {
		if item == nil || truthy(item["is_demo"]) {
			continue
		}
		if token := cleanString(item["access_token"]); token != "" {
			tokens = append(tokens, token)
		}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"tokens": tokens,
		"total":  len(tokens),
	})
}

// handleAPIAuthUsers 兼容 Python /api/auth/users：GET/HEAD 只读列表，POST 创建
// role=user 密钥（C3a 写，见 admin_authusers.go）。
func (s *Server) handleAPIAuthUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAuthUsersList(w, r)
	case http.MethodPost:
		s.handleAuthUsersCreate(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// truthy 对齐 Python bool(value)：nil/空串/空集合为 false，布尔/数值/非空字符串按真值处理。
func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case float64:
		return typed != 0
	case float32:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		return len(typed) != 0
	case []string:
		return len(typed) != 0
	case map[string]any:
		return len(typed) != 0
	default:
		return true
	}
}

// handleAPIAccountGroups 兼容 Python GET/HEAD /api/account-groups（列表）与
// POST /api/account-groups（C3b upsert，见 admin_accountgroups.go）。
func (s *Server) handleAPIAccountGroups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
			protocol.WriteError(w, r, err.Status, err.Detail)
			return
		}
		payload := accountGroupsPayload(s.Config, s.storage().LoadAccounts())
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
	case http.MethodPost:
		s.handleAPIAccountGroupUpsert(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// filterAccounts 对齐 Python api/accounts.py _filter_accounts。
func filterAccounts(reg *channels.Registry, items []map[string]any, query map[string][]string) []map[string]any {
	keyword := strings.TrimSpace(firstQuery(query, "keyword"))
	status := strings.TrimSpace(firstQuery(query, "status"))
	groupID := strings.TrimSpace(firstQuery(query, "group_id"))
	sourceType := strings.TrimSpace(firstQuery(query, "source_type"))
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		if !accountMatchesKeyword(item, keyword) {
			continue
		}
		if !accountMatchesStatus(item, status) {
			continue
		}
		if !accountMatchesGroup(item, groupID) {
			continue
		}
		if !accountMatchesSourceType(reg, item, sourceType) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func accountMatchesKeyword(account map[string]any, keyword string) bool {
	needle := strings.ToLower(strings.TrimSpace(keyword))
	if needle == "" {
		return true
	}
	for _, field := range []string{"access_token", "email", "user_id", "type", "source_type", "status", "proxy", "group_id"} {
		if strings.Contains(strings.ToLower(cleanString(account[field])), needle) {
			return true
		}
	}
	return false
}

func accountMatchesStatus(account map[string]any, statusFilter string) bool {
	statusFilter = strings.ToLower(strings.TrimSpace(statusFilter))
	if statusFilter == "" || statusFilter == "all" {
		return true
	}
	status := cleanString(account["status"])
	expected, mapped := map[string]string{
		"normal":   "正常",
		"limited":  "限流",
		"abnormal": "异常",
		"disabled": "禁用",
	}[statusFilter]
	if mapped {
		return status == expected
	}
	return strings.ToLower(status) == statusFilter
}

func accountMatchesGroup(account map[string]any, groupID string) bool {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" || groupID == "all" {
		return true
	}
	current := cleanString(account["group_id"])
	if groupID == "__ungrouped__" {
		return current == ""
	}
	return current == groupID
}

func accountMatchesSourceType(reg *channels.Registry, account map[string]any, sourceType string) bool {
	needle := strings.ToLower(strings.TrimSpace(sourceType))
	if needle == "" || needle == "all" {
		return true
	}
	current := strings.ToLower(cleanString(account["source_type"]))
	if needle == "chatgpt" {
		channelID := accounts.ChannelIDOf(current, cleanString(account["channel_id"]))
		if reg == nil {
			reg = channels.Default()
		}
		_, bypass := reg.BypassIDs()[channelID]
		return !bypass
	}
	return current == needle
}

func parseAccountPage(query map[string][]string) (page, pageSize int) {
	page = 1
	pageSize = 500
	if value := strings.TrimSpace(firstQuery(query, "page")); value != "" {
		if n, err := strconv.Atoi(value); err == nil && n >= 1 {
			page = n
		}
	}
	if value := strings.TrimSpace(firstQuery(query, "page_size")); value != "" {
		if n, err := strconv.Atoi(value); err == nil && n >= 1 {
			pageSize = n
		}
	}
	if pageSize > 500 {
		pageSize = 500
	}
	return page, pageSize
}

// accountGroupsPayload 对齐 Python api/accounts.py _account_group_payload。
// account_groups / proxy_groups 使用 config.Store 的最新 raw 读取（mtime reload），
// 避免外部配置变更后编辑面陈旧；account_count 由调用方传入的 accounts 计算。
func accountGroupsPayload(cfg *config.Store, accounts []map[string]any) map[string]any {
	counts := map[string]int{}
	for _, account := range accounts {
		if account == nil {
			continue
		}
		if groupID := cleanString(account["group_id"]); groupID != "" {
			counts[groupID]++
		}
	}
	groups := make([]map[string]any, 0)
	for _, raw := range cfg.AccountGroups() {
		groupID := slugID(raw["id"])
		if groupID == "" {
			continue
		}
		name := cleanString(raw["name"])
		if name == "" {
			name = groupID
		}
		proxy := accountGroupProxyReference(raw["proxy"], raw["proxy_group_id"])
		groups = append(groups, map[string]any{
			"id":             groupID,
			"name":           name,
			"proxy":          proxy,
			"proxy_group_id": proxyGroupIDFromReference(proxy),
			"enabled":        groupEnabled(raw["enabled"]),
			"notes":          cleanString(raw["notes"]),
			"account_count":  counts[groupID],
		})
	}
	proxyGroups := cfg.ProxyGroups()
	if proxyGroups == nil {
		proxyGroups = []map[string]any{}
	}
	return map[string]any{
		"groups":       groups,
		"proxy_groups": proxyGroups,
	}
}

func accountGroupProxyReference(proxy, proxyGroupID any) string {
	raw := cleanString(proxy)
	if strings.EqualFold(raw, "global") {
		return ""
	}
	if raw != "" {
		return raw
	}
	legacy := cleanString(proxyGroupID)
	if legacy != "" {
		return "group:" + legacy
	}
	return ""
}

func proxyGroupIDFromReference(proxy any) string {
	raw := cleanString(proxy)
	if !strings.HasPrefix(strings.ToLower(raw), "group:") {
		return ""
	}
	return cleanString(strings.SplitN(raw, ":", 2)[1])
}

func slugID(value any) string {
	var b strings.Builder
	for _, ch := range strings.ToLower(cleanString(value)) {
		switch {
		case ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_':
			b.WriteRune(ch)
		case unicode.IsSpace(ch):
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-_")
}

func groupEnabled(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return true
}

func cleanString(value any) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func firstQuery(query map[string][]string, key string) string {
	if query == nil {
		return ""
	}
	values := query[key]
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
