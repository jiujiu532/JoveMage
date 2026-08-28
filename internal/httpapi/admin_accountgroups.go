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
//   - items 使用 storage.AdminProjectAccounts：暴露顶层 access_token（admin 可见，
//     供列表/编辑定位账号），refresh/id token、cookie 等其余 credential 递归
//     [REDACTED]。
//   - bind 错误只回显 token 前 6 字符（Python token[:6] 兼容），不回显完整 token。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// handleAPIAccountGroupUpsert 处理 POST /api/account-groups（创建或更新 account group）。
func (s *Server) handleAPIAccountGroupUpsert(w http.ResponseWriter, r *http.Request) {
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := accounts.Actor{ID: ""}
	if identity != nil {
		actor.ID = identity.ID
	}

	input, meta, parseErr := parseAccountGroupUpsert(r)
	if parseErr != nil {
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.accountGroupsWriteReady(w, r) {
		return
	}

	var result accounts.AccountGroupResult
	gateErr := s.Control.WithWriteResource(control.DomainAccounts, configResource(s.Config, control.DomainAccounts), r.Context(), func(ctx context.Context) error {
		var innerErr error
		result, innerErr = s.AccountGroups.Upsert(ctx, input, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		s.handleAccountGroupsGateError(w, r, gateErr)
		return
	}
	payload := accountGroupsPayload(s.Config, s.storage().LoadAccounts())
	if result.Group != nil {
		payload["group"] = result.Group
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
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := accounts.Actor{ID: ""}
	if identity != nil {
		actor.ID = identity.ID
	}

	groupID := r.PathValue("group_id")
	meta, parseErr := parseAccountGroupDeleteMeta(r)
	if parseErr != nil {
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.accountGroupsWriteReady(w, r) {
		return
	}

	var result accounts.AccountGroupResult
	gateErr := s.Control.WithWriteResource(control.DomainAccounts, configResource(s.Config, control.DomainAccounts), r.Context(), func(ctx context.Context) error {
		var innerErr error
		result, innerErr = s.AccountGroups.Delete(ctx, groupID, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		s.handleAccountGroupsGateError(w, r, gateErr)
		return
	}
	payload := accountGroupsPayload(s.Config, s.storage().LoadAccounts())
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
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := accounts.Actor{ID: ""}
	if identity != nil {
		actor.ID = identity.ID
	}

	input, meta, parseErr := parseAccountGroupBind(r)
	if parseErr != nil {
		s.writeAccountGroupsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.accountGroupsWriteReady(w, r) {
		return
	}

	var result accounts.AccountGroupResult
	gateErr := s.Control.WithWriteResource(control.DomainAccounts, configResource(s.Config, control.DomainAccounts), r.Context(), func(ctx context.Context) error {
		var innerErr error
		result, innerErr = s.AccountGroups.Bind(ctx, input, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		s.handleAccountGroupsGateError(w, r, gateErr)
		return
	}
	payload := accountGroupsPayload(s.Config, s.storage().LoadAccounts())
	payload["updated"] = result.Updated
	payload["errors"] = result.Errors
	payload["group_id"] = result.GroupID
	payload["items"] = result.Items
	addAccountGroupsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// accountGroupsWriteReady 校验写入口可用的 owner/backend 前提；不满足时写出错误并返回 false。
func (s *Server) accountGroupsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s.Control == nil || s.Control.Owner(control.DomainAccounts) == nil {
		// Control 未装配，或已装配但不含 accounts 域（部分域 manager）：
		// 统一按「未启用」处理，避免 WithWrite 的 unknown-domain 错误落成 500。
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Account Groups 写入未启用：控制面未装配（owner 未激活或 Go 写 flag 关闭）", nil)
		return false
	}
	if s.AccountGroups == nil {
		if s.storage() != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
			s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
				"Account Groups 写入仅支持 JSON 存储后端", nil)
			return false
		}
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Account Groups 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return false
	}
	return true
}

// handleAccountGroupsGateError 处理 control.WithWrite 返回的错误。
func (s *Server) handleAccountGroupsGateError(w http.ResponseWriter, r *http.Request, gateErr error) {
	var denied *state.WriteDeniedError
	if errors.As(gateErr, &denied) {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Account Groups 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return
	}
	if errors.Is(gateErr, context.Canceled) || errors.Is(gateErr, context.DeadlineExceeded) {
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "cancelled", "Account Groups 写入已取消", nil)
		return
	}
	s.writeAccountGroupsUpdateError(w, r, gateErr)
}

// writeAccountGroupsUpdateError 把 AccountGroupRepository 写返回的错误映射为 HTTP 语义。
func (s *Server) writeAccountGroupsUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	var unavailable *accounts.UnavailableError
	if errors.As(err, &unavailable) {
		// 不向客户端回显内部错误：其中可能包含文件系统绝对路径或凭据相关上下文。
		if s.Logger != nil {
			s.Logger.Error(map[string]any{"event": "account_groups_unavailable", "error": unavailable.Error()})
		}
		s.writeAccountGroupsError(w, r, http.StatusServiceUnavailable, "accounts_unavailable", "Account Groups 写入暂不可用：存储恢复失败", nil)
		return
	}
	var stale *config.StaleConfigError
	if errors.As(err, &stale) {
		s.writeAccountGroupsError(w, r, http.StatusConflict, "stale_config",
			"Account Groups 写入被拒绝：配置已被外部修改，需运维恢复配置基线后重试", nil)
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
// （对齐 Python：access_tokens 去空白去重，group_id 空/__ungrouped__ → 解绑）。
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
	tokens := uniqueStrings(rawTokens)
	if len(tokens) == 0 {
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
		AccessTokens: tokens,
		GroupID:      groupID,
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
