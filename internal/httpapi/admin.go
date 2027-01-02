package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件实现管理台 HTTP API 切片（仅管理员会话 Cookie + 写操作 CSRF/同源校验，非 /v1 错误使用 detail envelope）。
// 除 handleAPISettingsPost（配置更新写路径）外，其余 handler 只读：不写入 accounts/auth_keys/channel_usage/其他 data/ 文件。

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
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	cfgMap := map[string]any{}
	generation := uint64(0)
	cfg := s.config()
	if cfg != nil {
		cfgMap, generation = cfg.PublicWithGeneration()
	}
	if err := s.enrichSettingsWithIPPolicy(r.Context(), cfgMap); err != nil {
		s.writeIPPolicyStoreError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"config":     cfgMap,
		"generation": generation,
	})
}

func (s *Server) handleAPIModelCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	payload := channels.ModelCatalogWithWired(s.registry(), s.config(), s.catalogAccounts(), s.WiredChannels)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

func (s *Server) handleAPIStorageInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	info := s.storage().Backend()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, info.Payload())
}

// handleAPIAccounts 兼容 Python /api/accounts：GET/HEAD 分页列表（已登录管理员投影，
// 支持查看四类上游凭据原文与稳定 id），POST create/import，DELETE 同步批量删除。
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

type sqlRawAccountsReader interface {
	LoadRawAccounts(ctx context.Context) ([]map[string]any, error)
}

type sqlRawAccountsWithGenerationReader interface {
	LoadRawAccountsWithGeneration(ctx context.Context) ([]map[string]any, uint64, error)
}

type sqlAccountGroupsReader interface {
	LoadAccountGroups(ctx context.Context) ([]map[string]any, error)
}

func (s *Server) loadAccountsForAPI(ctx context.Context) ([]map[string]any, error) {
	if s != nil {
		s.runtimeMu.RLock()
		accRepo := s.AccountsRepo
		grpRepo := s.AccountGroups
		s.runtimeMu.RUnlock()
		if reader, ok := accRepo.(sqlRawAccountsReader); ok && reader != nil {
			return reader.LoadRawAccounts(ctx)
		}
		if reader, ok := grpRepo.(sqlRawAccountsReader); ok && reader != nil {
			return reader.LoadRawAccounts(ctx)
		}
	}
	return s.storage().LoadAccounts(), nil
}

func safeRepoGeneration(fn func() uint64) (gen uint64, ok bool) {
	defer func() {
		if recover() != nil {
			gen = 0
			ok = false
		}
	}()
	return fn(), true
}

func (s *Server) loadAccountsWithGenerationForAPI(ctx context.Context) ([]map[string]any, *uint64, error) {
	if s != nil {
		s.runtimeMu.RLock()
		accRepo := s.AccountsRepo
		grpRepo := s.AccountGroups
		s.runtimeMu.RUnlock()
		if reader, ok := accRepo.(sqlRawAccountsWithGenerationReader); ok && reader != nil {
			items, gen, err := reader.LoadRawAccountsWithGeneration(ctx)
			if err != nil {
				return nil, nil, err
			}
			return items, &gen, nil
		}
		if reader, ok := grpRepo.(sqlRawAccountsWithGenerationReader); ok && reader != nil {
			items, gen, err := reader.LoadRawAccountsWithGeneration(ctx)
			if err != nil {
				return nil, nil, err
			}
			return items, &gen, nil
		}
		if reader, ok := accRepo.(sqlRawAccountsReader); ok && reader != nil {
			items, err := reader.LoadRawAccounts(ctx)
			if err != nil {
				return nil, nil, err
			}
			if gen, ok := safeRepoGeneration(accRepo.Generation); ok {
				return items, &gen, nil
			}
			return items, nil, nil
		}
		if reader, ok := grpRepo.(sqlRawAccountsReader); ok && reader != nil {
			items, err := reader.LoadRawAccounts(ctx)
			if err != nil {
				return nil, nil, err
			}
			if gen, ok := safeRepoGeneration(grpRepo.Generation); ok {
				return items, &gen, nil
			}
			return items, nil, nil
		}
		items := s.storage().LoadAccounts()
		if accRepo != nil {
			if gen, ok := safeRepoGeneration(accRepo.Generation); ok {
				return items, &gen, nil
			}
		}
		if grpRepo != nil {
			if gen, ok := safeRepoGeneration(grpRepo.Generation); ok {
				return items, &gen, nil
			}
		}
		return items, nil, nil
	}
	return s.storage().LoadAccounts(), nil, nil
}

func (s *Server) loadAccountGroupsPayloadForAPI(ctx context.Context) (map[string]any, error) {
	accs, err := s.loadAccountsForAPI(ctx)
	if err != nil {
		return nil, err
	}
	if s != nil {
		s.runtimeMu.RLock()
		grpRepo := s.AccountGroups
		accRepo := s.AccountsRepo
		s.runtimeMu.RUnlock()
		if reader, ok := grpRepo.(sqlAccountGroupsReader); ok && reader != nil {
			rawGroups, grpErr := reader.LoadAccountGroups(ctx)
			if grpErr != nil {
				return nil, grpErr
			}
			return accountGroupsPayloadFromRaw(s.config(), rawGroups, accs), nil
		}
		if reader, ok := accRepo.(sqlAccountGroupsReader); ok && reader != nil {
			rawGroups, grpErr := reader.LoadAccountGroups(ctx)
			if grpErr != nil {
				return nil, grpErr
			}
			return accountGroupsPayloadFromRaw(s.config(), rawGroups, accs), nil
		}
	}
	return accountGroupsPayload(s.config(), accs), nil
}

// handleAPIAccountsList 兼容 Python GET /api/accounts：分页 + keyword/status/status_mode/group_id/source_type/channel 筛选。
// 返回的 items 使用 AdminProjectAccounts：保留稳定不透明 id 与顶层四类上游凭据原文
// （access_token / refresh_token / cookie / session_token）供已登录管理员按需查看与管理，
// 代理密码、嵌套敏感字段与非白名单密钥仍严格脱敏。
func (s *Server) handleAPIAccountsList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	query := r.URL.Query()
	statusMode, modeErr := parseAccountStatusMode(query)
	if modeErr != nil {
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", modeErr.Error(), nil)
		return
	}
	if s.AccountsRepo == nil && s.domainNotReady(storage.DomainAccounts) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
		return
	}
	asOf := adminAccountsClock().UTC()
	all, generation, err := s.loadAccountsWithGenerationForAPI(r.Context())
	if err != nil {
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "accounts_read_failed", "账号数据读取失败，请检查数据库连接后重试", nil)
		return
	}
	runtimeMap := s.accountRuntimeSnapshotMap()
	filtered := filterAccountsWithEffective(s.registry(), all, runtimeMap, query, statusMode, asOf)
	page, pageSize := parseAccountPage(query)
	start := (page - 1) * pageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + pageSize
	if end > len(filtered) {
		end = len(filtered)
	}
	pageRows := filtered[start:end]
	pageSlice := make([]map[string]any, len(pageRows))
	pageClassifications := make([]accounts.EffectiveClassification, len(pageRows))
	for i, row := range pageRows {
		pageSlice[i] = row.raw
		pageClassifications[i] = row.cls
	}
	projected := storage.AdminProjectAccounts(pageSlice)
	s.enrichAdminAccountRuntimeAt(projected, pageSlice, runtimeMap, pageClassifications, asOf)
	payload := map[string]any{
		"items":     projected,
		"total":     len(filtered),
		"all_total": len(all),
		"page":      page,
		"page_size": pageSize,
		"as_of":     asOf.Format(time.RFC3339),
	}
	if generation != nil {
		payload["generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// enrichAdminAccountRuntime 将号池实时运行态（id、status、quota、image_quota_unknown、is_codex、
// 当日已生图张数、双轨冷却、人工验证暂停与统一有效状态）附加到管理员账号列表投影中，
// 保证管理台展示与操作使用的 ID 及实时配额/状态与号池完全一致。
func (s *Server) enrichAdminAccountRuntime(projected []map[string]any, rawSlice []map[string]any) {
	s.enrichAdminAccountRuntimeAt(projected, rawSlice, s.accountRuntimeSnapshotMap(), nil, adminAccountsClock().UTC())
}

func (s *Server) enrichAdminAccountRuntimeAt(
	projected []map[string]any,
	rawSlice []map[string]any,
	runtimeMap map[string]accounts.AccountSnapshot,
	classifications []accounts.EffectiveClassification,
	now time.Time,
) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	today := accounts.DailyImageDateInShanghai(now)
	reg := s.registry()
	for i, item := range projected {
		if item == nil {
			continue
		}
		var (
			rawRef   map[string]any
			snap     accounts.AccountSnapshot
			ok       bool
			fromPool bool
		)
		if i < len(rawSlice) {
			rawRef = rawSlice[i]
		}
		if len(runtimeMap) > 0 {
			if rawRef != nil {
				if found := accounts.LookupRuntimeSnapshot(rawRef, runtimeMap); found != nil {
					snap = *found
					ok = true
				}
			}
			if !ok {
				if found := accounts.LookupRuntimeSnapshot(item, runtimeMap); found != nil {
					snap = *found
					ok = true
				}
			}
			fromPool = ok
		} else if s != nil && s.Accounts != nil {
			if id := cleanString(item["id"]); id != "" {
				snap, ok = s.Accounts.GetAccount(id)
			}
			if !ok && rawRef != nil {
				if rawSnap, rawOK := accounts.SnapshotFromRaw(rawRef); rawOK && rawSnap.Identity() != "" {
					snap, ok = s.Accounts.GetAccount(rawSnap.Identity())
				}
			}
			if !ok {
				if tok := cleanString(item["access_token"]); tok != "" {
					snap, ok = s.Accounts.GetAccount(tok)
				} else if sess := cleanString(item["session_token"]); sess != "" {
					snap, ok = s.Accounts.GetAccount(sess)
				}
			}
			fromPool = ok
		}
		if !ok && rawRef != nil {
			snap, ok = accounts.SnapshotFromRaw(rawRef)
		}

		// 先按原始记录与运行态快照计算统一有效分类与计量状态，避免后续回填覆盖原始负值无限额标记。
		var cls accounts.EffectiveClassification
		if i < len(classifications) && classifications[i].EffectiveStatus != "" {
			cls = classifications[i]
		} else {
			sourceRaw := rawRef
			if sourceRaw == nil {
				sourceRaw = item
			}
			var rtPtr *accounts.AccountSnapshot
			if fromPool {
				copySnap := snap
				rtPtr = &copySnap
			}
			cls = accounts.ClassifyEffectiveAccount(sourceRaw, rtPtr, reg, now)
		}

		if ok {
			if id := accounts.StableOpaqueAccountID(rawRef, &snap); id != "" {
				item["id"] = id
			} else if id := snap.Identity(); id != "" {
				item["id"] = id
			}
			if fromPool {
				if snap.Status != "" {
					item["status"] = snap.Status
				}
				// 无限额账号（原始 quota < 0 且无更晚远程探活覆盖）严禁用 SnapshotFromRaw 截断出的 0 覆写 quota。
				if !cls.QuotaUnlimited {
					item["quota"] = snap.Quota
				}
				item["image_quota_unknown"] = snap.ImageQuotaUnknown
			}
			item["is_codex"] = snap.IsCodex
			if snap.DailyImageDate == today && snap.DailyImageCount > 0 {
				item["daily_image_count"] = snap.DailyImageCount
			} else {
				item["daily_image_count"] = 0
			}
			if snap.InImageCooldown(now) {
				item["image_cooldown_until"] = snap.ImageCooldownUntil.UTC().Format(time.RFC3339)
			} else {
				delete(item, "image_cooldown_until")
			}
			if snap.InUploadCooldown(now) {
				item["upload_cooldown_until"] = snap.UploadCooldownUntil.UTC().Format(time.RFC3339)
			} else {
				delete(item, "upload_cooldown_until")
			}
			if snap.IsVerificationPaused() {
				item["verification_required"] = true
				if strings.TrimSpace(snap.VerificationReason) != "" {
					item["verification_reason"] = snap.VerificationReason
				}
			} else {
				delete(item, "verification_required")
				delete(item, "verification_reason")
			}
		}

		item["effective_status"] = cls.EffectiveStatus
		item["reason_code"] = cls.ReasonCode
		item["meter_kind"] = cls.MeterKind
		item["quota_state"] = cls.QuotaState()
		if valPtr := cls.QuotaValuePtr(); valPtr != nil {
			item["quota_value"] = *valPtr
		} else {
			item["quota_value"] = nil
		}
	}
}

// handleAPIAccountIDs 兼容 Python GET /api/accounts/ids：按 keyword/status/status_mode/group_id/source_type/channel
// 筛选并排除 demo 账号，返回全部匹配标识（不分页）。
//   - 默认与 id_mode=legacy 保持旧版 {tokens, total, as_of} 响应契约；
//   - id_mode=opaque 仅返回去重、顺序稳定的不透明 ID 列表 {id_mode, account_ids, total, as_of}，
//     严禁包含 tokens 字段或任何 access_token/session_token/cookie 原文。
// 当 status_mode=effective 时与 /api/accounts?status_mode=effective 复用完全一致的有效状态筛选逻辑。
func (s *Server) handleAPIAccountIDs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	query := r.URL.Query()
	statusMode, modeErr := parseAccountStatusMode(query)
	if modeErr != nil {
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", modeErr.Error(), nil)
		return
	}
	idMode, idModeErr := parseAccountIDMode(query)
	if idModeErr != nil {
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", idModeErr.Error(), nil)
		return
	}
	if s.AccountsRepo == nil && s.domainNotReady(storage.DomainAccounts) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
		return
	}
	asOf := adminAccountsClock().UTC()
	all, err := s.loadAccountsForAPI(r.Context())
	if err != nil {
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "accounts_read_failed", "账号数据读取失败，请检查数据库连接后重试", nil)
		return
	}
	runtimeMap := s.accountRuntimeSnapshotMap()
	filtered := filterAccountsWithEffective(s.registry(), all, runtimeMap, query, statusMode, asOf)
	if idMode == "opaque" {
		seen := make(map[string]struct{}, len(filtered))
		accountIDs := make([]string, 0, len(filtered))
		for _, row := range filtered {
			item := row.raw
			if item == nil || truthy(item["is_demo"]) {
				continue
			}
			rtSnap := accounts.LookupRuntimeSnapshot(item, runtimeMap)
			id := accounts.StableOpaqueAccountID(item, rtSnap)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			accountIDs = append(accountIDs, id)
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"id_mode":     "opaque",
			"account_ids": accountIDs,
			"total":       len(accountIDs),
			"as_of":       asOf.Format(time.RFC3339),
		})
		return
	}

	tokens := make([]string, 0, len(filtered))
	for _, row := range filtered {
		item := row.raw
		if item == nil || truthy(item["is_demo"]) {
			continue
		}
		if token := cleanString(item["access_token"]); token != "" {
			tokens = append(tokens, token)
		} else if snap, ok := accounts.SnapshotFromRaw(item); ok && snap.Identity() != "" {
			tokens = append(tokens, snap.Identity())
		} else if rawID := cleanString(item["id"]); rawID != "" {
			tokens = append(tokens, rawID)
		}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"tokens": tokens,
		"total":  len(tokens),
		"as_of":  asOf.Format(time.RFC3339),
	})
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
		if _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		if s.AccountGroups == nil && s.domainNotReady(storage.DomainAccountGroups) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAccountGroups)
			return
		}
		payload, err := s.loadAccountGroupsPayloadForAPI(r.Context())
		if err != nil {
			s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "account_groups_read_failed", "账号分组读取失败，请检查数据库连接后重试", nil)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
	case http.MethodPost:
		s.handleAPIAccountGroupUpsert(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

type classifiedAccountRow struct {
	raw map[string]any
	cls accounts.EffectiveClassification
}

func parseAccountStatusMode(query map[string][]string) (string, error) {
	if query == nil {
		return "stored", nil
	}
	values := query["status_mode"]
	if len(values) == 0 {
		return "stored", nil
	}
	if len(values) > 1 {
		return "", fmt.Errorf("status_mode 不支持重复参数")
	}
	mode := strings.ToLower(strings.TrimSpace(values[0]))
	switch mode {
	case "", "stored":
		return "stored", nil
	case "effective":
		return "effective", nil
	default:
		return "", fmt.Errorf("status_mode 仅支持 stored 或 effective")
	}
}

func parseAccountIDMode(query map[string][]string) (string, error) {
	if query == nil {
		return "legacy", nil
	}
	values := query["id_mode"]
	if len(values) == 0 {
		return "legacy", nil
	}
	if len(values) > 1 {
		return "", fmt.Errorf("id_mode 不支持重复参数")
	}
	mode := strings.ToLower(strings.TrimSpace(values[0]))
	switch mode {
	case "legacy":
		return "legacy", nil
	case "opaque":
		return "opaque", nil
	default:
		return "", fmt.Errorf("id_mode 仅支持 legacy 或 opaque")
	}
}

// filterAccountsWithEffective 在固定 asOf 与轻量运行态映射下先计算有效状态、再按 status_mode 与多维条件筛选。
// /api/accounts 与 /api/accounts/ids 共用本函数，保证列表与 IDs 集合严格一致。
func filterAccountsWithEffective(
	reg *channels.Registry,
	items []map[string]any,
	runtimeMap map[string]accounts.AccountSnapshot,
	query map[string][]string,
	statusMode string,
	asOf time.Time,
) []classifiedAccountRow {
	keyword := strings.TrimSpace(firstQuery(query, "keyword"))
	status := strings.TrimSpace(firstQuery(query, "status"))
	groupID := strings.TrimSpace(firstQuery(query, "group_id"))
	sourceType := strings.TrimSpace(firstQuery(query, "source_type"))
	channelParam := strings.TrimSpace(firstQuery(query, "channel"))

	out := make([]classifiedAccountRow, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		if !accountMatchesKeyword(item, keyword) {
			continue
		}
		if !accountMatchesGroup(item, groupID) {
			continue
		}
		if !accountMatchesSourceType(reg, item, sourceType) {
			continue
		}
		if !accountMatchesSourceType(reg, item, channelParam) {
			continue
		}
		runtimeSnap := accounts.LookupRuntimeSnapshot(item, runtimeMap)
		cls := accounts.ClassifyEffectiveAccount(item, runtimeSnap, reg, asOf)
		if statusMode == "effective" {
			if !accountMatchesEffectiveStatus(cls.EffectiveStatus, status) {
				continue
			}
		} else if !accountMatchesStatus(item, status) {
			continue
		}
		out = append(out, classifiedAccountRow{raw: item, cls: cls})
	}
	return out
}

// filterAccounts 保留原有 stored 筛选签名供旧内部调用与单测兼容。
func filterAccounts(reg *channels.Registry, items []map[string]any, query map[string][]string) []map[string]any {
	rows := filterAccountsWithEffective(reg, items, nil, query, "stored", adminAccountsClock().UTC())
	out := make([]map[string]any, len(rows))
	for i, row := range rows {
		out[i] = row.raw
	}
	return out
}

func accountMatchesEffectiveStatus(effectiveStatus, statusFilter string) bool {
	filter := strings.ToLower(strings.TrimSpace(statusFilter))
	if filter == "" || filter == "all" {
		return true
	}
	switch filter {
	case "normal", "正常":
		return effectiveStatus == accounts.EffectiveStatusNormal
	case "limited", "限流":
		return effectiveStatus == accounts.EffectiveStatusLimited
	case "abnormal", "异常":
		return effectiveStatus == accounts.EffectiveStatusAbnormal
	case "disabled", "禁用":
		return effectiveStatus == accounts.EffectiveStatusDisabled
	default:
		return effectiveStatus == filter
	}
}

func accountMatchesKeyword(account map[string]any, keyword string) bool {
	needle := strings.ToLower(strings.TrimSpace(keyword))
	if needle == "" {
		return true
	}
	for _, field := range []string{"id", "access_token", "email", "user_id", "type", "source_type", "status", "proxy", "group_id"} {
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
	if accounts.IsRetainedChannelID(needle) {
		_, cid, ok := accounts.ResolveAccountSourceAndChannel(current, cleanString(account["channel_id"]))
		return ok && cid == needle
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
	var rawGroups []map[string]any
	if cfg != nil {
		rawGroups = cfg.AccountGroups()
	}
	return accountGroupsPayloadFromRaw(cfg, rawGroups, accounts)
}

func accountGroupsPayloadFromRaw(cfg *config.Store, rawGroups []map[string]any, accounts []map[string]any) map[string]any {
	counts := map[string]int{}
	for _, account := range accounts {
		if account == nil {
			continue
		}
		if groupID := cleanString(account["group_id"]); groupID != "" {
			counts[groupID]++
		}
	}
	groups := make([]map[string]any, 0, len(rawGroups))
	for _, raw := range rawGroups {
		groupID := slugID(raw["id"])
		if groupID == "" {
			continue
		}
		name := cleanString(raw["name"])
		if name == "" {
			name = groupID
		}
		rawProxy := accountGroupProxyReference(raw["proxy"], raw["proxy_group_id"])
		groups = append(groups, map[string]any{
			"id":             groupID,
			"name":           name,
			"proxy":          proxy.MaskProxyCredentials(rawProxy),
			"proxy_group_id": proxyGroupIDFromReference(rawProxy),
			"enabled":        groupEnabled(raw["enabled"]),
			"notes":          cleanString(raw["notes"]),
			"account_count":  counts[groupID],
		})
	}
	var proxyGroups []map[string]any
	if cfg != nil {
		proxyGroups = maskProxyGroupList(cfg.ProxyGroups())
	}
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
