package httpapi

// 本文件实现 Phase C3c Accounts 域 HTTP 写 handler：
// POST /api/accounts（create/import）、POST /api/accounts/update（patch）、
// POST /api/accounts/batch-update（status 批量，仅 as_task=false）、
// DELETE /api/accounts（批量删除，仅 as_task=false）。
//
// 与 C3b Account Groups 写一致：
//   - 统一 owner gate（control.Manager.WithWrite(control.DomainAccounts, ...)），
//     Control 未装配 / owner 未 active+go / flag 关闭时返回 503 write_not_enabled；
//     Accounts 仓库未装配且存储后端非 JSON 时返回 503 storage_backend_unsupported。
//   - 先 RequireAdmin，再解析/校验 body（malformed JSON 即使 flag 关闭也返回 400），
//     再调用唯一 domain service。
//   - 错误映射为非 /v1 的 {"detail": {...}} envelope。
//   - `as_task=true`（batch-update / delete）→ 501 task_owner_python：异步任务路径仍由
//     Python owner 提供，Go 不创建任务。
//
// 响应冻结（Vue/Python 兼容）：
//   - create：      {added,skipped,items,refreshed,errors,refresh_deferred?,...meta}
//   - update：      {item,items,...meta}
//   - batch-update：{updated,errors,items,...meta}
//   - delete：      {removed,items(空),...meta}
//   - meta：        generation / current_generation / previous_generation / idempotent /
//     degraded
//
// 安全约束：
//   - items/item 使用 storage.AdminProjectAccounts：仅面向已登录管理员暴露稳定不透明 id
//     与顶层四类上游凭据原文（access_token / refresh_token / cookie / session_token），
//     代理 URL 密码与其余嵌套/非白名单密钥仍递归脱敏；未登录与 API Key 请求一律 401/403 拒绝。
//   - batch 缺失 token 错误只返回 credential-free opaque identity，最多 50 条。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// handleAPIAccountCreate 处理 POST /api/accounts（create/import）。
func (s *Server) handleAPIAccountCreate(w http.ResponseWriter, r *http.Request) {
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
	input, meta, parseErr := parseAccountCreateBody(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_import", "account", "", "导入账号", "invalid_request", "导入账号请求格式错误")
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if err := s.validateAccountCreateItems(r.Context(), input.Accounts); err != nil {
		st, code := classifyAccountWriteErr(err)
		if st == ops.OpStatusRejected {
			s.recordRejectedSyncAudit(r, identity, "accounts", "account_import", "account", "", "导入账号", code, "导入账号参数校验未通过")
		}
		s.writeAccountsUpdateError(w, r, err)
		return
	}
	if !s.accountsWriteReady(w, r) {
		return
	}
	_, isSQL := s.AccountsRepo.(*accounts.SQLAccountsRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:      "accounts",
		Action:      "account_import",
		TargetType:  "account",
		TargetLabel: "导入账号",
		ScopeKind:   ops.ScopeKindIDs,
		Scope:       map[string]any{"requested_count": len(input.Tokens) + len(input.Accounts)},
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_import", map[string]any{
			"tokens":       input.Tokens,
			"accounts":     input.Accounts,
			"refresh":      input.Refresh,
			"return_items": input.ReturnItems,
		}),
		Summary: fmt.Sprintf("导入账号（提交 %d 项）", len(input.Tokens)+len(input.Accounts)),
	})
	if !auditOK {
		return
	}
	result, createErr := s.AccountsRepo.Create(auditCtx, input, meta, actor)
	if createErr != nil {
		st, code := classifyAccountWriteErr(createErr)
		txAudit.RecordFailure(r, createErr, st, code, "导入账号未完成")
		s.writeAccountsUpdateError(w, r, createErr)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status: ops.OpStatusSucceeded,
		Diff: map[string]any{
			"added":   result.Added,
			"skipped": result.Skipped,
		},
		Summary:               fmt.Sprintf("导入账号：新增 %d，跳过 %d", result.Added, result.Skipped),
		ReleaseIdempotencyKey: result.Added == 0,
	})
	s.enrichAdminAccountRuntime(result.Items, nil)
	payload := map[string]any{
		"added":     result.Added,
		"skipped":   result.Skipped,
		"items":     result.Items,
		"refreshed": result.Refreshed,
		"errors":    stringSliceOrEmpty(result.Errors),
	}
	if result.RefreshDeferred {
		payload["refresh_deferred"] = true
	}
	addAccountsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleAPIAccountUpdate 处理 POST /api/accounts/update（patch 显式字段）。
func (s *Server) handleAPIAccountUpdate(w http.ResponseWriter, r *http.Request) {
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
	input, meta, parseErr := parseAccountUpdateBody(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_update", "account", "", "更新账号", "invalid_request", "更新账号请求格式错误")
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	safeTargetID := safeAccountUpdateAuditTarget(input)
	safeTargetLabel := firstNonEmptyAuditStr(safeTargetID, "更新账号")
	if err := s.validateAccountUpdateInput(r.Context(), input); err != nil {
		st, code := classifyAccountWriteErr(err)
		if st == ops.OpStatusRejected {
			s.recordRejectedSyncAudit(r, identity, "accounts", "account_update", "account", safeTargetID, safeTargetLabel, code, "更新账号参数校验未通过")
		}
		s.writeAccountsUpdateError(w, r, err)
		return
	}
	if !s.accountsWriteReady(w, r) {
		return
	}
	_, isSQL := s.AccountsRepo.(*accounts.SQLAccountsRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:             "accounts",
		Action:             "account_update",
		TargetType:         "account",
		TargetID:           safeTargetID,
		TargetLabel:        safeTargetLabel,
		ScopeKind:          ops.ScopeKindSingle,
		IdempotencyKey:     meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_update", input),
		Summary:            "更新账号信息",
	})
	if !auditOK {
		return
	}
	result, updateErr := s.AccountsRepo.Update(auditCtx, input, meta, actor)
	if updateErr != nil {
		st, code := classifyAccountWriteErr(updateErr)
		txAudit.RecordFailure(r, updateErr, st, code, "更新账号未完成")
		s.writeAccountsUpdateError(w, r, updateErr)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:                ops.OpStatusSucceeded,
		TargetID:              cleanString(result.Item["id"]),
		TargetLabel:           firstNonEmptyAccountAuditLabel(result.Item, safeTargetLabel),
		Summary:               "已更新账号信息",
		ReleaseIdempotencyKey: result.Updated == 0,
	})
	if result.Item != nil {
		s.enrichAdminAccountRuntime([]map[string]any{result.Item}, nil)
	}
	s.enrichAdminAccountRuntime(result.Items, nil)
	payload := map[string]any{
		"item":  result.Item,
		"items": result.Items,
	}
	addAccountsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleAPIAccountClearCooldown 处理 POST /api/accounts/{id}/clear-cooldown：
// 管理员一键解除指定账号的生图冷却、上传冷却、人工验证暂停、历史限流/已知零余额阻断及 CooldownTracker 记录。
func (s *Server) handleAPIAccountClearCooldown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	accountID := strings.TrimSpace(r.PathValue("id"))
	if accountID == "" {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_clear_cooldown", "account", "", "", "invalid_request", "解除账号冷却缺少账号 ID")
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", "账号 ID 不能为空", nil)
		return
	}

	var (
		canonicalID string
		channelID   string
		isCodex     bool
		clearedDisk bool
		clearedPool bool
		updatedItem map[string]any
		txAudit     *txAuditHandle
		memAudit    *syncAuditSession
	)

	if s.AccountsRepo != nil {
		_, isSQL := s.AccountsRepo.(*accounts.SQLAccountsRepository)
		var (
			auditCtx context.Context
			auditOK  bool
		)
		auditCtx, txAudit, auditOK = s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
			Module:             "accounts",
			Action:             "account_clear_cooldown",
			TargetType:         "account",
			TargetID:           accountID,
			TargetLabel:        accountID,
			ScopeKind:          ops.ScopeKindSingle,
			RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_clear_cooldown", map[string]any{"account_id": accountID}),
			Summary:            "解除账号冷却/限流状态 " + accountID,
		})
		if !auditOK {
			return
		}
		actor := accounts.Actor{}
		if identity != nil {
			actor.ID = identity.ID
		}
		res, clearErr := s.AccountsRepo.ClearCooldown(auditCtx, accountID, actor)
		if clearErr != nil {
			st, code := classifyAccountWriteErr(clearErr)
			txAudit.RecordFailure(r, clearErr, st, code, "解除账号冷却未完成")
			s.writeAccountsUpdateError(w, r, clearErr)
			return
		}
		canonicalID = res.AccountID
		channelID = res.ChannelID
		isCodex = res.IsCodex
		clearedDisk = res.ClearedDisk
		clearedPool = res.ClearedPool
		updatedItem = res.Item
	} else {
		if s.domainNotReady(storage.DomainAccounts) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
			return
		}
		if s.Accounts == nil {
			s.writeAccountsError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "账号池尚未初始化", nil)
			return
		}
		snap, found := s.Accounts.GetAccountByStrictID(accountID)
		if !found {
			s.recordRejectedSyncAudit(r, identity, "accounts", "account_clear_cooldown", "account", accountID, accountID, "not_found", "解除账号冷却未找到指定账号")
			s.writeAccountsError(w, r, http.StatusNotFound, "not_found", "未找到指定账号", nil)
			return
		}
		var auditOK bool
		memAudit, auditOK = s.beginStrictSyncAudit(w, r, identity, ops.SyncOperationInput{
			Module:      "accounts",
			Action:      "account_clear_cooldown",
			TargetType:  "account",
			TargetID:    snap.Identity(),
			TargetLabel: firstNonEmptyAccountAuditLabel(snap.Fields, snap.Identity()),
			ScopeKind:   ops.ScopeKindSingle,
			Summary:     "解除账号冷却/限流状态 " + snap.Identity(),
		})
		if !auditOK {
			return
		}
		canonicalID = snap.Identity()
		channelID = snap.ChannelID
		isCodex = snap.IsCodex
		clearedPool = s.Accounts.ClearAccountCooldown(canonicalID)
	}

	clearedTracker := false
	if s.Cooldown != nil {
		clearedTracker = s.Cooldown.ClearAccount(channelID, canonicalID)
	}

	item := s.projectClearedAdminAccount(canonicalID, updatedItem)
	if s.Accounts != nil {
		if latestSnap, latestOK := s.Accounts.GetAccount(canonicalID); latestOK {
			canonicalID = latestSnap.Identity()
			channelID = latestSnap.ChannelID
			isCodex = latestSnap.IsCodex
		}
	}

	if txAudit != nil {
		txAudit.FinalizeFallback(w, r, false, ops.FinalizeSyncInput{
			Status:      ops.OpStatusSucceeded,
			TargetID:    canonicalID,
			TargetLabel: firstNonEmptyAccountAuditLabel(item, canonicalID),
			Diff: map[string]any{
				"cleared_disk":    clearedDisk,
				"cleared_pool":    clearedPool,
				"cleared_tracker": clearedTracker,
			},
			Summary: "已解除账号冷却/限流状态 " + canonicalID,
		})
	} else if memAudit != nil {
		memAudit.Finalize(w, r, ops.FinalizeSyncInput{
			Status:      ops.OpStatusSucceeded,
			TargetID:    canonicalID,
			TargetLabel: firstNonEmptyAccountAuditLabel(item, canonicalID),
			Diff: map[string]any{
				"cleared_pool":    clearedPool,
				"cleared_tracker": clearedTracker,
			},
			Summary: "已解除账号冷却/限流状态 " + canonicalID,
		})
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"cleared":         clearedDisk || clearedPool || clearedTracker,
		"account_id":      canonicalID,
		"channel_id":      channelID,
		"is_codex":        isCodex,
		"cleared_disk":    clearedDisk,
		"cleared_pool":    clearedPool,
		"cleared_tracker": clearedTracker,
		"item":            item,
	})
}

// projectClearedAdminAccount 生成清除冷却后的最新管理员投影（复用 AdminProjectAccounts + enrichAdminAccountRuntime），
// 确保不包含明文代理密码、ID 与号池完全一致，且运行态冷却、状态与显式计量字段（含无限额负值保护）均为最新值。
func (s *Server) projectClearedAdminAccount(canonicalID string, updatedItem map[string]any) map[string]any {
	finalize := func(item map[string]any) map[string]any {
		if item == nil {
			return nil
		}
		if canonicalID != "" && cleanString(item["id"]) == "" {
			item["id"] = canonicalID
		}
		return item
	}
	if updatedItem != nil {
		cloned := make(map[string]any, len(updatedItem))
		for k, v := range updatedItem {
			cloned[k] = v
		}
		if canonicalID != "" {
			cloned["id"] = canonicalID
		}
		projected := []map[string]any{cloned}
		s.enrichAdminAccountRuntime(projected, nil)
		return finalize(projected[0])
	}
	if s != nil {
		allAccounts, loadErr := s.loadAccountsForAPI(context.Background())
		if loadErr == nil {
			for _, raw := range allAccounts {
				if raw == nil {
					continue
				}
				rawSnap, ok := accounts.SnapshotFromRaw(raw)
				if !ok || rawSnap.Identity() != canonicalID {
					continue
				}
				projected := storage.AdminProjectAccounts([]map[string]any{raw})
				s.enrichAdminAccountRuntime(projected, []map[string]any{raw})
				if len(projected) > 0 && projected[0] != nil {
					return finalize(projected[0])
				}
			}
		}
	}
	if s != nil && s.Accounts != nil {
		if latest, found := s.Accounts.GetAccount(canonicalID); found {
			raw := make(map[string]any, len(latest.Fields)+6)
			for k, v := range latest.Fields {
				raw[k] = v
			}
			raw["id"] = latest.Identity()
			if latest.AccessToken != "" && cleanString(raw["access_token"]) == "" {
				raw["access_token"] = latest.AccessToken
			}
			raw["source_type"] = latest.SourceType
			raw["channel_id"] = latest.ChannelID
			raw["status"] = latest.Status
			raw["is_codex"] = latest.IsCodex
			projected := storage.AdminProjectAccounts([]map[string]any{raw})
			s.enrichAdminAccountRuntime(projected, []map[string]any{raw})
			if len(projected) > 0 {
				return finalize(projected[0])
			}
		}
	}
	return nil
}

// handleAPIAccountBatchUpdate 处理 POST /api/accounts/batch-update。as_task=true 返回
// 501 task_owner_python（异步任务路径不支持），不创建任务。
func (s *Server) handleAPIAccountBatchUpdate(w http.ResponseWriter, r *http.Request) {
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
	input, meta, asTask, parseErr := parseAccountBatchUpdateBody(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_batch_update", "account", "", "批量更新账号", "invalid_request", "批量更新账号请求格式错误")
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if asTask {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_batch_update", "account", "", "批量更新账号", "task_owner_python", "异步任务路径未启用")
		s.writeAccountsError(w, r, http.StatusNotImplemented, "task_owner_python",
			"异步任务路径未启用", nil)
		return
	}
	targets, _, valErr := input.ValidateBatchUpdateTargets()
	if valErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_batch_update", "account", "", "批量更新账号", "validation_error", "批量更新账号参数校验未通过")
		s.writeAccountsUpdateError(w, r, valErr)
		return
	}
	if !s.accountsWriteReady(w, r) {
		return
	}
	_, isSQL := s.AccountsRepo.(*accounts.SQLAccountsRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "accounts",
		Action:         "account_batch_update",
		TargetType:     "account",
		TargetLabel:    fmt.Sprintf("批量更新账号（%d 项）", len(targets)),
		ScopeKind:      ops.ScopeKindIDs,
		Scope:          map[string]any{"requested_count": len(targets), "action": input.Action, "status": input.Status},
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_batch_update", map[string]any{
			"account_ids":     input.AccountIDs,
			"access_tokens":   input.AccessTokens,
			"has_account_ids": input.HasAccountIDs,
			"action":          input.Action,
			"status":          input.Status,
		}),
		Summary: fmt.Sprintf("批量更新账号状态（%d 项）", len(targets)),
	})
	if !auditOK {
		return
	}
	result, batchErr := s.AccountsRepo.BatchUpdate(auditCtx, input, meta, actor)
	if batchErr != nil {
		st, code := classifyAccountWriteErr(batchErr)
		txAudit.RecordFailure(r, batchErr, st, code, "批量更新账号未完成")
		s.writeAccountsUpdateError(w, r, batchErr)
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
		Diff:                  map[string]any{"updated": result.Updated, "error_count": len(result.Errors)},
		Summary:               fmt.Sprintf("批量更新账号：更新 %d，未命中 %d", result.Updated, len(result.Errors)),
		ReleaseIdempotencyKey: result.Updated == 0,
	})
	s.enrichAdminAccountRuntime(result.Items, nil)
	payload := map[string]any{
		"updated": result.Updated,
		"errors":  stringSliceOrEmpty(result.Errors),
		"items":   result.Items,
	}
	addAccountsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// handleAPIAccountDelete 处理 DELETE /api/accounts（同步批量删除）。as_task=true 返回
// 501 task_owner_python，不创建任务。items恒为空列表。
func (s *Server) handleAPIAccountDelete(w http.ResponseWriter, r *http.Request) {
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
	input, meta, asTask, parseErr := parseAccountDeleteBody(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_delete", "account", "", "删除账号", "invalid_request", "删除账号请求格式错误")
		s.writeAccountsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if asTask {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_delete", "account", "", "删除账号", "task_owner_python", "异步任务路径未启用")
		s.writeAccountsError(w, r, http.StatusNotImplemented, "task_owner_python",
			"异步任务路径未启用", nil)
		return
	}
	targets, _, valErr := input.ValidateDeleteTargets()
	if valErr != nil {
		s.recordRejectedSyncAudit(r, identity, "accounts", "account_delete", "account", "", "删除账号", "validation_error", "删除账号参数校验未通过")
		s.writeAccountsUpdateError(w, r, valErr)
		return
	}
	if !s.accountsWriteReady(w, r) {
		return
	}
	_, isSQL := s.AccountsRepo.(*accounts.SQLAccountsRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "accounts",
		Action:         "account_delete",
		TargetType:     "account",
		TargetLabel:    fmt.Sprintf("删除账号（%d 项）", len(targets)),
		ScopeKind:      ops.ScopeKindIDs,
		Scope:          map[string]any{"requested_count": len(targets)},
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("accounts", "account_delete", map[string]any{
			"account_ids":     input.AccountIDs,
			"tokens":          input.Tokens,
			"has_account_ids": input.HasAccountIDs,
		}),
		Summary: fmt.Sprintf("删除账号（请求 %d 项）", len(targets)),
	})
	if !auditOK {
		return
	}
	result, deleteErr := s.AccountsRepo.Delete(auditCtx, input, meta, actor)
	if deleteErr != nil {
		st, code := classifyAccountWriteErr(deleteErr)
		txAudit.RecordFailure(r, deleteErr, st, code, "删除账号未完成")
		s.writeAccountsUpdateError(w, r, deleteErr)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:                ops.OpStatusSucceeded,
		Diff:                  map[string]any{"removed": result.Removed},
		Summary:               fmt.Sprintf("删除账号：移除 %d 个", result.Removed),
		ReleaseIdempotencyKey: result.Removed == 0,
	})
	payload := map[string]any{
		"removed": result.Removed,
		"items":   result.Items,
	}
	addAccountsMeta(payload, result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, payload)
}

// accountsWriteReady 校验写入口可用的仓库与后端前提；不满足时写出错误并返回 false。
func (s *Server) accountsWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s != nil && s.AccountsRepo != nil {
		return true
	}
	if s != nil && s.domainNotReady(storage.DomainAccounts) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
		return false
	}
	if s != nil && s.storage() != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
			"Accounts 写入仅支持 JSON 存储后端", nil)
		return false
	}
	s.writeAccountsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"Accounts 写入未启用：仓库未装配", nil)
	return false
}

// validateAccountUpdateInput 校验 update 的 source_type/status/group_id/proxy 引用
// （PRD §C3c）：source type 必须能归属 channel registry，status 只允许项目已有枚举，
// group/proxy 命名引用必须存在。quota 在 DTO 层严格解析，并在此拒绝负数。
func (s *Server) validateAccountUpdateInput(ctx context.Context, input accounts.AccountUpdateInput) error {
	if input.ChannelID != nil {
		cid := strings.ToLower(strings.TrimSpace(*input.ChannelID))
		if cid != "" {
			if _, ok := s.registry().Get(cid); !ok {
				return &accounts.ValidationError{Message: fmt.Sprintf("未知 channel_id：%s", *input.ChannelID)}
			}
		}
	}
	if input.SourceType != nil {
		if !s.knownChannelForSource(*input.SourceType) {
			return &accounts.ValidationError{Message: fmt.Sprintf("未知 source_type：%s", *input.SourceType)}
		}
	}
	if input.Status != nil {
		if !accounts.IsKnownStatus(*input.Status) {
			return &accounts.ValidationError{Message: fmt.Sprintf("未知 status：%s", *input.Status)}
		}
	}
	if input.Quota != nil && *input.Quota < 0 {
		return &accounts.ValidationError{Message: "quota 必须是非负整数"}
	}
	if input.GroupID != nil {
		gid := strings.TrimSpace(*input.GroupID)
		if gid != "" {
			exists, err := s.accountGroupExists(ctx, gid)
			if err != nil {
				return &accounts.UnavailableError{Err: err}
			}
			if !exists {
				return &accounts.ValidationError{Message: "account group not found"}
			}
		}
	}
	if input.Proxy != nil {
		if err := s.validateAccountProxy(*input.Proxy); err != nil {
			return err
		}
	}
	return nil
}

// validateAccountCreateItems 校验 create/import 的 accounts 条目：source_type 必须
// 能归属 channel registry，status 只允许已知枚举，group/proxy 命名引用必须存在。
// token 条目（source_type 缺省 web）恒有效。
func (s *Server) validateAccountCreateItems(ctx context.Context, items []map[string]any) error {
	for _, item := range items {
		if item == nil {
			continue
		}
		if source := cleanString(item["source_type"]); source != "" && !s.knownChannelForSource(source) {
			return &accounts.ValidationError{Message: fmt.Sprintf("未知 source_type：%s", source)}
		}
		if status := cleanString(item["status"]); status != "" && !accounts.IsKnownStatus(status) {
			return &accounts.ValidationError{Message: fmt.Sprintf("未知 status：%s", status)}
		}
		if gid := cleanString(item["group_id"]); gid != "" {
			exists, err := s.accountGroupExists(ctx, gid)
			if err != nil {
				return &accounts.UnavailableError{Err: err}
			}
			if !exists {
				return &accounts.ValidationError{Message: "account group not found"}
			}
		}
		if value, ok := item["proxy"]; ok && value != nil {
			if _, ok := value.(string); !ok {
				return &accounts.ValidationError{Message: "proxy 必须是字符串"}
			}
		}
		if value, ok := item["cookie"]; ok && value != nil {
			if _, ok := value.(string); !ok {
				return &accounts.ValidationError{Message: "cookie 必须是字符串"}
			}
		}
		if value, ok := item["refresh_token"]; ok && value != nil {
			if _, ok := value.(string); !ok {
				return &accounts.ValidationError{Message: "refresh_token 必须是字符串"}
			}
		}
		if value, ok := item["session_token"]; ok && value != nil {
			if _, ok := value.(string); !ok {
				return &accounts.ValidationError{Message: "session_token 必须是字符串"}
			}
		}
		if value, ok := item["quota"]; ok && value != nil {
			quota, valid := strictNonNegativeAccountQuota(value)
			if !valid {
				return &accounts.ValidationError{Message: "quota 必须是非负整数"}
			}
			item["quota"] = quota
		}
		if ref := cleanString(item["proxy"]); ref != "" && !strings.Contains(ref, "[REDACTED]") {
			if err := s.validateAccountProxy(ref); err != nil {
				return err
			}
		}
	}
	return nil
}

func strictNonNegativeAccountQuota(value any) (int, bool) {
	var parsed int64
	switch typed := value.(type) {
	case int:
		if typed < 0 {
			return 0, false
		}
		return typed, true
	case int64:
		parsed = typed
	case json.Number:
		var err error
		parsed, err = typed.Int64()
		if err != nil {
			return 0, false
		}
	case float64:
		if typed < 0 || math.Trunc(typed) != typed || typed > float64(math.MaxInt) {
			return 0, false
		}
		return int(typed), true
	default:
		return 0, false
	}
	if parsed < 0 || uint64(parsed) > uint64(math.MaxInt) {
		return 0, false
	}
	return int(parsed), true
}

// knownChannelForSource 报告 source_type 归一化后能否归属 channel registry
// （PRD：source type 必须能归属 channel registry，未知渠道整体 400）。
func (s *Server) knownChannelForSource(source string) bool {
	channelID := accounts.ChannelIDOf(accounts.NormalizeSourceType(source), "")
	_, ok := s.registry().Get(channelID)
	return ok
}

// accountGroupExists 报告 account group 是否存在（优先读取 SQL jm_account_groups，回退 config）。
func (s *Server) accountGroupExists(ctx context.Context, id string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	want := proxy.SlugID(proxy.StripPrefix(id, "group:"))
	if want == "" {
		return false, nil
	}
	if s != nil {
		s.runtimeMu.RLock()
		grpRepo := s.AccountGroups
		accRepo := s.AccountsRepo
		s.runtimeMu.RUnlock()
		var rawGroups []map[string]any
		var hasSQL bool
		if reader, ok := grpRepo.(sqlAccountGroupsReader); ok && reader != nil {
			groups, err := reader.LoadAccountGroups(ctx)
			if err != nil {
				return false, err
			}
			rawGroups = groups
			hasSQL = true
		} else if reader, ok := accRepo.(sqlAccountGroupsReader); ok && reader != nil {
			groups, err := reader.LoadAccountGroups(ctx)
			if err != nil {
				return false, err
			}
			rawGroups = groups
			hasSQL = true
		}
		if hasSQL {
			for _, group := range rawGroups {
				if proxy.SlugID(cleanString(group["id"])) == want {
					return true, nil
				}
			}
			return false, nil
		}
	}
	cfg := s.config()
	if cfg == nil {
		return true, nil
	}
	for _, group := range cfg.AccountGroups() {
		if proxy.SlugID(cleanString(group["id"])) == want {
			return true, nil
		}
	}
	return false, nil
}

// validateAccountProxy 校验 proxy 引用：空值/global 表示继承；direct 表示显式直连；
// profile:/group: 命名引用必须存在；masked 值交给仓库 round-trip 处理；其余经 proxy.NormalizeProxyURL 规范化。
func (s *Server) validateAccountProxy(ref string) error {
	value := strings.TrimSpace(ref)
	if value == "" || strings.EqualFold(value, "global") || strings.EqualFold(value, proxy.SourceDirect) {
		return nil
	}
	// masked 值：精确相等→保留 raw；修改 host/scheme/port→仓库返回
	// masked_value_requires_full_replacement，此处不拦截。
	if value == "[REDACTED]" || strings.Contains(value, "[REDACTED]@") ||
		strings.Contains(value, "***") || strings.Contains(value, "…") || strings.HasSuffix(value, "...") {
		return nil
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "profile:") {
		id := proxy.SlugID(proxy.StripPrefix(value, "profile:"))
		if id == "" {
			return &accounts.ValidationError{Message: "proxy profile reference 缺少 id"}
		}
		if !s.proxyProfileExists(id) {
			return &accounts.ValidationError{Message: fmt.Sprintf("proxy profile %q 不存在", id)}
		}
		return nil
	}
	if strings.HasPrefix(lower, "group:") {
		id := proxy.SlugID(proxy.StripPrefix(value, "group:"))
		if id == "" {
			return &accounts.ValidationError{Message: "proxy group reference 缺少 id"}
		}
		if !s.proxyGroupExists(id) {
			return &accounts.ValidationError{Message: fmt.Sprintf("proxy group %q 不存在", id)}
		}
		return nil
	}
	normalized := proxy.NormalizeProxyURL(value)
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return &accounts.ValidationError{Message: "无效的 proxy 地址"}
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5h":
		return nil
	default:
		return &accounts.ValidationError{Message: "无效的 proxy 地址"}
	}
}

// proxyProfileExists 报告命名 proxy profile 是否存在（对齐 C3b proxyProfileExists）。
func (s *Server) proxyProfileExists(id string) bool {
	cfg := s.config()
	if cfg == nil {
		return true
	}
	for _, item := range proxy.ConfigList(cfg.Raw()["proxy_profiles"]) {
		if proxy.SlugID(cleanString(item["id"])) == id {
			return true
		}
	}
	return false
}

// proxyGroupExists 报告命名 proxy group 是否存在（对齐 C3b proxyGroupExists）。
func (s *Server) proxyGroupExists(id string) bool {
	cfg := s.config()
	if cfg == nil {
		return true
	}
	for _, item := range proxy.ConfigList(cfg.Raw()["proxy_groups"]) {
		if proxy.SlugID(cleanString(item["id"])) == id {
			return true
		}
	}
	return false
}

// writeAccountsUpdateError 把 AccountRepository 写返回的错误映射为 HTTP 语义。
func (s *Server) writeAccountsUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		s.writeAccountsError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求", nil)
		return
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		s.writeAuditUnavailable(w, r)
		return
	}
	var generation *accounts.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeAccountsError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), &generation.Current)
		return
	}
	var idemConflict *accounts.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		s.writeAccountsError(w, r, http.StatusConflict, "idempotency_conflict", idemConflict.Error(), nil)
		return
	}
	var notFound *accounts.NotFoundError
	if errors.As(err, &notFound) {
		s.writeAccountsError(w, r, http.StatusNotFound, "not_found", notFound.Message, nil)
		return
	}
	var validation *accounts.ValidationError
	if errors.As(err, &validation) {
		s.writeAccountsError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var unavailable *accounts.UnavailableError
	if errors.As(err, &unavailable) {
		// 不向客户端回显内部错误：其中可能包含文件系统绝对路径或凭据相关上下文。
		if s.Logger != nil {
			s.Logger.Error(map[string]any{"event": "accounts_unavailable", "error": unavailable.Error()})
		}
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "accounts_unavailable", "Accounts 写入暂不可用：存储恢复失败", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "cancelled", "Accounts 写入已取消", nil)
		return
	}
	// 500 不回显内部错误/绝对路径，仅记录日志供诊断。
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "accounts_write_failed", "error": err.Error()})
	}
	s.writeAccountsError(w, r, http.StatusInternalServerError, "accounts_write_failed", "Accounts 写入失败，请稍后重试", nil)
}

// writeAccountsError 输出非 /v1 的 {"detail": {...}} 错误体（对齐 Account Groups 写错误）。
func (s *Server) writeAccountsError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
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

// addAccountsMeta 把域 generation/idempotency/degraded 元信息合并进写响应。
func addAccountsMeta(payload map[string]any, result accounts.AccountResult) {
	payload["generation"] = result.Generation
	payload["current_generation"] = result.CurrentGeneration
	payload["previous_generation"] = result.PreviousGeneration
	payload["idempotent"] = result.Idempotent
	payload["degraded"] = result.Degraded
}

func classifyAccountWriteErr(err error) (status, code string) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var generation *accounts.GenerationConflictError
	if errors.As(err, &generation) {
		return ops.OpStatusRejected, "generation_conflict"
	}
	var idemConflict *accounts.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var notFound *accounts.NotFoundError
	if errors.As(err, &notFound) {
		return ops.OpStatusRejected, "not_found"
	}
	var validation *accounts.ValidationError
	if errors.As(err, &validation) {
		return ops.OpStatusRejected, "validation_error"
	}
	var unavailable *accounts.UnavailableError
	if errors.As(err, &unavailable) {
		return ops.OpStatusFailed, "accounts_unavailable"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ops.OpStatusFailed, "cancelled"
	}
	return ops.OpStatusFailed, "accounts_write_failed"
}

var reOpaqueAccountTokenAuditID = regexp.MustCompile(`^token:[0-9a-f]{10}$`)

// safeAccountUpdateAuditTarget 在非严格 ID 模式下过滤旧版 input.ID 中可能混入的原始凭据或超长令牌，
// 仅保留合法稳定 ID 或 token:<10位十六进制> 摘要，杜绝凭据原样落库至 TargetID/TargetLabel。
func safeAccountUpdateAuditTarget(input accounts.AccountUpdateInput) string {
	if input.StrictIDMode() {
		return strings.TrimSpace(input.AccountID)
	}
	rawID := strings.TrimSpace(input.ID)
	if rawID == "" {
		return ""
	}
	if reOpaqueAccountTokenAuditID.MatchString(rawID) {
		return rawID
	}
	if utf8.RuneCountInString(rawID) > 64 {
		return ""
	}
	if strings.TrimSpace(input.AccessToken) != "" && rawID == strings.TrimSpace(input.AccessToken) {
		return ""
	}
	if strings.ContainsAny(rawID, " \t\r\n") || (strings.Contains(rawID, "=") && strings.Contains(rawID, ";")) {
		return ""
	}
	if ops.SanitizeText(rawID, 256) != rawID {
		return ""
	}
	return rawID
}

func firstNonEmptyAccountAuditLabel(item map[string]any, fallback string) string {
	if item != nil {
		if email := cleanString(item["email"]); email != "" {
			return ops.SanitizeText(email, 200)
		}
		if id := cleanString(item["id"]); id != "" {
			return ops.SanitizeText(id, 128)
		}
	}
	return ops.SanitizeText(fallback, 128)
}

// readAccountDomainWriteBody 读取并解析 DomainAccounts 写请求体（jsonio.Unmarshal
// 保留大数），同时解析 expected_generation / idempotency_key 控制元信息。
func readAccountDomainWriteBody(r *http.Request, out *map[string]any) (accounts.WriteMeta, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return accounts.WriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return accounts.WriteMeta{}, fmt.Errorf("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil {
		return accounts.WriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	if raw == nil {
		return accounts.WriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象")
	}
	*out = raw
	return accountDomainWriteMetaFrom(raw)
}

// parseAccountCreateBody 解析 POST /api/accounts 请求体
// （对齐 Python AccountCreateRequest：tokens/accounts/refresh/return_items）。
func parseAccountCreateBody(r *http.Request) (accounts.AccountCreateInput, accounts.WriteMeta, error) {
	var raw map[string]any
	meta, err := readAccountDomainWriteBody(r, &raw)
	if err != nil {
		return accounts.AccountCreateInput{}, meta, err
	}
	tokens, err := strictStringSliceField(raw, "tokens")
	if err != nil {
		return accounts.AccountCreateInput{}, meta, err
	}
	rawAccounts, err := strictObjectSliceField(raw, "accounts")
	if err != nil {
		return accounts.AccountCreateInput{}, meta, err
	}
	refresh, err := strictBoolField(raw, "refresh", true)
	if err != nil {
		return accounts.AccountCreateInput{}, meta, err
	}
	returnItems, err := strictBoolField(raw, "return_items", true)
	if err != nil {
		return accounts.AccountCreateInput{}, meta, err
	}
	return accounts.AccountCreateInput{
		Tokens:      tokens,
		Accounts:    rawAccounts,
		Refresh:     refresh,
		ReturnItems: returnItems,
	}, meta, nil
}

// parseAccountUpdateBody 解析 POST /api/accounts/update 请求体。指针字段区分「未传」
// 与显式 null（null 视为未传，对齐 Python 的 `if value is not None`）。
// 支持 account_id 严格稳定 ID 定位（不回落至凭据匹配，空值拒绝 400），也保留旧版 id 与
// access_token 向后兼容；当显式传入 account_id 或 id 且同时传 access_token 时视为原地替换新值。
func parseAccountUpdateBody(r *http.Request) (accounts.AccountUpdateInput, accounts.WriteMeta, error) {
	var raw map[string]any
	meta, err := readAccountDomainWriteBody(r, &raw)
	if err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	accountIDPtr, err := optionalStringField(raw, "account_id")
	if err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	accountID := ""
	hasAccountID := false
	if accountIDPtr != nil {
		hasAccountID = true
		accountID = *accountIDPtr
		if accountID == "" {
			return accounts.AccountUpdateInput{}, meta, fmt.Errorf("account_id 不能为空")
		}
	}
	idVal, err := strictStringField(raw, "id")
	if err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if accountID != "" && idVal != "" && accountID != idVal {
		return accounts.AccountUpdateInput{}, meta, fmt.Errorf("account_id 与 id 不能同时传入不同的值")
	}
	token, err := strictStringField(raw, "access_token")
	if err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	input := accounts.AccountUpdateInput{
		ID:           strings.TrimSpace(idVal),
		AccountID:    accountID,
		HasAccountID: hasAccountID,
	}
	if !input.StrictIDMode() {
		input.AccessToken = strings.TrimSpace(token)
	}
	// 当请求显式传入 account_id 或 id 定位账号，且同时传入了 access_token 字段时，将 access_token 视为原地更新值。
	if input.AccountID != "" || input.ID != "" {
		if newAccess, optErr := optionalStringField(raw, "access_token"); optErr != nil {
			return accounts.AccountUpdateInput{}, meta, optErr
		} else if newAccess != nil {
			input.NewAccessToken = newAccess
		}
	}
	if newAccess, optErr := optionalStringField(raw, "new_access_token"); optErr != nil {
		return accounts.AccountUpdateInput{}, meta, optErr
	} else if newAccess != nil {
		input.NewAccessToken = newAccess
	}
	if input.RefreshToken, err = optionalStringField(raw, "refresh_token"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.Type, err = optionalStringField(raw, "type"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.SourceType, err = optionalStringField(raw, "source_type"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.ChannelID, err = optionalStringField(raw, "channel_id"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.Status, err = optionalStringField(raw, "status"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.Proxy, err = optionalStringField(raw, "proxy"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.GroupID, err = optionalStringField(raw, "group_id"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.Notes, err = optionalStringField(raw, "notes"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.Cookie, err = optionalStringField(raw, "cookie"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if input.SessionToken, err = optionalStringField(raw, "session_token"); err != nil {
		return accounts.AccountUpdateInput{}, meta, err
	}
	if value, ok := raw["quota"]; ok && value != nil {
		quota, err := strictIntField(raw, "quota")
		if err != nil {
			return accounts.AccountUpdateInput{}, meta, err
		}
		input.Quota = &quota
	}
	return input, meta, nil
}

// parseAccountBatchUpdateBody 解析 POST /api/accounts/batch-update 请求体。
// 返回 asTask 供 handler 在 gate 前拒绝；action 严格限制为 enable|disable|reset。
func parseAccountBatchUpdateBody(r *http.Request) (accounts.AccountBatchUpdateInput, accounts.WriteMeta, bool, error) {
	var raw map[string]any
	meta, err := readAccountDomainWriteBody(r, &raw)
	if err != nil {
		return accounts.AccountBatchUpdateInput{}, meta, false, err
	}
	tokens, err := strictStringSliceField(raw, "access_tokens")
	if err != nil {
		return accounts.AccountBatchUpdateInput{}, meta, false, err
	}
	accountIDs, err := strictStringSliceField(raw, "account_ids")
	if err != nil {
		return accounts.AccountBatchUpdateInput{}, meta, false, err
	}
	rawAccountIDsVal, hasAccountIDsKey := raw["account_ids"]
	hasAccountIDs := hasAccountIDsKey && rawAccountIDsVal != nil
	status, err := strictStringField(raw, "status")
	if err != nil {
		return accounts.AccountBatchUpdateInput{}, meta, false, err
	}
	action, err := strictStringField(raw, "action")
	if err != nil {
		return accounts.AccountBatchUpdateInput{}, meta, false, err
	}
	if action != "" && action != "enable" && action != "disable" && action != "reset" {
		return accounts.AccountBatchUpdateInput{}, meta, false, fmt.Errorf("action 必须是 enable|disable|reset")
	}
	asTask, err := strictBoolField(raw, "as_task", false)
	if err != nil {
		return accounts.AccountBatchUpdateInput{}, meta, false, err
	}
	return accounts.AccountBatchUpdateInput{
		AccessTokens:  tokens,
		AccountIDs:    accountIDs,
		HasAccountIDs: hasAccountIDs,
		Status:        status,
		Action:        action,
	}, meta, asTask, nil
}

// parseAccountDeleteBody 解析 DELETE /api/accounts 请求体（可空 body）。
// 返回 asTask 供 handler 在 gate 前拒绝。
func parseAccountDeleteBody(r *http.Request) (accounts.AccountDeleteInput, accounts.WriteMeta, bool, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return accounts.AccountDeleteInput{}, accounts.WriteMeta{}, false, fmt.Errorf("读取请求体失败：%v", err)
	}
	var raw map[string]any
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
			return accounts.AccountDeleteInput{}, accounts.WriteMeta{}, false, fmt.Errorf("请求体必须是 JSON 对象")
		}
	}
	meta, err := accountDomainWriteMetaFrom(raw)
	if err != nil {
		return accounts.AccountDeleteInput{}, meta, false, err
	}
	tokens, err := strictStringSliceField(raw, "tokens")
	if err != nil {
		return accounts.AccountDeleteInput{}, meta, false, err
	}
	accountIDs, err := strictStringSliceField(raw, "account_ids")
	if err != nil {
		return accounts.AccountDeleteInput{}, meta, false, err
	}
	rawAccountIDsVal, hasAccountIDsKey := raw["account_ids"]
	hasAccountIDs := hasAccountIDsKey && rawAccountIDsVal != nil
	asTask, err := strictBoolField(raw, "as_task", false)
	if err != nil {
		return accounts.AccountDeleteInput{}, meta, false, err
	}
	return accounts.AccountDeleteInput{
		Tokens:        tokens,
		AccountIDs:    accountIDs,
		HasAccountIDs: hasAccountIDs,
	}, meta, asTask, nil
}

// optionalStringField 解析可选字符串字段：缺失/null 返回 nil；存在但类型非 string
// 时返回 400 契约错误。返回的 *string 指向 trim 后的副本。
func optionalStringField(raw map[string]any, field string) (*string, error) {
	value, ok := raw[field]
	if !ok || value == nil {
		return nil, nil
	}
	text, isString := value.(string)
	if !isString {
		return nil, fmt.Errorf("%s 必须是字符串", field)
	}
	trimmed := strings.TrimSpace(text)
	return &trimmed, nil
}

// strictObjectSliceField 解析可选对象数组字段：缺失/null 返回 nil；存在但类型非数组、
// 或含非 object 元素时返回 400 契约错误。
func strictObjectSliceField(raw map[string]any, field string) ([]map[string]any, error) {
	value, ok := raw[field]
	if !ok || value == nil {
		return nil, nil
	}
	list, isList := value.([]any)
	if !isList {
		return nil, fmt.Errorf("%s 必须是对象数组", field)
	}
	out := make([]map[string]any, 0, len(list))
	for index, item := range list {
		object, isObject := item.(map[string]any)
		if !isObject || object == nil {
			return nil, fmt.Errorf("%s[%d] 必须是对象", field, index)
		}
		out = append(out, object)
	}
	return out, nil
}

// strictIntField 解析整数字段：值必须是 json.Number/float/int 的整数值；布尔、字符串、
// 小数、null 返回 400 契约错误（对齐 Pydantic 严格 int 校验，不做隐式强转）。
func strictIntField(raw map[string]any, field string) (int, error) {
	value, ok := raw[field]
	if !ok || value == nil {
		return 0, fmt.Errorf("%s 必须是整数", field)
	}
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s 必须是整数", field)
		}
		return int(number), nil
	case int:
		return typed, nil
	case int64:
		return int(typed), nil
	case float64:
		if typed != math.Trunc(typed) {
			return 0, fmt.Errorf("%s 必须是整数", field)
		}
		return int(typed), nil
	case float32:
		value64 := float64(typed)
		if value64 != math.Trunc(value64) {
			return 0, fmt.Errorf("%s 必须是整数", field)
		}
		return int(value64), nil
	default:
		return 0, fmt.Errorf("%s 必须是整数", field)
	}
}

// stringSliceOrEmpty 把 nil 切片归一化为空数组，保证 JSON 输出为 [] 而非 null。
func stringSliceOrEmpty(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
