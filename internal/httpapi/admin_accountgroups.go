package httpapi

// 本文件实现 Phase C3b Account Groups 域 HTTP 写 handler：
// POST /api/account-groups（upsert）、DELETE /api/account-groups/{group_id}、
// POST /api/accounts/group（bind/unbind）。
//
// 与 C2 Proxy / C3a Auth Users 写一致：
//   - 统一 owner gate（control.Manager.WithWrite(control.DomainAccounts, ...)），
//     Control 未装配 / owner 未 active+go / flag 关闭时返回 503 write_not_enabled；
//     AccountGroups 仓库未装配且存储后端非 JSON 时返回 503 storage_backend_unsupported。
//   - 先 RequireAdmin，再解析/校验 body（malformed JSON 即使 flag 关闭也返回 400），
//     再调用唯一 domain service。
//   - 错误映射为非 /v1 的 {"detail": {...}} envelope：generation/idempotency 冲突 →
//     409；业务校验 → 400；对象不存在 → 404；Accounts 域 fail-closed → 503；取消 →
//     503；其余 → 500（500 不回显内部路径）。
//
// 响应冻结（Vue 兼容）：
//   - upsert：{group, groups, proxy_groups, ...meta}
//   - bind：  {updated, errors, group_id, groups, proxy_groups, items, ...meta}
//   - delete：{deleted, groups, proxy_groups, items, ...meta}
//   - meta：  generation / current_generation / previous_generation / idempotent /
//     degraded
//
// 安全约束：
//   - items 使用 storage.AdminProjectAccounts：仅面向已登录管理员暴露稳定不透明 id
//     与顶层四类上游凭据原文（access_token / refresh_token / cookie / session_token），
//     代理 URL 密码、id_token 与其余嵌套/非白名单密钥仍递归脱敏；未登录与 API Key 请求一律 401/403 拒绝。
//   - bind 错误只回显 token 前 6 字符（Python token[:6] 兼容），不回显完整 token。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// handleAPIAccountGroupUpsert 处理 POST /api/account-groups（创建或更新 account group）。
func (s *Server) handleAPIAccountGroupUpsert(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	actor := accounts.Actor{ID: ""}
	if identity != nil {
		actor.ID = identity.ID
	}

	input, meta, parseErr := parseAccountGroupUpsert(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_group_upsert", "account_group", "", "", "invalid_request", "保存账号分组请求格式错误")
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.accountGroupsWriteReady(w, r) {
		return
	}

	_, isSQL := s.AccountGroups.(*accounts.SQLAccountGroupsRepository)
	groupTarget := strings.TrimSpace(input.ID)
	if groupTarget == "" {
		groupTarget = strings.TrimSpace(input.Name)
	}
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "accounts",
		Action:         "account_group_upsert",
		TargetType:     "account_group",
		TargetID:       groupTarget,
		TargetLabel:    firstNonEmptyAuditStr(input.Name, groupTarget),
		ScopeKind:      ops.ScopeKindSingle,
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_group_upsert", map[string]any{
			"id":             input.ID,
			"name":           input.Name,
			"proxy":          input.Proxy,
			"proxy_group_id": input.ProxyGroupID,
			"enabled":        input.Enabled,
			"notes":          input.Notes,
			"create_only":    input.CreateOnly,
		}),
		Summary: "保存账号分组 " + firstNonEmptyAuditStr(input.Name, groupTarget),
	})
	if !auditOK {
		return
	}

	result, updateErr := s.AccountGroups.Upsert(auditCtx, input, meta, actor)
	if updateErr != nil {
		st, code := classifyAccountGroupWriteErr(updateErr)
		txAudit.RecordFailure(r, updateErr, st, code, "保存账号分组未完成")
		s.writeAccountGroupsUpdateError(w, r, updateErr)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    cleanString(result.Group["id"]),
		TargetLabel: firstNonEmptyAuditStr(cleanString(result.Group["name"]), cleanString(result.Group["id"])),
		Diff: map[string]any{
			"name":    cleanString(result.Group["name"]),
			"enabled": result.Group["enabled"],
			"proxy":   sanitizeProxyAuditURL(cleanString(result.Group["proxy"])),
		},
		Summary: "已保存账号分组 " + firstNonEmptyAuditStr(cleanString(result.Group["name"]), cleanString(result.Group["id"])),
	})
	payload, payloadErr := s.loadAccountGroupsPayloadForAPI(r.Context())
	if payloadErr != nil {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "account_groups_read_failed", "账号分组读取失败，请检查数据库连接后重试", nil)
		return
	}
	if result.Group != nil {
		maskedGroup := make(map[string]any, len(result.Group))
		for k, v := range result.Group {
			maskedGroup[k] = v
		}
		if p, ok := maskedGroup["proxy"].(string); ok && p != "" {
			maskedGroup["proxy"] = proxy.MaskProxyCredentials(p)
		}
		if pgid := proxyGroupIDFromReference(maskedGroup["proxy"]); pgid != "" {
			maskedGroup["proxy_group_id"] = pgid
		} else {
			delete(maskedGroup, "proxy_group_id")
		}
		payload["group"] = maskedGroup
	}
	addAccountGroupsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleAPIAccountGroupDelete 处理 DELETE /api/account-groups/{group_id}。
func (s *Server) handleAPIAccountGroupDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	actor := accounts.Actor{ID: ""}
	if identity != nil {
		actor.ID = identity.ID
	}

	groupID := r.PathValue("group_id")
	meta, parseErr := parseAccountGroupDeleteMeta(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_group_delete", "account_group", groupID, groupID, "invalid_request", "删除账号分组请求格式错误")
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.accountGroupsWriteReady(w, r) {
		return
	}

	_, isSQL := s.AccountGroups.(*accounts.SQLAccountGroupsRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:             "accounts",
		Action:             "account_group_delete",
		TargetType:         "account_group",
		TargetID:           groupID,
		TargetLabel:        groupID,
		ScopeKind:          ops.ScopeKindSingle,
		IdempotencyKey:     meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_group_delete", map[string]any{"id": proxy.SlugID(proxy.StripPrefix(groupID, "group:"))}),
		Summary:            "删除账号分组 " + groupID,
	})
	if !auditOK {
		return
	}

	result, deleteErr := s.AccountGroups.Delete(auditCtx, groupID, meta, actor)
	if deleteErr != nil {
		st, code := classifyAccountGroupWriteErr(deleteErr)
		txAudit.RecordFailure(r, deleteErr, st, code, "删除账号分组未完成")
		s.writeAccountGroupsUpdateError(w, r, deleteErr)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    result.Deleted,
		TargetLabel: result.Deleted,
		Diff:        map[string]any{"deleted": true},
		Summary:     "已删除账号分组 " + result.Deleted,
	})
	payload, payloadErr := s.loadAccountGroupsPayloadForAPI(r.Context())
	if payloadErr != nil {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "account_groups_read_failed", "账号分组读取失败，请检查数据库连接后重试", nil)
		return
	}
	s.enrichAdminAccountRuntime(result.Items, nil)
	payload["deleted"] = result.Deleted
	payload["items"] = result.Items
	addAccountGroupsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleAPIAccountGroupBind 处理 POST /api/accounts/group（bind/unbind）。
func (s *Server) handleAPIAccountGroupBind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	actor := accounts.Actor{ID: ""}
	if identity != nil {
		actor.ID = identity.ID
	}

	input, meta, parseErr := parseAccountGroupBind(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_group_bind", "account", "", "绑定账号分组", "invalid_request", "绑定账号分组请求格式错误")
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.accountGroupsWriteReady(w, r) {
		return
	}

	_, isSQL := s.AccountGroups.(*accounts.SQLAccountGroupsRepository)
	targetCount := len(input.AccountIDs)
	if targetCount == 0 {
		targetCount = len(input.AccessTokens)
	}
	groupLabel := input.GroupID
	if groupLabel == "" {
		groupLabel = "__ungrouped__"
	}
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "accounts",
		Action:         "account_group_bind",
		TargetType:     "account",
		TargetID:       input.GroupID,
		TargetLabel:    groupLabel,
		ScopeKind:      ops.ScopeKindIDs,
		Scope:          map[string]any{"group_id": input.GroupID, "requested_count": targetCount},
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_group_bind", map[string]any{
			"account_ids":     input.AccountIDs,
			"access_tokens":   input.AccessTokens,
			"has_account_ids": input.HasAccountIDs,
			"group_id":        input.GroupID,
		}),
		Summary: fmt.Sprintf("绑定账号至分组 %s（%d 项）", groupLabel, targetCount),
	})
	if !auditOK {
		return
	}

	result, bindErr := s.AccountGroups.Bind(auditCtx, input, meta, actor)
	if bindErr != nil {
		st, code := classifyAccountGroupWriteErr(bindErr)
		txAudit.RecordFailure(r, bindErr, st, code, "绑定账号分组未完成")
		s.writeAccountGroupsUpdateError(w, r, bindErr)
		return
	}
	fbStatus := ops.OpStatusSucceeded
	fbReason := ""
	if result.Updated > 0 && len(result.Errors) > 0 {
		fbStatus = ops.OpStatusPartial
		fbReason = "partial_not_found"
	} else if result.Updated == 0 && len(result.Errors) > 0 {
		fbStatus = ops.OpStatusFailed
		fbReason = "targets_not_found"
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:                fbStatus,
		ReasonCode:            fbReason,
		Diff:                  map[string]any{"group_id": result.GroupID, "updated": result.Updated, "error_count": len(result.Errors)},
		Summary:               fmt.Sprintf("绑定账号至分组 %s：更新 %d，未命中 %d", groupLabel, result.Updated, len(result.Errors)),
		ReleaseIdempotencyKey: result.Updated == 0,
	})
	payload, payloadErr := s.loadAccountGroupsPayloadForAPI(r.Context())
	if payloadErr != nil {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "account_groups_read_failed", "账号分组读取失败，请检查数据库连接后重试", nil)
		return
	}
	s.enrichAdminAccountRuntime(result.Items, nil)
	payload["updated"] = result.Updated
	payload["errors"] = result.Errors
	payload["group_id"] = result.GroupID
	payload["items"] = result.Items
	addAccountGroupsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// accountGroupsWriteReady 校验写入口可用的仓库与后端前提；不满足时写出错误并返回 false。
func (s *Server) accountGroupsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s != nil && s.AccountGroups != nil {
		return true
	}
	if s != nil && s.domainNotReady(storage.DomainAccountGroups) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAccountGroups)
		return false
	}
	if s != nil && s.storage() != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
			"Account Groups 写入仅支持 JSON 存储后端", nil)
		return false
	}
	s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"Account Groups 写入未启用：仓库未装配", nil)
	return false
}

// writeAccountGroupsUpdateError 把 AccountGroupRepository 写返回的错误映射为 HTTP 语义。
func (s *Server) writeAccountGroupsUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		s.writeAccountGroupsError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求", nil)
		return
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		s.writeAuditUnavailable(w, r)
		return
	}
	var unavailable *accounts.UnavailableError
	if errors.As(err, &unavailable) {
		// 不向客户端回显内部错误：其中可能包含文件系统绝对路径或凭据相关上下文。
		if s.Logger != nil {
			s.Logger.Error(map[string]any{"event": "account_groups_unavailable", "error": unavailable.Error()})
		}
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "accounts_unavailable", "Account Groups 写入暂不可用：存储恢复失败", nil)
		return
	}
	var generation *accounts.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeAccountGroupsError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), &generation.Current)
		return
	}
	var idemConflict *accounts.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		s.writeAccountGroupsError(w, r, http.StatusConflict, "idempotency_conflict", idemConflict.Error(), nil)
		return
	}
	var notFound *accounts.NotFoundError
	if errors.As(err, &notFound) {
		s.writeAccountGroupsError(w, r, http.StatusNotFound, "not_found", notFound.Message, nil)
		return
	}
	var cfgNotFound *config.AccountGroupNotFoundError
	if errors.As(err, &cfgNotFound) {
		s.writeAccountGroupsError(w, r, http.StatusNotFound, "not_found", cfgNotFound.Error(), nil)
		return
	}
	var validation *accounts.ValidationError
	if errors.As(err, &validation) {
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var cfgValidation *config.AccountGroupValidationError
	if errors.As(err, &cfgValidation) {
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "validation_error", cfgValidation.Error(), nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "cancelled", "Account Groups 写入已取消", nil)
		return
	}
	// 500 不回显内部错误/绝对路径，仅记录日志供诊断。
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "account_groups_write_failed", "error": err.Error()})
	}
	s.writeAccountGroupsError(w, r, http.StatusInternalServerError, "account_groups_write_failed", "Account Groups 写入失败，请稍后重试", nil)
}

// writeAccountGroupsError 输出非 /v1 的 {"detail": {...}} 错误体（对齐 Settings/Proxy 写错误）。
func (s *Server) writeAccountGroupsError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{
		"error": message,
		"code":  code,
	}
	if generation != nil {
		detail["generation"] = *generation
		detail["current_generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

// addAccountGroupsMeta 把域 generation/idempotency/degraded 元信息合并进写响应。
func addAccountGroupsMeta(payload map[string]any, result accounts.AccountGroupResult) {
	payload["generation"] = result.Generation
	payload["current_generation"] = result.CurrentGeneration
	payload["previous_generation"] = result.PreviousGeneration
	payload["idempotent"] = result.Idempotent
	payload["degraded"] = result.Degraded
}

func classifyAccountGroupWriteErr(err error) (status, code string) {
	var cfgNotFound *config.AccountGroupNotFoundError
	if errors.As(err, &cfgNotFound) {
		return ops.OpStatusRejected, "not_found"
	}
	var cfgValidation *config.AccountGroupValidationError
	if errors.As(err, &cfgValidation) {
		return ops.OpStatusRejected, "validation_error"
	}
	return classifyAccountWriteErr(err)
}

func firstNonEmptyAuditStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// parseAccountGroupUpsert 解析 POST /api/account-groups 的 flat body
// （对齐 Vue：id/name/proxy/proxy_group_id/enabled/notes/create_only）。
func parseAccountGroupUpsert(r *http.Request) (accounts.AccountGroupUpsert, accounts.WriteMeta, error) {
	var raw map[string]any
	meta, err := readAccountGroupWriteBody(r, &raw)
	if err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	var upsert accounts.AccountGroupUpsert
	if upsert.ID, err = strictStringField(raw, "id"); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	if upsert.Name, err = strictStringField(raw, "name"); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	if upsert.Proxy, err = strictStringField(raw, "proxy"); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	if upsert.ProxyGroupID, err = strictStringField(raw, "proxy_group_id"); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	if strings.EqualFold(upsert.Proxy, proxy.SourceDirect) {
		upsert.Proxy = proxy.SourceDirect
		upsert.ProxyGroupID = ""
	}
	if upsert.Enabled, err = strictBoolField(raw, "enabled", true); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	if upsert.Notes, err = strictStringField(raw, "notes"); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	if upsert.CreateOnly, err = strictBoolField(raw, "create_only", false); err != nil {
		return accounts.AccountGroupUpsert{}, meta, err
	}
	return upsert, meta, nil
}

// parseAccountGroupBind 解析 POST /api/accounts/group 请求体
// （支持严格 ID 字段 account_ids 与旧版 access_tokens，两者互斥且禁止空集合；
// group_id 空/__ungrouped__ → 解绑）。
func parseAccountGroupBind(r *http.Request) (accounts.AccountGroupBind, accounts.WriteMeta, error) {
	var raw map[string]any
	meta, err := readAccountGroupWriteBody(r, &raw)
	if err != nil {
		return accounts.AccountGroupBind{}, meta, err
	}
	rawTokens, err := strictStringSliceField(raw, "access_tokens")
	if err != nil {
		return accounts.AccountGroupBind{}, meta, err
	}
	rawAccountIDs, err := strictStringSliceField(raw, "account_ids")
	if err != nil {
		return accounts.AccountGroupBind{}, meta, err
	}
	rawAccountIDsVal, hasAccountIDsKey := raw["account_ids"]
	hasAccountIDs := hasAccountIDsKey && rawAccountIDsVal != nil
	tokens := uniqueStrings(rawTokens)
	var accountIDs []string
	if hasAccountIDs {
		accountIDs = uniqueStrings(rawAccountIDs)
	}
	if len(tokens) > 0 && len(accountIDs) > 0 {
		return accounts.AccountGroupBind{}, meta, errors.New("account_ids 与 access_tokens 不能同时传入")
	}
	if hasAccountIDs {
		if len(accountIDs) == 0 {
			return accounts.AccountGroupBind{}, meta, errors.New("account_ids 不能为空")
		}
	} else if len(tokens) == 0 {
		return accounts.AccountGroupBind{}, meta, errors.New("access_tokens is required")
	}
	rawGroup, err := strictStringField(raw, "group_id")
	if err != nil {
		return accounts.AccountGroupBind{}, meta, err
	}
	groupID := ""
	if rawGroup != "" && rawGroup != "__ungrouped__" {
		groupID = slugID(rawGroup)
	}
	return accounts.AccountGroupBind{
		AccessTokens:  tokens,
		AccountIDs:    accountIDs,
		HasAccountIDs: hasAccountIDs,
		GroupID:       groupID,
	}, meta, nil
}

// parseAccountGroupDeleteMeta 解析 DELETE 请求体（可空）：仅接受 expected_generation /
// idempotency_key 控制元信息，其余字段忽略。
func parseAccountGroupDeleteMeta(r *http.Request) (accounts.WriteMeta, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return accounts.WriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return accounts.WriteMeta{}, nil
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		return accounts.WriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	return accountDomainWriteMetaFrom(raw)
}

// readAccountGroupWriteBody 读取并解析 account groups 写请求体（jsonio.Unmarshal
// 保留大数），同时解析 expected_generation / idempotency_key 控制元信息。
func readAccountGroupWriteBody(r *http.Request, out *map[string]any) (accounts.WriteMeta, error) {
	return readAccountDomainWriteBody(r, out)
}

// accountDomainWriteMetaFrom 从 body 中提取写控制元信息（不写入任何文件）。
// C3b Account Groups 与 C3c Accounts 共用同一套 expected_generation/idempotency_key
// 控制元信息（都属 DomainAccounts 域）。
func accountDomainWriteMetaFrom(raw map[string]any) (accounts.WriteMeta, error) {
	meta := accounts.WriteMeta{}
	if genValue, ok := raw["expected_generation"]; ok {
		gen, err := parseUint64(genValue)
		if err != nil {
			return meta, fmt.Errorf("expected_generation 必须是正整数：%v", err)
		}
		meta.ExpectedGeneration = &gen
	}
	if _, ok := raw["idempotency_key"]; ok {
		key, err := strictStringField(raw, "idempotency_key")
		if err != nil {
			return meta, err
		}
		meta.IdempotencyKey = key
	}
	return meta, nil
}

// strictStringField 解析可选字符串字段：缺失/空返回 ""；字段存在但类型非 string 时
// 返回 400 契约错误（不做静默强转，对齐 Pydantic 严格类型校验）。
func strictStringField(raw map[string]any, field string) (string, error) {
	value, ok := raw[field]
	if !ok || value == nil {
		return "", nil
	}
	text, isString := value.(string)
	if !isString {
		return "", fmt.Errorf("%s 必须是字符串", field)
	}
	return strings.TrimSpace(text), nil
}

// strictBoolField 解析可选布尔字段：缺失返回 fallback；字段存在但类型非 bool 时返回
// 400 契约错误（不做 "true"/"yes"/1 静默强转）。
func strictBoolField(raw map[string]any, field string, fallback bool) (bool, error) {
	value, ok := raw[field]
	if !ok || value == nil {
		return fallback, nil
	}
	flag, isBool := value.(bool)
	if !isBool {
		return false, fmt.Errorf("%s 必须是布尔值", field)
	}
	return flag, nil
}

// strictStringSliceField 解析可选字符串数组字段：缺失返回 nil；字段存在但类型非数组、
// 或含非 string 元素时返回 400 契约错误。元素去空白，空元素跳过。
func strictStringSliceField(raw map[string]any, field string) ([]string, error) {
	value, ok := raw[field]
	if !ok || value == nil {
		return nil, nil
	}
	list, isList := value.([]any)
	if !isList {
		return nil, fmt.Errorf("%s 必须是字符串数组", field)
	}
	out := make([]string, 0, len(list))
	for index, item := range list {
		text, isString := item.(string)
		if !isString {
			return nil, fmt.Errorf("%s[%d] 必须是字符串", field, index)
		}
		text = strings.TrimSpace(text)
		if text != "" {
			out = append(out, text)
		}
	}
	return out, nil
}

// uniqueStrings 保序去重字符串切片（对齐 Python _unique_tokens）。
func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, text := range values {
		if seen[text] {
			continue
		}
		seen[text] = true
		out = append(out, text)
	}
	return out
}
